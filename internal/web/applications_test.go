package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

func TestGroupApplications(t *testing.T) {
	day := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	groups := groupApplications([]store.ApplicationCard{
		{ID: 1, Status: "applied", FollowUpDate: &day, Due: true},
		{ID: 2, Status: "identified"},
		{ID: 3, Status: "applied", FollowUpDate: &day},
		{ID: 4, Status: "withdrawn", FollowUpDate: &day},
		{ID: 5, Status: "interviewing"},
		{ID: 6, Status: "closed_offer"},
	}, 3)

	var got []string
	for _, g := range groups {
		for _, r := range g.Rows {
			got = append(got, fmt.Sprintf("%s/%d/%s", g.Title, r.ID, r.Label))
			if r.Selected != (r.ID == 3) {
				t.Errorf("application %d: Selected = %v", r.ID, r.Selected)
			}
		}
	}
	want := "Follow-up due/1/Due Mar 4, Interviewing/5/, Applied/3/Follow up Mar 4, Saved/2/, Closed/4/Withdrawn, Closed/6/Offer"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("groups =\n%s\nwant\n%s", s, want)
	}
}

// The form must offer exactly the values the database accepts.
func TestStageOptionsMatchStatuses(t *testing.T) {
	if len(stageOptions) != len(store.ApplicationStatuses) {
		t.Fatalf("%d stages for %d statuses", len(stageOptions), len(store.ApplicationStatuses))
	}
	for _, status := range store.ApplicationStatuses {
		if !allowed(stageOptions, status) {
			t.Errorf("no stage for status %q", status)
		}
	}
}

func (s *site) addApplication(title string) int64 {
	s.t.Helper()
	id := s.addJob(title, "", "pursue")
	if err := store.SavePosting(context.Background(), s.pool, id); err != nil {
		s.t.Fatal(err)
	}
	return *s.job(id).ApplicationID
}

func (s *site) application(id int64) *store.ApplicationDetail {
	s.t.Helper()
	a, err := store.GetApplication(context.Background(), s.pool, id)
	if err != nil {
		s.t.Fatal(err)
	}
	return a
}

func (s *site) postApplication(id int64, action string, form url.Values) *http.Response {
	r := httptest.NewRequest("POST", fmt.Sprintf("/applications/%d/%s", id, action), strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return s.do(r)
}

// change submits an action and returns the page it leads to.
func (s *site) change(id int64, action string, form url.Values) string {
	s.t.Helper()
	resp := s.postApplication(id, action, form)
	if resp.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("POST %s = %d", action, resp.StatusCode)
	}
	return s.page(resp.Header.Get("Location"))
}

