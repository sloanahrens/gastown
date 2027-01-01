package trackerreplay

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
)

// Unit tier: a scripted feed and a recording runner, no process and no clock.

// fakeSource serves events in pages of pageSize, after the seq asked for, and
// reports firstSeq as the oldest seq it still holds. Like the store, it echoes
// the cursor on an empty page.
type fakeSource struct {
	events   []api.Event
	pageSize int
	firstSeq int64
}

func (f *fakeSource) Events(_ context.Context, after int64, _ int) (api.EventsPage, error) {
	var out []api.Event
	for _, e := range f.events {
		if e.Seq > after && (f.pageSize == 0 || len(out) < f.pageSize) {
			out = append(out, e)
		}
	}
	first := f.firstSeq
	if first == 0 && len(f.events) > 0 {
		first = f.events[0].Seq
	}
	page := api.EventsPage{Events: out, FirstSeq: first, NextAfter: after}
	if len(out) > 0 {
		page.NextAfter = out[len(out)-1].Seq
	}
	return page, nil
}

// recorder runs nothing: it keeps each argv it was asked to apply and fails
// the call at failAt (1-based), if set.
type recorder struct {
	calls  [][]string
	failAt int
	err    error
}

func (r *recorder) apply(argv []string) error {
	r.calls = append(r.calls, argv)
	if r.failAt == len(r.calls) {
		return r.err
	}
	return nil
}

func str(s string) *string { return &s }

