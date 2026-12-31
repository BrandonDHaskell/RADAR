package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

func TestPostingsNotSeenRecentlyAreHidden(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	token := fmt.Sprintf("test-seen-%d", time.Now().UnixNano())

	company, err := store.CreateCompany(ctx, pool, store.NewCompany{
		Name: "Recently Seen Co", ATSType: "greenhouse", ATSToken: token,
	})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })

	vec := make([]float32, 1024)
	vec[0] = 1
	mk := func(name string) int64 {
		t.Helper()
		p, err := store.UpsertPosting(ctx, pool, store.PostingUpsert{
			CompanyID: company.ID, Source: "greenhouse", ExternalID: token + name, Title: name,
			CanonicalKey: name, ContentHash: "hash-" + name,
		})
		if err != nil {
			t.Fatalf("UpsertPosting(%s): %v", name, err)
		}
		if err := store.SetPostingScreen(ctx, pool, p.ID, "passed", nil, "profile"); err != nil {
			t.Fatalf("SetPostingScreen(%s): %v", name, err)
		}
		if err := store.UpsertPostingEmbedding(ctx, pool, p.ID, vec, "test-model", "hash-"+name); err != nil {
			t.Fatalf("UpsertPostingEmbedding(%s): %v", name, err)
		}
		return p.ID
	}
	age := func(id int64, days int) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE postings SET last_seen_at = now() - make_interval(days => $2) WHERE id = $1", id, days); err != nil {
			t.Fatalf("aging posting %d: %v", id, err)
		}
	}
	check := func(phase string, id int64, want bool) {
		t.Helper()
		digest, err := store.DigestPostings(ctx, pool, "profile", "", 1000)
		if err != nil {
			t.Fatalf("DigestPostings: %v", err)
		}
		if got := slices.ContainsFunc(digest, func(p store.DigestPosting) bool { return p.ID == id }); got != want {
			t.Errorf("%s: in digest = %v, want %v", phase, got, want)
		}
		candidates, err := store.VerdictCandidatePool(ctx, pool, "profile", store.VerdictLimits{PoolSize: 1000, PerRun: 1000})
		if err != nil {
			t.Fatalf("VerdictCandidatePool: %v", err)
		}
		if got := slices.Contains(candidates, id); got != want {
			t.Errorf("%s: in verdict pool = %v, want %v", phase, got, want)
		}
	}

	current := mk("current")
	briefOutage := mk("brief outage")
	deadBoard := mk("dead board")
	age(briefOutage, 13)
	age(deadBoard, 15)

	check("seen today", current, true)
	check("unseen for 13 days", briefOutage, true)
	check("unseen for 15 days", deadBoard, false)

	// With no sync at all for months, nothing is stale relative to the rest.
	// Other tests in this package run sequentially and delete their rows, so
	// these three are the newest in the database.
	age(current, 100)
	age(briefOutage, 100)
	age(deadBoard, 100)
	check("long gap between syncs", current, true)
}