func TestApplicationFlow(t *testing.T) {
	s := newSite(t)
	id := s.addApplication("Tracked <job>")
	contact, err := store.CreateContact(context.Background(), s.pool, store.ContactInput{CompanyIDs: []int64{s.company.ID}, Name: "Pat Example"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.pool.Exec(context.Background(), "DELETE FROM contacts WHERE id = $1", contact.ID) })
	wantContains(t, s.page(applicationURL(id)), "Tracked &lt;job&gt;", "Not applied yet", "Pat Example", "Nothing logged yet.")

	body := s.change(id, "stage", url.Values{"status": {"interviewing"}, "notes": {" Panel Friday "}})
	wantContains(t, body, "Stage changed to interviewing", `name="status" value="identified"`)
	if a := s.application(id); a.Status != "interviewing" || a.Notes != "Panel Friday" || a.AppliedAt == nil {
		t.Errorf("after stage: %s, %q, %v", a.Status, a.Notes, a.AppliedAt)
	}

	s.change(id, "applied", url.Values{"applied": {"2026-01-02"}})
	if got := formatApplied(s.application(id).AppliedAt); got != "2026-01-02" {
		t.Errorf("applied = %s, want 2026-01-02", got)
	}

	// Undoing a move back to saved restores the date it cleared.
	s.change(id, "stage", url.Values{"status": {"identified"}})
	s.change(id, "stage", url.Values{"status": {"interviewing"}, "applied": {"2026-01-02"}, "undo": {"1"}})
	if got := formatApplied(s.application(id).AppliedAt); got != "2026-01-02" {
		t.Errorf("applied = %s after undo, want 2026-01-02", got)
	}

	body = s.change(id, "follow-up", url.Values{"follow_up": {"2026-01-09"}})
	wantContains(t, body, "Follow-up set for January 9, 2026", "Mark follow-up done", "Due Jan 9")

	message := url.Values{"direction": {"inbound"}, "channel": {"phone"}, "contact": {fmt.Sprint(contact.ID)},
		"occurred": {"2026-01-08"}, "summary": {"<i>Good call</i>"}, "follow_up": {"2040-02-03"}}
	resp := s.postApplication(id, "log", message)
	location, err := resp.Location()
	if err != nil {
		t.Fatal(err)
	}
	wantContains(t, s.page(location.String()), "Message logged", "&lt;i&gt;Good call&lt;/i&gt;",
		"January 8, 2026, received by phone, Pat Example", `name="follow_up" value="2026-01-09"`)
	if got := formatDate(s.application(id).FollowUpDate); got != "2040-02-03" {
		t.Errorf("follow-up = %s, want the new one to replace the one that was due", got)
	}

	q := location.Query()
	body = s.change(id, "unlog", url.Values{"message": {q.Get("message")}, "follow_up": {q.Get("was_follow_up")}})
	wantContains(t, body, "Undone", "Nothing logged yet.", "Due Jan 9")

	wantContains(t, s.change(id, "done", nil), "Follow-up done")
	if got := s.application(id).FollowUpDate; got != nil {
		t.Errorf("follow-up = %v, want none once done", got)
	}

	// The jobs screen links here.
	wantContains(t, s.page(fmt.Sprintf("/jobs?state=applied&id=%d", s.application(id).PostingID)), applicationURL(id))
}

func TestChangeApplicationRejectsBadInput(t *testing.T) {
	s := newSite(t)
	id := s.addApplication("Job")
	tomorrow := time.Now().AddDate(0, 0, 1).Format(dateLayout)
	message := func(key, value string) url.Values {
		v := url.Values{"direction": {"inbound"}, "channel": {"email"}, "occurred": {"2026-01-02"}, "summary": {"Hi"}}
		v.Set(key, value)
		return v
	}
	tests := []struct {
		name, action string
		id           int64
		form         url.Values
		want         int
	}{
		{"unknown action", "explode", id, nil, http.StatusNotFound},
		{"unknown application", "done", -1, nil, http.StatusNotFound},
		{"unknown stage", "stage", id, url.Values{"status": {"hired"}}, http.StatusBadRequest},
		{"future applied date", "applied", id, url.Values{"applied": {tomorrow}}, http.StatusBadRequest},
		{"bad follow-up date", "follow-up", id, url.Values{"follow_up": {"soon"}}, http.StatusBadRequest},
		{"unknown direction", "log", id, message("direction", "sideways"), http.StatusBadRequest},
		{"unknown channel", "log", id, message("channel", "fax"), http.StatusBadRequest},
		{"empty message", "log", id, message("summary", " "), http.StatusBadRequest},
		{"future message", "log", id, message("occurred", tomorrow), http.StatusBadRequest},
		{"malformed contact", "log", id, message("contact", "x"), http.StatusBadRequest},
		{"unknown contact", "log", id, message("contact", "-1"), http.StatusNotFound},
		{"no message to undo", "unlog", id, url.Values{"message": {"-1"}}, http.StatusConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.postApplication(tt.id, tt.action, tt.form).StatusCode; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
		})
	}
	if a := s.application(id); a.Status != "identified" || a.FollowUpDate != nil || len(a.Messages) != 0 {
		t.Errorf("rejected requests changed the application: %+v", a)
	}
}
