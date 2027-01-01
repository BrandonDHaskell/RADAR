package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/match"
	"github.com/BrandonDHaskell/RADAR/internal/store"
)

const (
	longDate  = "January 2, 2006"
	shortDate = "Jan 2"
)

var (
	stageOptions = []option{
		{"identified", "Saved"}, {"applied", "Applied"}, {"interviewing", "Interviewing"},
		{"closed_offer", "Offer"}, {"closed_rejected", "Rejected"}, {"withdrawn", "Withdrawn"},
	}
	// openStages are the list's groups after the due ones, most active first.
	openStages       = []string{"interviewing", "applied", "identified"}
	directionOptions = []option{{"outbound", "Sent"}, {"inbound", "Received"}}
	channelOptions   = []option{{"email", "Email"}, {"linkedin", "LinkedIn"}, {"phone", "Phone"}, {"other", "Other"}}
)

func label(options []option, value string) string {
	for _, o := range options {
		if o.Value == value {
			return o.Label
		}
	}
	return value
}

type applicationsPage struct {
	Nav                          nav
	Groups                       []applicationGroup
	App                          *applicationView
	Stages, Directions, Channels []option
	PrevURL, NextURL             string
	Notice                       *noticeView
}

type applicationGroup struct {
	Title string
	Due   bool
	Rows  []applicationRow
}

type applicationRow struct {
	store.ApplicationCard
	Label, URL string
	Selected   bool
}

type applicationView struct {
	*store.ApplicationDetail
	AppliedOn, Applied, FollowUp, Resume string
	Today, FollowUpDefault               string
	ActionURL, JobURL                    string
	Log                                  []messageView
}

type messageView struct {
	Meta, Summary string
}

func applicationURL(id int64) string { return fmt.Sprintf("/applications?id=%d", id) }

// formatDate formats an optional date as a form field holds it.
func formatDate(d *time.Time) string {
	if d == nil {
		return ""
	}
	return d.Format(dateLayout)
}

// formatApplied is formatDate for a moment in time, which has a date only in
// the operator's time zone.
func formatApplied(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Local().Format(dateLayout)
}

// groupApplications splits cards into the list's sections, leaving out empty
// ones. Cards keep their order within a section.
func groupApplications(cards []store.ApplicationCard, selected int64) []applicationGroup {
	due := applicationGroup{Title: "Follow-up due", Due: true}
	closed := applicationGroup{Title: "Closed"}
	byStage := map[string]*applicationGroup{}
	for _, stage := range openStages {
		byStage[stage] = &applicationGroup{Title: label(stageOptions, stage)}
	}

	for _, c := range cards {
		row := applicationRow{ApplicationCard: c, URL: applicationURL(c.ID), Selected: c.ID == selected}
		group, open := byStage[c.Status]
		switch {
		case c.Due:
			group, row.Label = &due, "Due "+c.FollowUpDate.Format(shortDate)
		case !open:
			group, row.Label = &closed, label(stageOptions, c.Status)
		case c.FollowUpDate != nil:
			row.Label = "Follow up " + c.FollowUpDate.Format(shortDate)
		}
		group.Rows = append(group.Rows, row)
	}

	groups := []applicationGroup{due}
	for _, stage := range openStages {
		groups = append(groups, *byStage[stage])
	}
	groups = append(groups, closed)
	return slices.DeleteFunc(groups, func(g applicationGroup) bool { return len(g.Rows) == 0 })
}

func (s *server) showApplications(w http.ResponseWriter, r *http.Request) error {
	ctx, q := r.Context(), r.URL.Query()
	hash, err := s.loadProfileHash()
	if err != nil {
		return err
	}
	page := applicationsPage{Stages: stageOptions, Directions: directionOptions, Channels: channelOptions}
	if page.Nav, err = s.nav(ctx, "applications", hash); err != nil {
		return err
	}
	cards, err := store.ListApplicationCards(ctx, s.pool)
	if err != nil {
		return err
	}

	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	page.Groups = groupApplications(cards, id)
	if id == 0 && len(page.Groups) > 0 {
		first := &page.Groups[0].Rows[0]
		id, first.Selected = first.ID, true
	}
	var rows []applicationRow // in the order shown
	for _, g := range page.Groups {
		rows = append(rows, g.Rows...)
	}
	if i := slices.IndexFunc(rows, func(row applicationRow) bool { return row.Selected }); i >= 0 {
		if i > 0 {
			page.PrevURL = rows[i-1].URL
		}
		if i+1 < len(rows) {
			page.NextURL = rows[i+1].URL
		}
	}

	if id != 0 {
		a, err := store.GetApplication(ctx, s.pool, id)
		if err != nil && !errors.Is(err, store.ErrApplicationNotFound) {
			return err
		}
		if a != nil {
			page.App = s.applicationView(a)
			page.Notice = applicationNotice(a, q)
		}
	}
	return render(w, applicationsTemplate, page)
}

