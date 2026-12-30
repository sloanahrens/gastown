package contract

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store"
)

func init() {
	register(Case{Name: "events record a lifecycle in order and outlive a delete", Run: eventsLifecycle})
	register(Case{Name: "events page by seq and say where the feed starts", Run: eventsPaging})
	register(Case{Name: "events record the actor from the request context", Run: eventsActor})
	register(Case{Name: "a delete keeps what it deleted", Fake: true, Run: deleteKeepsWhatItDeleted})
}

func eventsFor(t *testing.T, s store.Store, id string) []api.Event {
	t.Helper()
	page, err := s.EventsAfter(ctx(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []api.Event
	for _, e := range page.Events {
		if e.IssueID == id {
			out = append(out, e)
		}
	}
	return out
}

func ops(es []api.Event) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Op
	}
	return out
}

func eventsLifecycle(t *testing.T, s store.Store) {
	a := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "a", Labels: []string{"x", "y"}, Actor: "alice"})
	b := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "b"})
	mustUpdate(t, s, a.ID, api.UpdatePatch{Status: str("in_progress"), Title: str("a2"), Description: str("body"), AppendNotes: "a line", AddLabels: []string{"z"}, RemoveLabels: []string{"x"}, Actor: "alice"}, api.Guard{})
	if err := s.AddComment(ctx(), a.ID, "bob", "hi"); err != nil {
		t.Fatal(err)
	}
	mustDep(t, s, a.ID, b.ID, "tracks")
	if err := s.RemoveDependency(ctx(), a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseIssues(api.WithActor(ctx(), "carol"), []string{a.ID}, "done", false); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, s, a.ID, api.UpdatePatch{Status: str("open"), Actor: "dave"}, api.Guard{})

	got := eventsFor(t, s, a.ID)
	want := []string{"created", "updated", "label_added", "label_added", "updated", "updated", "updated", "status_changed", "label_removed", "label_added", "commented", "dependency_added", "dependency_removed", "closed", "reopened"}
	if !slices.Equal(ops(got), want) {
		t.Fatalf("ops = %v\nwant  %v", ops(got), want)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Seq <= got[i-1].Seq {
			t.Errorf("seq %d is not after %d", got[i].Seq, got[i-1].Seq)
		}
	}
	byOp := func(op string) api.Event {
		for _, e := range got {
			if e.Op == op {
				return e
			}
		}
		t.Fatalf("no %s event", op)
		return api.Event{}
	}
	if e := byOp("status_changed"); e.OldValue == nil || *e.OldValue != "open" || e.NewValue == nil || *e.NewValue != "in_progress" || e.Actor != "alice" {
		t.Errorf("status_changed = %+v, want open -> in_progress by alice", e)
	}
	if e := byOp("closed"); e.Actor != "carol" || e.Comment == nil || *e.Comment != "done" {
		t.Errorf("closed = %+v, want carol with the reason as its comment", e)
	}
	if e := byOp("commented"); e.Actor != "bob" || e.NewValue == nil || *e.NewValue != "hi" {
		t.Errorf("commented = %+v, want bob with the comment text, so a rollback replay can apply it", e)
	}
	// A rollback replay (gt tracker replay) applies these from the feed alone,
	// so the whole-text fields carry their new value.
	updateFor := func(field string) api.Event {
		for _, e := range got {
			if e.Op == "updated" && e.Comment != nil && *e.Comment == field {
				return e
			}
		}
		t.Fatalf("no updated/%s event", field)
		return api.Event{}
	}
	if e := updateFor("description"); e.NewValue == nil || *e.NewValue != "body" {
		t.Errorf("updated/description = %+v, want the new value", e)
	}
	if e := updateFor("notes"); e.NewValue == nil || *e.NewValue != "a line" {
		t.Errorf("updated/notes = %+v, want the line the store appended", e)
	}
	// A label event carries its label in new_value, the field a rollback replay
	// reads for both kinds (gt tracker replay, gt-akiu0s).
	labelEvent := func(op, label string) {
		for _, e := range got {
			if e.Op == op && e.NewValue != nil && *e.NewValue == label {
				return
			}
		}
		t.Errorf("no %s event with new_value %q", op, label)
	}
	labelEvent("label_removed", "x")
	labelEvent("label_added", "z")
	if e := byOp("reopened"); e.Actor != "dave" {
		t.Errorf("reopened actor = %q, want dave", e.Actor)
	}
	if err := s.DeleteIssues(ctx(), []string{a.ID}); err != nil {
		t.Fatal(err)
	}
	after := eventsFor(t, s, a.ID)
	if len(after) != len(want)+1 || after[len(after)-1].Op != "deleted" {
		t.Errorf("after delete: %v, want every earlier event kept and a final deleted", ops(after))
	}
}

