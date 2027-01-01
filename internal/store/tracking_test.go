package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

func dateIn(days int) *time.Time {
	y, m, d := time.Now().AddDate(0, 0, days).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return &t
}

func (f *reviewFixture) saved(externalID string) int64 {
	f.t.Helper()
	ctx := context.Background()
	postingID := f.posting(externalID, "h-"+externalID, "pursue", 0.9)
	f.must(store.SavePosting(ctx, f.pool, postingID))
	return *f.job(postingID).ApplicationID
}

func (f *reviewFixture) application(id int64) *store.ApplicationDetail {
	f.t.Helper()
	a, err := store.GetApplication(context.Background(), f.pool, id)
	f.must(err)
	return a
}

func (f *reviewFixture) wantFollowUp(what string, id int64, want *time.Time, due bool) {
	f.t.Helper()
	a := f.application(id)
	same := (a.FollowUpDate == nil) == (want == nil) && (want == nil || a.FollowUpDate.Equal(*want))
	if !same || a.Due != due {
		f.t.Errorf("%s: follow-up = %v, due = %v; want %v, %v", what, a.FollowUpDate, a.Due, want, due)
	}
}

func TestUpdateApplication(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	id := f.saved("a")
	notes, interviewing, identified := "Panel on Friday", "interviewing", "identified"

	f.must(store.UpdateApplication(ctx, f.pool, id, store.ApplicationUpdate{Notes: &notes}))
	if a := f.application(id); a.Notes != notes || a.Status != "identified" || a.AppliedAt != nil {
		t.Errorf("after notes: %q, %s, %v; want only the notes to change", a.Notes, a.Status, a.AppliedAt)
	}

	f.must(store.UpdateApplication(ctx, f.pool, id, store.ApplicationUpdate{Status: &interviewing}))
	a := f.application(id)
	if a.Status != "interviewing" || a.AppliedAt == nil || a.Notes != notes {
		t.Errorf("after status: %s, %v, %q; want interviewing, a date, and the notes kept", a.Status, a.AppliedAt, a.Notes)
	}

	// An application that was never sent has no date, so applying later
	// does not pick up a stale one.
	f.must(store.UpdateApplication(ctx, f.pool, id, store.ApplicationUpdate{Status: &identified}))
	if got := f.application(id).AppliedAt; got != nil {
		t.Errorf("AppliedAt = %v, want none once moved back to identified", got)
	}
	f.must(store.UpdateApplication(ctx, f.pool, id, store.ApplicationUpdate{Status: &interviewing, AppliedAt: dateIn(-4)}))
	if got := f.application(id).AppliedAt; got == nil || !got.Equal(*dateIn(-4)) {
		t.Errorf("AppliedAt = %v, want %v", got, dateIn(-4))
	}

	if err := store.UpdateApplication(ctx, f.pool, -1, store.ApplicationUpdate{}); !errors.Is(err, store.ErrApplicationNotFound) {
		t.Errorf("unknown application: %v, want ErrApplicationNotFound", err)
	}
	if _, err := store.GetApplication(ctx, f.pool, -1); !errors.Is(err, store.ErrApplicationNotFound) {
		t.Errorf("unknown application: %v, want ErrApplicationNotFound", err)
	}
}

