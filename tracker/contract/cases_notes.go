package contract

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store"
)

func init() {
	register(Case{Name: "a notes patch replaces the notes whole, and a pointer to empty clears them", Fake: true, Run: updateNotesReplace})
	register(Case{Name: "a notes patch equal to the current notes writes nothing and moves no revision", Fake: true, Run: updateNotesEqual})
	register(Case{Name: "a patch with both notes and append_notes is refused as invalid and writes nothing", Fake: true, Run: updateNotesBoth})
	register(Case{Name: "a notes_replaced event carries the previous and the new notes", Run: eventsNotesReplaced})
}

func updateNotesReplace(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{AppendNotes: "old block"}, api.Guard{})
	mustUpdate(t, s, is.ID, api.UpdatePatch{Notes: str("new block")}, api.Guard{})
	if got := mustGet(t, s, is.ID); got.Notes != "new block" {
		t.Errorf("Notes = %q after a replace, want %q", got.Notes, "new block")
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{Notes: str("")}, api.Guard{})
	if got := mustGet(t, s, is.ID); got.Notes != "" {
		t.Errorf("Notes = %q after a pointer to empty, want cleared", got.Notes)
	}
}

func updateNotesEqual(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{AppendNotes: "same"}, api.Guard{})
	before, events := mustGet(t, s, is.ID), len(eventsFor(t, s, is.ID))
	mustUpdate(t, s, is.ID, api.UpdatePatch{Notes: str("same")}, api.Guard{})
	after := mustGet(t, s, is.ID)
	if before.Revision == nil || after.Revision == nil || *after.Revision != *before.Revision || after.Notes != "same" || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("an equal notes patch changed the issue: before %+v, after %+v", before, after)
	}
	if n := len(eventsFor(t, s, is.ID)); n != events {
		t.Errorf("an equal notes patch wrote %d events, want %d", n, events)
	}
}

func updateNotesBoth(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{AppendNotes: "keep"}, api.Guard{})
	before := mustGet(t, s, is.ID)
	err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("renamed"), Notes: str("new"), AppendNotes: "more"}, api.Guard{})
	if !errors.Is(err, api.ErrInvalid) {
		t.Errorf("a patch with notes and append_notes = %v, want api.ErrInvalid", err)
	}
	got := mustGet(t, s, is.ID)
	if got.Title != "t" || got.Notes != "keep" || got.Revision == nil || before.Revision == nil || *got.Revision != *before.Revision {
		t.Errorf("a refused notes patch changed the issue: before %+v, after %+v", before, got)
	}
}

// eventsNotesReplaced: each replacing write's event carries the whole old and
// new notes, so a replay can restore or reapply them.
func eventsNotesReplaced(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	for _, n := range []string{"first", "second", ""} {
		mustUpdate(t, s, is.ID, api.UpdatePatch{Notes: str(n)}, api.Guard{})
	}
	var have []string
	for _, e := range eventsFor(t, s, is.ID) {
		if e.Op == "updated" && e.Comment != nil && *e.Comment == "notes_replaced" {
			have = append(have, eventVal(e.OldValue)+" -> "+eventVal(e.NewValue))
		}
	}
	want := []string{" -> first", "first -> second", "second -> "}
	if got, w := strings.Join(have, " | "), strings.Join(want, " | "); got != w {
		t.Errorf("notes_replaced events = %q, want %q", got, w)
	}
}
