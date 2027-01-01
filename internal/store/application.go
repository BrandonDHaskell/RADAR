package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ApplicationCloseStatuses are the terminal statuses CloseApplication accepts.
var ApplicationCloseStatuses = []string{"closed_offer", "closed_rejected", "withdrawn"}

// ErrApplicationNotFound is returned when an application id does not exist.
var ErrApplicationNotFound = errors.New("application not found")

// ErrApplicationClosed is returned when applying to a posting whose
// application already has a terminal status.
var ErrApplicationClosed = errors.New("application is closed")

// ErrPostingNotFound is returned when a posting id does not exist.
var ErrPostingNotFound = errors.New("posting not found")

// Application is a row in the applications table.
type Application struct {
	ID               int64
	PostingID        int64
	Status           string
	AppliedAt        *time.Time
	ResumeVariant    string
	UsedCoverLetter  bool
	NextFollowUpDate *time.Time
	Notes            string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// ApplyInput holds the fields accepted when marking a posting applied. When
// the application already exists, a nil field keeps its stored value.
type ApplyInput struct {
	PostingID       int64
	ResumeVariant   *string
	UsedCoverLetter *bool
	AppliedAt       *time.Time // defaults to now; ignored once an applied date is stored
	FollowUpDate    *time.Time
	ClearFollowUp   bool // removes the stored follow-up date; overrides FollowUpDate
	Reopen          bool // allows updating a closed application, returning it to applied
}

// ApplyToPosting marks a posting applied: it creates the application if none
// exists yet, or updates only the fields set in `in` if the operator re-runs
// apply. An interviewing application keeps that status. A closed one is left
// untouched and reported as ErrApplicationClosed unless in.Reopen is set.
// applied_at is set once and preserved across re-runs.
func ApplyToPosting(ctx context.Context, pool *pgxpool.Pool, in ApplyInput) (*Application, error) {
	a := &Application{}
	err := pool.QueryRow(ctx, `
		INSERT INTO applications (posting_id, status, applied_at, resume_variant, used_cover_letter, next_follow_up_date)
		VALUES ($1, 'applied', coalesce($7::timestamptz, now()), NULLIF($2::text, ''), coalesce($3::boolean, false),
		        CASE WHEN $5::boolean THEN NULL ELSE $4::date END)
		ON CONFLICT (posting_id) DO UPDATE SET
			status              = CASE WHEN applications.status = 'interviewing' THEN applications.status ELSE 'applied' END,
			applied_at          = coalesce(applications.applied_at, $7::timestamptz, now()),
			resume_variant      = CASE WHEN $2::text IS NULL THEN applications.resume_variant ELSE NULLIF($2::text, '') END,
			used_cover_letter   = coalesce($3::boolean, applications.used_cover_letter),
			next_follow_up_date = CASE WHEN $5::boolean THEN NULL
			                           ELSE coalesce($4::date, applications.next_follow_up_date) END,
			updated_at          = now()
		WHERE $6::boolean OR applications.`+openApplicationStatusFilter+`
		RETURNING id, posting_id, status, applied_at, coalesce(resume_variant, ''), used_cover_letter,
		          next_follow_up_date, coalesce(notes, ''), created_at, updated_at
	`, in.PostingID, in.ResumeVariant, in.UsedCoverLetter, in.FollowUpDate, in.ClearFollowUp, in.Reopen, in.AppliedAt).Scan(
		&a.ID, &a.PostingID, &a.Status, &a.AppliedAt, &a.ResumeVariant, &a.UsedCoverLetter,
		&a.NextFollowUpDate, &a.Notes, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		// The upsert always returns a row unless its WHERE clause rejected a
		// closed application.
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrApplicationClosed
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return nil, ErrPostingNotFound
		}
		return nil, fmt.Errorf("applying to posting %d: %w", in.PostingID, err)
	}
	return a, nil
}

// CloseApplication transitions an application to a terminal status
// (one of ApplicationCloseStatuses).
func CloseApplication(ctx context.Context, pool *pgxpool.Pool, applicationID int64, status string) (*Application, error) {
	a := &Application{}
	err := pool.QueryRow(ctx, `
		UPDATE applications
		SET status = $2, updated_at = now()
		WHERE id = $1
		RETURNING id, posting_id, status, applied_at, coalesce(resume_variant, ''), used_cover_letter,
		          next_follow_up_date, coalesce(notes, ''), created_at, updated_at
	`, applicationID, status).Scan(
		&a.ID, &a.PostingID, &a.Status, &a.AppliedAt, &a.ResumeVariant, &a.UsedCoverLetter,
		&a.NextFollowUpDate, &a.Notes, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrApplicationNotFound
		}
		return nil, fmt.Errorf("closing application %d: %w", applicationID, err)
	}
	return a, nil
}

// ApplicationSummary is an application joined with its posting's title and
// company, for listing.
type ApplicationSummary struct {
	ID               int64
	PostingID        int64
	CompanyName      string
	PostingTitle     string
	Status           string
	AppliedAt        *time.Time
	NextFollowUpDate *time.Time
}

// ListApplications returns applications, newest first. Closed and withdrawn
// ones, and saved ones whose posting was dismissed, are left out unless
// includeClosed is set.
func ListApplications(ctx context.Context, pool *pgxpool.Pool, includeClosed bool) ([]ApplicationSummary, error) {
	rows, err := pool.Query(ctx, `
		SELECT a.id, a.posting_id, c.name, p.title, a.status, a.applied_at, `+followUpDateSQL("$2")+`
		FROM applications a
		JOIN postings p ON p.id = a.posting_id
		JOIN companies c ON c.id = p.company_id
		WHERE $1::boolean OR (a.`+openApplicationStatusFilter+` AND NOT `+dismissedSavedFilter+`)
		ORDER BY a.applied_at DESC NULLS LAST, a.id DESC
	`, includeClosed, today())
	if err != nil {
		return nil, fmt.Errorf("listing applications: %w", err)
	}
	defer rows.Close()

	var applications []ApplicationSummary
	for rows.Next() {
		var a ApplicationSummary
		if err := rows.Scan(&a.ID, &a.PostingID, &a.CompanyName, &a.PostingTitle, &a.Status,
			&a.AppliedAt, &a.NextFollowUpDate); err != nil {
			return nil, fmt.Errorf("scanning application: %w", err)
		}
		applications = append(applications, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing applications: %w", err)
	}
	return applications, nil
}