func TestCommandMapsEachReplayableEventToItsBdCall(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ev     api.Event
		prefix string // "" means the rig's "gt-"
		want   []string
	}{
		"created with an actor": {
			ev:   api.Event{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("Add x"), Actor: "town/crew/x"},
			want: []string{"create", "--id=gt-1", "--title=Add x", "--actor=town/crew/x"},
		},
		"created without an actor": {
			ev:   api.Event{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("Add x")},
			want: []string{"create", "--id=gt-1", "--title=Add x"},
		},
		// A wisp creation is an ordinary created event whose id is the only
		// mark it was a wisp; replaying it without --ephemeral would make it a
		// persistent, versioned issue. bd 1.2.2 takes the pair: create refuses
		// --ephemeral only with --no-history, and an explicit id passes prefix
		// validation like any other (beads cmd/bd/create.go:183).
		"created as a wisp": {
			ev:   api.Event{Seq: 1, Op: "created", IssueID: "gt-wisp-c3w9x1", NewValue: str("a wisp")},
			want: []string{"create", "--id=gt-wisp-c3w9x1", "--title=a wisp", "--ephemeral"},
		},
		"created as a wisp with an actor": {
			ev:   api.Event{Seq: 1, Op: "created", IssueID: "gt-wisp-c3w9x1", NewValue: str("a wisp"), Actor: "town/crew/x"},
			want: []string{"create", "--id=gt-wisp-c3w9x1", "--title=a wisp", "--ephemeral", "--actor=town/crew/x"},
		},
		// "wisp" elsewhere in an id is not a wisp: only the segment right after
		// this rig's prefix makes one, so a foreign rig's wisp stays a plain
		// create here.
		"created with a wisp-shaped id of another rig": {
			ev:   api.Event{Seq: 1, Op: "created", IssueID: "gtx-wisp-c3w9x1", NewValue: str("another rig's wisp")},
			want: []string{"create", "--id=gtx-wisp-c3w9x1", "--title=another rig's wisp"},
		},
		// A rig whose prefix ends in "-wisp" has ordinary issues shaped like a
		// wisp; its ids go through as the plain creates they are.
		"created under a prefix that ends in wisp": {
			ev:     api.Event{Seq: 1, Op: "created", IssueID: "gt-wisp-a1b2c", NewValue: str("an ordinary issue")},
			prefix: "gt-wisp-",
			want:   []string{"create", "--id=gt-wisp-a1b2c", "--title=an ordinary issue"},
		},
		"status changed": {
			ev:   api.Event{Seq: 2, Op: "status_changed", IssueID: "gt-1", NewValue: str("in_progress")},
			want: []string{"update", "gt-1", "--status=in_progress", "--force", "--actor=tracker-replay"},
		},
		"reopened": {
			ev:   api.Event{Seq: 3, Op: "reopened", IssueID: "gt-1", NewValue: str("open")},
			want: []string{"update", "gt-1", "--status=open", "--force", "--actor=tracker-replay"},
		},
		"label added": {
			ev:   api.Event{Seq: 4, Op: "label_added", IssueID: "gt-1", NewValue: str("gt:agent")},
			want: []string{"update", "gt-1", "--add-label=gt:agent", "--force", "--actor=tracker-replay"},
		},
		// The store writes a removed label in new_value, like an added one, with
		// no old value.
		"label removed": {
			ev:     api.Event{Seq: 11706, Op: "label_removed", IssueID: "al-3i4tu", NewValue: str("sp-minutes:5.6"), Actor: "daemon"},
			prefix: "al-",
			want:   []string{"update", "al-3i4tu", "--remove-label=sp-minutes:5.6", "--force", "--actor=tracker-replay"},
		},
		// bd refuses to close a bead assigned to another actor without --force
		// (AssigneeMatches); the tracker already accepted these closes.
		"closed with a reason": {
			ev:   api.Event{Seq: 6, Op: "closed", IssueID: "gt-1", Comment: str("done")},
			want: []string{"close", "gt-1", "--reason=done", "--force", "--actor=tracker-replay"},
		},
		"closed without a reason": {
			ev:   api.Event{Seq: 7, Op: "closed", IssueID: "gt-1"},
			want: []string{"close", "gt-1", "--force", "--actor=tracker-replay"},
		},
		// al-3i4tu was closed while still assigned to a polecat seat (seq 11724).
		"closed while assigned to a polecat seat": {
			ev:     api.Event{Seq: 11724, Op: "closed", IssueID: "al-3i4tu", Comment: str("done")},
			prefix: "al-",
			want:   []string{"close", "al-3i4tu", "--reason=done", "--force", "--actor=tracker-replay"},
		},
		"deleted": {
			ev:   api.Event{Seq: 8, Op: "deleted", IssueID: "gt-1"},
			want: []string{"delete", "gt-1", "--force"},
		},
		"dependency added": {
			ev:   api.Event{Seq: 9, Op: "dependency_added", IssueID: "gt-1", NewValue: str("gt-2"), Comment: str("blocks")},
			want: []string{"dep", "add", "gt-1", "gt-2", "--type=blocks"},
		},
		"dependency removed": {
			ev:   api.Event{Seq: 10, Op: "dependency_removed", IssueID: "gt-1", OldValue: str("gt-2"), Comment: str("blocks")},
			want: []string{"dep", "remove", "gt-1", "gt-2"},
		},
		"title updated": {
			ev:   api.Event{Seq: 11, Op: "updated", IssueID: "gt-1", NewValue: str("New title"), Comment: str("title")},
			want: []string{"update", "gt-1", "--title=New title", "--force", "--actor=tracker-replay"},
		},
		"priority updated": {
			ev:   api.Event{Seq: 12, Op: "updated", IssueID: "gt-1", NewValue: str("1"), Comment: str("priority")},
			want: []string{"update", "gt-1", "--priority=1", "--force", "--actor=tracker-replay"},
		},
		"assignee cleared": {
			ev:   api.Event{Seq: 13, Op: "updated", IssueID: "gt-1", NewValue: str(""), Comment: str("assignee")},
			want: []string{"update", "gt-1", "--assignee=", "--force", "--actor=tracker-replay"},
		},
		"commented": {
			ev:   api.Event{Seq: 14, Op: "commented", IssueID: "gt-1", NewValue: str("working on it")},
			want: []string{"comments", "add", "gt-1", "--", "working on it"},
		},
		"comment that opens with a dash": {
			ev:   api.Event{Seq: 15, Op: "commented", IssueID: "gt-1", NewValue: str("-x is not a flag")},
			want: []string{"comments", "add", "gt-1", "--", "-x is not a flag"},
		},
		"commented by an actor": {
			ev:   api.Event{Seq: 14, Op: "commented", IssueID: "gt-1", NewValue: str("working on it"), Actor: "gastown/polecats/nux"},
			want: []string{"comments", "add", "gt-1", "--author=gastown/polecats/nux", "--", "working on it"},
		},
		"comment that opens with a dash by an actor": {
			ev:   api.Event{Seq: 15, Op: "commented", IssueID: "gt-1", NewValue: str("-x is not a flag"), Actor: "gastown/polecats/nux"},
			want: []string{"comments", "add", "gt-1", "--author=gastown/polecats/nux", "--", "-x is not a flag"},
		},
		"description updated": {
			ev:   api.Event{Seq: 16, Op: "updated", IssueID: "gt-1", NewValue: str("new body"), Comment: str("description")},
			want: []string{"update", "gt-1", "--description=new body", "--force", "--actor=tracker-replay"},
		},
		"description cleared": {
			ev:   api.Event{Seq: 17, Op: "updated", IssueID: "gt-1", NewValue: str(""), Comment: str("description")},
			want: []string{"update", "gt-1", "--description=", "--force", "--actor=tracker-replay"},
		},
		// Seq 11679 is the first held-edit refusal: a crew actor's description update.
		"description updated at seq 11679 by a crew actor": {
			ev:     api.Event{Seq: 11679, Op: "updated", IssueID: "al-3i4tu", NewValue: str("new body"), Comment: str("description"), Actor: "town/crew/dipper"},
			prefix: "al-",
			want:   []string{"update", "al-3i4tu", "--description=new body", "--force", "--actor=tracker-replay"},
		},
		"acceptance updated": {
			ev:   api.Event{Seq: 18, Op: "updated", IssueID: "gt-1", NewValue: str("[ ] a box"), Comment: str("acceptance_criteria")},
			want: []string{"update", "gt-1", "--acceptance=[ ] a box", "--untick", "--force", "--actor=tracker-replay"},
		},
		"notes appended": {
			ev:   api.Event{Seq: 19, Op: "updated", IssueID: "gt-1", NewValue: str("a line"), Comment: str("notes")},
			want: []string{"update", "gt-1", "--append-notes=a line", "--force", "--actor=tracker-replay"},
		},
		"notes replaced": {
			ev:   api.Event{Seq: 22, Op: "updated", IssueID: "gt-1", NewValue: str("new notes"), Comment: str("notes_replaced")},
			want: []string{"update", "gt-1", "--notes=new notes", "--force", "--actor=tracker-replay"},
		},
		"notes cleared": {
			ev:   api.Event{Seq: 23, Op: "updated", IssueID: "gt-1", NewValue: str(""), Comment: str("notes_replaced")},
			want: []string{"update", "gt-1", "--notes=", "--force", "--actor=tracker-replay"},
		},
		"promoted to persistent": {
			ev:   api.Event{Seq: 20, Op: "updated", IssueID: "gt-1", Comment: str("promoted to persistent")},
			want: []string{"update", "gt-1", "--persistent", "--force", "--actor=tracker-replay"},
		},
		"issue type updated": {
			ev:   api.Event{Seq: 21, Op: "updated", IssueID: "gt-1", NewValue: str("bug"), Comment: str("issue_type")},
			want: []string{"update", "gt-1", "--type=bug", "--force", "--actor=tracker-replay"},
		},
	}
	for name, tc := range cases {
		prefix := tc.prefix
		if prefix == "" {
			prefix = "gt-"
		}
		got, err := Command(tc.ev, prefix)
		if err != nil {
			t.Errorf("%s: Command = %v, want %v", name, err, tc.want)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Command = %q, want %q", name, got, tc.want)
		}
	}
}

