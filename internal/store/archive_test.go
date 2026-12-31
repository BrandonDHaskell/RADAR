package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

// TestArchivedCompanyPostingsAreHidden checks every query that feeds the
// pipeline or the operator's review, before archiving, while archived, and
// after re-confirming.
func TestArchivedCompanyPostingsAreHidden(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-archive-%d", time.Now().UnixNano())

	company, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name: "Archive Test Co " + token, ATSType: "greenhouse", ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })

	mk := func(name, screenStatus string) int64 {
		t.Helper()
		p, err := store.UpsertPosting(ctx, pool, store.PostingUpsert{
			CompanyID: company.ID, Source: "greenhouse", ExternalID: token + name, Title: name,
			CanonicalKey: name, ContentHash: "hash-" + name,
		})
		if err != nil {
			t.Fatalf("UpsertPosting(%s): %v", name, err)
		}
		if err := store.SetPostingScreen(ctx, pool, p.ID, screenStatus, nil, "old-profile"); err != nil {
			t.Fatalf("SetPostingScreen(%s): %v", name, err)
		}
		return p.ID
	}
	unembeddedID := mk("unembedded", "passed")
	embeddedID := mk("embedded", "passed")
	mk("excluded", "excluded")

	vec := make([]float32, 1024)
	vec[0] = 1
	if err := store.UpsertPostingEmbedding(ctx, pool, embeddedID, vec, "test-model", "hash-embedded"); err != nil {
		t.Fatalf("UpsertPostingEmbedding: %v", err)
	}

	check := func(phase string, want bool) {
		t.Helper()
		report := func(query string, got bool) {
			t.Helper()
			if got != want {
				t.Errorf("%s: %s includes the posting = %v, want %v", phase, query, got, want)
			}
		}

		screen, err := store.ScreenCandidates(ctx, pool, "new-profile")
		if err != nil {
			t.Fatalf("ScreenCandidates: %v", err)
		}
		report("ScreenCandidates", containsScreenCandidate(screen, embeddedID))

		embedding, err := store.EmbeddingCandidates(ctx, pool)
		if err != nil {
			t.Fatalf("EmbeddingCandidates: %v", err)
		}
		report("EmbeddingCandidates", slices.ContainsFunc(embedding, func(c store.EmbeddingCandidate) bool {
			return c.PostingID == unembeddedID
		}))

		if _, err := pool.Exec(ctx, "DELETE FROM fit_scores WHERE posting_id = $1", embeddedID); err != nil {
			t.Fatalf("clearing fit score: %v", err)
		}
		if _, err := store.RefreshSemanticScores(ctx, pool, vec); err != nil {
			t.Fatalf("RefreshSemanticScores: %v", err)
		}
		var scored bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM fit_scores WHERE posting_id = $1)", embeddedID).Scan(&scored); err != nil {
			t.Fatalf("querying fit score: %v", err)
		}
		report("RefreshSemanticScores", scored)

		verdicts, err := store.VerdictCandidatePool(ctx, pool, "new-profile", store.VerdictLimits{PoolSize: 1000, PerRun: 1000})
		if err != nil {
			t.Fatalf("VerdictCandidatePool: %v", err)
		}
		report("VerdictCandidatePool", slices.Contains(verdicts, embeddedID))

		digest, err := store.DigestPostings(ctx, pool, "new-profile", "", 1000)
		if err != nil {
			t.Fatalf("DigestPostings: %v", err)
		}
		report("DigestPostings", slices.ContainsFunc(digest, func(p store.DigestPosting) bool { return p.ID == embeddedID }))

		excluded, err := store.ExcludedPostings(ctx, pool, 1000)
		if err != nil {
			t.Fatalf("ExcludedPostings: %v", err)
		}
		report("ExcludedPostings", slices.ContainsFunc(excluded, func(e store.ExcludedPosting) bool {
			return e.CompanyName == company.Name
		}))
	}

	setStatus := func(status string) {
		t.Helper()
		if _, err := store.SetCompanyStatus(ctx, pool, company.ID, status); err != nil {
			t.Fatalf("SetCompanyStatus(%s): %v", status, err)
		}
	}

	setStatus(store.CompanyStatusConfirmed)
	check("confirmed", true)
	setStatus(store.CompanyStatusArchived)
	check("archived", false)
	setStatus(store.CompanyStatusConfirmed)
	check("re-confirmed", true)
}
