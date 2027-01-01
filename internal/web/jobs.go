package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/digest"
	"github.com/BrandonDHaskell/RADAR/internal/match"
	"github.com/BrandonDHaskell/RADAR/internal/store"
)

const (
	maxJobRows      = 200
	dateLayout      = "2006-01-02"
	defaultFollowUp = 7 // days
)

// option is one entry of a select element.
type option struct {
	Value, Label string
}

var (
	stateOptions = []option{
		{string(store.JobNew), "New"}, {string(store.JobSaved), "Saved"},
		{string(store.JobApplied), "Applied"}, {string(store.JobDismissed), "Dismissed"},
	}
	verdictOptions = []option{
		{store.VerdictAny, "Any verdict"}, {store.VerdictJudged, "Has a verdict"},
		{"pursue", "Pursue"}, {"stretch", "Stretch"}, {"skip", "Skip"},
		{store.VerdictUnjudged, "No verdict yet"},
	}
)

func roleOptions() []option {
	options := []option{{"", "Any role"}}
	for _, tag := range match.ValidRoleTags {
		options = append(options, option{tag, roleLabel(tag)})
	}
	return options
}

// roleLabel turns a role tag into words: "automation-engineer" becomes
// "Automation engineer".
func roleLabel(tag string) string {
	return capitalize(strings.ReplaceAll(tag, "-", " "))
}

