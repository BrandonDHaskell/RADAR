package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

func (s *site) postContact(path string, form url.Values) *http.Response {
	r := httptest.NewRequest("POST", "/contacts"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return s.do(r)
}

// addContact submits the form and returns the new contact's id.
func (s *site) addContact(form url.Values) int64 {
	s.t.Helper()
	location, err := s.postContact("", form).Location()
	if err != nil {
		s.t.Fatal(err)
	}
	id, err := strconv.ParseInt(location.Query().Get("id"), 10, 64)
	if err != nil || location.Path != "/contacts" {
		s.t.Fatalf("adding a contact redirects to %s", location)
	}
	s.t.Cleanup(func() { s.pool.Exec(context.Background(), "DELETE FROM contacts WHERE id = $1", id) })
	return id
}

func TestContactTypeOptionsMatchStore(t *testing.T) {
	if len(contactTypeOptions) != len(store.ContactTypes)+1 {
		t.Fatalf("%d options for %d types and \"not set\"", len(contactTypeOptions), len(store.ContactTypes))
	}
	for _, typ := range store.ContactTypes {
		if !allowed(contactTypeOptions, typ) {
			t.Errorf("no option for type %q", typ)
		}
	}
}

func TestContactFlow(t *testing.T) {
	s := newSite(t)
	app := s.addApplication("Tracked job")
	company := fmt.Sprint(s.company.ID)

	// An agency recruiter, with no company, can be attached to a message.
	agency := s.addContact(url.Values{"name": {" <b>Agency</b> "}, "type": {"recruiter"}, "linkedin": {"example.com/in/a"}, "company": {""}})
	body := s.page(contactsURL(agency, ""))
	wantContains(t, body, "<h1>&lt;b&gt;Agency&lt;/b&gt;</h1>", "No company", `href="https://example.com/in/a"`, "Nothing logged yet.")
	wantContains(t, s.page(applicationURL(app)), "Everyone else", "No contacts at this company yet.")
	s.change(app, "log", url.Values{"direction": {"inbound"}, "channel": {"email"}, "occurred": {"2026-01-02"},
		"summary": {"Hello"}, "contact": {fmt.Sprint(agency)}})
	wantContains(t, s.page(contactsURL(agency, "")), "January 2, 2026, received by email, about", "Tracked job", "Hello")

	// Saving replaces the companies, and search covers them.
	resp := s.postContact(fmt.Sprintf("/%d/save", agency), url.Values{"name": {"Agency"}, "company": {company, ""}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save = %d", resp.StatusCode)
	}
	body = s.page(contactsURL(0, strings.ToUpper(s.company.Name)))
	wantContains(t, body, "<h1>Agency</h1>", `name="company" value="`+company+`" checked`, applicationURL(app))
	if body = s.page(contactsURL(0, "no such person")); !strings.Contains(body, "No contacts match this search.") {
		t.Error("a search without matches should say so")
	}

	// Opened from an application, the form has its company and leads back.
	wantContains(t, s.page(fmt.Sprintf("/contacts?new=1&application=%d", app)), "New contact", `value="`+company+`" checked`)
	resp = s.postContact("", url.Values{"name": {"Inside"}, "company": {company}, "application": {fmt.Sprint(app)}})
	if got, want := resp.Header.Get("Location"), fmt.Sprintf("/applications?done=contact&id=%d", app); got != want {
		t.Errorf("redirected to %q, want %q", got, want)
	}
	for _, c := range s.application(app).Contacts {
		t.Cleanup(func() { s.pool.Exec(context.Background(), "DELETE FROM contacts WHERE id = $1", c.ID) })
	}
	wantContains(t, s.page(resp.Header.Get("Location")), "Contact added", "Inside", "At this company")

	if resp = s.postContact(fmt.Sprintf("/%d/delete", agency), nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
	wantContains(t, s.page(contactsURL(agency, "")), "That contact no longer exists")
	if m := s.application(app).Messages; len(m) != 1 || m[0].ContactName != "" {
		t.Errorf("Messages = %+v, want the message kept without a name", m)
	}
}

func TestContactRejectsBadInput(t *testing.T) {
	s := newSite(t)
	id := s.addContact(url.Values{"name": {"Kept"}})
	tests := []struct {
		name, path string
		form       url.Values
		want       int
	}{
		{"no name", "", url.Values{"name": {" "}}, http.StatusBadRequest},
		{"unknown relationship", "", url.Values{"name": {"A"}, "type": {"enemy"}}, http.StatusBadRequest},
		{"script address", "", url.Values{"name": {"A"}, "linkedin": {"javascript://x/%0aalert(1)"}}, http.StatusBadRequest},
		{"malformed company", "", url.Values{"name": {"A"}, "company": {"x"}}, http.StatusBadRequest},
		{"unknown company", "", url.Values{"name": {"A"}, "company": {"-1"}}, http.StatusNotFound},
		{"unknown contact", "/-1/save", url.Values{"name": {"A"}}, http.StatusNotFound},
		{"unknown action", fmt.Sprintf("/%d/explode", id), nil, http.StatusNotFound},
		{"bad change", fmt.Sprintf("/%d/save", id), url.Values{"name": {""}}, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.postContact(tt.path, tt.form).StatusCode; got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
		})
	}
	wantContains(t, s.page(contactsURL(id, "")), "<h1>Kept</h1>")
}
