package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// keptSeatAttentionNow is the tick every collection in these tests judges
// against, so no test reads the wall clock.
var keptSeatAttentionNow = time.Date(2026, 11, 12, 22, 0, 0, 0, time.UTC)

// keptSeatSince writes a kept record for gastown/name whose keep began age ago.
func keptSeatSince(t *testing.T, town, name, bead string, age time.Duration) {
	t.Helper()
	keptSeatRecord(t, town, name, bead, keptSeatReason, age)
}

// keptSeatRetiredSince writes a kept record for gastown/name, kept age ago, for
// the reason a record that does not say stop gives: what a slung polecat's
// record says.
func keptSeatRetiredSince(t *testing.T, town, name, bead string, age time.Duration) {
	t.Helper()
	keptSeatRecord(t, town, name, bead, retiredRecordKeepReason, age)
}

func keptSeatRecord(t *testing.T, town, name, bead, reason string, age time.Duration) {
	t.Helper()
	rec := keptSandboxSeatRecord{Bead: bead, Reason: reason, Since: keptSeatAttentionNow.Add(-age)}
	if err := writeKeptSandboxSeat(town, attentionRig, name, rec); err != nil {
		t.Fatalf("writing the kept record for %s: %v", name, err)
	}
}

// keptSeatAgentID is the agent bead id gastown/name's fake reader can seed.
func keptSeatAgentID(f *attentionFixture, name string) string {
	town := f.d.config.TownRoot
	return beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, attentionRig), attentionRig, name)
}

// keptSeatIntentSeat is the intent record key of gastown/name.
func keptSeatIntentSeat(name string) intent.Seat {
	return intent.Seat{Rig: attentionRig, Role: constants.RolePolecat, Name: name}
}

// keptSeatTurn writes gastown/name's turn record, turn_state state on bead, so
// AgentRecord answers it from the record alone and reads no agent bead
// (gt-a58nn4).
func keptSeatTurn(t *testing.T, f *attentionFixture, name, state, bead string) {
	t.Helper()
	if _, err := intent.Update(f.d.config.TownRoot, keptSeatIntentSeat(name), func(r *intent.Record) error {
		r.TurnState, r.WorkBead = state, bead
		return nil
	}); err != nil {
		t.Fatalf("writing the turn record of %s: %v", name, err)
	}
}

// keptSeatSilentRecord writes gastown/name's intent record with no turn state,
// no sling and no work bead, so AgentRecord reads a present record that says
// nothing rather than an absent one.
func keptSeatSilentRecord(t *testing.T, f *attentionFixture, name string) {
	t.Helper()
	if _, err := intent.Update(f.d.config.TownRoot, keptSeatIntentSeat(name), func(*intent.Record) error { return nil }); err != nil {
		t.Fatalf("writing the silent record of %s: %v", name, err)
	}
}

// keptSeatUnreadableTurn writes a record at gastown/name's path that cannot be
// decoded, so AgentRecord returns its read error.
func keptSeatUnreadableTurn(t *testing.T, f *attentionFixture, name string) {
	t.Helper()
	if _, err := intent.Update(f.d.config.TownRoot, keptSeatIntentSeat(name), func(*intent.Record) error { return nil }); err != nil {
		t.Fatalf("creating the record of %s: %v", name, err)
	}
	if err := os.WriteFile(keptSeatIntentSeat(name).Path(f.d.config.TownRoot), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("breaking the record of %s: %v", name, err)
	}
}

// keptSeatDirOnLog makes the record path a directory when the daemon logs a
// line: AgentRecord reads an absent record, logs it silent and returns, so the
// existence check after it finds a directory where the record should be.
type keptSeatDirOnLog struct{ path string }

func (w keptSeatDirOnLog) Write(p []byte) (int, error) { return len(p), os.MkdirAll(w.path, 0o755) }

