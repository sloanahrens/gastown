package contract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store"
)

func init() {
	register(Case{Name: "metadata keys set and unset show in show and list, an absent unset succeeds, an empty object is omitted", Run: updateMetadata})
	register(Case{Name: "a store that does not model metadata refuses a metadata patch whole and writes nothing", Fake: true, Run: updateMetadataRefused})
	register(Case{Name: "update changes fields, notes and labels and bumps updated_at", Run: updateFields})
	register(Case{Name: "update refuses an empty title, an unknown status and a missing issue", Run: updateRefusals})
	register(Case{Name: "update guards: a guard that does not hold writes nothing", Run: updateGuards})
	register(Case{Name: "two racing claims with a guard have exactly one winner", Run: updateClaimRace})
	register(Case{Name: "another actor's live in_progress claim is not overwritten without a guard or force", Run: updateClaimFence})
	register(Case{Name: "a reassignment needs the holder on every status, and only an admin token takes a held issue", Run: updateReassignHolder})
	register(Case{Name: "update persistent promotes a wisp", Run: updatePersistent})
	register(Case{Name: "a status write alone obeys the guards, the close fences and the reopen clear", Fake: true, Run: updateStatusOnly})
	register(Case{Name: "update writes the title, description, acceptance and appended notes the shim's delete and defer send", Fake: true, Run: updateTextFields})
	register(Case{Name: "a label patch sets, then adds, then removes labels, and a patch that changes none leaves the issue alone", Fake: true, Run: updateLabelOrder})
	register(Case{Name: "a write with the revision it read applies and moves the revision, and a stale one is refused and writes nothing", Fake: true, Run: updateRevision})
	register(Case{Name: "claim, release, transfer and close each move the revision", Fake: true, Run: updateRevisionVerbs})
}

// updateRevision is the lost-update check the revision guard makes: a write
// with the revision it read applies and moves the revision, and a second write
// with the old one is refused and writes nothing. The JSON checks hold the
// wire to omitting a nil revision and naming the guard's field if_revision. A
// store that reports no revision (Postgres until its migration lands) skips
// the case after them.
func updateRevision(t *testing.T, s store.Store) {
	if b, err := json.Marshal(api.Issue{ID: "gt-1"}); err != nil || strings.Contains(string(b), `"revision"`) {
		t.Errorf("an Issue with no revision marshals as %s, want no revision key", b)
	}
	if b, err := json.Marshal(api.Guard{}); err != nil || string(b) != "{}" {
		t.Errorf("the zero Guard marshals as %s, want {}", b)
	}
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	first := mustGet(t, s, is.ID)
	if first.Revision == nil {
		t.Skip("the store reports no issue revision")
	}
	old := *first.Revision
	if b, err := json.Marshal(first); err != nil || !strings.Contains(string(b), fmt.Sprintf(`"revision":%d`, old)) {
		t.Errorf("the read's wire %s, want revision %d", b, old)
	}
	if b, err := json.Marshal(api.Guard{IfRevision: &old}); err != nil || string(b) != fmt.Sprintf(`{"if_revision":%d}`, old) {
		t.Errorf("a guard on revision %d marshals as %s", old, b)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{Title: str("renamed")}, api.Guard{IfRevision: &old})
	next := mustGet(t, s, is.ID)
	if next.Revision == nil || *next.Revision == old {
		t.Fatalf("revision after a write = %v, want a revision other than %d", next.Revision, old)
	}
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("stale")}, api.Guard{IfRevision: &old}); !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("a stale revision = %v, want api.ErrGuardFailed", err)
	}
	if got := mustGet(t, s, is.ID); got.Title != "renamed" || got.Revision == nil || *got.Revision != *next.Revision {
		t.Errorf("a refused write changed the issue: %+v", got)
	}
}

// updateRevisionVerbs: claim, release, transfer and close each move the issue's
// revision. A store that reports no revision (Postgres until its migration
// lands) skips the case.
func updateRevisionVerbs(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	prev := mustGet(t, s, is.ID).Revision
	if prev == nil {
		t.Skip("the store reports no issue revision")
	}
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"claim", func() error { return s.Claim(as("alice"), is.ID) }},
		{"transfer", func() error { return s.Transfer(as("alice"), is.ID, "", "bob") }},
		{"release", func() error { return s.Release(as("bob"), is.ID) }},
		{"close", func() error { return s.CloseIssues(ctx(), []string{is.ID}, "done", false) }},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s = %v, want nil", step.name, err)
		}
		got := mustGet(t, s, is.ID)
		if got.Revision == nil || *got.Revision == *prev {
			t.Fatalf("revision after %s = %v, want a revision other than %d", step.name, got.Revision, *prev)
		}
		prev = got.Revision
	}
}

