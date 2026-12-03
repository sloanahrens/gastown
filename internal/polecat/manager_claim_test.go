package polecat

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// The manager claims the seat on the intent record at allocation, inside the
// locks the allocation already holds (gt-wbokd1): a claim that cannot be
// written fails it, a held seat is refused, and a claim is only made for an
// allocation that names both an agent and a hook bead.

// An allocation leaves the record claiming the seat for its hook bead.
func TestManagerClaimAtAllocation(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := canonicalRig(t)
	mgr.clock = clockwork.NewFakeClockAt(testEpoch)
	name, _, err := mgr.AllocateAndAdd(AddOptions{HookBead: "gt-work", Agent: "sbx-flash"})
	if err != nil {
		t.Fatalf("AllocateAndAdd: %v", err)
	}
	rec := readSeatRecord(t, mgr, name)
	if rec.Agent != "sbx-flash" || rec.SlungBead != "gt-work" || !rec.SlungAt.Equal(testEpoch) || rec.Actor != "gt sling" {
		t.Fatalf("record = agent %q slung %q at %s actor %q, want sbx-flash claiming gt-work at %s", rec.Agent, rec.SlungBead, rec.SlungAt, rec.Actor, testEpoch)
	}
}

// A claim that cannot be written fails a fresh allocation.
func TestManagerClaimUnwritable(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := canonicalRig(t)
	mgr.clock = clockwork.NewFakeClockAt(testEpoch)
	// The record's path is a directory, so the claim's atomic write fails.
	if err := os.MkdirAll(intentSeat(mgr.rig.Name, "toast").Path(mgr.townRoot), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AddNamedWithOptions("toast", AddOptions{HookBead: "gt-work", Agent: "sbx-flash"}); err == nil || !strings.Contains(err.Error(), "claiming seat") {
		t.Fatalf("AddNamedWithOptions error = %v, want a failed claim", err)
	}
	if mgr.exists("toast") {
		t.Fatal("polecat directory survived a failed claim")
	}
}

// The reuse path fails the same way, naming the seat, when its record cannot
// be written.
func TestManagerClaimUnwrittenReuse(t *testing.T) {
	t.Parallel()
	mgr := seedToast(t, intent.Record{Agent: "sbx-haiku", TurnState: "done", CleanupStatus: "clean"})
	// A file where the intent lock directory belongs fails every intent write.
	locks := filepath.Join(mgr.townRoot, ".runtime", "locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locks, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ReuseIdlePolecat("toast", AddOptions{HookBead: "gt-next", Agent: "sbx-flash"}); err == nil ||
		!strings.Contains(err.Error(), "claiming seat") || !strings.Contains(err.Error(), "toast") {
		t.Fatalf("ReuseIdlePolecat error = %v, want the failed claim to name the seat", err)
	}
}

// A claim that cannot be written after the seat is allocated leaves no claim
// behind: the record keeps the state it had, and the allocation's directory
// does not survive.
func TestManagerClaimGivenBack(t *testing.T) {
	t.Parallel()
	mgr, _, _, _ := canonicalRig(t)
	mgr.clock = clockwork.NewFakeClockAt(testEpoch)
	writeSeatRecord(t, mgr, "toast", intent.Record{Agent: "sbx-haiku"})
	// A file where the intent lock directory belongs fails the claim's write.
	locks := filepath.Join(mgr.townRoot, ".runtime", "locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locks, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AddNamedWithOptions("toast", AddOptions{HookBead: "gt-work", Agent: "sbx-flash"}); err == nil || !strings.Contains(err.Error(), "claiming seat") {
		t.Fatalf("AddNamedWithOptions error = %v, want a failed claim", err)
	}
	if rec := readSeatRecord(t, mgr, "toast"); rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Fatalf("record still claims %q at %s, want no claim", rec.SlungBead, rec.SlungAt)
	}
	if mgr.exists("toast") {
		t.Fatal("polecat directory survived a failed claim")
	}
}

// A sling that names no agent or no hook bead claims nothing, so a record
// carrying a submission waiting to land reads back unchanged.
func TestManagerClaimBlankFieldsLeaveRecord(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ agent, hook string }{{"", "gt-next"}, {"sbx-flash", ""}} {
		// gt-old is seeded closed, so the record naming it still leaves the
		// seat reusable; SubmittedAt is the fact RecordClaim would drop.
		mgr := seedToast(t, intent.Record{
			Agent: "sbx-haiku", WorkBead: "gt-old", SubmittedAt: testEpoch,
			TurnState: "done", ExitType: "done", CleanupStatus: "clean",
		})
		before := readSeatRecord(t, mgr, "toast")
		if _, err := mgr.ReuseIdlePolecat("toast", AddOptions{HookBead: tt.hook, Agent: tt.agent}); err != nil {
			t.Fatalf("agent %q hook %q: ReuseIdlePolecat: %v", tt.agent, tt.hook, err)
		}
		if after := readSeatRecord(t, mgr, "toast"); !reflect.DeepEqual(before, after) {
			t.Errorf("agent %q hook %q: a claim that names nothing changed the record:\nbefore %+v\nafter  %+v", tt.agent, tt.hook, before, after)
		}
	}
}