func TestCommandRefusesWhatTheFeedCannotReplayAndNamesKindAndSeq(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ev   api.Event
		kind string
	}{
		"comment text is not in the feed": {
			ev:   api.Event{Seq: 60, Op: "commented", IssueID: "gt-1"},
			kind: "commented",
		},
		"description update has no new value": {
			ev:   api.Event{Seq: 61, Op: "updated", IssueID: "gt-1", Comment: str("description")},
			kind: "updated/description",
		},
		"acceptance update has no new value": {
			ev:   api.Event{Seq: 62, Op: "updated", IssueID: "gt-1", Comment: str("acceptance_criteria")},
			kind: "updated/acceptance_criteria",
		},
		"notes update has no new value": {
			ev:   api.Event{Seq: 63, Op: "updated", IssueID: "gt-1", Comment: str("notes")},
			kind: "updated/notes",
		},
		"notes replacement has no new value": {
			ev:   api.Event{Seq: 67, Op: "updated", IssueID: "gt-1", Comment: str("notes_replaced")},
			kind: "updated/notes_replaced",
		},
		"issue type update has no new value": {
			ev:   api.Event{Seq: 66, Op: "updated", IssueID: "gt-1", Comment: str("issue_type")},
			kind: "updated/issue_type",
		},
		"deferral update carries no replayable value": {
			ev:   api.Event{Seq: 64, Op: "updated", IssueID: "gt-1", Comment: str("defer_until")},
			kind: "updated/defer_until",
		},
		"priority outside 0-4": {
			ev:   api.Event{Seq: 23, Op: "updated", IssueID: "gt-1", NewValue: str("9"), Comment: str("priority")},
			kind: "updated/priority",
		},
		"unknown event kind": {
			ev:   api.Event{Seq: 24, Op: "frobnicated", IssueID: "gt-1"},
			kind: "frobnicated",
		},
		"dependency without its type": {
			ev:   api.Event{Seq: 25, Op: "dependency_added", IssueID: "gt-1", NewValue: str("gt-2")},
			kind: "dependency_added",
		},
		"creation without a title": {
			ev:   api.Event{Seq: 26, Op: "created", IssueID: "gt-1"},
			kind: "created",
		},
		"status change without the new status": {
			ev:   api.Event{Seq: 27, Op: "status_changed", IssueID: "gt-1"},
			kind: "status_changed",
		},
		"label added without its name": {
			ev:   api.Event{Seq: 28, Op: "label_added", IssueID: "gt-1"},
			kind: "label_added",
		},
		"label removed without its name": {
			ev:   api.Event{Seq: 29, Op: "label_removed", IssueID: "gt-1"},
			kind: "label_removed",
		},
		// The store has never written a removed label to old_value, so a
		// replay does not fall back to it.
		"label removed with its name only in old_value": {
			ev:   api.Event{Seq: 65, Op: "label_removed", IssueID: "gt-1", OldValue: str("gt:agent")},
			kind: "label_removed",
		},
		"dependency added without its target": {
			ev:   api.Event{Seq: 30, Op: "dependency_added", IssueID: "gt-1", Comment: str("blocks")},
			kind: "dependency_added",
		},
		"dependency removed without its target": {
			ev:   api.Event{Seq: 31, Op: "dependency_removed", IssueID: "gt-1"},
			kind: "dependency_removed",
		},
		"issue id that bd would read as a flag": {
			ev:   api.Event{Seq: 32, Op: "deleted", IssueID: "--force"},
			kind: "deleted",
		},
		"issue id holding a space": {
			ev:   api.Event{Seq: 33, Op: "status_changed", IssueID: "gt 1", NewValue: str("open")},
			kind: "status_changed",
		},
		"dependency target that bd would read as a flag": {
			ev:   api.Event{Seq: 34, Op: "dependency_added", IssueID: "gt-1", NewValue: str("-x"), Comment: str("blocks")},
			kind: "dependency_added",
		},
	}
	for name, tc := range cases {
		argv, err := Command(tc.ev, "gt-")
		var u *UnreplayableError
		if !errors.As(err, &u) {
			t.Errorf("%s: Command = %q, %v; want *UnreplayableError", name, argv, err)
			continue
		}
		if u.Seq != tc.ev.Seq || u.Kind != tc.kind {
			t.Errorf("%s: refused seq %d kind %q, want seq %d kind %q", name, u.Seq, u.Kind, tc.ev.Seq, tc.kind)
		}
	}
}