// keptSeatHooked gives gastown/name the intent record the daemon reads, slung
// on hook (empty for no hook), the agent bead beside it, and answers the hooked
// bead's own read with status. The seat's hook answers from the record alone:
// the agent bead's hook_bead is no longer read (gt-4xcr46). A seat whose keep
// reason is not the retired record never asks it.
func keptSeatHooked(t *testing.T, f *attentionFixture, name, hook, status string) {
	t.Helper()
	id := keptSeatAgentID(f, name)
	r := keptSeatHookReader{issues: map[string]*beads.Issue{
		id: {ID: id, Description: "hook_bead: " + hook},
	}}
	if hook != "" {
		r.issues[hook] = &beads.Issue{ID: hook, Status: status}
		if err := intent.RecordSlungBead(f.d.config.TownRoot, keptSeatIntentSeat(name), hook, "test", keptSeatAttentionNow); err != nil {
			t.Fatalf("recording the slung bead of %s: %v", name, err)
		}
	}
	f.d.openWorkBeads = r.open
}

// keptSeatHookReader answers the daemon's hook reads from memory: the issue by
// id, a routing error for the ids in fail, no bead and no error for the ids in
// noBead, and beads.ErrNotFound otherwise.
type keptSeatHookReader struct {
	issues map[string]*beads.Issue
	fail   map[string]error
	noBead map[string]bool
}

func (r keptSeatHookReader) open([]string, time.Duration) workBeadReader { return r }

func (r keptSeatHookReader) Show(id string) (*beads.Issue, error) {
	if err := r.fail[id]; err != nil {
		return nil, err
	}
	if r.noBead[id] {
		return nil, nil
	}
	if is, ok := r.issues[id]; ok {
		return is, nil
	}
	return nil, beads.ErrNotFound
}

func (r keptSeatHookReader) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, nil }

// A seat kept more than thirty minutes raises one high item that names the seat,
// its bead and the age, and carries the daemon's reason verbatim. A seat kept
// for just under thirty minutes raises nothing.
func TestKeptSeatAttentionRaisesAfterTheWindow(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	keptSeatSince(t, f.d.config.TownRoot, "capable", "gt-abc12", 31*time.Minute)
	keptSeatSince(t, f.d.config.TownRoot, "nux", "gt-abc13", 29*time.Minute)
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

	items, err := c.collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one (the 29m seat raises none)", items)
	}
	it := items[0]
	if it.Key != "sandbox-seat-kept:gastown/capable" || it.Kind != attention.KindSandboxSeatKept ||
		it.Severity != attention.SeverityHigh || it.Rig != attentionRig || it.Bead != "gt-abc12" {
		t.Errorf("item = %+v, want a high sandbox-seat-kept item on gastown/capable and gt-abc12", it)
	}
	want := "gastown/capable kept 31m on gt-abc12: " + keptSeatReason
	if it.Summary != want {
		t.Errorf("summary = %q, want %q", it.Summary, want)
	}
}

// The item's key is the seat, so two ticks over the same record give one item
// with the same key, and removing the record clears it.
func TestKeptSeatAttentionKeyIsTheSeat(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	town := f.d.config.TownRoot
	keptSeatSince(t, town, "capable", "gt-abc12", 3*time.Hour)
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

	first, err := c.collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || len(second) != 1 || first[0].Key != second[0].Key {
		t.Fatalf("ticks = %+v then %+v, want one item with the same key", first, second)
	}

	if err := removeKeptSandboxSeat(town, attentionRig, "capable"); err != nil {
		t.Fatalf("removing the kept record: %v", err)
	}
	after, err := c.collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 0 {
		t.Errorf("items after the record is gone = %+v, want none", after)
	}
}

// A record the reader cannot decode fails the collection: it returns the error
// and no items, so the previous tick's items are kept rather than cleared.
func TestKeptSeatAttentionFailsOnAnUnreadableRecord(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	keptSeatSince(t, f.d.config.TownRoot, "nux", "gt-abc13", 3*time.Hour)
	path, err := keptSandboxSeatPath(f.d.config.TownRoot, attentionRig, "capable")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

	items, err := c.collect(context.Background())
	if err == nil {
		t.Fatalf("collector read a malformed record as clean: items = %+v", items)
	}
	if items != nil {
		t.Errorf("items = %+v beside an unreadable record, want none", items)
	}
	if !strings.Contains(err.Error(), "capable.json") {
		t.Errorf("error %q does not name the unreadable record", err)
	}
}

