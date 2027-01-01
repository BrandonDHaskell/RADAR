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
)

const reviewProfileHash = "review-profile-hash"

type reviewFixture struct {
	t         *testing.T
	pool      *pgxpool.Pool
	companyID int64
	company   string
}

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	pool := openTestPool(t)
	name := fmt.Sprintf("Review Test Co %d", time.Now().UnixNano())
	c, err := store.CreateCompany(context.Background(), pool, store.NewCompany{Name: name, ATSType: "greenhouse", ATSToken: name})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", c.ID) })
	return &reviewFixture{t: t, pool: pool, companyID: c.ID, company: name}
}

// posting upserts a screened-in posting with an embedding, and a fresh model
// verdict unless verdict is empty.
func (f *reviewFixture) posting(externalID, contentHash, verdict string, score float32) int64 {
	f.t.Helper()
	ctx := context.Background()
	p, err := store.UpsertPosting(ctx, f.pool, store.PostingUpsert{
		CompanyID: f.companyID, Source: "greenhouse", ExternalID: f.company + externalID, Title: "Role " + externalID,
		CanonicalKey: f.company + externalID, ContentHash: contentHash, Description: "About the role",
	})
	if err != nil {
		f.t.Fatalf("UpsertPosting: %v", err)
	}
	f.must(store.SetPostingScreen(ctx, f.pool, p.ID, "passed", nil, reviewProfileHash))
	vec := make([]float32, 1024)
	vec[0] = 1
	f.must(store.UpsertPostingEmbedding(ctx, f.pool, p.ID, vec, "test-model", contentHash))
	if verdict != "" {
		ph, reasoning, tag := reviewProfileHash, "Model reasoning", "automation-engineer"
		f.must(store.UpsertVerdict(ctx, f.pool, store.Verdict{PostingID: p.ID, LLMVerdict: &verdict, LLMReasoning: &reasoning,
			MatchedRoleTag: &tag, VerdictProfileHash: &ph, VerdictContentHash: &contentHash}))
	}
	_, err = f.pool.Exec(ctx, `
		INSERT INTO fit_scores (posting_id, semantic_score) VALUES ($1, $2)
		ON CONFLICT (posting_id) DO UPDATE SET semantic_score = EXCLUDED.semantic_score`, p.ID, score)
	f.must(err)
	return p.ID
}

