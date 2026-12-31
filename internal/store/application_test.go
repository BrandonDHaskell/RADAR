package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

func TestApplyToPostingCreatesAndUpdates(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-apply-%d", time.Now().UnixNano())

	company, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name: "Apply Test Co", ATSType: "greenhouse", ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })

	posting, err := store.UpsertPosting(ctx, pool, store.PostingUpsert{
		CompanyID: company.ID, Source: "greenhouse", ExternalID: "ext-apply",
		Title: "Automation Engineer", CanonicalKey: "apply test co|automation engineer|", ContentHash: "hash-1",
	})
	if err != nil {
		t.Fatalf("UpsertPosting: %v", err)
	}

	a, err := store.ApplyToPosting(ctx, pool, store.ApplyInput{PostingID: posting.ID, ResumeVariant: ptr("general"), UsedCoverLetter: ptr(true)})
	if err != nil {
		t.Fatalf("ApplyToPosting: %v", err)
	}
	if a.Status != "applied" {
		t.Errorf("Status = %q, want %q", a.Status, "applied")
	}
	if a.AppliedAt == nil {
		t.Error("AppliedAt is nil, want set")
	}
	if a.ResumeVariant != "general" {
		t.Errorf("ResumeVariant = %q, want %q", a.ResumeVariant, "general")
	}
	firstAppliedAt := *a.AppliedAt

	followUp := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	updated, err := store.ApplyToPosting(ctx, pool, store.ApplyInput{PostingID: posting.ID, ResumeVariant: ptr("swe-focused"), UsedCoverLetter: ptr(false), FollowUpDate: &followUp})
	if err != nil {
		t.Fatalf("ApplyToPosting (re-run): %v", err)
	}
	if updated.ID != a.ID {
		t.Errorf("re-applying created a new row: %d != %d", updated.ID, a.ID)
	}
	if updated.ResumeVariant != "swe-focused" {
		t.Errorf("ResumeVariant after re-run = %q, want %q", updated.ResumeVariant, "swe-focused")
	}
	if updated.UsedCoverLetter {
		t.Error("UsedCoverLetter after re-run = true, want false")
	}
	if updated.NextFollowUpDate == nil || !updated.NextFollowUpDate.Equal(followUp) {
		t.Errorf("NextFollowUpDate = %v, want %v", updated.NextFollowUpDate, followUp)
	}
	if !updated.AppliedAt.Equal(firstAppliedAt) {
		t.Errorf("AppliedAt changed on re-run: %v != %v (should be preserved)", updated.AppliedAt, firstAppliedAt)
	}

	if _, err := store.ApplyToPosting(ctx, pool, store.ApplyInput{PostingID: 999999999}); !errors.Is(err, store.ErrPostingNotFound) {
		t.Errorf("ApplyToPosting(nonexistent posting): got err %v, want ErrPostingNotFound", err)
	}
}

func TestCloseApplication(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-close-%d", time.Now().UnixNano())

	company, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name: "Close Test Co", ATSType: "greenhouse", ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })

	posting, err := store.UpsertPosting(ctx, pool, store.PostingUpsert{
		CompanyID: company.ID, Source: "greenhouse", ExternalID: "ext-close",
		Title: "Technical Support Engineer", CanonicalKey: "close test co|technical support engineer|", ContentHash: "hash-1",
	})
	if err != nil {
		t.Fatalf("UpsertPosting: %v", err)
	}

	a, err := store.ApplyToPosting(ctx, pool, store.ApplyInput{PostingID: posting.ID})
	if err != nil {
		t.Fatalf("ApplyToPosting: %v", err)
	}

	open, err := store.ListApplications(ctx, pool, false)
	if err != nil {
		t.Fatalf("ListApplications: %v", err)
	}
	if !slices.ContainsFunc(open, func(s store.ApplicationSummary) bool { return s.ID == a.ID }) {
		t.Error("open application is missing from the default list")
	}

	closed, err := store.CloseApplication(ctx, pool, a.ID, "closed_rejected")
	if err != nil {
		t.Fatalf("CloseApplication: %v", err)
	}
	listed := func(includeClosed bool) bool {
		t.Helper()
		applications, err := store.ListApplications(ctx, pool, includeClosed)
		if err != nil {
			t.Fatalf("ListApplications: %v", err)
		}
		return slices.ContainsFunc(applications, func(s store.ApplicationSummary) bool {
			return s.ID == a.ID && s.PostingID == posting.ID && s.CompanyName == "Close Test Co"
		})
	}
	if listed(false) {
		t.Error("closed application is in the default list, want it hidden")
	}
	if !listed(true) {
		t.Error("closed application is missing from the full list")
	}
	if closed.Status != "closed_rejected" {
		t.Errorf("Status = %q, want %q", closed.Status, "closed_rejected")
	}

	if _, err := store.CloseApplication(ctx, pool, 999999999, "withdrawn"); !errors.Is(err, store.ErrApplicationNotFound) {
		t.Errorf("CloseApplication(nonexistent): got err %v, want ErrApplicationNotFound", err)
	}
}