// failingSource is a feed that cannot be read.
type failingSource struct{ err error }

func (f failingSource) Events(_ context.Context, _ int64, _ int) (api.EventsPage, error) {
	return api.EventsPage{}, f.err
}

func TestReplayReturnsAFeedReadFailureWithoutRunningAnything(t *testing.T) {
	t.Parallel()
	readErr := errors.New("tracker unreachable")
	run := &recorder{}
	res, err := Replay(context.Background(), failingSource{err: readErr}, run.apply, 3, "gt-", false, nil)
	if !errors.Is(err, readErr) || res != (Result{Applied: 3}) || len(run.calls) != 0 {
		t.Errorf("Replay over an unreadable feed = %+v, %v with %d calls; want the read error, Applied 3 and no calls", res, err, len(run.calls))
	}
}

func TestReplayDryRunPrintsEachBdCallAndRunsNone(t *testing.T) {
	t.Parallel()
	src := &fakeSource{pageSize: 1, events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("Title with space")},
		{Seq: 2, Op: "status_changed", IssueID: "gt-1", NewValue: str("in_progress")},
	}}
	var out bytes.Buffer
	res, err := Replay(context.Background(), src, nil, 0, "gt-", true, &out)
	if err != nil {
		t.Fatalf("Replay dry run: %v", err)
	}
	want := "bd create --id=gt-1 '--title=Title with space'\nbd update gt-1 --status=in_progress --force --actor=tracker-replay\n"
	if out.String() != want {
		t.Errorf("dry run printed %q, want %q", out.String(), want)
	}
	if res != (Result{Applied: 2, Commands: 2, Defaulted: 1}) {
		t.Errorf("dry run result = %+v, want Applied 2 Commands 2 Defaulted 1 (the one creation)", res)
	}
}

// A dry run prints the wisp's --ephemeral, so the operator sees the replay
// keeping it a wisp before anything runs.
func TestReplayDryRunPrintsAWispCreationAsEphemeral(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-wisp-c3w9x1", NewValue: str("a wisp")},
		{Seq: 2, Op: "created", IssueID: "gt-2", NewValue: str("not a wisp")},
	}}
	var out bytes.Buffer
	res, err := Replay(context.Background(), src, nil, 0, "gt-", true, &out)
	if err != nil {
		t.Fatalf("Replay dry run: %v", err)
	}
	want := "bd create --id=gt-wisp-c3w9x1 '--title=a wisp' --ephemeral\n" +
		"bd create --id=gt-2 '--title=not a wisp'\n"
	if out.String() != want {
		t.Errorf("dry run printed %q, want %q", out.String(), want)
	}
	if res != (Result{Applied: 2, Commands: 2, Defaulted: 2}) {
		t.Errorf("dry run result = %+v, want both creations counted as defaulted", res)
	}
}