// A held record makes RecordClaim a silent no-op, so the allocation must
// refuse it, naming the seat and its hold, and write nothing.
func TestManagerClaimHeldRefuses(t *testing.T) {
	t.Parallel()
	mgr, _, bd, _ := canonicalRig(t)
	mgr.clock = clockwork.NewFakeClockAt(testEpoch)
	writeSeatRecord(t, mgr, "toast", intent.Record{Agent: "sbx-haiku", Desired: intent.DesiredPark, Reason: "operator testing"})
	before := readSeatRecord(t, mgr, "toast")
	if _, err := mgr.AddNamedWithOptions("toast", AddOptions{HookBead: "gt-work", Agent: "sbx-flash"}); err == nil ||
		!strings.Contains(err.Error(), "claiming seat") || !strings.Contains(err.Error(), "toast") || !strings.Contains(err.Error(), "operator testing") {
		t.Fatalf("AddNamedWithOptions error = %v, want a refusal naming the seat's hold", err)
	}
	if _, err := bd.Show(mgr.agentBeadID("toast")); !errors.Is(err, beads.ErrNotFound) {
		t.Fatalf("agent bead read after the refused allocation = %v, want not found", err)
	}
	if after := readSeatRecord(t, mgr, "toast"); !reflect.DeepEqual(before, after) {
		t.Fatalf("held record changed by a refused allocation:\nbefore %+v\nafter  %+v", before, after)
	}
}

// The other two allocation paths refuse a held seat the same way: the plain
// add, and the repair that rebuilds a damaged worktree. Each names the seat and
// its hold, and the record is left as the hold wrote it.
func TestManagerClaimHeldRefusesAddAndRepair(t *testing.T) {
	t.Parallel()
	held := intent.Record{Agent: "sbx-haiku", Desired: intent.DesiredPark, Reason: "operator testing"}
	opts := AddOptions{HookBead: "gt-work", Agent: "sbx-flash"}
	for _, tc := range []struct {
		name string
		rig  func(t *testing.T) *Manager
		run  func(mgr *Manager) error
	}{
		{"add", func(t *testing.T) *Manager { mgr, _, _, _ := canonicalRig(t); return mgr },
			func(mgr *Manager) error { _, err := mgr.AddWithOptions("toast", opts); return err }},
		{"repair", func(t *testing.T) *Manager { mgr, _, _, _, _ := canonicalWithPolecats(t, true, "toast"); return mgr },
			func(mgr *Manager) error { _, err := mgr.RepairWorktreeWithOptions("toast", true, opts); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mgr := tc.rig(t)
			mgr.clock = clockwork.NewFakeClockAt(testEpoch)
			writeSeatRecord(t, mgr, "toast", held)
			before := readSeatRecord(t, mgr, "toast")
			err := tc.run(mgr)
			if err == nil || !strings.Contains(err.Error(), "seat claim required") ||
				!strings.Contains(err.Error(), "toast") || !strings.Contains(err.Error(), "operator testing") {
				t.Fatalf("%s error = %v, want a refusal naming the seat's hold", tc.name, err)
			}
			if after := readSeatRecord(t, mgr, "toast"); !reflect.DeepEqual(before, after) {
				t.Fatalf("held record changed by a refused %s:\nbefore %+v\nafter  %+v", tc.name, before, after)
			}
		})
	}
}

// A reuse ingests its prior turn before the claim replaces the slung bead that
// turn's TURN END note is found through (gt-5rqwba).
func TestManagerClaimIngestsPriorTurnFirst(t *testing.T) {
	t.Parallel()
	mgr := seedToast(t, intent.Record{
		Agent: "sbx-haiku", WorkBead: "gt-old", TurnState: "done",
		SlungBead: "gt-prior", LastWorkBead: "gt-done",
	})
	// Stand in for ingestPriorTurn: it reads the bead the record was slung on,
	// which the claim must not have replaced yet.
	mgr.PriorTurn = func(seat intent.Seat) {
		rec, err := intent.Read(mgr.townRoot, seat)
		if err != nil {
			t.Fatalf("reading %s before the claim: %v", seat, err)
		}
		if err := intent.MarkTurnEnded(mgr.townRoot, seat, intent.TurnEnd{TurnState: "done", WorkBead: rec.SlungBead}, "ingest", mgr.clk().Now()); err != nil {
			t.Fatalf("ingesting the prior turn of %s: %v", seat, err)
		}
	}
	if _, err := mgr.ReuseIdlePolecat("toast", AddOptions{HookBead: "gt-next", Agent: "sbx-flash"}); err != nil {
		t.Fatalf("ReuseIdlePolecat: %v", err)
	}
	rec := readSeatRecord(t, mgr, "toast")
	if rec.SlungBead != "gt-next" || rec.LastWorkBead != "gt-prior" {
		t.Fatalf("record slung %q last work %q, want gt-next claiming with the prior turn gt-prior ingested first", rec.SlungBead, rec.LastWorkBead)
	}
}
