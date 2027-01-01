package web

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

const testHash = "web-test-profile"

func TestParseView(t *testing.T) {
	tests := []struct {
		name, query string
		want        view
	}{
		{"defaults", "", view{State: "new", Verdict: "judged"}},
		{"any verdict can be chosen", "state=new&verdict=", view{State: "new"}},
		{"other states show every verdict", "state=saved", view{State: "saved"}},
		{"switching state resets the verdict", "from=new&state=saved&verdict=judged", view{State: "saved"}},
		{"same state keeps the verdict", "from=new&state=new&verdict=skip", view{State: "new", Verdict: "skip"}},
		{"unknown values fall back", "state=x&verdict=y&role=z&id=q", view{State: "new", Verdict: "judged"}},
		{"everything", "state=applied&verdict=pursue&role=automation-engineer&q=+a+b+&id=3&next=4",
			view{State: "applied", Verdict: "pursue", Role: "automation-engineer", Search: "a b", ID: 3, Next: 4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, err := url.ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}
			got := parseView(q)
			if got != tt.want {
				t.Errorf("parseView(%q) = %+v, want %+v", tt.query, got, tt.want)
			}
			if again := parseView(got.query()); again != got {
				t.Errorf("parseView(query()) = %+v, want %+v", again, got)
			}
		})
	}
}

func TestFoundLabel(t *testing.T) {
	now := time.Date(2026, 3, 10, 0, 30, 0, 0, time.Local)
	for _, tt := range []struct {
		seen time.Time
		want string
	}{
		{now, "Found today"},
		{now.Add(-time.Hour), "Found yesterday"},
		{now.AddDate(0, 0, -5), "Found 5 days ago"},
	} {
		if got := foundLabel(tt.seen, now); got != tt.want {
			t.Errorf("foundLabel(%v) = %q, want %q", tt.seen, got, tt.want)
		}
	}
}

// Requests refused here never reach a handler, so no database is needed.
func TestRefusesOtherSites(t *testing.T) {
	h := NewHandler(nil, func() (string, error) { return testHash, nil })
	tests := []struct {
		name, method, host string
		header             map[string]string
		want               int
	}{
		{"loopback address", "GET", "127.0.0.1:8080", nil, http.StatusSeeOther},
		{"localhost", "GET", "localhost:8080", nil, http.StatusSeeOther},
		{"IPv6 loopback", "GET", "[::1]:8080", nil, http.StatusSeeOther},
		{"another domain pointed at this machine", "GET", "evil.example:8080", nil, http.StatusForbidden},
		{"lookalike domain", "GET", "127.0.0.1.evil.example", nil, http.StatusForbidden},
		{"network address", "GET", "192.168.1.5:8080", nil, http.StatusForbidden},
		{"cross-site form", "POST", "127.0.0.1:8080", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"another local port", "POST", "127.0.0.1:8080", map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"foreign origin", "POST", "127.0.0.1:8080", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := "/"
			if tt.method == "POST" {
				path = "/jobs/1/dismiss"
			}
			r := httptest.NewRequest(tt.method, path, nil)
			r.Host = tt.host
			for k, v := range tt.header {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
			if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
				t.Errorf("Content-Security-Policy = %q, want scripts limited to this server", csp)
			}
		})
	}
}

func TestServeStopsWithContext(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, l, http.NotFoundHandler()) }()

	resp, err := http.Get("http://" + l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v, want nil after a requested stop", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop")
	}
}

// site is a handler backed by the test database, holding one company whose
// postings no other test sees.
type site struct {
	t       *testing.T
	pool    *pgxpool.Pool
	handler http.Handler
	company *store.Company
}

func newSite(t *testing.T) *site {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping integration test")
	}
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	name := fmt.Sprintf("Web Test Co %d", time.Now().UnixNano())
	company, err := store.CreateCompany(ctx, pool, store.NewCompany{Name: name, ATSType: "greenhouse", ATSToken: name})
	if err != nil {
		t.Fatalf("CreateCompany: %v", err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), "DELETE FROM companies WHERE id = $1", company.ID) })
	return &site{t: t, pool: pool, company: company,
		handler: NewHandler(pool, func() (string, error) { return testHash, nil })}
}