// A creation's priority follows "created" in the feed only when the store
// carries it, and a nil old value marks that write. pageSize 1 puts each
// marker on a later page than its creation.
func TestReplayCountsACreationDefaultedOnlyWhenTheFeedLeftItBare(t *testing.T) {
	t.Parallel()
	created := api.Event{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("a")}
	cases := map[string]struct {
		events []api.Event
		want   int
	}{
		"created alone is defaulted":                             {events: []api.Event{created}, want: 1},
		"create-time priority after created is not defaulted":    {events: []api.Event{created, {Seq: 2, Op: "updated", IssueID: "gt-1", Comment: str("priority"), NewValue: str("1")}}, want: 0},
		"priority change with an old value is defaulted":         {events: []api.Event{created, {Seq: 2, Op: "updated", IssueID: "gt-1", Comment: str("priority"), OldValue: str("0"), NewValue: str("1")}}, want: 1},
		"another issue's create-time priority does not clear it": {events: []api.Event{created, {Seq: 2, Op: "updated", IssueID: "gt-2", Comment: str("priority"), NewValue: str("1")}}, want: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &fakeSource{events: tc.events, pageSize: 1}
			run := &recorder{}
			res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
			if err != nil {
				t.Fatalf("Replay: %v", err)
			}
			if res.Defaulted != tc.want {
				t.Errorf("Defaulted = %d, want %d", res.Defaulted, tc.want)
			}
		})
	}
}

func TestReplayStopsAtTheFirstFailingCommandAndKeepsItsErrorOutOfTheMessage(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("a")},
		{Seq: 2, Op: "status_changed", IssueID: "gt-1", NewValue: str("open")},
		{Seq: 3, Op: "closed", IssueID: "gt-1"},
	}}
	run := &recorder{failAt: 2, err: errors.New("database locked: token sk-secret-value")}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)

	var ae *ApplyError
	if !errors.As(err, &ae) || ae.Seq != 2 || ae.Verb != "update" {
		t.Fatalf("Replay error = %v, want *ApplyError at seq 2 verb update", err)
	}
	if strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("error message carries the runner's output: %q", err.Error())
	}
	if res != (Result{Applied: 1, Commands: 1, Defaulted: 1}) {
		t.Errorf("result = %+v, want Applied 1 (the last seq that ran) Commands 1 Defaulted 1", res)
	}
	if len(run.calls) != 2 {
		t.Errorf("runner was called %d times, want 2: the close after the failure must not run", len(run.calls))
	}
}

func TestReplayRefusesAnUnknownKindAfterRunningTheCommandsBeforeIt(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("a")},
		{Seq: 2, Op: "frobnicated", IssueID: "gt-1"},
		{Seq: 3, Op: "created", IssueID: "gt-2", NewValue: str("b")},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)

	var u *UnreplayableError
	if !errors.As(err, &u) || u.Seq != 2 || u.Kind != "frobnicated" {
		t.Fatalf("Replay error = %v, want unreplayable frobnicated at seq 2", err)
	}
	if res.Applied != 1 || len(run.calls) != 1 {
		t.Errorf("result %+v with %d calls, want seq 1 applied and nothing after the refusal", res, len(run.calls))
	}
}

func TestReplayResumesAfterSinceAndAppliesTheRest(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "deleted", IssueID: "gt-0"},
		{Seq: 2, Op: "deleted", IssueID: "gt-1"},
		{Seq: 3, Op: "deleted", IssueID: "gt-2"},
		{Seq: 4, Op: "deleted", IssueID: "gt-3"},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 2, "gt-", false, nil)
	if err != nil {
		t.Fatalf("Replay from 2: %v", err)
	}
	want := [][]string{{"delete", "gt-2", "--force"}, {"delete", "gt-3", "--force"}}
	if !reflect.DeepEqual(run.calls, want) {
		t.Errorf("applied %q, want %q: a rerun from the last applied seq starts after it", run.calls, want)
	}
	if res.Applied != 4 {
		t.Errorf("Applied = %d, want 4", res.Applied)
	}
}

// The feed carries every rig on the tracker; a replay applies only its own
// rig's events, in seq order, and counts the rest as skipped.
func TestReplaySkipsEventsForOtherRigsAndCountsThem(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("a")},
		{Seq: 2, Op: "created", IssueID: "dv-1", NewValue: str("b")},
		{Seq: 3, Op: "status_changed", IssueID: "gt-1", NewValue: str("in_progress")},
		{Seq: 4, Op: "closed", IssueID: "dv-1"},
		{Seq: 5, Op: "closed", IssueID: "gt-2"},
		{Seq: 6, Op: "deleted", IssueID: "dv-2"},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	if err != nil {
		t.Fatalf("Replay over a feed of two rigs = %v, want no error", err)
	}
	want := [][]string{
		{"create", "--id=gt-1", "--title=a"},
		{"update", "gt-1", "--status=in_progress", "--force", "--actor=tracker-replay"},
		{"close", "gt-2", "--force", "--actor=tracker-replay"},
	}
	if !reflect.DeepEqual(run.calls, want) {
		t.Errorf("applied %q, want only the gt- events in seq order: %q", run.calls, want)
	}
	if res != (Result{Applied: 5, Commands: 3, Defaulted: 1, Skipped: 3}) {
		t.Errorf("result = %+v, want the last applied seq 5, 3 commands, 1 defaulted creation and 3 skipped; the dv- creation takes no defaulted count", res)
	}
}