func (s *server) applicationView(a *store.ApplicationDetail) *applicationView {
	now := s.now()
	v := &applicationView{
		ApplicationDetail: a, Applied: formatApplied(a.AppliedAt), FollowUp: formatDate(a.FollowUpDate),
		Resume: a.ResumeVariant, Today: now.Format(dateLayout),
		FollowUpDefault: now.AddDate(0, 0, defaultFollowUp).Format(dateLayout),
		ActionURL:       fmt.Sprintf("/applications/%d", a.ID),
	}
	if slices.Contains(match.ValidRoleTags, a.ResumeVariant) {
		v.Resume = roleLabel(a.ResumeVariant)
	}
	if a.AppliedAt != nil {
		v.AppliedOn = a.AppliedAt.Local().Format(longDate)
	}
	// A reminder that is still ahead is kept unless the operator changes it.
	if a.FollowUpDate != nil && v.FollowUp > v.Today {
		v.FollowUpDefault = v.FollowUp
	}
	state := store.JobApplied
	if a.Status == "identified" {
		state = store.JobSaved
	}
	v.JobURL = view{State: string(state), ID: a.PostingID}.url()

	for _, m := range a.Messages {
		meta := messageMeta(m)
		if m.ContactName != "" {
			meta += ", " + m.ContactName
		}
		v.Log = append(v.Log, messageView{Meta: meta, Summary: m.Summary})
	}
	return v
}

// messageMeta says when and how a message was exchanged.
func messageMeta(m store.Message) string {
	meta := m.OccurredAt.Local().Format(longDate) + ", " + strings.ToLower(label(directionOptions, m.Direction))
	switch m.Channel {
	case "", "other":
		return meta
	case "linkedin":
		return meta + " by LinkedIn"
	default:
		return meta + " by " + m.Channel
	}
}

// applicationNotice confirms the action named in the query. What undo needs
// travels there too: undo submits it as an ordinary change, so it is checked
// like one. The text never comes from the query.
func applicationNotice(a *store.ApplicationDetail, q url.Values) *noticeView {
	action := func(name string) string { return fmt.Sprintf("/applications/%d/%s", a.ID, name) }
	was := func(field string) string { return q.Get("was_" + field) }

	switch q.Get("done") {
	case "stage":
		return &noticeView{Text: "Stage changed to " + strings.ToLower(label(stageOptions, a.Status)), UndoURL: action("stage"),
			Fields: map[string]string{"status": was("status"), "applied": was("applied"), "undo": "1"}}
	case "applied":
		return &noticeView{Text: "Date applied changed", UndoURL: action("applied"),
			Fields: map[string]string{"applied": was("applied"), "undo": "1"}}
	case "follow-up":
		text := "Follow-up removed"
		if a.FollowUpDate != nil {
			text = "Follow-up set for " + a.FollowUpDate.Format(longDate)
		}
		return &noticeView{Text: text, UndoURL: action("follow-up"),
			Fields: map[string]string{"follow_up": was("follow_up"), "undo": "1"}}
	case "done":
		return &noticeView{Text: "Follow-up done", UndoURL: action("follow-up"),
			Fields: map[string]string{"follow_up": was("follow_up"), "undo": "1"}}
	case "log":
		return &noticeView{Text: "Message logged", UndoURL: action("unlog"),
			Fields: map[string]string{"message": q.Get("message"), "follow_up": was("follow_up")}}
	case "contact":
		return &noticeView{Text: "Contact added"}
	case "undo":
		return &noticeView{Text: "Undone"}
	}
	return nil
}