// A store that cannot be listed fails the collection with the listing error and
// no items, so the previous tick's items stand rather than clearing as an empty
// queue.
func TestKeptSeatAttentionFailsOnAStoreThatCannotBeListed(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	dir := keptSandboxSeatsDir(f.d.config.TownRoot)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	// A file where the store's directory should be: a listing of it fails.
	if err := os.WriteFile(dir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

	items, err := c.collect(context.Background())
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("collector err = %v, want the listing error", err)
	}
	if items != nil {
		t.Errorf("items = %+v beside an unlistable store, want none", items)
	}
}

// A kept seat with no bead recorded says so in its summary, and its item has no
// bead.
func TestKeptSeatAttentionNamesAnUnrecordedBead(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	keptSeatSince(t, f.d.config.TownRoot, "capable", "", 3*time.Hour)
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

	items, err := c.collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	if items[0].Bead != "" || !strings.Contains(items[0].Summary, "on no recorded bead: ") {
		t.Errorf("item = %+v, want no bead and the summary to say no recorded bead", items[0])
	}
}

// An alarm-only gateway tally raises its kept-seat item unless the seat's
// record reads nuked: a nuked seat is already gone, so the tally alone raises
// nothing for it (gt-5bch6b). The working and unreadable rows are
// TestAlarmOnlyKeptSeatItem's; this pins the collector on the loop that swaps
// the item builder in.
func TestKeptSeatAttentionSkipsANukedAlarmOnlySeat(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	keptSeatTurn(t, f, "capable", string(beads.AgentStateNuked), "gt-work")
	f.d.gatewayTallies = map[string]gatewayTally{
		gatewayTallyKey(attentionRig, "capable"): {alarm: "cannot count gateway tries for gastown/capable"},
	}
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

	items, err := c.collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("items = %+v, want none for a nuked seat", items)
	}
}

// A seat kept with the retired-record reason whose polecat now hooks a
// different bead that is still live work — open, hooked or in progress — raises
// no item: the seat was slung new work, not left waiting for the overseer
// (gt-jw437c, gt-b87gmu).
func TestKeptSeatAttentionSkipsAReSlungSeat(t *testing.T) {
	t.Parallel()
	for _, status := range []string{string(beads.StatusOpen), beads.StatusHooked, string(beads.StatusInProgress)} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
			keptSeatHooked(t, f, "capable", "gt-new1", status)
			c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

			items, err := c.collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 0 {
				t.Fatalf("items = %+v, want none for a seat slung new work", items)
			}
		})
	}
}

// A seat kept with the sandbox-not-confirmed-gone reason whose polecat now
// hooks a different live bead was re-slung too: the sandbox that existed was
// the new run's, so the seat is not one waiting for the overseer (gt-xqa3hs).
func TestKeptSeatAttentionSkipsAReSlungSeatWithItsSandboxNotGone(t *testing.T) {
	t.Parallel()
	for _, status := range []string{string(beads.StatusOpen), beads.StatusHooked} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			keptSeatRecord(t, f.d.config.TownRoot, "capable", "gt-old1", sandboxNotGoneReason, 3*time.Hour)
			keptSeatHooked(t, f, "capable", "gt-new1", status)
			c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

			items, err := c.collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 0 {
				t.Fatalf("items = %+v, want none for a seat slung new work", items)
			}
		})
	}
}