// A foreign event of a kind Command refuses is skipped, not replayed and not a
// stop: the run pages past it and applies the rig's own event that follows.
func TestReplaySkipsAForeignEventItCouldNotReplay(t *testing.T) {
	t.Parallel()
	src := &pageSource{pages: []api.EventsPage{
		{Events: []api.Event{
			{Seq: 1, Op: "frobnicated", IssueID: "dv-1"},
			{Seq: 2, Op: "deleted", IssueID: "--force"},
		}, FirstSeq: 1, NextAfter: 2},
		{Events: []api.Event{{Seq: 3, Op: "closed", IssueID: "gt-1"}}, FirstSeq: 1, NextAfter: 3},
		{FirstSeq: 1, NextAfter: 3},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	if err != nil {
		t.Fatalf("Replay over a foreign unreplayable kind and a foreign flag-like id = %v, want both skipped", err)
	}
	if want := [][]string{{"close", "gt-1", "--force", "--actor=tracker-replay"}}; !reflect.DeepEqual(run.calls, want) {
		t.Errorf("applied %q, want %q: the foreign events must not reach Command", run.calls, want)
	}
	if res != (Result{Applied: 3, Commands: 1, Skipped: 2}) {
		t.Errorf("result = %+v, want seq 3 applied and 2 skipped", res)
	}
	if want := []int64{0, 2, 3}; !reflect.DeepEqual(src.asked, want) {
		t.Errorf("pages were asked for after %v, want %v: a skipped event still moves the cursor", src.asked, want)
	}
}

// An event with no issue id names no rig, so the run stops on it rather than
// passing it over as another rig's; the cursor is not moved past it.
func TestReplayRefusesAnEventWithNoIssueIdInsteadOfSkippingIt(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "closed", IssueID: "gt-1"},
		{Seq: 2, Op: "closed", IssueID: ""},
		{Seq: 3, Op: "closed", IssueID: "gt-3"},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	var u *UnreplayableError
	if !errors.As(err, &u) || u.Seq != 2 || u.Kind != "closed" {
		t.Fatalf("Replay over an event with no issue id = %v, want unreplayable closed at seq 2", err)
	}
	if res != (Result{Applied: 1, Commands: 1}) || len(run.calls) != 1 {
		t.Errorf("result %+v with %d calls, want seq 1 applied and nothing after the id-less event", res, len(run.calls))
	}
}

// A dry run of a shared feed prints only the rig's own bd calls.
func TestReplayDryRunPrintsNoCallForAnotherRigsEvent(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("a")},
		{Seq: 2, Op: "created", IssueID: "dv-1", NewValue: str("b")},
	}}
	var out bytes.Buffer
	res, err := Replay(context.Background(), src, nil, 0, "gt-", true, &out)
	if err != nil {
		t.Fatalf("Replay dry run: %v", err)
	}
	if want := "bd create --id=gt-1 --title=a\n"; out.String() != want {
		t.Errorf("dry run printed %q, want %q", out.String(), want)
	}
	if res != (Result{Applied: 1, Commands: 1, Defaulted: 1, Skipped: 1}) {
		t.Errorf("result = %+v, want 1 command on the last own seq and 1 skipped", res)
	}
}

// A replay with no prefix could not tell its rig's events from the others, so
// it refuses before reading the feed rather than applying another rig's writes.
func TestReplayRefusesAnEmptyPrefix(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{{Seq: 1, Op: "closed", IssueID: "gt-1"}}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 3, "-", false, nil)
	if err == nil || !strings.Contains(err.Error(), "beads prefix") {
		t.Fatalf("Replay with no prefix = %v, want a refusal naming the missing prefix", err)
	}
	if len(run.calls) != 0 || res != (Result{Applied: 3}) {
		t.Errorf("result %+v with %d calls, want nothing applied", res, len(run.calls))
	}
}

func TestReplayRefusesAFeedPrunedPastSince(t *testing.T) {
	t.Parallel()
	src := &fakeSource{firstSeq: 5, events: []api.Event{
		{Seq: 5, Op: "deleted", IssueID: "gt-5"},
	}}
	run := &recorder{}
	_, err := Replay(context.Background(), src, run.apply, 2, "gt-", false, nil)
	var tr *TruncatedError
	if !errors.As(err, &tr) || tr.Since != 2 || tr.Floor != 5 {
		t.Fatalf("Replay from 2 with oldest retained 5 = %v, want *TruncatedError{Since:2, Floor:5}", err)
	}
	if len(run.calls) != 0 {
		t.Errorf("runner was called %d times on a pruned feed, want 0", len(run.calls))
	}
	if _, err := Replay(context.Background(), src, run.apply, 4, "gt-", false, nil); err != nil {
		t.Errorf("Replay from 4 with oldest retained 5 = %v, want no error: nothing is missing", err)
	}
}

