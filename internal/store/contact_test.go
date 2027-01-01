package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/BrandonDHaskell/RADAR/internal/store"
	"github.com/BrandonDHaskell/RADAR/migrations"
)

func contactCompany(t *testing.T, pool *pgxpool.Pool, name string) int64 {
	t.Helper()
	company, err := store.CreateCompany(context.Background(), pool, store.NewCompany{
		Name: name, ATSType: "greenhouse", ATSToken: fmt.Sprintf("test-contact-%s-%d", name, time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })
	return company.ID
}

func addContact(t *testing.T, pool *pgxpool.Pool, in store.ContactInput) *store.Contact {
	t.Helper()
	c, err := store.CreateContact(context.Background(), pool, in)
	if err != nil {
		t.Fatalf("CreateContact: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM contacts WHERE id = $1", c.ID) })
	return c
}

func TestContactCRUD(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	beta, alpha := contactCompany(t, pool, "Beta"), contactCompany(t, pool, "Alpha")

	c := addContact(t, pool, store.ContactInput{
		Name: "Jamie Recruiter", Type: "recruiter", Email: "jamie@example.com", CompanyIDs: []int64{beta, alpha, beta},
	})
	if got := c.CompanyNames(); got != "Alpha, Beta" {
		t.Errorf("CompanyNames = %q, want both, by name", got)
	}
	if c.Type != "recruiter" || c.Email != "jamie@example.com" || !c.At(beta) || c.At(-1) {
		t.Errorf("created %+v", c)
	}

	in := store.ContactInput{Name: "Jamie R", Title: "Partner", LinkedInURL: "https://example.com/j", Notes: "Calls back"}
	if err := store.UpdateContact(ctx, pool, c.ID, in); err != nil {
		t.Fatalf("UpdateContact: %v", err)
	}
	d, err := store.GetContact(ctx, pool, c.ID)
	if err != nil {
		t.Fatalf("GetContact: %v", err)
	}
	if d.Name != in.Name || d.Title != in.Title || d.LinkedInURL != in.LinkedInURL || d.Notes != in.Notes || d.Type != "" || len(d.Companies) != 0 {
		t.Errorf("updated to %+v, want every field replaced", d.Contact)
	}
	all, err := store.ListContacts(ctx, pool)
	if err != nil {
		t.Fatalf("ListContacts: %v", err)
	}
	if !slices.ContainsFunc(all, func(o store.Contact) bool { return o.ID == c.ID }) {
		t.Error("ListContacts left out a contact without a company")
	}

	// A failed change leaves nothing behind.
	ghost := store.ContactInput{Name: "Ghost", CompanyIDs: []int64{alpha, 999999999}}
	if _, err := store.CreateContact(ctx, pool, ghost); !errors.Is(err, store.ErrCompanyNotFound) {
		t.Errorf("CreateContact(unknown company) = %v, want ErrCompanyNotFound", err)
	}
	if err := store.UpdateContact(ctx, pool, c.ID, ghost); !errors.Is(err, store.ErrCompanyNotFound) {
		t.Errorf("UpdateContact(unknown company) = %v, want ErrCompanyNotFound", err)
	}
	if d, err = store.GetContact(ctx, pool, c.ID); err != nil || d.Name != in.Name {
		t.Errorf("after a failed update: %v, %v", d, err)
	}

	if err := store.DeleteContact(ctx, pool, c.ID); err != nil {
		t.Fatalf("DeleteContact: %v", err)
	}
	_, getErr := store.GetContact(ctx, pool, c.ID)
	for what, err := range map[string]error{
		"GetContact": getErr, "DeleteContact": store.DeleteContact(ctx, pool, c.ID), "UpdateContact": store.UpdateContact(ctx, pool, c.ID, in),
	} {
		if !errors.Is(err, store.ErrContactNotFound) {
			t.Errorf("%s after deletion = %v, want ErrContactNotFound", what, err)
		}
	}
}

// A recruiter outside the company can be attached to its messages, and the
// messages outlive the contact.
func TestContactApplicationsAndMessages(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	id := f.saved("a")
	inside := addContact(t, f.pool, store.ContactInput{Name: "Inside", CompanyIDs: []int64{f.companyID}})
	agency := addContact(t, f.pool, store.ContactInput{Name: "Agency"})

	a := f.application(id)
	named := func(list []store.Contact, id int64) bool {
		return slices.ContainsFunc(list, func(c store.Contact) bool { return c.ID == id })
	}
	if !named(a.Contacts, inside.ID) || named(a.Contacts, agency.ID) || !named(a.OtherContacts, agency.ID) || named(a.OtherContacts, inside.ID) {
		t.Errorf("Contacts = %+v, OtherContacts = %+v", a.Contacts, a.OtherContacts)
	}

	_, err := store.LogCorrespondence(ctx, f.pool, store.NewCorrespondence{
		ApplicationID: id, ContactID: &agency.ID, Direction: "inbound", Channel: "email", Summary: "Hello",
	})
	f.must(err)
	d, err := store.GetContact(ctx, f.pool, agency.ID)
	f.must(err)
	if len(d.Applications) != 0 || len(d.Messages) != 1 || d.Messages[0].Summary != "Hello" || d.Messages[0].ApplicationID != id {
		t.Errorf("agency contact: %+v", d)
	}
	d, err = store.GetContact(ctx, f.pool, inside.ID)
	f.must(err)
	if len(d.Applications) != 1 || d.Applications[0].ID != id || len(d.Messages) != 0 {
		t.Errorf("company contact: %+v", d)
	}

	f.must(store.DeleteContact(ctx, f.pool, agency.ID))
	if m := f.application(id).Messages; len(m) != 1 || m[0].Summary != "Hello" || m[0].ContactName != "" {
		t.Errorf("Messages = %+v, want the message kept without a name", m)
	}
}

func TestContactCompaniesMigration(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	first, second := contactCompany(t, pool, "First"), contactCompany(t, pool, "Second")
	both := addContact(t, pool, store.ContactInput{Name: "Both", CompanyIDs: []int64{first, second}})
	neither := addContact(t, pool, store.ContactInput{Name: "Neither"})

	// Rolled back, so other tests keep the current schema.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	run := func(name string) {
		t.Helper()
		sql, err := migrations.FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	run("0008_contact_companies.down.sql")
	var bothCompany, neitherCompany *int64
	if err := tx.QueryRow(ctx, `SELECT (SELECT company_id FROM contacts WHERE id = $1), (SELECT company_id FROM contacts WHERE id = $2)`,
		both.ID, neither.ID).Scan(&bothCompany, &neitherCompany); err != nil {
		t.Fatal(err)
	}
	if bothCompany == nil || *bothCompany != first || neitherCompany != nil {
		t.Errorf("after down: %v and %v, want the first company and none", bothCompany, neitherCompany)
	}

	run("0008_contact_companies.up.sql")
	var links []int64
	if err := tx.QueryRow(ctx, `SELECT array_agg(company_id) FROM contact_companies WHERE contact_id IN ($1, $2)`,
		both.ID, neither.ID).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(links, []int64{first}) {
		t.Errorf("after up: companies %v, want the existing link %d kept", links, first)
	}
}