// A seat still raises its item when any one of the three does not hold: the
// hook names the record's own bead, there is no hook, the hooked bead is no
// longer live work, the reason is one a re-sling does not withhold, or the hook
// cannot be read — never a skip (gt-jw437c, gt-b87gmu). The
// sandbox-not-confirmed-gone reason's rows pin the same raises for a closed new
// bead, a hook on the record's bead, a gateway alarm and an unreadable record
// (gt-xqa3hs); a gateway alarm raises whatever the hook says.
func TestKeptSeatAttentionRaisesForASeatStillKept(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(t *testing.T, f *attentionFixture)
		want  string
		// wantLog is the read failure the row drives, as the collector logs it:
		// empty for a row that asks no hook and so logs nothing.
		wantLog string
	}{
		{
			name: "the record's own bead",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-old1", string(beads.StatusOpen))
			},
			want: retiredRecordKeepReason,
		},
		{
			name: "no hook",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				keptSeatHooked(t, f, "capable", "", "")
			},
			want: retiredRecordKeepReason,
		},
		{
			name: "the hooked bead is no longer live work",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-new1", string(beads.StatusClosed))
			},
			want: retiredRecordKeepReason,
		},
		{
			name: "another keep reason, however the hook reads",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-new1", string(beads.StatusOpen))
			},
			want: keptSeatReason,
		},
		{
			name: "a sandbox not confirmed gone whose new bead is closed",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRecord(t, f.d.config.TownRoot, "capable", "gt-old1", sandboxNotGoneReason, 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-new1", string(beads.StatusClosed))
			},
			want: sandboxNotGoneReason,
		},
		{
			name: "a sandbox not confirmed gone whose hook is the record's own bead",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRecord(t, f.d.config.TownRoot, "capable", "gt-old1", sandboxNotGoneReason, 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-old1", string(beads.StatusOpen))
			},
			want: sandboxNotGoneReason,
		},
		{
			name: "a sandbox not confirmed gone with a gateway alarm",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRecord(t, f.d.config.TownRoot, "capable", "gt-old1", sandboxNotGoneReason, 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-new1", string(beads.StatusOpen))
				f.d.gatewayTallies = map[string]gatewayTally{
					gatewayTallyKey(attentionRig, "capable"): {alarm: "cannot count gateway tries for gastown/capable"},
				}
			},
			want: "cannot count gateway tries",
		},
		{
			name: "a sandbox not confirmed gone whose record cannot be read",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRecord(t, f.d.config.TownRoot, "capable", "gt-old1", sandboxNotGoneReason, 3*time.Hour)
				keptSeatUnreadableTurn(t, f, "capable")
			},
			want:    sandboxNotGoneReason,
			wantLog: "cannot read its hook",
		},
		{
			name: "the record cannot be read",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				keptSeatUnreadableTurn(t, f, "capable")
			},
			want:    retiredRecordKeepReason,
			wantLog: "cannot read its hook",
		},
		{
			name: "the hooked bead cannot be read",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				if err := intent.RecordSlungBead(f.d.config.TownRoot, keptSeatIntentSeat("capable"), "gt-new1", "test", keptSeatAttentionNow); err != nil {
					t.Fatal(err)
				}
				f.d.openWorkBeads = keptSeatHookReader{
					fail: map[string]error{"gt-new1": errors.New("bd show: store unavailable")},
				}.open
			},
			want:    retiredRecordKeepReason,
			wantLog: "cannot read the hooked bead gt-new1",
		},
		{
			name: "the hooked bead reads as no bead",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				if err := intent.RecordSlungBead(f.d.config.TownRoot, keptSeatIntentSeat("capable"), "gt-new1", "test", keptSeatAttentionNow); err != nil {
					t.Fatal(err)
				}
				f.d.openWorkBeads = keptSeatHookReader{
					noBead: map[string]bool{"gt-new1": true},
				}.open
			},
			want:    retiredRecordKeepReason,
			wantLog: "the hooked bead gt-new1 reads as no bead",
		},
		{
			name: "a gateway alarm",
			setup: func(t *testing.T, f *attentionFixture) {
				keptSeatRetiredSince(t, f.d.config.TownRoot, "capable", "gt-old1", 3*time.Hour)
				keptSeatHooked(t, f, "capable", "gt-new1", string(beads.StatusOpen))
				f.d.gatewayTallies = map[string]gatewayTally{
					gatewayTallyKey(attentionRig, "capable"): {alarm: "cannot count gateway tries for gastown/capable"},
				}
			},
			want: "cannot count gateway tries",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			tt.setup(t, f)
			c := collectorFor(t, f.src, attention.KindSandboxSeatKept)

			items, err := c.collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			if !strings.Contains(items[0].Summary, ": "+tt.want) {
				t.Errorf("summary = %q, want it to carry the reason %q", items[0].Summary, tt.want)
			}
			if tt.wantLog == "" {
				// A silent intent record says why it gave no answer; that line
				// is not a read failure, so ignore it and still fail on any
				// other line.
				var other strings.Builder
				for _, line := range strings.Split(f.logs.String(), "\n") {
					if line != "" && !strings.Contains(line, "intent record silent") {
						other.WriteString(line)
					}
				}
				if other.Len() != 0 {
					t.Errorf("logged %q, want no read failure logged", f.logs.String())
				}
			} else if !strings.Contains(f.logs.String(), tt.wantLog) {
				t.Errorf("logged %q, want the read failure %q", f.logs.String(), tt.wantLog)
			}
		})
	}
}

