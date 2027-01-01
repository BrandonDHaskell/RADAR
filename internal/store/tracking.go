package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ApplicationStatuses are the values applications.status can take, in the
// order an application moves through them.
var ApplicationStatuses = []string{"identified", "applied", "interviewing", "closed_offer", "closed_rejected", "withdrawn"}

// undoWindow limits how long a logged message can be undone, in SQL.
const undoWindow = "interval '1 hour'"

// followUpDateSQL returns SQL for when an application next needs attention:
// the earliest of its own follow-up date and any reminders left on its
// correspondence. An undated reminder is due now. It expects applications
// aliased as a; todayParam is the placeholder holding today().
func followUpDateSQL(todayParam string) string {
	return `least(a.next_follow_up_date, (
		SELECT min(coalesce(co.follow_up_date, ` + todayParam + `::date))
		FROM correspondence co WHERE co.application_id = a.id AND co.follow_up_needed))`
}

// today is the current date where the operator is. The database server may
// run in another time zone, so its CURRENT_DATE can be a day off.
func today() string { return time.Now().Format("2006-01-02") }

// ApplicationCard is one application on the tracking screen's list.
type ApplicationCard struct {
	ID           int64
	PostingID    int64
	PostingTitle string
	CompanyName  string
	Status       string
	FollowUpDate *time.Time // the earliest reminder, or nil
	Due          bool       // open, with a follow-up date that has arrived
}

// ApplicationDetail is everything the tracking screen shows about one
// application.
type ApplicationDetail struct {
	ApplicationCard
	CompanyID       int64
	AppliedAt       *time.Time
	ResumeVariant   string
	UsedCoverLetter bool
	Notes           string
	ApplyURL        string
	Messages        []Message // newest first
	Contacts        []Contact // people at the company
	OtherContacts   []Contact // everyone else
}

// Message is a correspondence entry with its contact's name.
type Message struct {
	ID          int64
	Direction   string
	Channel     string
	Summary     string
	ContactName string
	OccurredAt  time.Time
}

// applicationCardColumns expects today() as $1.
var applicationCardColumns = `a.id, a.posting_id, p.title, c.name, a.status, ` + followUpDateSQL("$1") + `, ` + followUpDueSQL

var followUpDueSQL = `(a.` + openApplicationStatusFilter + ` AND ` + followUpDateSQL("$1") + ` <= $1::date) IS TRUE`

const applicationTables = `
	FROM applications a
	JOIN postings p ON p.id = a.posting_id
	JOIN companies c ON c.id = p.company_id`

func (c *ApplicationCard) fields() []any {
	return []any{&c.ID, &c.PostingID, &c.PostingTitle, &c.CompanyName, &c.Status, &c.FollowUpDate, &c.Due}
}

// ListApplicationCards returns every application, closed ones included,
// soonest follow-up first. Saved ones whose posting was dismissed are left
// out.
func ListApplicationCards(ctx context.Context, pool *pgxpool.Pool) ([]ApplicationCard, error) {
	return queryApplicationCards(ctx, pool, "true")
}

// queryApplicationCards returns the cards matching a SQL condition, whose
// arguments start at $2.
func queryApplicationCards(ctx context.Context, pool *pgxpool.Pool, where string, args ...any) ([]ApplicationCard, error) {
	rows, err := pool.Query(ctx, `
		SELECT `+applicationCardColumns+applicationTables+`
		WHERE NOT `+dismissedSavedFilter+` AND `+where+`
		ORDER BY 6 NULLS LAST, a.applied_at DESC NULLS LAST, a.id DESC
	`, append([]any{today()}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("listing application cards: %w", err)
	}
	defer rows.Close()

	var cards []ApplicationCard
	for rows.Next() {
		var c ApplicationCard
		if err := rows.Scan(c.fields()...); err != nil {
			return nil, fmt.Errorf("scanning application card: %w", err)
		}
		cards = append(cards, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing application cards: %w", err)
	}
	return cards, nil
}

// CountDueApplications counts the cards ListApplicationCards marks as due.
func CountDueApplications(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `
		SELECT count(*)`+applicationTables+`
		WHERE NOT `+dismissedSavedFilter+` AND `+followUpDueSQL, today()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting due applications: %w", err)
	}
	return n, nil
}

// GetApplication returns one application with its messages and the contacts
// at its company, or ErrApplicationNotFound.
func GetApplication(ctx context.Context, pool *pgxpool.Pool, id int64) (*ApplicationDetail, error) {
	d := &ApplicationDetail{}
	err := pool.QueryRow(ctx, `
		SELECT `+applicationCardColumns+`, c.id, a.applied_at, coalesce(a.resume_variant, ''), a.used_cover_letter,
		       coalesce(a.notes, ''), coalesce(p.apply_url, p.source_url, '')`+applicationTables+`
		WHERE a.id = $2
	`, today(), id).Scan(append(d.fields(),
		&d.CompanyID, &d.AppliedAt, &d.ResumeVariant, &d.UsedCoverLetter, &d.Notes, &d.ApplyURL)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrApplicationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("getting application %d: %w", id, err)
	}

	rows, err := pool.Query(ctx, `
		SELECT co.id, co.direction, coalesce(co.channel, ''), coalesce(co.summary, ''), coalesce(ct.name, ''), co.occurred_at
		FROM correspondence co
		LEFT JOIN contacts ct ON ct.id = co.contact_id
		WHERE co.application_id = $1
		ORDER BY co.occurred_at DESC, co.id DESC
	`, id)
	if err != nil {
		return nil, fmt.Errorf("listing messages for application %d: %w", id, err)
	}
	d.Messages, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Message])
	if err != nil {
		return nil, fmt.Errorf("listing messages for application %d: %w", id, err)
	}

	contacts, err := ListContacts(ctx, pool)
	if err != nil {
		return nil, err
	}
	for _, c := range contacts {
		if c.At(d.CompanyID) {
			d.Contacts = append(d.Contacts, c)
		} else {
			d.OtherContacts = append(d.OtherContacts, c)
		}
	}
	return d, nil
}