// pageSource serves the pages it was given in order, whatever cursor it is
// asked for, so a test can script a feed that changes shape between reads.
type pageSource struct {
	pages []api.EventsPage
	asked []int64
}

func (p *pageSource) Events(_ context.Context, after int64, _ int) (api.EventsPage, error) {
	p.asked = append(p.asked, after)
	if len(p.asked) > len(p.pages) {
		return api.EventsPage{}, nil
	}
	return p.pages[len(p.asked)-1], nil
}

func TestReplayRefusesAPrunedFeedWhoseFirstPageIsEmpty(t *testing.T) {
	t.Parallel()
	src := &pageSource{pages: []api.EventsPage{{FirstSeq: 5}}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 2, "gt-", false, nil)
	var tr *TruncatedError
	if !errors.As(err, &tr) || tr.Since != 2 || tr.Floor != 5 {
		t.Fatalf("Replay from 2 over an empty page with oldest retained 5 = %v, want *TruncatedError{Since:2, Floor:5}", err)
	}
	if len(run.calls) != 0 || res != (Result{Applied: 2}) {
		t.Errorf("result %+v with %d calls, want nothing applied: events 3 and 4 were pruned", res, len(run.calls))
	}
}

func TestReplayRefusesAFeedPrunedWhileItReads(t *testing.T) {
	t.Parallel()
	src := &pageSource{pages: []api.EventsPage{
		{Events: []api.Event{{Seq: 2, Op: "deleted", IssueID: "gt-2"}}, FirstSeq: 1, NextAfter: 2},
		{FirstSeq: 6, NextAfter: 2},
	}}
	run := &recorder{}
	_, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	var tr *TruncatedError
	if !errors.As(err, &tr) || tr.Since != 2 || tr.Floor != 6 {
		t.Fatalf("Replay whose feed pruned past its cursor = %v, want *TruncatedError{Since:2, Floor:6}", err)
	}
	if len(run.calls) != 1 {
		t.Errorf("runner was called %d times, want 1: seq 2 ran before the gap was seen", len(run.calls))
	}
}