// A submission read twice raises its seat's item at once, naming the seat, bead
// and read error, with no age window (gt-pencmq).
func TestKeptSeatAttentionRaisesAnUnreadSubmission(t *testing.T) {
	t.Parallel()
	const unreadItem = "sandbox-seat-kept:gastown/capable | gt-old1 | gastown/capable kept with an unread submission on gt-old1: could not resolve host: origin"
	tests := []struct {
		name    string
		keptAge time.Duration
		turn    string
		hook    string
		fault   string // "unreadable" or "hookFails" fails one check; "storeFile" fails the listing
		want    []string
		wantErr bool
		wantLog string
	}{
		{name: "a submission unread twice raises one item", want: []string{unreadItem}},
		{name: "a seat already raised keeps one item", keptAge: 31 * time.Minute, want: []string{"sandbox-seat-kept:gastown/capable | gt-old1 | gastown/capable kept 31m on gt-old1: " + keptSeatReason}},
		{name: "a nuked seat raises none", turn: string(beads.AgentStateNuked)},
		{name: "a re-slung seat raises none", hook: "gt-new1"},
		{name: "a failed nuked check raises the item and logs the read", fault: "unreadable", want: []string{unreadItem}, wantLog: "cannot read its record"},
		{name: "a failed re-slung check raises the item and logs the read", fault: "hookFails", want: []string{unreadItem}, wantLog: "cannot read the hooked bead gt-new1"},
		{name: "a listing error fails the collection with the wrapped text", fault: "storeFile", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			town := f.d.config.TownRoot
			if tt.fault == "storeFile" {
				writeRawFile(t, appliedSeatOutboxDir(town), "not a directory") // a file where the store should be
			} else {
				writeRawFile(t, recordPath(t, town, attentionRig, "capable"), `{"bead":"gt-old1","read_fails":2,"read_error":"could not resolve host: origin"}`)
			}
			keptSeatSilentRecord(t, f, "capable")
			if tt.keptAge > 0 {
				keptSeatSince(t, town, "capable", "gt-old1", tt.keptAge)
			}
			if tt.turn != "" {
				keptSeatTurn(t, f, "capable", tt.turn, "gt-old1")
			}
			if tt.hook != "" {
				keptSeatHooked(t, f, "capable", tt.hook, string(beads.StatusOpen))
			}
			switch tt.fault {
			case "unreadable":
				keptSeatUnreadableTurn(t, f, "capable")
			case "hookFails":
				if err := intent.RecordSlungBead(town, keptSeatIntentSeat("capable"), "gt-new1", "test", keptSeatAttentionNow); err != nil {
					t.Fatal(err)
				}
				f.d.openWorkBeads = keptSeatHookReader{fail: map[string]error{"gt-new1": errors.New("bd show: store unavailable")}}.open
			}
			items, err := collectorFor(t, f.src, attention.KindSandboxSeatKept).collect(context.Background())
			if gotErr := err != nil; gotErr != tt.wantErr {
				t.Errorf("collect error = %v, want an error %t", err, tt.wantErr)
			} else if err != nil && !strings.Contains(err.Error(), "unread seat submissions") {
				t.Errorf("collect error = %v, want the wrapped text", err)
			}
			var got []string
			for _, it := range items {
				got = append(got, it.Key+" | "+it.Bead+" | "+it.Summary)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("items = %q, want %q", got, tt.want)
			}
			logged := f.logs.String()
			if tt.wantLog != "" && !strings.Contains(logged, tt.wantLog) {
				t.Errorf("logged %q, want the read failure %q", logged, tt.wantLog)
			} else if tt.wantLog == "" && strings.Contains(logged, "attention: kept sandbox seat") {
				t.Errorf("logged %q, want no kept-seat read failure", logged)
			}
		})
	}
}