func capitalize(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func allowed(options []option, value string) bool {
	return slices.ContainsFunc(options, func(o option) bool { return o.Value == value })
}

// view is the part of the screen's state that lives in the URL: the filters
// and the selected job.
type view struct {
	State, Verdict, Role, Search string
	ID, Next                     int64 // Next is where to continue if ID leaves the list
}

// parseView reads a view from a query, replacing anything it does not
// recognize with the default.
func parseView(q url.Values) view {
	v := view{State: q.Get("state"), Verdict: q.Get("verdict"), Role: q.Get("role"), Search: strings.TrimSpace(q.Get("q"))}
	if !allowed(stateOptions, v.State) {
		v.State = string(store.JobNew)
	}
	// Each state has its own default verdict filter, so switching state
	// starts from that one. "from" is the state the filter form was drawn for.
	from, changedState := q.Get("from"), false
	if from != "" {
		changedState = from != v.State
	}
	if !q.Has("verdict") || changedState || !allowed(verdictOptions, v.Verdict) {
		v.Verdict = store.VerdictAny
		if v.State == string(store.JobNew) {
			v.Verdict = store.VerdictJudged
		}
	}
	if !allowed(roleOptions(), v.Role) {
		v.Role = ""
	}
	v.ID, _ = strconv.ParseInt(q.Get("id"), 10, 64)
	v.Next, _ = strconv.ParseInt(q.Get("next"), 10, 64)
	return v
}

// query encodes v, so that parseView(v.query()) == v.
func (v view) query() url.Values {
	q := url.Values{"state": {v.State}, "verdict": {v.Verdict}}
	if v.Role != "" {
		q.Set("role", v.Role)
	}
	if v.Search != "" {
		q.Set("q", v.Search)
	}
	if v.ID != 0 {
		q.Set("id", strconv.FormatInt(v.ID, 10))
	}
	if v.Next != 0 {
		q.Set("next", strconv.FormatInt(v.Next, 10))
	}
	return q
}

func (v view) url() string { return "/jobs?" + v.query().Encode() }

func (v view) at(id int64) view {
	v.ID, v.Next = id, 0
	return v
}

// notice confirms an action and, when it can be reversed, offers to.
type notice struct {
	text string
	undo string // action that reverses it, or ""
}

// notices are keyed by action. The page names an action in its URL rather
// than the text to show, so a crafted link cannot put words on the page.
var notices = map[string]notice{
	"save":          {"Saved", "unsave"},
	"unsave":        {"Moved back to new", "save"},
	"dismiss":       {"Dismissed", "restore"},
	"restore":       {"Restored", "dismiss"},
	"apply":         {"Marked applied", "unapply"},
	"apply-saved":   {"Marked applied", "unapply-saved"},
	"unapply":       {"No longer marked applied", ""},
	"unapply-saved": {"No longer marked applied", ""},
}

type jobsPage struct {
	View                   view
	States, Verdicts, Role []option
	NewCount               int
	Rows                   []jobRow
	RowLimit               int // 0 unless the list was cut short
	Filtered               bool
	Job                    *jobDetail
	PrevURL, NextURL       string
	Notice                 *noticeView
}

type noticeView struct {
	Text, Title, UndoURL, Return string
}

type jobRow struct {
	store.JobSummary
	VerdictLabel string
	Selected     bool
	URL          string
}

type jobDetail struct {
	*store.Job
	Location, Salary, Found, RoleLabel  string
	ModelLabel                          string
	AppliedOn, FollowUpOn               string
	Calls                               []callButton
	Agreement                           string
	Roles                               []option
	Today, FollowUpDefault              string
	ActionURL, ReturnHere, ReturnToNext string
}

type callButton struct {
	Value, Label string
	Key          int
	Pressed      bool
}

func (s *server) showJobs(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	hash, err := s.profileHash()
	if err != nil {
		return userError{http.StatusInternalServerError, fmt.Sprintf("Your profile could not be read: %v", err)}
	}

	v := parseView(r.URL.Query())
	// One extra row shows whether the list was cut short.
	jobs, err := store.ListJobs(ctx, s.pool, hash, store.JobFilter{
		State: store.JobState(v.State), Verdict: v.Verdict, RoleTag: v.Role, Search: v.Search, Limit: maxJobRows + 1,
	})
	if err != nil {
		return err
	}
	newCount, err := store.CountNewJobs(ctx, s.pool, hash)
	if err != nil {
		return err
	}

	page := jobsPage{
		States: stateOptions, Verdicts: verdictOptions, Role: roleOptions(), NewCount: newCount,
		Filtered: v.Role != "" || v.Search != "" || v.Verdict != parseView(url.Values{"state": {v.State}}).Verdict,
	}
	if len(jobs) > maxJobRows {
		jobs, page.RowLimit = jobs[:maxJobRows], maxJobRows
	}

	index := func(id int64) int {
		return slices.IndexFunc(jobs, func(j store.JobSummary) bool { return j.ID == id })
	}
	if v.ID == 0 && len(jobs) > 0 {
		v.ID = jobs[0].ID
	}
	// The selected job may be missing from the list, for example when the
	// operator's call no longer matches the verdict filter. It stays on
	// screen, and the next job is the one that followed it.
	var next int64
	if i := index(v.ID); i >= 0 {
		if i > 0 {
			page.PrevURL = v.at(jobs[i-1].ID).url()
		}
		if i+1 < len(jobs) {
			next = jobs[i+1].ID
		}
	} else if i := max(index(v.Next), 0); i < len(jobs) {
		next = jobs[i].ID
	}
	if next != 0 {
		page.NextURL = v.at(next).url()
	}
	page.View = v

	for _, j := range jobs {
		page.Rows = append(page.Rows, jobRow{
			JobSummary: j, VerdictLabel: cmp.Or(capitalize(j.Verdict), "No verdict"),
			Selected: j.ID == v.ID, URL: v.at(j.ID).url(),
		})
	}

	if v.ID != 0 {
		job, err := store.GetJob(ctx, s.pool, hash, v.ID)
		if err != nil && !errors.Is(err, store.ErrPostingNotFound) {
			return err
		}
		if job != nil {
			here, after := v, v.at(next)
			here.Next = next
			if next == 0 && len(jobs) > 1 && page.PrevURL != "" {
				after = v.at(jobs[len(jobs)-2].ID) // the last job was handled: step back
			}
			page.Job = s.detail(job, here, after)
		}
	}

	if done := notices[r.URL.Query().Get("done")]; done.text != "" {
		if id, err := strconv.ParseInt(r.URL.Query().Get("on"), 10, 64); err == nil {
			job, err := store.GetJob(ctx, s.pool, hash, id)
			if err != nil && !errors.Is(err, store.ErrPostingNotFound) {
				return err
			}
			if job != nil {
				page.Notice = &noticeView{Text: done.text, Title: job.Title, Return: v.at(id).query().Encode()}
				if done.undo != "" {
					page.Notice.UndoURL = actionURL(id, done.undo)
				}
			}
		}
	}

	return render(w, jobsTemplate, page)
}

func actionURL(id int64, action string) string { return fmt.Sprintf("/jobs/%d/%s", id, action) }

func (s *server) detail(j *store.Job, here, after view) *jobDetail {
	now := s.now()
	d := &jobDetail{
		Job: j, Location: j.Location, Salary: cmp.Or(digest.FormatSalary(j.SalaryMin, j.SalaryMax, j.SalaryCurrency), "Pay not listed"),
		Found: foundLabel(j.FirstSeenAt, now), ModelLabel: capitalize(j.ModelVerdict),
		Roles: roleOptions()[1:], Today: now.Format(dateLayout),
		FollowUpDefault: now.AddDate(0, 0, defaultFollowUp).Format(dateLayout),
		ActionURL:       fmt.Sprintf("/jobs/%d", j.ID),
		ReturnHere:      here.query().Encode(), ReturnToNext: after.query().Encode(),
	}
	if j.RoleTag != "" {
		d.RoleLabel = roleLabel(j.RoleTag)
	}
	if j.IsRemote && !strings.Contains(strings.ToLower(j.Location), "remote") {
		d.Location = strings.TrimSpace(j.Location + " (remote)")
	}
	if j.AppliedAt != nil {
		d.AppliedOn = j.AppliedAt.Local().Format("January 2, 2006")
	}
	if j.NextFollowUpDate != nil {
		d.FollowUpOn = j.NextFollowUpDate.Format("January 2, 2006")
	}
	for i, verdict := range store.Verdicts {
		d.Calls = append(d.Calls, callButton{Value: verdict, Label: capitalize(verdict), Key: i + 1, Pressed: j.OperatorVerdict == verdict})
	}
	switch {
	case j.OperatorVerdict == "":
		d.Agreement = "Your call is final: it replaces the model's verdict everywhere."
	case j.ModelVerdict == "" || j.ModelStale:
		d.Agreement = "Your call stands."
	case j.OperatorVerdict == j.ModelVerdict:
		d.Agreement = "Your call stands. You agree with the model."
	default:
		d.Agreement = "Your call stands. You disagree with the model."
	}
	return d
}

func foundLabel(seen, now time.Time) string {
	midnight := func(t time.Time) time.Time {
		y, m, d := t.Local().Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	switch days := int(midnight(now).Sub(midnight(seen)).Hours() / 24); {
	case days <= 0:
		return "Found today"
	case days == 1:
		return "Found yesterday"
	default:
		return fmt.Sprintf("Found %d days ago", days)
	}
}

// changeJob performs one action on a job, then returns to the list.
func (s *server) changeJob(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return userError{http.StatusNotFound, "No such job."}
	}
	if err := r.ParseForm(); err != nil {
		return userError{http.StatusBadRequest, "That form could not be read. Your reason may be too long."}
	}
	ctx, action := r.Context(), r.PathValue("action")

	// A reason typed just before pressing another button arrives with it.
	if r.PostForm.Has("reason") {
		if err := store.SetReviewReason(ctx, s.pool, id, strings.TrimSpace(r.PostForm.Get("reason"))); err != nil {
			return err
		}
	}

	switch action {
	case "reason": // saved above
	case "call":
		verdict := r.PostForm.Get("verdict")
		if verdict != "" && !slices.Contains(store.Verdicts, verdict) {
			return userError{http.StatusBadRequest, "Unknown verdict."}
		}
		err = store.SetReviewVerdict(ctx, s.pool, id, verdict)
	case "save":
		err = store.SavePosting(ctx, s.pool, id)
	case "unsave":
		err = store.UnsavePosting(ctx, s.pool, id)
	case "dismiss":
		err = store.DismissPosting(ctx, s.pool, id)
	case "restore":
		err = store.RestorePosting(ctx, s.pool, id)
	case "apply", "apply-saved":
		err = s.apply(r, id)
	case "unapply", "unapply-saved":
		err = store.UndoApply(ctx, s.pool, id, action == "unapply-saved")
	default:
		return userError{http.StatusNotFound, "Unknown action."}
	}
	if err != nil {
		return err
	}

	// Rebuilding the address from its parsed form keeps the redirect on
	// this page whatever "return" holds.
	back, err := url.ParseQuery(r.PostForm.Get("return"))
	if err != nil {
		back = url.Values{}
	}
	q := parseView(back).query()
	if _, ok := notices[action]; ok {
		q.Set("done", action)
		q.Set("on", strconv.FormatInt(id, 10))
	}
	http.Redirect(w, r, "/jobs?"+q.Encode(), http.StatusSeeOther)
	return nil
}

func (s *server) apply(r *http.Request, id int64) error {
	in := store.ApplyInput{PostingID: id}

	applied, err := time.ParseInLocation(dateLayout, r.PostForm.Get("applied"), time.Local)
	if err != nil {
		return userError{http.StatusBadRequest, "Enter the date you applied."}
	}
	now := s.now()
	if applied.After(now) {
		return userError{http.StatusBadRequest, "The date you applied can't be in the future."}
	}
	if applied.Format(dateLayout) == now.Format(dateLayout) {
		applied = now
	}
	in.AppliedAt = &applied

	if f := r.PostForm.Get("follow_up"); f != "" {
		followUp, err := time.Parse(dateLayout, f)
		if err != nil {
			return userError{http.StatusBadRequest, "The follow-up date isn't a valid date."}
		}
		in.FollowUpDate = &followUp
	}
	if resume := r.PostForm.Get("resume"); slices.Contains(match.ValidRoleTags, resume) {
		in.ResumeVariant = &resume
	}
	_, err = store.ApplyToPosting(r.Context(), s.pool, in)
	return err
}