func TestReplayRefusesAnEmptyPageThatSaysMoreEventsFollow(t *testing.T) {
	t.Parallel()
	src := &pageSource{pages: []api.EventsPage{
		{Events: []api.Event{{Seq: 1, Op: "deleted", IssueID: "gt-1"}}, FirstSeq: 1, NextAfter: 1},
		{NextAfter: 9, FirstSeq: 1},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	if err == nil || !strings.Contains(err.Error(), "empty page") || !strings.Contains(err.Error(), "9") {
		t.Fatalf("Replay over an empty page that points at seq 9 = %v, want a refusal naming it", err)
	}
	if res != (Result{Applied: 1, Commands: 1}) {
		t.Errorf("result = %+v, want seq 1 applied and the feed not read as ended", res)
	}
	if len(src.asked) != 2 || src.asked[1] != 1 {
		t.Errorf("pages were asked for after %v, want the second after 1: the cursor follows the last event applied", src.asked)
	}
}

func TestReplayEndsOnAnEmptyPageThatHoldsItsCursor(t *testing.T) {
	t.Parallel()
	src := &pageSource{pages: []api.EventsPage{
		{Events: []api.Event{{Seq: 4, Op: "deleted", IssueID: "gt-4"}}, FirstSeq: 1, NextAfter: 4},
		{FirstSeq: 1, NextAfter: 4},
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	if err != nil {
		t.Fatalf("Replay over an empty page that holds its cursor = %v, want no error", err)
	}
	if res != (Result{Applied: 4, Commands: 1}) {
		t.Errorf("result = %+v, want seq 4 applied and the feed read as ended", res)
	}
}

func TestReplayRefusesAnEmptyPageThatDoesNotHoldItsCursor(t *testing.T) {
	t.Parallel()
	src := &pageSource{pages: []api.EventsPage{
		{Events: []api.Event{{Seq: 4, Op: "deleted", IssueID: "gt-4"}}, FirstSeq: 1, NextAfter: 4},
		{}, // neither a cursor nor a log: a feed that stalled or lost its place
	}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	if err == nil || !strings.Contains(err.Error(), "empty page") || !strings.Contains(err.Error(), "cursor") {
		t.Fatalf("Replay over an empty page holding no cursor = %v, want a refusal naming the stalled feed", err)
	}
	if res != (Result{Applied: 4, Commands: 1}) {
		t.Errorf("result = %+v, want seq 4 applied and the feed not read as ended", res)
	}
}

func TestReplayRefusesAnEmptyFeedThatHoldsNoEventsAtAll(t *testing.T) {
	t.Parallel()
	// The cursor is echoed, so the page looks like the end of the feed, but a
	// log with no events cannot account for the seqs a replay from 3 is past.
	src := &pageSource{pages: []api.EventsPage{{NextAfter: 3, FirstSeq: 0}}}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 3, "gt-", false, nil)
	if err == nil || !strings.Contains(err.Error(), "holding no events") {
		t.Fatalf("Replay from 3 over an empty feed = %v, want a refusal naming the missing log", err)
	}
	if len(run.calls) != 0 || res != (Result{Applied: 3}) {
		t.Errorf("result %+v with %d calls, want nothing applied", res, len(run.calls))
	}
}

// endlessSource hands out one new event per call, forever.
type endlessSource struct{}

func (endlessSource) Events(_ context.Context, after int64, _ int) (api.EventsPage, error) {
	next := after + 1
	return api.EventsPage{Events: []api.Event{{Seq: next, Op: "deleted", IssueID: "gt-x"}}, NextAfter: next}, nil
}

func TestReplayStopsAFeedThatNeverEnds(t *testing.T) {
	t.Parallel()
	run := &recorder{}
	res, err := Replay(context.Background(), endlessSource{}, run.apply, 0, "gt-", false, nil)
	if err == nil || !strings.Contains(err.Error(), "did not end") {
		t.Fatalf("Replay over an endless feed = %v, want a refusal naming the page bound", err)
	}
	if res.Applied != maxPages || len(run.calls) != maxPages {
		t.Errorf("result %+v with %d calls, want the run stopped after %d events", res, len(run.calls), maxPages)
	}
}

func TestReplayDryRunQuotesAValueTheShellWouldRewrite(t *testing.T) {
	t.Parallel()
	src := &fakeSource{events: []api.Event{
		{Seq: 1, Op: "created", IssueID: "gt-1", NewValue: str("line one\nline two")},
		{Seq: 2, Op: "created", IssueID: "gt-2", NewValue: str("café")},
		{Seq: 3, Op: "created", IssueID: "gt-3", NewValue: str("$(id) `id`; a|b&c >out")},
		{Seq: 4, Op: "created", IssueID: "gt-4", NewValue: str("it's a *glob*")},
		{Seq: 5, Op: "created", IssueID: "gt-5", NewValue: str("$HOME")},
		{Seq: 6, Op: "created", IssueID: "gt-6", NewValue: str("a|b&c;d")},
	}}
	var out bytes.Buffer
	if _, err := Replay(context.Background(), src, nil, 0, "gt-", true, &out); err != nil {
		t.Fatalf("Replay dry run: %v", err)
	}
	want := "bd create --id=gt-1 '--title=line one\nline two'\n" +
		"bd create --id=gt-2 '--title=café'\n" +
		"bd create --id=gt-3 '--title=$(id) `id`; a|b&c >out'\n" +
		"bd create --id=gt-4 '--title=it'\\''s a *glob*'\n" +
		"bd create --id=gt-5 '--title=$HOME'\n" +
		"bd create --id=gt-6 '--title=a|b&c;d'\n"
	if out.String() != want {
		t.Errorf("dry run printed %q, want %q", out.String(), want)
	}
}

func TestReplayReadsEveryPageOfTheFeed(t *testing.T) {
	t.Parallel()
	var evs []api.Event
	for i := int64(1); i <= 5; i++ {
		evs = append(evs, api.Event{Seq: i, Op: "deleted", IssueID: "gt-x"})
	}
	src := &fakeSource{pageSize: 2, events: evs}
	run := &recorder{}
	res, err := Replay(context.Background(), src, run.apply, 0, "gt-", false, nil)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if res != (Result{Applied: 5, Commands: 5}) || len(run.calls) != 5 {
		t.Errorf("result %+v with %d calls, want all 5 events applied across pages", res, len(run.calls))
	}
}

// unorderedSource hands out a seq that does not move the feed forward. It
// ends the feed after a few pages, so a replay that stops checking ordering
// fails the test instead of looping on seq 2 forever.
type unorderedSource struct{ calls int }

func (u *unorderedSource) Events(_ context.Context, _ int64, _ int) (api.EventsPage, error) {
	u.calls++
	switch {
	case u.calls == 1:
		return api.EventsPage{Events: []api.Event{{Seq: 3, Op: "deleted", IssueID: "gt-3"}}}, nil
	case u.calls <= 3:
		return api.EventsPage{Events: []api.Event{{Seq: 2, Op: "deleted", IssueID: "gt-2"}}}, nil
	default:
		return api.EventsPage{}, nil
	}
}

func TestReplayRefusesAFeedThatGoesBackwards(t *testing.T) {
	t.Parallel()
	run := &recorder{}
	_, err := Replay(context.Background(), &unorderedSource{}, run.apply, 0, "gt-", false, nil)
	if err == nil || !strings.Contains(err.Error(), "not ascending") {
		t.Fatalf("Replay over a backwards feed = %v, want a not-ascending refusal", err)
	}
	if len(run.calls) != 1 {
		t.Errorf("runner was called %d times, want 1: only the ordered event runs", len(run.calls))
	}
}