// beadIsLiveWork keeps livework.Check's two error texts: a read that fails is
// "cannot read the hooked bead <id>: <cause>" and a read that returns no bead
// is "the hooked bead <id> reads as no bead". Neither may read as (false, nil),
// which the seat takes for a bead no longer under way and skips as idle
// (gt-pihggb, gt-jw437c).
func TestBeadIsLiveWorkReadFailureAndNoBeadAreErrors(t *testing.T) {
	t.Parallel()
	cause := errors.New("bd show: store unavailable")
	tests := []struct {
		name    string
		reader  keptSeatHookReader
		wantErr string
	}{
		{
			name:    "a failed read",
			reader:  keptSeatHookReader{fail: map[string]error{"gt-new1": cause}},
			wantErr: "cannot read the hooked bead gt-new1: bd show: store unavailable",
		},
		{
			name:    "a read that returns no bead",
			reader:  keptSeatHookReader{noBead: map[string]bool{"gt-new1": true}},
			wantErr: "the hooked bead gt-new1 reads as no bead",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			f.d.openWorkBeads = tt.reader.open
			h := &patrolScanHost{d: f.d}

			live, err := beadIsLiveWork(h, attentionRig, "gt-new1")
			if live {
				t.Errorf("beadIsLiveWork = true beside %v, want false", err)
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("beadIsLiveWork err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// keptSeatNuked answers whether the seat is nuked: true for a record reading
// nuked, an absent record, and a record removed the way the nuke removes it;
// false for another state and for a silent record; and the read's error on a
// record that cannot be read (gt-btnzan, gt-a58nn4, gt-cg3w3q).
func TestKeptSeatNuked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		state      string // the record's turn_state; "" when it names none
		silent     bool   // seed a present record with no facts
		unreadable bool
		removed    bool   // seed a record, then remove it the way the nuke does
		dir        bool   // the record path is a directory when the existence check runs
		wantErr    string // a substring the error must carry; "" for no error
		want       bool
	}{
		{name: "a record reading nuked", state: string(beads.AgentStateNuked), want: true},
		{name: "a record reading working", state: string(beads.AgentStateWorking)},
		{name: "a silent record", silent: true},
		{name: "an absent record", want: true},
		{name: "a record removed the way the nuke removes it", state: string(beads.AgentStateWorking), removed: true, want: true},
		{name: "a record that cannot be read", unreadable: true, wantErr: "cannot read its record"},
		{name: "a record path that is a directory", dir: true, wantErr: "cannot tell whether its record is gone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			if tt.unreadable {
				keptSeatUnreadableTurn(t, f, "capable")
			} else if tt.silent {
				keptSeatSilentRecord(t, f, "capable")
			} else if tt.state != "" {
				keptSeatTurn(t, f, "capable", tt.state, "gt-work")
			}
			if tt.removed {
				if err := intent.Remove(f.d.config.TownRoot, keptSeatIntentSeat("capable")); err != nil {
					t.Fatalf("removing the record of capable: %v", err)
				}
			}
			if tt.dir {
				f.d.logger = log.New(keptSeatDirOnLog{path: keptSeatIntentSeat("capable").Path(f.d.config.TownRoot)}, "", 0)
			}

			nuked, err := f.src.keptSeatNuked(attentionRig, "capable")
			if nuked != tt.want {
				t.Errorf("keptSeatNuked = %t beside %v, want %t", nuked, err, tt.want)
			}
			switch {
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("keptSeatNuked err = %v, want it to carry %q", err, tt.wantErr)
			case tt.wantErr == "" && err != nil:
				t.Errorf("keptSeatNuked err = %v, want nil", err)
			}
		})
	}
}

// alarmOnlyKeptSeatItem builds the alarm-only kept-seat item unless the seat is
// nuked: nuked raises nothing, a present record in any other state raises the
// item, and an unreadable record raises the item all the same and logs the seat
// and the error (gt-kgawkr, gt-cg3w3q).
func TestAlarmOnlyKeptSeatItem(t *testing.T) {
	t.Parallel()
	const alarm = "cannot count gateway tries for gastown/capable"
	tests := []struct {
		name       string
		state      string // the record's turn_state; "" when it names none
		silent     bool   // seed a present record with no facts
		unreadable bool
		wantOK     bool
	}{
		{name: "a record reading nuked", state: string(beads.AgentStateNuked)},
		{name: "a record reading working", state: string(beads.AgentStateWorking), wantOK: true},
		{name: "a silent record", silent: true, wantOK: true},
		{name: "a record that cannot be read", unreadable: true, wantOK: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, keptSeatAttentionNow)
			if tt.unreadable {
				keptSeatUnreadableTurn(t, f, "capable")
			} else if tt.silent {
				keptSeatSilentRecord(t, f, "capable")
			} else if tt.state != "" {
				keptSeatTurn(t, f, "capable", tt.state, "gt-work")
			}

			item, ok := f.src.alarmOnlyKeptSeatItem(attentionRig, "capable", alarm)
			if ok != tt.wantOK {
				t.Fatalf("alarmOnlyKeptSeatItem ok = %t, want %t", ok, tt.wantOK)
			}
			if !tt.wantOK {
				if item != (attention.Item{}) {
					t.Errorf("item = %+v beside ok=false, want the zero item", item)
				}
				return
			}
			want := "gastown/capable kept with no readable record on no recorded bead: " + alarm
			if item.Key != "sandbox-seat-kept:gastown/capable" || item.Kind != attention.KindSandboxSeatKept ||
				item.Rig != attentionRig || item.Bead != "" || item.Summary != want {
				t.Errorf("item = %+v, want the alarm-only item of gastown/capable, summary %q", item, want)
			}
			if tt.unreadable {
				logs := f.logs.String()
				if !strings.Contains(logs, "gastown/capable") || !strings.Contains(logs, "malformed intent record") {
					t.Errorf("logged %q, want the seat gastown/capable and the unreadable record", logs)
				}
			}
		})
	}
}

