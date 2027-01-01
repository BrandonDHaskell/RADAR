package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ContactTypes are the type values accepted by the contacts table.
var ContactTypes = []string{"recruiter", "hiring_manager", "team_lead", "referral", "other"}

// Contact is a row in the contacts table with the companies it belongs to.
type Contact struct {
	ID          int64
	Name        string
	Title       string
	Type        string
	Email       string
	LinkedInURL string
	Notes       string
	CreatedAt   time.Time
	Companies   []ContactCompany // by name; may be empty
}

// ContactCompany is a company a contact belongs to.
type ContactCompany struct {
	ID   int64
	Name string
}

// At reports whether the contact belongs to a company.
func (c *Contact) At(companyID int64) bool {
	return slices.ContainsFunc(c.Companies, func(cc ContactCompany) bool { return cc.ID == companyID })
}

// CompanyNames returns the contact's companies as a comma-separated list.
func (c *Contact) CompanyNames() string {
	names := make([]string, len(c.Companies))
	for i, cc := range c.Companies {
		names[i] = cc.Name
	}
	return strings.Join(names, ", ")
}

// ContactInput holds everything the operator can set on a contact. Only Name
// is required.
type ContactInput struct {
	Name        string
	Title       string
	Type        string
	Email       string
	LinkedInURL string
	Notes       string
	CompanyIDs  []int64
}

// ContactDetail is a contact with the applications at its companies and the
// messages exchanged with it.
type ContactDetail struct {
	Contact
	Applications []ApplicationCard
	Messages     []ContactMessage // newest first
}

// ContactMessage is a message along with the application it was about.
type ContactMessage struct {
	Message
	ApplicationID int64
	PostingTitle  string
}

const contactSelect = `
	SELECT ct.id, ct.name, coalesce(ct.title, ''), coalesce(ct.type, ''), coalesce(ct.email, ''),
	       coalesce(ct.linkedin_url, ''), coalesce(ct.notes, ''), ct.created_at,
	       coalesce((SELECT json_agg(json_build_object('ID', c.id, 'Name', c.name) ORDER BY c.name, c.id)
	                 FROM contact_companies cc JOIN companies c ON c.id = cc.company_id
	                 WHERE cc.contact_id = ct.id), '[]')
	FROM contacts ct`

// CreateContact adds a contact. It returns ErrCompanyNotFound if one of its
// companies does not exist.
func CreateContact(ctx context.Context, pool *pgxpool.Pool, in ContactInput) (*Contact, error) {
	var id int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO contacts (name, title, type, email, linkedin_url, notes)
			VALUES ($1, NULLIF($2, ''), NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''))
			RETURNING id
		`, in.Name, in.Title, in.Type, in.Email, in.LinkedInURL, in.Notes).Scan(&id); err != nil {
			return err
		}
		return setContactCompanies(ctx, tx, id, in.CompanyIDs)
	})
	if err != nil {
		return nil, contactError("creating contact", err)
	}
	return getContact(ctx, pool, id)
}

// UpdateContact replaces everything in ContactInput, companies included.
func UpdateContact(ctx context.Context, pool *pgxpool.Pool, id int64, in ContactInput) error {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE contacts
			SET name = $2, title = NULLIF($3, ''), type = NULLIF($4, ''), email = NULLIF($5, ''),
			    linkedin_url = NULLIF($6, ''), notes = NULLIF($7, ''), updated_at = now()
			WHERE id = $1
		`, id, in.Name, in.Title, in.Type, in.Email, in.LinkedInURL, in.Notes)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrContactNotFound
		}
		return setContactCompanies(ctx, tx, id, in.CompanyIDs)
	})
	if err != nil {
		return contactError(fmt.Sprintf("updating contact %d", id), err)
	}
	return nil
}

// DeleteContact removes a contact. Messages exchanged with it stay on their
// applications, without a name.
func DeleteContact(ctx context.Context, pool *pgxpool.Pool, id int64) error {
	tag, err := pool.Exec(ctx, `DELETE FROM contacts WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("deleting contact %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrContactNotFound
	}
	return nil
}

func setContactCompanies(ctx context.Context, tx pgx.Tx, id int64, companyIDs []int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM contact_companies WHERE contact_id = $1`, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO contact_companies (contact_id, company_id)
		SELECT DISTINCT $1::bigint, unnest($2::bigint[])
	`, id, companyIDs)
	return err
}

func contactError(action string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrCompanyNotFound
	}
	return fmt.Errorf("%s: %w", action, err)
}

func getContact(ctx context.Context, pool *pgxpool.Pool, id int64) (*Contact, error) {
	rows, err := pool.Query(ctx, contactSelect+` WHERE ct.id = $1`, id)
	if err != nil {
		return nil, fmt.Errorf("getting contact %d: %w", id, err)
	}
	c, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Contact])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrContactNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("getting contact %d: %w", id, err)
	}
	return &c, nil
}

// GetContact returns one contact in full, or ErrContactNotFound.
func GetContact(ctx context.Context, pool *pgxpool.Pool, id int64) (*ContactDetail, error) {
	c, err := getContact(ctx, pool, id)
	if err != nil {
		return nil, err
	}
	d := &ContactDetail{Contact: *c}
	if d.Applications, err = queryApplicationCards(ctx, pool,
		`p.company_id IN (SELECT company_id FROM contact_companies WHERE contact_id = $2)`, id); err != nil {
		return nil, err
	}

	rows, err := pool.Query(ctx, `
		SELECT co.id, co.direction, coalesce(co.channel, ''), coalesce(co.summary, ''), co.occurred_at, a.id, p.title
		FROM correspondence co
		JOIN applications a ON a.id = co.application_id
		JOIN postings p ON p.id = a.posting_id
		WHERE co.contact_id = $1
		ORDER BY co.occurred_at DESC, co.id DESC
	`, id)
	if err != nil {
		return nil, fmt.Errorf("listing messages with contact %d: %w", id, err)
	}
	d.Messages, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ContactMessage, error) {
		m := ContactMessage{Message: Message{ContactName: c.Name}}
		err := row.Scan(&m.ID, &m.Direction, &m.Channel, &m.Summary, &m.OccurredAt, &m.ApplicationID, &m.PostingTitle)
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing messages with contact %d: %w", id, err)
	}
	return d, nil
}

// ListContacts returns every contact, by name.
func ListContacts(ctx context.Context, pool *pgxpool.Pool) ([]Contact, error) {
	rows, err := pool.Query(ctx, contactSelect+` ORDER BY lower(ct.name), ct.id`)
	if err != nil {
		return nil, fmt.Errorf("listing contacts: %w", err)
	}
	contacts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Contact])
	if err != nil {
		return nil, fmt.Errorf("listing contacts: %w", err)
	}
	return contacts, nil
}