func TestApplyToPostingRerunKeepsUnsetFields(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-reapply-%d", time.Now().UnixNano())

	company, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name: "Reapply Test Co", ATSType: "greenhouse", ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })

	posting, err := store.UpsertPosting(ctx, pool, store.PostingUpsert{
		CompanyID: company.ID, Source: "greenhouse", ExternalID: token,
		Title: "Automation Engineer", CanonicalKey: "reapply test co|automation engineer|", ContentHash: "hash-1",
	})
	if err != nil {
		t.Fatalf("UpsertPosting: %v", err)
	}

	apply := func(in store.ApplyInput) *store.Application {
		t.Helper()
		in.PostingID = posting.ID
		a, err := store.ApplyToPosting(ctx, pool, in)
		if err != nil {
			t.Fatalf("ApplyToPosting(%+v): %v", in, err)
		}
		return a
	}
	followUp := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	apply(store.ApplyInput{ResumeVariant: ptr("general"), UsedCoverLetter: ptr(true)})
	a := apply(store.ApplyInput{FollowUpDate: &followUp})
	if a.ResumeVariant != "general" || !a.UsedCoverLetter {
		t.Errorf("setting only the follow-up gave (%q, %v), want (%q, true)", a.ResumeVariant, a.UsedCoverLetter, "general")
	}

	a = apply(store.ApplyInput{ResumeVariant: ptr("support")})
	if a.NextFollowUpDate == nil || !a.NextFollowUpDate.Equal(followUp) {
		t.Errorf("NextFollowUpDate = %v, want %v kept", a.NextFollowUpDate, followUp)
	}

	if a = apply(store.ApplyInput{ClearFollowUp: true}); a.NextFollowUpDate != nil {
		t.Errorf("NextFollowUpDate = %v after clearing, want nil", a.NextFollowUpDate)
	}

	if _, err := pool.Exec(ctx, "UPDATE applications SET status = 'interviewing' WHERE id = $1", a.ID); err != nil {
		t.Fatalf("setting interviewing: %v", err)
	}
	if a = apply(store.ApplyInput{}); a.Status != "interviewing" {
		t.Errorf("Status = %q, want interviewing kept", a.Status)
	}

	for _, status := range store.ApplicationCloseStatuses {
		if _, err := store.CloseApplication(ctx, pool, a.ID, status); err != nil {
			t.Fatalf("CloseApplication(%s): %v", status, err)
		}
		_, err := store.ApplyToPosting(ctx, pool, store.ApplyInput{PostingID: posting.ID, ResumeVariant: ptr("changed")})
		if !errors.Is(err, store.ErrApplicationClosed) {
			t.Errorf("ApplyToPosting on %s: got err %v, want ErrApplicationClosed", status, err)
		}
		if a = apply(store.ApplyInput{Reopen: true}); a.Status != "applied" || a.ResumeVariant != "support" {
			t.Errorf("reopening %s gave (%q, %q), want (applied, support)", status, a.Status, a.ResumeVariant)
		}
	}
}
