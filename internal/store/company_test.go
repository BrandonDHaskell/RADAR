package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

func TestCompanyCRUD(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-%d", time.Now().UnixNano())

	created, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name:     "Acme Test Co",
		ATSType:  "greenhouse",
		ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", created.ID)
	})

	if created.Status != store.CompanyStatusCandidate {
		t.Errorf("status = %q, want %q", created.Status, store.CompanyStatusCandidate)
	}

	if _, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name:     "Duplicate Co",
		ATSType:  "greenhouse",
		ATSToken: token,
	}); !errors.Is(err, store.ErrDuplicateCompany) {
		t.Errorf("duplicate insert: got err %v, want ErrDuplicateCompany", err)
	}

	all, err := store.ListCompanies(ctx, pool, "")
	if err != nil {
		t.Fatalf("ListCompanies: %v", err)
	}
	if !containsCompany(all, created.ID) {
		t.Errorf("ListCompanies(\"\") did not include company %d", created.ID)
	}

	candidates, err := store.ListCompanies(ctx, pool, store.CompanyStatusCandidate)
	if err != nil {
		t.Fatalf("ListCompanies(candidate): %v", err)
	}
	if !containsCompany(candidates, created.ID) {
		t.Errorf("ListCompanies(candidate) did not include company %d", created.ID)
	}

	confirmed, err := store.SetCompanyStatus(ctx, pool, created.ID, store.CompanyStatusConfirmed)
	if err != nil {
		t.Fatalf("SetCompanyStatus(confirmed): %v", err)
	}
	if confirmed.Status != store.CompanyStatusConfirmed {
		t.Errorf("status = %q, want %q", confirmed.Status, store.CompanyStatusConfirmed)
	}

	archived, err := store.SetCompanyStatus(ctx, pool, created.ID, store.CompanyStatusArchived)
	if err != nil {
		t.Fatalf("SetCompanyStatus(archived): %v", err)
	}
	if archived.Status != store.CompanyStatusArchived {
		t.Errorf("status = %q, want %q", archived.Status, store.CompanyStatusArchived)
	}

	if _, err := store.SetCompanyStatus(ctx, pool, 999999999, store.CompanyStatusConfirmed); !errors.Is(err, store.ErrCompanyNotFound) {
		t.Errorf("SetCompanyStatus(nonexistent): got err %v, want ErrCompanyNotFound", err)
	}
}

func TestSetCompanyStatusRejectsRemovedActiveStatus(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-%d", time.Now().UnixNano())

	created, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name:     "Status Check Co",
		ATSType:  "greenhouse",
		ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", created.ID)
	})

	if _, err := store.SetCompanyStatus(ctx, pool, created.ID, "active"); err == nil {
		t.Error("SetCompanyStatus(active) succeeded, want a CHECK constraint error since active was removed")
	}
}

func containsCompany(companies []store.Company, id int64) bool {
	for _, c := range companies {
		if c.ID == id {
			return true
		}
	}
	return false
}

func TestUpdateCompanyBoard(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-board-%d", time.Now().UnixNano())

	mkCompany := func(atsToken string) *store.Company {
		t.Helper()
		c, err := store.CreateCompany(ctx, pool, store.NewCompany{Name: "Board Test Co", ATSType: "ashby", ATSToken: atsToken})
		if err != nil {
			t.Fatalf("CreateCompany: %v", err)
		}
		t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", c.ID) })
		return c
	}
	company := mkCompany(token)
	other := mkCompany(token + "-other")

	for _, c := range []*store.Company{company, other} {
		if _, err := store.UpsertPosting(ctx, pool, store.PostingUpsert{
			CompanyID: c.ID, Source: "ashby", ExternalID: c.ATSToken, Title: "Role", CanonicalKey: "k", ContentHash: "h",
		}); err != nil {
			t.Fatalf("UpsertPosting: %v", err)
		}
	}
	openCount := func(id int64) int64 {
		t.Helper()
		n, err := store.CountOpenPostings(ctx, pool, id, "ashby")
		if err != nil {
			t.Fatalf("CountOpenPostings: %v", err)
		}
		return n
	}

	got, err := store.UpdateCompanyBoard(ctx, pool, company.ID, "", token+" with spaces")
	if err != nil {
		t.Fatalf("UpdateCompanyBoard(token): %v", err)
	}
	if got.ATSType != "ashby" || got.ATSToken != token+" with spaces" {
		t.Errorf("after token change = (%q, %q), want the type kept and the token replaced", got.ATSType, got.ATSToken)
	}
	if n := openCount(company.ID); n != 1 {
		t.Errorf("open postings after token change = %d, want 1 (sync expires them)", n)
	}

	if _, err := store.UpdateCompanyBoard(ctx, pool, company.ID, "", other.ATSToken); !errors.Is(err, store.ErrDuplicateCompany) {
		t.Errorf("reusing another company's board: got err %v, want ErrDuplicateCompany", err)
	}

	got, err = store.UpdateCompanyBoard(ctx, pool, company.ID, "greenhouse", "")
	if err != nil {
		t.Fatalf("UpdateCompanyBoard(type): %v", err)
	}
	if got.ATSType != "greenhouse" || got.ATSToken != token+" with spaces" {
		t.Errorf("after type change = (%q, %q), want the type replaced and the token kept", got.ATSType, got.ATSToken)
	}
	if n := openCount(company.ID); n != 0 {
		t.Errorf("open postings from the old ATS = %d, want 0", n)
	}
	if n := openCount(other.ID); n != 1 {
		t.Errorf("another company's open postings = %d, want 1", n)
	}

	if _, err := store.UpdateCompanyBoard(ctx, pool, 999999999, "", "x"); !errors.Is(err, store.ErrCompanyNotFound) {
		t.Errorf("UpdateCompanyBoard(nonexistent): got err %v, want ErrCompanyNotFound", err)
	}
}