// The retired-record reason this collector skips on is the one the seat end
// gives a record that does not say stop: the seat end returns this constant,
// and the test pins that its keepReason still answers with it (gt-jw437c,
// gt-b87gmu).
func TestKeptSeatAttentionRetiredReasonMatchesTheSeatEnd(t *testing.T) {
	t.Parallel()
	const branch = "polecat/nux/gt-old1+x1"
	e := sandboxSeatEnd{
		SandboxSeat: true, SandboxGone: true, Landed: true, Retired: false,
		Branch: branch, LandedBranch: branch, CleanupStatus: polecat.CleanupClean,
	}
	if got := e.keepReason(); got != retiredRecordKeepReason {
		t.Errorf("retiredRecordKeepReason = %q, want the seat end's reason %q", retiredRecordKeepReason, got)
	}
}

// The collector is in the queue's set and owns its own items: a failed
// collection keeps the previous tick's kept-seat item and no other kind's.
func TestKeptSeatAttentionIsInTheCollectorSet(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, keptSeatAttentionNow)
	c := collectorFor(t, f.src, attention.KindSandboxSeatKept)
	kept := attention.Item{Key: "sandbox-seat-kept:gastown/capable", Kind: attention.KindSandboxSeatKept, Severity: attention.SeverityHigh}
	other := attention.Item{Key: "config-parse-failed", Kind: attention.KindConfigParseFailed, Severity: attention.SeverityHigh}
	prev := attention.State{Items: []attention.Item{kept, other}}

	got := c.kept(prev)
	if len(got) != 1 || got[0].Key != kept.Key {
		t.Errorf("kept(prev) = %+v, want only the kept-seat item", got)
	}
}

// A re-slung seat withholds its kept-seat item only for the two reasons that
// say nothing is waiting on the seat's own run; every other reason names a fact
// about that run, so the seat still raises (gt-xqa3hs).
func TestKeptSeatReSlingWithholds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		reason string
		want   bool
	}{
		{name: "the retired record", reason: retiredRecordKeepReason, want: true},
		{name: "a sandbox not confirmed gone", reason: sandboxNotGoneReason, want: true},
		{name: "no reason", reason: "", want: false},
		{name: "the seat works its own branch", reason: seatWorksKeepPrefix + "gt-new1", want: false},
		{name: "a gateway with no answer", reason: gatewayNoAnswerKeepReason(keptSeatAttentionNow), want: false},
		{name: "rules still to ask", reason: rulesPendingReason, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := keptSeatReSlingWithholds(tt.reason); got != tt.want {
				t.Errorf("keptSeatReSlingWithholds(%q) = %v, want %v", tt.reason, got, tt.want)
			}
		})
	}
}