// changeApplication performs one action on an application, then returns to
// it.
func (s *server) changeApplication(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return userError{http.StatusNotFound, "No such application."}
	}
	if err := r.ParseForm(); err != nil {
		return userError{http.StatusBadRequest, "That form could not be read. Your text may be too long."}
	}
	ctx, form, action := r.Context(), r.PostForm, r.PathValue("action")
	before, err := store.GetApplication(ctx, s.pool, id)
	if err != nil {
		return err
	}

	// Notes typed just before pressing another button arrive with it.
	var update store.ApplicationUpdate
	if form.Has("notes") {
		notes := strings.TrimSpace(form.Get("notes"))
		update.Notes = &notes
	}

	back := url.Values{"id": {strconv.FormatInt(id, 10)}}
	switch action {
	case "notes":
		err = store.UpdateApplication(ctx, s.pool, id, update)

	case "stage":
		status := form.Get("status")
		if !allowed(stageOptions, status) {
			return userError{http.StatusBadRequest, "Unknown stage."}
		}
		update.Status = &status
		if d := form.Get("applied"); d != "" { // from undo, which restores the old date
			applied, err := s.parsePastDate(d, "the date you applied")
			if err != nil {
				return err
			}
			update.AppliedAt = &applied
		}
		back.Set("was_status", before.Status)
		back.Set("was_applied", formatApplied(before.AppliedAt))
		err = store.UpdateApplication(ctx, s.pool, id, update)

	case "applied":
		applied, dateErr := s.parsePastDate(form.Get("applied"), "the date you applied")
		if dateErr != nil {
			return dateErr
		}
		update.AppliedAt = &applied
		back.Set("was_applied", formatApplied(before.AppliedAt))
		err = store.UpdateApplication(ctx, s.pool, id, update)

	case "follow-up", "done":
		update.FollowUp = &store.FollowUpChange{}
		if action == "follow-up" {
			if update.FollowUp.Date, err = parseFollowUp(form.Get("follow_up")); err != nil {
				return err
			}
		}
		back.Set("was_follow_up", formatDate(before.FollowUpDate))
		err = store.UpdateApplication(ctx, s.pool, id, update)

	case "log":
		in, inputErr := s.parseMessage(form, before)
		if inputErr != nil {
			return inputErr
		}
		if update.Notes != nil {
			if err := store.UpdateApplication(ctx, s.pool, id, update); err != nil {
				return err
			}
		}
		var logged *store.Correspondence
		if logged, err = store.LogCorrespondence(ctx, s.pool, in); err != nil {
			return err
		}
		back.Set("message", strconv.FormatInt(logged.ID, 10))
		back.Set("was_follow_up", formatDate(before.FollowUpDate))

	case "unlog":
		messageID, parseErr := strconv.ParseInt(form.Get("message"), 10, 64)
		if parseErr != nil {
			return userError{http.StatusBadRequest, "Unknown message."}
		}
		followUp, dateErr := parseFollowUp(form.Get("follow_up"))
		if dateErr != nil {
			return dateErr
		}
		err = store.UndoCorrespondence(ctx, s.pool, id, messageID, followUp)

	default:
		return userError{http.StatusNotFound, "Unknown action."}
	}
	if err != nil {
		return err
	}

	switch {
	case action == "unlog" || form.Has("undo"):
		back = url.Values{"id": back["id"], "done": {"undo"}}
	case action != "notes":
		back.Set("done", action)
	}
	http.Redirect(w, r, "/applications?"+back.Encode(), http.StatusSeeOther)
	return nil
}

func (s *server) parseMessage(form url.Values, a *store.ApplicationDetail) (store.NewCorrespondence, error) {
	in := store.NewCorrespondence{
		ApplicationID: a.ID, Direction: form.Get("direction"), Channel: form.Get("channel"),
		Summary: strings.TrimSpace(form.Get("summary")),
	}
	if !allowed(directionOptions, in.Direction) || !allowed(channelOptions, in.Channel) {
		return in, userError{http.StatusBadRequest, "Choose a direction and a channel."}
	}
	if in.Summary == "" {
		return in, userError{http.StatusBadRequest, "Enter what was said."}
	}
	if c := form.Get("contact"); c != "" {
		contactID, err := strconv.ParseInt(c, 10, 64)
		if err != nil {
			return in, userError{http.StatusBadRequest, "Choose a contact from the list."}
		}
		in.ContactID = &contactID
	}
	occurred, err := s.parsePastDate(form.Get("occurred"), "the date of the message")
	if err != nil {
		return in, err
	}
	in.OccurredAt = &occurred
	followUp, err := parseFollowUp(form.Get("follow_up"))
	if err != nil {
		return in, err
	}
	in.FollowUp = &store.FollowUpChange{Date: followUp}
	return in, nil
}
