package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

var contactTypeOptions = []option{
	{"", "Not set"}, {"recruiter", "Recruiter"}, {"hiring_manager", "Hiring manager"},
	{"team_lead", "Team lead"}, {"referral", "Referral"}, {"other", "Other"},
}

// contactNotices are keyed by the action they confirm.
var contactNotices = map[string]string{"add": "Contact added", "save": "Changes saved", "delete": "Contact deleted"}

type contactsPage struct {
	Nav              nav
	Search           string
	AddURL           string
	Rows             []contactRow
	Contact          *contactView
	Types            []option
	PrevURL, NextURL string
	Notice           *noticeView
}

type contactRow struct {
	Name, Companies, Type, URL string
	Selected                   bool
}

// contactView is the form for one contact, which is new if its ID is 0, and
// what is known about it.
type contactView struct {
	store.Contact
	ActionURL      string
	ApplicationID  int64 // for a new contact, the application to return to
	OtherCompanies []store.ContactCompany
	Applications   []applicationRow
	Log            []contactMessageView
}

type contactMessageView struct {
	messageView
	PostingTitle, URL string
}

// contactsURL addresses the contacts screen; a zero id or empty search is
// left out.
func contactsURL(id int64, search string) string {
	q := url.Values{}
	if id != 0 {
		q.Set("id", strconv.FormatInt(id, 10))
	}
	if search != "" {
		q.Set("q", search)
	}
	if len(q) == 0 {
		return "/contacts"
	}
	return "/contacts?" + q.Encode()
}

func matchesSearch(c store.Contact, search string) bool {
	return strings.Contains(strings.ToLower(c.Name+"\n"+c.CompanyNames()), strings.ToLower(search))
}

func (s *server) showContacts(w http.ResponseWriter, r *http.Request) error {
	ctx, q := r.Context(), r.URL.Query()
	hash, err := s.loadProfileHash()
	if err != nil {
		return err
	}
	page := contactsPage{Search: strings.TrimSpace(q.Get("q")), AddURL: "/contacts?new=1", Types: contactTypeOptions}
	if page.Nav, err = s.nav(ctx, "contacts", hash); err != nil {
		return err
	}
	contacts, err := store.ListContacts(ctx, s.pool)
	if err != nil {
		return err
	}
	contacts = slices.DeleteFunc(contacts, func(c store.Contact) bool { return !matchesSearch(c, page.Search) })

	adding := q.Has("new")
	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	if id == 0 && len(contacts) > 0 {
		id = contacts[0].ID
	}
	for i, c := range contacts {
		selected := c.ID == id && !adding
		page.Rows = append(page.Rows, contactRow{
			Name: c.Name, Companies: c.CompanyNames(), URL: contactsURL(c.ID, page.Search), Selected: selected,
		})
		if c.Type != "" {
			page.Rows[i].Type = label(contactTypeOptions, c.Type)
		}
		if selected && i > 0 {
			page.PrevURL = contactsURL(contacts[i-1].ID, page.Search)
		}
		if selected && i+1 < len(contacts) {
			page.NextURL = contactsURL(contacts[i+1].ID, page.Search)
		}
	}

	switch {
	case adding:
		page.Contact, err = s.newContactView(r)
	case id != 0:
		page.Contact, err = s.contactView(r, id)
	}
	if err != nil && !errors.Is(err, store.ErrContactNotFound) {
		return err
	}
	if text := contactNotices[q.Get("done")]; text != "" {
		page.Notice = &noticeView{Text: text}
	}
	return render(w, contactsTemplate, page)
}

// newContactView is an empty form, filled in with the company of the
// application it was opened from, if any.
func (s *server) newContactView(r *http.Request) (*contactView, error) {
	v := &contactView{ActionURL: "/contacts"}
	if id, err := strconv.ParseInt(r.URL.Query().Get("application"), 10, 64); err == nil {
		a, err := store.GetApplication(r.Context(), s.pool, id)
		if err != nil {
			return nil, err
		}
		v.ApplicationID = id
		v.Companies = []store.ContactCompany{{ID: a.CompanyID, Name: a.CompanyName}}
	}
	return v, s.addOtherCompanies(r, v)
}