// updateLabelOrder is the label write the bd shim's label handler makes
// (gt-p85pw.98): SetLabels, then AddLabels, then RemoveLabels, each label kept
// once, and no updated_at bump for a patch that changes no label. The fake
// models the same order, so the case is flagged Fake. The labels are compared
// sorted: Postgres reads them ORDER BY label, and the fake keeps apply order.
func updateLabelOrder(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t", Labels: []string{"a", "b"}})
	mustUpdate(t, s, is.ID, api.UpdatePatch{
		SetLabels: []string{"x", "y", "x"}, AddLabels: []string{"y", "z"}, RemoveLabels: []string{"z"},
	}, api.Guard{})
	if got := sortedLabels(mustGet(t, s, is.ID)); !slices.Equal(got, []string{"x", "y"}) {
		t.Errorf("after set, add and remove Labels = %v, want [x y]", got)
	}
	before := mustGet(t, s, is.ID).UpdatedAt
	mustUpdate(t, s, is.ID, api.UpdatePatch{AddLabels: []string{"x"}, RemoveLabels: []string{"q"}}, api.Guard{})
	if after := mustGet(t, s, is.ID); !after.UpdatedAt.Equal(before) {
		t.Errorf("a label patch that changed nothing moved UpdatedAt from %v to %v", before, after.UpdatedAt)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{SetLabels: []string{}}, api.Guard{})
	if got := mustGet(t, s, is.ID); len(got.Labels) != 0 {
		t.Errorf("Labels = %v after an empty SetLabels, want none", got.Labels)
	}
}

// updateMetadata is the metadata write the spec dispatcher makes: set, unset,
// an absent unset, and show and list answer the object at each step.
func updateMetadata(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	before := mustGet(t, s, is.ID).UpdatedAt
	mustUpdate(t, s, is.ID, api.UpdatePatch{SetMetadata: map[string]string{"retry": "2", "gone": "soon"}}, api.Guard{})
	if got := mustGet(t, s, is.ID); !got.UpdatedAt.After(before) {
		t.Errorf("a patch that only sets metadata left UpdatedAt at %v", before)
	}
	checkMetadata(t, s, is.ID, map[string]string{"retry": "2", "gone": "soon"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{UnsetMetadata: []string{"gone", "never-set"}}, api.Guard{})
	checkMetadata(t, s, is.ID, map[string]string{"retry": "2"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{UnsetMetadata: []string{"retry"}}, api.Guard{})
	checkMetadata(t, s, is.ID, nil)
}

// checkMetadata checks show and list each answer the metadata want (nil for
// none); an absent object is no metadata field on the wire.
func checkMetadata(t *testing.T, s store.Store, id string, want map[string]string) {
	t.Helper()
	page := mustList(t, s, api.ListFilter{Rig: "gt"})
	i := slices.IndexFunc(page.Issues, func(is api.Issue) bool { return is.ID == id })
	if i < 0 {
		t.Fatalf("list does not return %s", id)
	}
	for _, got := range []api.Issue{mustGet(t, s, id), page.Issues[i]} {
		var have map[string]string
		if err := json.Unmarshal(got.Metadata, &have); len(got.Metadata) > 0 && err != nil {
			t.Fatalf("metadata %s is not an object of strings: %v", got.Metadata, err)
		}
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(have, want) || strings.Contains(string(b), `"metadata"`) != (len(want) > 0) {
			t.Errorf("metadata = %v, want %v; wire %s", have, want, b)
		}
	}
}

// updateMetadataRefused: a store that does not model metadata refuses the patch whole.
func updateMetadataRefused(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("renamed"), SetMetadata: map[string]string{"k": "v"}}, api.Guard{})
	if err == nil {
		checkMetadata(t, s, is.ID, map[string]string{"k": "v"})
		return
	}
	if got := mustGet(t, s, is.ID); !errors.Is(err, store.ErrUnimplemented) || got.Title != "t" || len(got.Metadata) != 0 {
		t.Errorf("metadata patch = %v, title %q, metadata %s; want store.ErrUnimplemented and no change", err, got.Title, got.Metadata)
	}
}

