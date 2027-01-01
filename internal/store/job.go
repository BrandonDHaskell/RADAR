package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// JobState says where a posting stands in the operator's review.
type JobState string

const (
	JobNew       JobState = "new"
	JobSaved     JobState = "saved"
	JobApplied   JobState = "applied" // any application past "saved", closed ones included
	JobDismissed JobState = "dismissed"
)

// Values of JobFilter.Verdict besides the entries of Verdicts.
const (
	VerdictAny      = ""
	VerdictJudged   = "judged"   // has a current verdict, the model's or the operator's
	VerdictUnjudged = "unjudged" // has neither
)

// JobFilter selects postings for ListJobs. Zero fields other than State do
// not filter.
type JobFilter struct {
	State   JobState
	Verdict string
	RoleTag string
	Search  string // matched against title and company, ignoring case
	Limit   int
}

// JobSummary is one row of the jobs list.
type JobSummary struct {
	ID           int64
	Title        string
	CompanyName  string
	Verdict      string // the operator's if set, else the model's current one, else ""
	OperatorCall bool   // Verdict is the operator's
	IsOpen       bool
	Edited       bool // changed since the operator dismissed it
}

// Job is everything the review screen shows about one posting.
type Job struct {
	JobSummary
	State            JobState
	Location         string
	IsRemote         bool
	SalaryMin        *float64
	SalaryMax        *float64
	SalaryCurrency   string
	Description      string
	ApplyURL         string
	FirstSeenAt      time.Time
	ModelVerdict     string // "" if the model has not judged the posting
	ModelStale       bool   // ModelVerdict predates a profile or posting change
	ModelReasoning   string
	RoleTag          string
	OperatorVerdict  string
	OperatorReason   string
	ApplicationID    *int64 // nil if there is no application
	AppliedAt        *time.Time
	NextFollowUpDate *time.Time
}

// The jobs queries share these fragments. $1 is the current profile hash.
const (
	jobTables = `
		FROM postings p
		JOIN companies c ON c.id = p.company_id
		LEFT JOIN fit_scores fs ON fs.posting_id = p.id
		LEFT JOIN posting_reviews r ON r.posting_id = p.id
		LEFT JOIN applications a ON a.posting_id = p.id`

	jobVerdictFresh = `((fs.verdict_profile_hash = $1 AND fs.verdict_content_hash = p.content_hash) IS TRUE)`

	jobModelVerdict = `CASE WHEN ` + jobVerdictFresh + ` THEN fs.llm_verdict END`

	jobVerdict = `coalesce(r.verdict, ` + jobModelVerdict + `, '')`

	jobStateSQL = `CASE WHEN a.status <> 'identified' THEN 'applied'
		WHEN ` + dismissedFilter + ` THEN 'dismissed'
		WHEN a.id IS NOT NULL THEN 'saved'
		ELSE 'new' END`

	jobSummaryColumns = `p.id, p.title, c.name, ` + jobVerdict + `, r.verdict IS NOT NULL, p.is_open,
		r.dismissed_content_hash IS NOT NULL AND NOT ` + dismissedFilter

	// Only new jobs are limited to live, screened-in postings. Anything the
	// operator acted on stays visible.
	jobReviewable = `(` + jobStateSQL + ` <> 'new' OR (p.is_open AND p.screen_status <> 'excluded'
		AND c.status <> 'archived' AND ` + recentlySeenFilter + `))`
)

// ListJobs returns the postings matching f, best first. The order follows
// the model's verdict and not the operator's, so that making a call does not
// move a posting while the operator works down the list.
func ListJobs(ctx context.Context, pool *pgxpool.Pool, profileHash string, f JobFilter) ([]JobSummary, error) {
	rows, err := pool.Query(ctx, `
		SELECT `+jobSummaryColumns+jobTables+`
		WHERE `+jobStateSQL+` = $2 AND `+jobReviewable+`
		  AND CASE $3::text
		        WHEN '' THEN true
		        WHEN 'judged' THEN `+jobVerdict+` <> ''
		        WHEN 'unjudged' THEN `+jobVerdict+` = ''
		        ELSE `+jobVerdict+` = $3 END
		  AND ($4::text = '' OR fs.matched_role_tag = $4)
		  AND ($5::text = '' OR position(lower($5) IN lower(p.title || ' ' || c.name)) > 0)
		ORDER BY CASE `+jobModelVerdict+` WHEN 'pursue' THEN 3 WHEN 'stretch' THEN 2 WHEN 'skip' THEN 1 ELSE 0 END DESC,
		         fs.semantic_score DESC NULLS LAST, p.id
		LIMIT $6
	`, profileHash, string(f.State), f.Verdict, f.RoleTag, f.Search, f.Limit)
	if err != nil {
		return nil, fmt.Errorf("listing jobs: %w", err)
	}
	defer rows.Close()

	var jobs []JobSummary
	for rows.Next() {
		var j JobSummary
		if err := rows.Scan(&j.ID, &j.Title, &j.CompanyName, &j.Verdict, &j.OperatorCall, &j.IsOpen, &j.Edited); err != nil {
			return nil, fmt.Errorf("scanning job: %w", err)
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing jobs: %w", err)
	}
	return jobs, nil
}

// CountNewJobs returns how many judged postings await the operator's review.
func CountNewJobs(ctx context.Context, pool *pgxpool.Pool, profileHash string) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `
		SELECT count(*)`+jobTables+`
		WHERE `+jobStateSQL+` = 'new' AND `+jobReviewable+` AND `+jobVerdict+` <> ''
	`, profileHash).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting new jobs: %w", err)
	}
	return n, nil
}

// GetJob returns one posting, whatever its state, or ErrPostingNotFound.
func GetJob(ctx context.Context, pool *pgxpool.Pool, profileHash string, postingID int64) (*Job, error) {
	j := &Job{}
	err := pool.QueryRow(ctx, `
		SELECT `+jobSummaryColumns+`, `+jobStateSQL+`,
		       coalesce(p.location, ''), p.is_remote, p.salary_min, p.salary_max, coalesce(p.salary_currency, ''),
		       coalesce(p.description, ''), coalesce(p.apply_url, p.source_url, ''), p.first_seen_at,
		       coalesce(fs.llm_verdict, ''), fs.llm_verdict IS NOT NULL AND NOT `+jobVerdictFresh+`,
		       CASE WHEN fs.llm_verdict IS NULL THEN '' ELSE coalesce(fs.llm_reasoning, '') END,
		       coalesce(fs.matched_role_tag, ''), coalesce(r.verdict, ''), coalesce(r.reason, ''),
		       a.id, a.applied_at, `+followUpDateSQL("$3")+jobTables+`
		WHERE p.id = $2
	`, profileHash, postingID, today()).Scan(
		&j.ID, &j.Title, &j.CompanyName, &j.Verdict, &j.OperatorCall, &j.IsOpen, &j.Edited, &j.State,
		&j.Location, &j.IsRemote, &j.SalaryMin, &j.SalaryMax, &j.SalaryCurrency,
		&j.Description, &j.ApplyURL, &j.FirstSeenAt,
		&j.ModelVerdict, &j.ModelStale, &j.ModelReasoning,
		&j.RoleTag, &j.OperatorVerdict, &j.OperatorReason,
		&j.ApplicationID, &j.AppliedAt, &j.NextFollowUpDate,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrPostingNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("getting job %d: %w", postingID, err)
	}
	return j, nil
}