func (s *site) addJob(title, description, verdict string) int64 {
	s.t.Helper()
	ctx := context.Background()
	hash := "hash"
	p, err := store.UpsertPosting(ctx, s.pool, store.PostingUpsert{
		CompanyID: s.company.ID, Source: "greenhouse", ExternalID: s.company.Name + title, Title: title,
		Description: description, ApplyURL: "javascript:alert(1)", CanonicalKey: s.company.Name + title, ContentHash: hash,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	ph, reasoning, tag := testHash, "Because.", "automation-engineer"
	if err := store.UpsertVerdict(ctx, s.pool, store.Verdict{PostingID: p.ID, LLMVerdict: &verdict, LLMReasoning: &reasoning,
		MatchedRoleTag: &tag, VerdictProfileHash: &ph, VerdictContentHash: &hash}); err != nil {
		s.t.Fatal(err)
	}
	return p.ID
}

func (s *site) do(r *http.Request) *http.Response {
	r.Host = "127.0.0.1:8080"
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return w.Result()
}

// page fetches target and returns its body.
func (s *site) page(target string) string {
	s.t.Helper()
	resp := s.do(httptest.NewRequest("GET", target, nil))
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		s.t.Fatalf("GET %s = %d: %s", target, resp.StatusCode, body)
	}
	return string(body)
}

func (s *site) post(id int64, action string, form url.Values) *http.Response {
	r := httptest.NewRequest("POST", fmt.Sprintf("/jobs/%d/%s", id, action), strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return s.do(r)
}

// mustPost submits an action and returns where it redirects.
func (s *site) mustPost(id int64, action string, form url.Values) string {
	s.t.Helper()
	resp := s.post(id, action, form)
	if resp.StatusCode != http.StatusSeeOther {
		body, _ := io.ReadAll(resp.Body)
		s.t.Fatalf("POST %s = %d: %s", action, resp.StatusCode, body)
	}
	return resp.Header.Get("Location")
}

func (s *site) job(id int64) *store.Job {
	s.t.Helper()
	j, err := store.GetJob(context.Background(), s.pool, testHash, id)
	if err != nil {
		s.t.Fatal(err)
	}
	return j
}

func wantContains(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
}

func TestJobsPageEscapesPostingContent(t *testing.T) {
	s := newSite(t)
	id := s.addJob("<b>Engineer</b>", "<script>alert(1)</script>", "pursue")
	body := s.page(fmt.Sprintf("/jobs?id=%d", id))
	wantContains(t, body, "&lt;b&gt;Engineer&lt;/b&gt;", "&lt;script&gt;alert(1)&lt;/script&gt;", "Because.")
	if strings.Contains(body, "<script>alert") || strings.Contains(body, `href="javascript:`) {
		t.Error("page contains unescaped posting content")
	}
}

func TestReviewFlow(t *testing.T) {
	s := newSite(t)
	first := s.addJob("First job", "", "pursue")
	second := s.addJob("Second job", "", "stretch")
	search := url.Values{"q": {s.company.Name}}
	next := url.Values{"return": {view{State: "new", Verdict: "judged", Search: s.company.Name, ID: second}.query().Encode()}}

	body := s.page("/jobs?" + search.Encode())
	wantContains(t, body, "<h1>First job</h1>", "Second job", `data-key="j"`)

	body = s.page(s.mustPost(first, "dismiss", next))
	wantContains(t, body, "<h1>Second job</h1>", "Dismissed: First job", fmt.Sprintf("/jobs/%d/restore", first))
	if got := s.job(first).State; got != store.JobDismissed {
		t.Errorf("state = %s, want dismissed", got)
	}
	s.mustPost(first, "restore", next)

	// A reason typed before pressing a button is kept with it.
	s.mustPost(first, "call", url.Values{"verdict": {"skip"}, "reason": {" Too far "}, "return": next["return"]})
	if j := s.job(first); j.OperatorVerdict != "skip" || j.OperatorReason != "Too far" || j.Verdict != "skip" {
		t.Errorf("call = %q, reason = %q, verdict = %q", j.OperatorVerdict, j.OperatorReason, j.Verdict)
	}

	// The called job no longer matches the filter: it stays on screen, and
	// "next" continues from where it was.
	v := view{State: "new", Verdict: "pursue", Search: s.company.Name, ID: first}
	wantContains(t, s.page(v.url()), "<h1>First job</h1>", "You disagree with the model", "No jobs match these filters")

	yesterday := time.Now().AddDate(0, 0, -1).Format(dateLayout)
	body = s.page(s.mustPost(first, "apply", url.Values{"applied": {yesterday}, "follow_up": {"2030-01-02"},
		"resume": {"automation-engineer"}, "return": next["return"]}))
	wantContains(t, body, "Marked applied: First job")
	if j := s.job(first); j.State != store.JobApplied || j.AppliedAt.Local().Format(dateLayout) != yesterday ||
		j.NextFollowUpDate.Format(dateLayout) != "2030-01-02" {
		t.Errorf("state = %s, applied %v, follow up %v", j.State, j.AppliedAt, j.NextFollowUpDate)
	}
	s.mustPost(first, "unapply", next)
	s.mustPost(first, "save", next)
	if got := s.job(first).State; got != store.JobSaved {
		t.Errorf("state = %s, want saved", got)
	}
}

func TestChangeJobRejectsBadInput(t *testing.T) {
	s := newSite(t)
	id := s.addJob("Job", "", "pursue")
	tomorrow := time.Now().AddDate(0, 0, 1).Format(dateLayout)
	tests := []struct {
		name, action string
		id           int64
		form         url.Values
		want         int
	}{
		{"unknown action", "explode", id, nil, http.StatusNotFound},
		{"unknown job", "dismiss", -1, nil, http.StatusNotFound},
		{"unknown verdict", "call", id, url.Values{"verdict": {"maybe"}}, http.StatusBadRequest},
		{"no applied date", "apply", id, nil, http.StatusBadRequest},
		{"future applied date", "apply", id, url.Values{"applied": {tomorrow}}, http.StatusBadRequest},
		{"bad follow-up date", "apply", id, url.Values{"applied": {"2026-01-02"}, "follow_up": {"soon"}}, http.StatusBadRequest},
		{"nothing to undo", "unapply", id, nil, http.StatusConflict},
		{"oversized reason", "reason", id, url.Values{"reason": {strings.Repeat("x", maxFormBytes)}}, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.post(tt.id, tt.action, tt.form).StatusCode; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
		})
	}
	if got := s.job(id).State; got != store.JobNew {
		t.Errorf("state = %s, want new: rejected requests must change nothing", got)
	}

	// Whatever "return" holds, the redirect stays on the jobs page.
	for _, back := range []string{"https://evil.example/", "//evil.example", "%zz"} {
		if got := s.mustPost(id, "save", url.Values{"return": {back}}); !strings.HasPrefix(got, "/jobs?state=new") && !strings.HasPrefix(got, "/jobs?done=") {
			t.Errorf("return %q redirects to %q", back, got)
		}
	}
}