// sortedLabels returns a sorted copy of is's labels, so a case compares the
// set a read answers without pinning the order a store returns it in.
func sortedLabels(is api.Issue) []string {
	out := slices.Clone(is.Labels)
	slices.Sort(out)
	return out
}

// updateStatusOnly is the status write the bd shim's update, close and reopen
// handlers make (gt-p85pw.96), and the fences that answer them: the fake models
// this write and nothing more of a patch, so the case is flagged Fake.
func updateStatusOnly(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{Status: str("in_progress")}, api.Guard{})
	if got := mustGet(t, s, is.ID); got.Status != "in_progress" {
		t.Errorf("status = %q after the update, want in_progress", got.Status)
	}
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Status: str("wip")}, api.Guard{}); !errors.Is(err, api.ErrInvalid) {
		t.Errorf("an unknown status = %v, want api.ErrInvalid", err)
	}
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Status: str("open")}, api.Guard{IfStatus: str("open")}); !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("a guard that did not hold = %v, want api.ErrGuardFailed", err)
	}
	if got := mustGet(t, s, is.ID); got.Status != "in_progress" {
		t.Errorf("a refused status write changed the issue: %+v", got)
	}

	blocker := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "blocker"})
	work := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "blocked"})
	mustDep(t, s, work.ID, blocker.ID, "blocks")
	if err := s.UpdateIssue(ctx(), work.ID, api.UpdatePatch{Status: str("closed")}, api.Guard{}); !errors.Is(err, api.ErrConflict) {
		t.Errorf("closing a blocked issue = %v, want api.ErrConflict", err)
	}
	mustUpdate(t, s, work.ID, api.UpdatePatch{Status: str("closed"), Force: true}, api.Guard{})
	if got := mustGet(t, s, work.ID); got.Status != "closed" || got.ClosedAt == nil {
		t.Errorf("after a forced close: %+v", got)
	}
	mustUpdate(t, s, work.ID, api.UpdatePatch{Status: str("open")}, api.Guard{})
	if got := mustGet(t, s, work.ID); got.Status != "open" || got.ClosedAt != nil || got.CloseReason != "" {
		t.Errorf("after the reopen: %+v, want open with no close time or reason", got)
	}

	parent := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "epic"})
	mustCreate(t, s, api.CreateParams{Rig: "gt", Parent: parent.ID, Title: "kid"})
	if err := s.CloseIssues(ctx(), []string{parent.ID}, "r", false); !errors.Is(err, api.ErrConflict) {
		t.Errorf("closing a parent with an open child = %v, want api.ErrConflict", err)
	}
	if err := s.CloseIssues(ctx(), []string{parent.ID}, "r", true); err != nil {
		t.Errorf("forcing the parent closed = %v, want nil", err)
	}
}

// updateTextFields is the text write the bd shim's delete and defer handlers
// make (gt-p85pw.97): delete rewrites references in title, description and
// acceptance, and defer appends its reason to the notes. The fake models these
// fields for those handlers' unit tests, so the case is flagged Fake.
func updateTextFields(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "old", Description: "first draft", Acceptance: "- [ ] one"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{
		Title: str("new"), Description: str("second draft"), Acceptance: str("- [x] one"), AppendNotes: "note one",
	}, api.Guard{})
	mustUpdate(t, s, is.ID, api.UpdatePatch{AppendNotes: "note two"}, api.Guard{})
	got := mustGet(t, s, is.ID)
	if got.Title != "new" || got.Description != "second draft" || got.AcceptanceCriteria != "- [x] one" {
		t.Errorf("after the text writes: %+v", got)
	}
	if got.Notes != "note one\nnote two" {
		t.Errorf("Notes = %q, want the two appended notes on separate lines", got.Notes)
	}
	before := got.UpdatedAt
	mustUpdate(t, s, is.ID, api.UpdatePatch{Title: str("new")}, api.Guard{})
	if after := mustGet(t, s, is.ID).UpdatedAt; !after.Equal(before) {
		t.Errorf("a patch that changes nothing moved UpdatedAt from %v to %v", before, after)
	}
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("   ")}, api.Guard{}); !errors.Is(err, api.ErrInvalid) {
		t.Errorf("a whitespace title = %v, want api.ErrInvalid", err)
	}
	if got := mustGet(t, s, is.ID); got.Title != "new" {
		t.Errorf("a refused title write left title %q, want new", got.Title)
	}
}

func str(s string) *string { return &s }