func eventsPaging(t *testing.T, s store.Store) {
	if page, err := s.EventsAfter(ctx(), 0, 0); err != nil || len(page.Events) != 0 || page.FirstSeq != 0 || page.NextAfter != 0 || page.Events == nil {
		t.Fatalf("an empty feed = %+v, %v; want no events (non-nil), FirstSeq 0, NextAfter 0", page, err)
	}
	for i := 0; i < 5; i++ {
		mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "n"})
	}
	var all []int64
	after := int64(0)
	for pages := 0; pages < 10; pages++ {
		page, err := s.EventsAfter(ctx(), after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if page.FirstSeq <= 0 {
			t.Errorf("FirstSeq = %d, want the oldest stored seq", page.FirstSeq)
		}
		for _, e := range page.Events {
			all = append(all, e.Seq)
		}
		if len(page.Events) == 0 {
			if page.NextAfter != after {
				t.Errorf("an empty page moved NextAfter from %d to %d", after, page.NextAfter)
			}
			break
		}
		after = page.NextAfter
	}
	if len(all) != 10 || !slices.IsSorted(all) || len(slices.Compact(slices.Clone(all))) != 10 {
		t.Errorf("paged seqs = %v, want 10 distinct ascending", all)
	}
}

func eventsActor(t *testing.T, s store.Store) {
	a := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "a"})
	var bg context.Context = api.WithActor(ctx(), "town/crew/x")
	if err := s.DeleteIssues(bg, []string{a.ID}); err != nil {
		t.Fatal(err)
	}
	es := eventsFor(t, s, a.ID)
	if last := es[len(es)-1]; last.Op != "deleted" || last.Actor != "town/crew/x" {
		t.Errorf("last event = %+v, want deleted by the context's actor", last)
	}
}

func init() {
	register(Case{Name: "an event carries the issue's status after the change, and none after a delete", Run: eventsCarryStatus})
	register(Case{Name: "defer_until and metadata events carry the old and new value", Run: eventsCarryChangedValues})
}

// eventsCarryChangedValues: defer_until and metadata events say what the write
// replaced and wrote, so a bad write can be read back from the feed.
func eventsCarryChangedValues(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "values"})
	first := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	next := first.Add(24 * time.Hour)
	mustUpdate(t, s, is.ID, api.UpdatePatch{DeferUntil: &first, SetMetadata: map[string]string{"k": "one"}}, api.Guard{})
	mustUpdate(t, s, is.ID, api.UpdatePatch{DeferUntil: &next, SetMetadata: map[string]string{"k": "two"}}, api.Guard{})
	mustUpdate(t, s, is.ID, api.UpdatePatch{DeferUntil: &time.Time{}, UnsetMetadata: []string{"k"}}, api.Guard{})
	got := eventsFor(t, s, is.ID)
	for field, want := range map[string]string{
		"defer_until": "<nil> -> 2026-01-02T03:04:05.123456Z | 2026-01-02T03:04:05.123456Z -> 2026-01-03T03:04:05.123456Z | 2026-01-03T03:04:05.123456Z -> <nil>",
		"metadata.k":  "<nil> -> one | one -> two | two -> <nil>",
	} {
		var have []string
		for _, e := range got {
			if e.Op == "updated" && e.Comment != nil && *e.Comment == field {
				have = append(have, eventVal(e.OldValue)+" -> "+eventVal(e.NewValue))
			}
		}
		if joined := strings.Join(have, " | "); joined != want {
			t.Errorf("%s events = %q, want %q", field, joined, want)
		}
	}
}
func eventVal(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func eventStatus(t *testing.T, e api.Event) string {
	t.Helper()
	if len(e.Payload) == 0 {
		return ""
	}
	var p struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatalf("event %d payload %s is not JSON: %v", e.Seq, e.Payload, err)
	}
	return p.Status
}