func (f *reviewFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// list returns the ids ListJobs yields for this fixture's company.
func (f *reviewFixture) list(filter store.JobFilter) []int64 {
	f.t.Helper()
	filter.Limit = 100
	if filter.Search == "" {
		filter.Search = f.company
	}
	jobs, err := store.ListJobs(context.Background(), f.pool, reviewProfileHash, filter)
	f.must(err)
	ids := []int64{}
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	return ids
}

func (f *reviewFixture) wantList(what string, filter store.JobFilter, want ...int64) {
	f.t.Helper()
	if got := f.list(filter); !slices.Equal(got, append([]int64{}, want...)) {
		f.t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func (f *reviewFixture) job(id int64) *store.Job {
	f.t.Helper()
	j, err := store.GetJob(context.Background(), f.pool, reviewProfileHash, id)
	f.must(err)
	return j
}

func TestListJobsFiltersAndOrder(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	skip := f.posting("skip", "h1", "skip", 0.9)
	pursue := f.posting("pursue", "h2", "pursue", 0.5)
	none := f.posting("none", "h3", "", 0.8)
	excluded := f.posting("excluded", "h4", "pursue", 0.9)
	reason := "location"
	f.must(store.SetPostingScreen(ctx, f.pool, excluded, "excluded", &reason, reviewProfileHash))

	f.wantList("any verdict", store.JobFilter{State: store.JobNew}, pursue, skip, none)
	f.wantList("judged", store.JobFilter{State: store.JobNew, Verdict: store.VerdictJudged}, pursue, skip)
	f.wantList("unjudged", store.JobFilter{State: store.JobNew, Verdict: store.VerdictUnjudged}, none)
	f.wantList("search ignores case", store.JobFilter{State: store.JobNew, Search: "PURSUE " + f.company}, pursue)
	f.wantList("search takes wildcards literally", store.JobFilter{State: store.JobNew, Search: "%" + f.company})
	f.wantList("other role", store.JobFilter{State: store.JobNew, RoleTag: "technical-program-manager"})

	// The operator's call replaces the model's in filters without moving the
	// posting in the list.
	f.must(store.SetReviewVerdict(ctx, f.pool, skip, "pursue"))
	f.must(store.SetReviewVerdict(ctx, f.pool, pursue, "skip"))
	f.wantList("order is stable", store.JobFilter{State: store.JobNew, Verdict: store.VerdictJudged}, pursue, skip)
	f.wantList("filter uses the operator's call", store.JobFilter{State: store.JobNew, Verdict: "pursue"}, skip)

	f.must(store.SetReviewVerdict(ctx, f.pool, skip, ""))
	if j := f.job(skip); j.Verdict != "skip" || j.OperatorCall {
		t.Errorf("after withdrawing the call: verdict = %q, operator = %v; want the model's skip", j.Verdict, j.OperatorCall)
	}
}

func TestDismissedPostingReturnsWhenEdited(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	id := f.posting("a", "h1", "pursue", 0.9)

	f.must(store.SavePosting(ctx, f.pool, id))
	f.must(store.DismissPosting(ctx, f.pool, id))
	if j := f.job(id); j.State != store.JobDismissed {
		t.Fatalf("state = %s, want dismissed", j.State)
	}
	if apps, err := store.ListApplications(ctx, f.pool, false); err != nil {
		t.Fatal(err)
	} else if slices.ContainsFunc(apps, func(a store.ApplicationSummary) bool { return a.PostingID == id }) {
		t.Error("ListApplications lists a saved application whose posting was dismissed")
	}

	f.must(store.RestorePosting(ctx, f.pool, id))
	if j := f.job(id); j.State != store.JobSaved {
		t.Errorf("state after restore = %s, want saved", j.State)
	}

	f.must(store.UnsavePosting(ctx, f.pool, id))
	f.must(store.DismissPosting(ctx, f.pool, id))
	f.posting("a", "h1", "pursue", 0.9)
	if j := f.job(id); j.State != store.JobDismissed {
		t.Errorf("state after an unchanged sync = %s, want dismissed", j.State)
	}
	f.posting("a", "h2", "pursue", 0.9)
	if j := f.job(id); j.State != store.JobNew || !j.Edited {
		t.Errorf("after an edit: state = %s, edited = %v; want new, true", j.State, j.Edited)
	}
}

func TestReviewedPostingsNeedNoModelVerdict(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	called := f.posting("called", "h1", "", 0.9)
	dismissed := f.posting("dismissed", "h2", "", 0.9)
	untouched := f.posting("untouched", "h3", "", 0.9)
	f.must(store.SetReviewVerdict(ctx, f.pool, called, "stretch"))
	f.must(store.DismissPosting(ctx, f.pool, dismissed))

	ids, err := store.VerdictCandidatePool(ctx, f.pool, reviewProfileHash, store.VerdictLimits{PoolSize: 1000, PerRun: 1000})
	f.must(err)
	if slices.Contains(ids, called) || slices.Contains(ids, dismissed) || !slices.Contains(ids, untouched) {
		t.Errorf("VerdictCandidatePool = %v, want %d but neither %d nor %d", ids, untouched, called, dismissed)
	}
}

func TestDigestUsesOperatorCall(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	up := f.posting("up", "h1", "skip", 0.9)
	down := f.posting("down", "h2", "pursue", 0.9)
	gone := f.posting("gone", "h3", "pursue", 0.9)
	f.must(store.SetReviewVerdict(ctx, f.pool, up, "pursue"))
	f.must(store.SetReviewVerdict(ctx, f.pool, down, "skip"))
	f.must(store.DismissPosting(ctx, f.pool, gone))

	postings, err := store.DigestPostings(ctx, f.pool, reviewProfileHash, "pursue", 1000)
	f.must(err)
	found := map[int64]store.DigestPosting{}
	for _, p := range postings {
		found[p.ID] = p
	}
	if _, ok := found[down]; ok {
		t.Error("digest lists a posting the operator called skip")
	}
	if _, ok := found[gone]; ok {
		t.Error("digest lists a dismissed posting")
	}
	p, ok := found[up]
	if !ok {
		t.Fatal("digest is missing the posting the operator called pursue")
	}
	if !p.OperatorCall || p.LLMReasoning != nil {
		t.Errorf("operator call = %v, reasoning = %v; want true and no model reasoning for the overruled verdict", p.OperatorCall, p.LLMReasoning)
	}

	f.must(store.SetReviewReason(ctx, f.pool, up, "My reason"))
	postings, err = store.DigestPostings(ctx, f.pool, reviewProfileHash, "pursue", 1000)
	f.must(err)
	for _, p := range postings {
		if p.ID == up && (p.LLMReasoning == nil || *p.LLMReasoning != "My reason") {
			t.Errorf("reasoning = %v, want the operator's", p.LLMReasoning)
		}
	}
}

func TestUndoApply(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	id := f.posting("a", "h1", "pursue", 0.9)
	date := time.Date(2026, 3, 4, 12, 0, 0, 0, time.Local)
	apply := func() *store.Application {
		t.Helper()
		a, err := store.ApplyToPosting(ctx, f.pool, store.ApplyInput{PostingID: id, AppliedAt: &date})
		f.must(err)
		return a
	}

	if a := apply(); a.AppliedAt == nil || !a.AppliedAt.Equal(date) {
		t.Errorf("AppliedAt = %v, want %v", a.AppliedAt, date)
	}
	f.must(store.UndoApply(ctx, f.pool, id, false))
	if j := f.job(id); j.State != store.JobNew {
		t.Errorf("state = %s, want new", j.State)
	}

	f.must(store.SavePosting(ctx, f.pool, id))
	a := apply()
	f.must(store.UndoApply(ctx, f.pool, id, true))
	if j := f.job(id); j.State != store.JobSaved || j.AppliedAt != nil {
		t.Errorf("state = %s, applied at %v; want saved and no date", j.State, j.AppliedAt)
	}

	apply()
	if _, err := store.LogCorrespondence(ctx, f.pool, store.NewCorrespondence{ApplicationID: a.ID, Direction: "inbound"}); err != nil {
		t.Fatal(err)
	}
	for _, wasSaved := range []bool{true, false} {
		if err := store.UndoApply(ctx, f.pool, id, wasSaved); !errors.Is(err, store.ErrApplicationInUse) {
			t.Errorf("UndoApply(wasSaved=%v) with correspondence = %v, want ErrApplicationInUse", wasSaved, err)
		}
	}
}

func TestReviewUnknownPosting(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	for name, err := range map[string]error{
		"verdict": store.SetReviewVerdict(ctx, pool, -1, "skip"),
		"reason":  store.SetReviewReason(ctx, pool, -1, "x"),
		"dismiss": store.DismissPosting(ctx, pool, -1),
		"save":    store.SavePosting(ctx, pool, -1),
	} {
		if !errors.Is(err, store.ErrPostingNotFound) {
			t.Errorf("%s: err = %v, want ErrPostingNotFound", name, err)
		}
	}
}