func mustGet(t *testing.T, s store.Store, id string) api.Issue {
	t.Helper()
	got, err := s.GetIssues(ctx(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	is, ok := got[id]
	if !ok {
		t.Fatalf("issue %s is missing", id)
	}
	return is
}

func mustUpdate(t *testing.T, s store.Store, id string, p api.UpdatePatch, g api.Guard) {
	t.Helper()
	if err := s.UpdateIssue(ctx(), id, p, g); err != nil {
		t.Fatalf("UpdateIssue(%s, %+v, %+v): %v", id, p, g, err)
	}
}

func updateFields(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "old", Priority: 2, Labels: []string{"a", "b"}})
	prio := 0
	mustUpdate(t, s, is.ID, api.UpdatePatch{
		Title: str("new"), Description: str("d"), Acceptance: str("- [ ] x"), Priority: &prio, Assignee: str("me"),
		Status: str("in_progress"), AppendNotes: "one", AddLabels: []string{"c"}, RemoveLabels: []string{"a"},
	}, api.Guard{})
	mustUpdate(t, s, is.ID, api.UpdatePatch{AppendNotes: "two"}, api.Guard{})
	got := mustGet(t, s, is.ID)
	if got.Title != "new" || got.Description != "d" || got.AcceptanceCriteria != "- [ ] x" || got.Priority != 0 || got.Assignee != "me" || got.Status != "in_progress" {
		t.Errorf("after update: %+v", got)
	}
	if got.Notes != "one\ntwo" {
		t.Errorf("Notes = %q, want the two notes on separate lines", got.Notes)
	}
	if !slices.Equal(got.Labels, []string{"b", "c"}) {
		t.Errorf("Labels = %v, want [b c]", got.Labels)
	}
	if !got.UpdatedAt.After(is.UpdatedAt) {
		t.Errorf("UpdatedAt %v not after %v", got.UpdatedAt, is.UpdatedAt)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{SetLabels: []string{"z"}}, api.Guard{})
	if got := mustGet(t, s, is.ID); !slices.Equal(got.Labels, []string{"z"}) {
		t.Errorf("after SetLabels Labels = %v, want [z]", got.Labels)
	}
	before := mustGet(t, s, is.ID).UpdatedAt
	mustUpdate(t, s, is.ID, api.UpdatePatch{Title: str("new")}, api.Guard{}) // no change
	if after := mustGet(t, s, is.ID).UpdatedAt; !after.Equal(before) {
		t.Errorf("a patch that changes nothing moved UpdatedAt from %v to %v", before, after)
	}
}

func updateRefusals(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t"})
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("  ")}, api.Guard{}); !errors.Is(err, api.ErrInvalid) {
		t.Errorf("empty title error = %v, want api.ErrInvalid", err)
	}
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Status: str("wip")}, api.Guard{}); !errors.Is(err, api.ErrInvalid) {
		t.Errorf("unknown status error = %v, want api.ErrInvalid", err)
	}
	if err := s.UpdateIssue(ctx(), "gt-nope", api.UpdatePatch{Title: str("x")}, api.Guard{}); !errors.Is(err, api.ErrNotFound) {
		t.Errorf("missing issue error = %v, want api.ErrNotFound", err)
	}
	if got := mustGet(t, s, is.ID); got.Title != "t" || got.Status != "open" {
		t.Errorf("a refused update changed the issue: %+v", got)
	}
}

func updateGuards(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t", Assignee: "alice"})
	err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("hijacked"), Assignee: str("bob")}, api.Guard{IfAssignee: str("carol")})
	if !errors.Is(err, api.ErrGuardFailed) {
		t.Fatalf("wrong if_assignee error = %v, want api.ErrGuardFailed", err)
	}
	err = s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Title: str("x")}, api.Guard{IfStatus: str("in_progress")})
	if !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("wrong if_status error = %v, want api.ErrGuardFailed", err)
	}
	if got := mustGet(t, s, is.ID); got.Title != "t" || got.Assignee != "alice" {
		t.Errorf("a failed guard wrote something: %+v", got)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{Assignee: str(""), Actor: "alice"}, api.Guard{IfAssignee: str("alice"), IfStatus: str("open")})
	if got := mustGet(t, s, is.ID); got.Assignee != "" {
		t.Errorf("Assignee = %q after a release that held its guard, want empty", got.Assignee)
	}

	// An if_acceptance guard holds only while the criteria still read as the
	// caller saw them: a digest of the old text is refused, the new one writes.
	box := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "t", Acceptance: "box one"})
	mustUpdate(t, s, box.ID, api.UpdatePatch{Acceptance: str("box one, amended")}, api.Guard{})
	err = s.UpdateIssue(ctx(), box.ID, api.UpdatePatch{Title: str("x")}, api.Guard{IfAcceptance: str(api.AcceptanceDigest("box one"))})
	if !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("a stale if_acceptance = %v, want api.ErrGuardFailed", err)
	}
	if got := mustGet(t, s, box.ID); got.Title != "t" || got.AcceptanceCriteria != "box one, amended" {
		t.Errorf("a refused if_acceptance write changed the issue: %+v", got)
	}
	mustUpdate(t, s, box.ID, api.UpdatePatch{Title: str("x")}, api.Guard{IfAcceptance: str(api.AcceptanceDigest("box one, amended"))})
	if got := mustGet(t, s, box.ID); got.Title != "x" {
		t.Errorf("Title = %q after a current if_acceptance, want x", got.Title)
	}
}