func eventsCarryStatus(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "journaled"})
	if err := s.CloseIssues(ctx(), []string{is.ID}, "r", false); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{Status: str("open")}, api.Guard{})
	mustUpdate(t, s, is.ID, api.UpdatePatch{Title: str("renamed")}, api.Guard{})
	if err := s.DeleteIssues(ctx(), []string{is.ID}); err != nil {
		t.Fatal(err)
	}
	page, err := s.EventsAfter(ctx(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range page.Events {
		if e.IssueID == is.ID {
			got = append(got, e.Op+":"+eventStatus(t, e))
		}
	}
	want := []string{"created:open", "updated:open", "closed:closed", "reopened:open", "updated:open", "deleted:"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events for %s = %v, want %v (status after each change; a delete has none)", is.ID, got, want)
	}
}

type deletedLink struct{ ID, Type string }

type deletedDoc struct {
	Issue struct {
		ID    string
		Title string
	} `json:"issue"`
	Labels   []string `json:"labels"`
	Comments []struct {
		Author    string
		CreatedAt time.Time `json:"created_at"`
		Text      string
	} `json:"comments"`
	DependsOn  []deletedLink `json:"depends_on"`
	Dependents []deletedLink
	Children   []string
}

// deleteKeepsWhatItDeleted: a delete's payload holds the issue as it was, so a
// mistaken delete can be read back from the event feed. Both issues are deleted
// in one call, so each document shows the state before either was deleted.
func deleteKeepsWhatItDeleted(t *testing.T, s store.Store) {
	p := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "alpha", Labels: []string{"keep"}})
	q := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "beta"})
	kid := mustCreate(t, s, api.CreateParams{Rig: "gt", Parent: p.ID, Title: "kid"})
	if err := s.AddComment(ctx(), p.ID, "alice", "still here"); err != nil {
		t.Fatal(err)
	}
	mustDep(t, s, p.ID, q.ID, "tracks")
	if err := s.DeleteIssues(ctx(), []string{p.ID, q.ID}); err != nil {
		t.Fatal(err)
	}
	deleted := func(id string) deletedDoc {
		var payload json.RawMessage
		for _, e := range eventsFor(t, s, id) {
			if e.Op == "deleted" {
				payload = e.Payload
			}
		}
		var w struct {
			Deleted deletedDoc `json:"deleted"`
		}
		if err := json.Unmarshal(payload, &w); err != nil {
			t.Fatalf("deleted payload for %s = %s: %v", id, payload, err)
		}
		return w.Deleted
	}
	pd, qd := deleted(p.ID), deleted(q.ID)
	if pd.Issue.ID != p.ID || pd.Issue.Title != "alpha" || !slices.Equal(pd.Labels, []string{"keep"}) || !slices.Equal(pd.Children, []string{kid.ID}) || len(pd.DependsOn) != 1 || pd.DependsOn[0] != (deletedLink{q.ID, "tracks"}) {
		t.Errorf("p's deleted document = %+v, want alpha with label keep, child %s and link to %s", pd, kid.ID, q.ID)
	}
	if len(pd.Comments) != 1 || pd.Comments[0].Author != "alice" || pd.Comments[0].Text != "still here" || pd.Comments[0].CreatedAt.IsZero() {
		t.Errorf("p's deleted comments = %+v, want alice's comment with its time", pd.Comments)
	}
	if qd.Issue.ID != q.ID || qd.Issue.Title != "beta" || len(qd.Dependents) != 1 || qd.Dependents[0] != (deletedLink{p.ID, "tracks"}) {
		t.Errorf("q's deleted document = %+v, want beta and the link from %s before both were deleted", qd, p.ID)
	}
	// Empty lists are written as [], so a reader can tell them from absent ones.
	if qd.Labels == nil || qd.Comments == nil || qd.DependsOn == nil || qd.Children == nil || len(qd.Labels)+len(qd.Comments)+len(qd.DependsOn)+len(qd.Children) != 0 {
		t.Errorf("q's deleted document = %+v, want empty labels, comments, depends_on and children as []", qd)
	}
}