func TestFollowUpReminders(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	id := f.saved("a")
	set := func(d *time.Time) {
		t.Helper()
		f.must(store.UpdateApplication(ctx, f.pool, id, store.ApplicationUpdate{FollowUp: &store.FollowUpChange{Date: d}}))
	}
	log := func(in store.NewCorrespondence) int64 {
		t.Helper()
		in.ApplicationID, in.Direction = id, "outbound"
		c, err := store.LogCorrespondence(ctx, f.pool, in)
		f.must(err)
		return c.ID
	}

	f.wantFollowUp("none", id, nil, false)
	set(dateIn(0))
	f.wantFollowUp("today", id, dateIn(0), true)
	set(dateIn(3))
	f.wantFollowUp("later", id, dateIn(3), false)

	log(store.NewCorrespondence{})
	f.wantFollowUp("a message keeps a later reminder", id, dateIn(3), false)

	log(store.NewCorrespondence{FollowUpNeeded: true})
	f.wantFollowUp("an undated reminder is due now", id, dateIn(0), true)
	log(store.NewCorrespondence{})
	f.wantFollowUp("the next message clears it", id, nil, false)

	log(store.NewCorrespondence{FollowUpNeeded: true, FollowUpDate: dateIn(-2)})
	f.wantFollowUp("overdue", id, dateIn(-2), true)
	due, err := store.ListFollowUps(ctx, f.pool, 0)
	f.must(err)
	if !slices.ContainsFunc(due, func(u store.FollowUp) bool { return u.ApplicationID == id }) {
		t.Error("ListFollowUps is missing the overdue reminder")
	}

	messageID := log(store.NewCorrespondence{FollowUp: &store.FollowUpChange{Date: dateIn(7)}})
	f.wantFollowUp("replaced", id, dateIn(7), false)
	f.must(store.UndoCorrespondence(ctx, f.pool, id, messageID, dateIn(-2)))
	f.wantFollowUp("undone", id, dateIn(-2), true)
	if err := store.UndoCorrespondence(ctx, f.pool, id, messageID, nil); !errors.Is(err, store.ErrApplicationInUse) {
		t.Errorf("second undo = %v, want ErrApplicationInUse", err)
	}

	closed := "withdrawn"
	f.must(store.UpdateApplication(ctx, f.pool, id, store.ApplicationUpdate{Status: &closed}))
	f.wantFollowUp("closed applications are never due", id, dateIn(-2), false)
}

func TestListApplicationCards(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	none, later, due, dismissed := f.saved("none"), f.saved("later"), f.saved("due"), f.saved("dismissed")
	f.must(store.UpdateApplication(ctx, f.pool, later, store.ApplicationUpdate{FollowUp: &store.FollowUpChange{Date: dateIn(5)}}))
	f.must(store.UpdateApplication(ctx, f.pool, due, store.ApplicationUpdate{FollowUp: &store.FollowUpChange{Date: dateIn(-1)}}))
	f.must(store.DismissPosting(ctx, f.pool, f.application(dismissed).PostingID))

	cards, err := store.ListApplicationCards(ctx, f.pool)
	f.must(err)
	var got []int64
	for _, c := range cards {
		if c.CompanyName == f.company {
			got = append(got, c.ID)
		}
	}
	n, err := store.CountDueApplications(ctx, f.pool)
	f.must(err)
	if want := len(slices.DeleteFunc(cards, func(c store.ApplicationCard) bool { return !c.Due })); n != want {
		t.Errorf("CountDueApplications = %d, want %d as listed", n, want)
	}
	if want := []int64{due, later, none}; !slices.Equal(got, want) {
		t.Errorf("ListApplicationCards = %v, want %v", got, want)
	}
}

func TestGetApplicationMessagesAndContacts(t *testing.T) {
	f := newReviewFixture(t)
	ctx := context.Background()
	id := f.saved("a")
	contact, err := store.CreateContact(ctx, f.pool, store.ContactInput{CompanyIDs: []int64{f.companyID}, Name: "Pat Example"})
	f.must(err)
	t.Cleanup(func() { store.DeleteContact(context.Background(), f.pool, contact.ID) })
	for _, m := range []store.NewCorrespondence{
		{Summary: "newer", OccurredAt: dateIn(-1), ContactID: &contact.ID},
		{Summary: "older", OccurredAt: dateIn(-9)},
	} {
		m.ApplicationID, m.Direction, m.Channel = id, "inbound", "phone"
		_, err := store.LogCorrespondence(ctx, f.pool, m)
		f.must(err)
	}
	a := f.application(id)
	if len(a.Messages) != 2 || a.Messages[0].Summary != "newer" || a.Messages[0].ContactName != "Pat Example" || a.Messages[1].ContactName != "" {
		t.Errorf("Messages = %+v, want the newer one first with its contact", a.Messages)
	}
	if len(a.Contacts) != 1 || a.Contacts[0].ID != contact.ID {
		t.Errorf("Contacts = %+v, want only the one at this company", a.Contacts)
	}
}