func updateClaimRace(t *testing.T, s store.Store) {
	// Many rounds, each with every claimer released at the same instant, so a
	// guard checked outside the row lock shows up as a round with two winners.
	const rounds, claimers = 25, 8
	for round := 0; round < rounds; round++ {
		is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "contested"})
		errs := make([]error, claimers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < claimers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				who := fmt.Sprintf("claimer-%d", i)
				<-start
				errs[i] = s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Assignee: str(who), Status: str("in_progress"), Actor: who}, api.Guard{IfAssignee: str("")})
			}(i)
		}
		close(start)
		wg.Wait()
		wins := 0
		for _, err := range errs {
			switch {
			case err == nil:
				wins++
			case errors.Is(err, api.ErrGuardFailed):
			default:
				t.Errorf("round %d: unexpected error %v", round, err)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: %d claims won, want exactly 1 (the guard is checked under the row lock)", round, wins)
		}
		if got := mustGet(t, s, is.ID); got.Assignee == "" || got.Status != "in_progress" {
			t.Fatalf("round %d: %+v, want a single claimant holding it in_progress", round, got)
		}
	}
}

func updateClaimFence(t *testing.T, s store.Store) {
	is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "held", Assignee: "alice"})
	mustUpdate(t, s, is.ID, api.UpdatePatch{Status: str("in_progress"), Actor: "alice"}, api.Guard{})
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Assignee: str("bob"), Actor: "bob"}, api.Guard{}); !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("overwriting another actor's live claim = %v, want api.ErrGuardFailed", err)
	}
	if err := s.UpdateIssue(ctx(), is.ID, api.UpdatePatch{Status: str("open"), Assignee: str(""), Actor: "bob"}, api.Guard{}); !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("another actor releasing a live claim = %v, want api.ErrGuardFailed", err)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{AppendNotes: "alice works", Actor: "alice"}, api.Guard{})
	if err := s.UpdateIssue(as("bob"), is.ID, api.UpdatePatch{Assignee: str("carol"), Force: true}, api.Guard{}); !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("a seat's forced reassignment of a live claim = %v, want api.ErrGuardFailed", err)
	}
	admin := api.WithIdentity(ctx(), api.Identity{Actor: "town/daemon", Scope: api.ScopeAdmin})
	if err := s.UpdateIssue(admin, is.ID, api.UpdatePatch{Assignee: str("carol"), Force: true}, api.Guard{}); err != nil {
		t.Fatalf("an admin's forced reassignment = %v, want nil", err)
	}
	if got := mustGet(t, s, is.ID); got.Assignee != "carol" {
		t.Errorf("Assignee = %q after a forced reassignment, want carol", got.Assignee)
	}
	if err := s.UpdateIssue(as("erin"), is.ID, api.UpdatePatch{Assignee: str("dave")}, api.Guard{IfAssignee: str("carol")}); !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("a guard naming the holder let another actor reassign = %v, want api.ErrGuardFailed", err)
	}
	mustUpdate(t, s, is.ID, api.UpdatePatch{Assignee: str("dave"), Actor: "carol"}, api.Guard{IfAssignee: str("carol")})
	if got := mustGet(t, s, is.ID); got.Assignee != "dave" {
		t.Errorf("Assignee = %q after the holder's guarded reassignment, want dave", got.Assignee)
	}
}