// ApplicationUpdate holds changes to an application. A nil field keeps its
// stored value.
type ApplicationUpdate struct {
	Status    *string
	AppliedAt *time.Time
	Notes     *string
	// FollowUp replaces every reminder on the application, including those
	// left on its correspondence.
	FollowUp *FollowUpChange
}

// FollowUpChange sets the next follow-up date. A nil Date means none.
type FollowUpChange struct {
	Date *time.Time
}

// UpdateApplication applies u. An "identified" application has no applied
// date; moving it to any other status records now unless u has a date.
func UpdateApplication(ctx context.Context, pool *pgxpool.Pool, id int64, u ApplicationUpdate) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE applications
			SET status     = coalesce($2, status),
			    applied_at = CASE WHEN coalesce($2, status) <> 'identified' THEN coalesce($3, applied_at, now()) END,
			    notes      = CASE WHEN $4::text IS NULL THEN notes ELSE NULLIF($4::text, '') END,
			    updated_at = now()
			WHERE id = $1
		`, id, u.Status, u.AppliedAt, u.Notes)
		if err != nil {
			return fmt.Errorf("updating application %d: %w", id, err)
		}
		if tag.RowsAffected() == 0 {
			return ErrApplicationNotFound
		}
		if u.FollowUp != nil {
			return replaceFollowUp(ctx, tx, id, u.FollowUp.Date)
		}
		return nil
	})
}

// replaceFollowUp makes date the application's only reminder.
func replaceFollowUp(ctx context.Context, tx pgx.Tx, applicationID int64, date *time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE applications SET next_follow_up_date = $2, updated_at = now() WHERE id = $1
	`, applicationID, date); err != nil {
		return fmt.Errorf("setting follow-up for application %d: %w", applicationID, err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE correspondence SET follow_up_needed = false WHERE application_id = $1 AND follow_up_needed
	`, applicationID); err != nil {
		return fmt.Errorf("clearing reminders for application %d: %w", applicationID, err)
	}
	return nil
}

// clearDueFollowUps drops the application's reminders that have come due and
// keeps later ones.
func clearDueFollowUps(ctx context.Context, tx pgx.Tx, applicationID int64) error {
	if _, err := tx.Exec(ctx, `
		UPDATE applications SET next_follow_up_date = NULL, updated_at = now()
		WHERE id = $1 AND next_follow_up_date <= $2::date
	`, applicationID, today()); err != nil {
		return fmt.Errorf("clearing follow-up for application %d: %w", applicationID, err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE correspondence SET follow_up_needed = false
		WHERE application_id = $1 AND follow_up_needed AND (follow_up_date IS NULL OR follow_up_date <= $2::date)
	`, applicationID, today()); err != nil {
		return fmt.Errorf("clearing reminders for application %d: %w", applicationID, err)
	}
	return nil
}

// UndoCorrespondence removes a message logged within the last hour and puts
// the application's reminder back to followUp. It returns
// ErrApplicationInUse if there is no such message.
func UndoCorrespondence(ctx context.Context, pool *pgxpool.Pool, applicationID, messageID int64, followUp *time.Time) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM correspondence
			WHERE id = $2 AND application_id = $1 AND created_at > now() - `+undoWindow+`
		`, applicationID, messageID)
		if err != nil {
			return fmt.Errorf("removing message %d: %w", messageID, err)
		}
		if tag.RowsAffected() == 0 {
			return ErrApplicationInUse
		}
		return replaceFollowUp(ctx, tx, applicationID, followUp)
	})
}