func (s *server) contactView(r *http.Request, id int64) (*contactView, error) {
	c, err := store.GetContact(r.Context(), s.pool, id)
	if err != nil {
		return nil, err
	}
	v := &contactView{Contact: c.Contact, ActionURL: fmt.Sprintf("/contacts/%d", id)}
	for _, a := range c.Applications {
		v.Applications = append(v.Applications, applicationRow{
			ApplicationCard: a, Label: strings.ToLower(label(stageOptions, a.Status)), URL: applicationURL(a.ID),
		})
	}
	for _, m := range c.Messages {
		v.Log = append(v.Log, contactMessageView{
			messageView:  messageView{Meta: messageMeta(m.Message), Summary: m.Summary},
			PostingTitle: m.PostingTitle, URL: applicationURL(m.ApplicationID),
		})
	}
	return v, s.addOtherCompanies(r, v)
}

// addOtherCompanies fills in the companies the contact could be added to.
func (s *server) addOtherCompanies(r *http.Request, v *contactView) error {
	companies, err := store.ListCompanies(r.Context(), s.pool, "")
	if err != nil {
		return err
	}
	for _, c := range companies {
		if !v.At(c.ID) {
			v.OtherCompanies = append(v.OtherCompanies, store.ContactCompany{ID: c.ID, Name: c.Name})
		}
	}
	return nil
}

func (s *server) addContact(w http.ResponseWriter, r *http.Request) error {
	in, err := parseContact(r)
	if err != nil {
		return err
	}
	c, err := store.CreateContact(r.Context(), s.pool, in)
	if err != nil {
		return err
	}
	back := url.Values{"id": {strconv.FormatInt(c.ID, 10)}, "done": {"add"}}
	path := "/contacts?"
	if id, err := strconv.ParseInt(r.PostForm.Get("application"), 10, 64); err == nil && id != 0 {
		path = "/applications?"
		back = url.Values{"id": {strconv.FormatInt(id, 10)}, "done": {"contact"}}
	}
	http.Redirect(w, r, path+back.Encode(), http.StatusSeeOther)
	return nil
}

func (s *server) changeContact(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return store.ErrContactNotFound
	}
	back := url.Values{}
	action := r.PathValue("action")
	switch action {
	case "save":
		in, err := parseContact(r)
		if err != nil {
			return err
		}
		if err := store.UpdateContact(r.Context(), s.pool, id, in); err != nil {
			return err
		}
		back.Set("id", strconv.FormatInt(id, 10))
	case "delete":
		if err := store.DeleteContact(r.Context(), s.pool, id); err != nil {
			return err
		}
	default:
		return userError{http.StatusNotFound, "Unknown action."}
	}
	back.Set("done", action)
	http.Redirect(w, r, "/contacts?"+back.Encode(), http.StatusSeeOther)
	return nil
}

func parseContact(r *http.Request) (store.ContactInput, error) {
	if err := r.ParseForm(); err != nil {
		return store.ContactInput{}, userError{http.StatusBadRequest, "That form could not be read. Your notes may be too long."}
	}
	field := func(name string) string { return strings.TrimSpace(r.PostForm.Get(name)) }
	in := store.ContactInput{
		Name: field("name"), Title: field("title"), Type: field("type"), Email: field("email"), Notes: field("notes"),
	}
	if in.Name == "" {
		return in, userError{http.StatusBadRequest, "Enter a name."}
	}
	if !allowed(contactTypeOptions, in.Type) {
		return in, userError{http.StatusBadRequest, "Unknown relationship."}
	}

	if link := field("linkedin"); link != "" {
		// Addresses are often copied without the scheme, which would make
		// them links within RADAR.
		if !strings.Contains(link, "://") {
			link = "https://" + link
		}
		u, err := url.Parse(link)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return in, userError{http.StatusBadRequest, "The LinkedIn address isn't a valid web address."}
		}
		in.LinkedInURL = link
	}

	for _, value := range r.PostForm["company"] {
		if value == "" { // nothing chosen under "Add a company"
			continue
		}
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return in, userError{http.StatusBadRequest, "Unknown company."}
		}
		in.CompanyIDs = append(in.CompanyIDs, id)
	}
	return in, nil
}