// updateReassignHolder holds a reassignment to the issue's holder on every
// status. A guard and a seat's force do not make the caller the holder; only
// a proxy or admin-scope token takes a held issue, with or without force.
func updateReassignHolder(t *testing.T, s store.Store) {
	admin := api.WithIdentity(ctx(), api.Identity{Actor: "town/daemon", Scope: api.ScopeAdmin})
	proxy := api.WithIdentity(ctx(), api.Identity{Actor: "town/proxy", Scope: api.ScopeProxy})
	for _, tc := range []struct {
		name    string
		holder  string // the assignee at setup; "" for none
		status  string // "open", "in_progress" or "closed" at setup
		ctx     context.Context
		patch   api.UpdatePatch
		guard   api.Guard
		refused bool
		want    string // the assignee after the patch
	}{
		{name: "an open issue held by another seat is refused", holder: "alice", status: "open", ctx: as("bob"), patch: api.UpdatePatch{Assignee: str("bob")}, refused: true, want: "alice"},
		{name: "an in_progress issue held by another seat is refused", holder: "alice", status: "in_progress", ctx: as("bob"), patch: api.UpdatePatch{Assignee: str("bob")}, refused: true, want: "alice"},
		{name: "a closed issue held by another seat is refused", holder: "alice", status: "closed", ctx: as("bob"), patch: api.UpdatePatch{Assignee: str("bob")}, refused: true, want: "alice"},
		{name: "a guard naming the holder does not authorize another seat", holder: "alice", status: "open", ctx: as("bob"), patch: api.UpdatePatch{Assignee: str("bob")},
			guard: api.Guard{IfAssignee: str("alice")}, refused: true, want: "alice"},
		{name: "a seat's force does not authorize another seat", holder: "alice", status: "in_progress", ctx: as("bob"), patch: api.UpdatePatch{Assignee: str("bob"), Force: true}, refused: true, want: "alice"},
		{name: "an admin's force takes an abandoned claim", holder: "alice", status: "in_progress", ctx: admin, patch: api.UpdatePatch{Assignee: str("bob"), Force: true}, want: "bob"},
		{name: "an admin takes a held issue without force, as the daemon's dead-holder reopen does", holder: "alice", status: "open", ctx: admin,
			patch: api.UpdatePatch{Assignee: str("bob")}, guard: api.Guard{IfAssignee: str("alice")}, want: "bob"},
		{name: "a proxy's force takes an abandoned claim", holder: "alice", status: "in_progress", ctx: proxy, patch: api.UpdatePatch{Assignee: str("bob"), Force: true}, want: "bob"},
		{name: "a proxy takes a held issue without force, as a gateway's reassign does", holder: "alice", status: "open", ctx: proxy,
			patch: api.UpdatePatch{Assignee: str("bob")}, guard: api.Guard{IfAssignee: str("alice")}, want: "bob"},
		{name: "an unheld issue can be assigned", holder: "", status: "open", ctx: as("bob"), patch: api.UpdatePatch{Assignee: str("bob")}, want: "bob"},
		{name: "the holder can reassign its issue", holder: "alice", status: "open", ctx: as("alice"), patch: api.UpdatePatch{Assignee: str("bob")}, want: "bob"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			is := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "held", Assignee: tc.holder})
			switch tc.status {
			case "in_progress":
				if err := s.Claim(as(tc.holder), is.ID); err != nil {
					t.Fatalf("claim = %v, want nil", err)
				}
			case "closed":
				if err := s.CloseIssues(as(tc.holder), []string{is.ID}, "done", false); err != nil {
					t.Fatalf("close = %v, want nil", err)
				}
			}
			err := s.UpdateIssue(tc.ctx, is.ID, tc.patch, tc.guard)
			if tc.refused && !errors.Is(err, api.ErrGuardFailed) {
				t.Errorf("UpdateIssue = %v, want api.ErrGuardFailed", err)
			}
			if !tc.refused && err != nil {
				t.Errorf("UpdateIssue = %v, want nil", err)
			}
			if got := mustGet(t, s, is.ID); got.Assignee != tc.want {
				t.Errorf("assignee after the patch = %q, want %q", got.Assignee, tc.want)
			}
		})
	}
}

func updatePersistent(t *testing.T, s store.Store) {
	w := mustCreate(t, s, api.CreateParams{Rig: "gt", Title: "w", Ephemeral: true})
	mustUpdate(t, s, w.ID, api.UpdatePatch{Persistent: true}, api.Guard{})
	if got := mustGet(t, s, w.ID); got.Ephemeral {
		t.Error("the issue is still ephemeral after Persistent")
	}
}
