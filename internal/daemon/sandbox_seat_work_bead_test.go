package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/seatfacts"
	"github.com/steveyegge/gastown/internal/session"
)

// seatWorkBeadSeat is the seat the rows read.
var seatWorkBeadSeat = intent.Seat{Rig: "myr", Role: constants.RolePolecat, Name: "mycat"}

// seedSeatRecord files rec as the seat's intent record, or an unparseable file
// when malformed is set.
func seedSeatRecord(t *testing.T, town string, rec intent.Record, malformed bool) {
	t.Helper()
	path := seatWorkBeadSeat.Path(town)
	if malformed {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create the agents directory: %v", err)
		}
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatalf("write the malformed record: %v", err)
		}
		return
	}
	if _, err := intent.Update(town, seatWorkBeadSeat, func(r *intent.Record) error { *r = rec; return nil }); err != nil {
		t.Fatalf("seed the record: %v", err)
	}
}

// TestAgentBeadRetireSeatWorkBead holds sandboxSeatWorkBead to the choice the
// sandbox seat's end makes (gt-w9bzv1, gt-3wo8n6): the record's work bead when
// it names one, nothing when it names none — a recorded turn or a silent
// record, since no agent bead answers for it — and an error, never the hook,
// for a record that cannot be read. A turn that ended done names no hook at
// all: its work bead is the work it submitted (gt-cfv8te).
func TestAgentBeadRetireSeatWorkBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, want         string
		record             *intent.Record
		malformed, wantErr bool
	}{
		{name: "a record with a work bead answers it",
			record: &intent.Record{WorkBead: "gt-record"}, want: "gt-record"},
		{name: "a finished record with no work bead and no hook answers empty",
			record: &intent.Record{TurnState: string(beads.AgentStateDone), ExitType: done.ExitCompleted}},
		{name: "a finished turn's submitted work bead is not a hook",
			record: &intent.Record{TurnState: string(beads.AgentStateDone), ExitType: done.ExitCompleted, WorkBead: "gt-submitted"},
			want:   ""},
		{name: "a recorded turn naming no work bead answers empty",
			record: &intent.Record{TurnState: string(beads.AgentStateStuck), ExitType: done.ExitEscalated}},
		{name: "a seat with no intent facts answers empty"},
		{name: "a record that cannot be read is an error, never the hook",
			malformed: true, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.malformed {
				seedSeatRecord(t, town, intent.Record{}, true)
			} else if tc.record != nil {
				seedSeatRecord(t, town, *tc.record, false)
			}
			d := &Daemon{config: &Config{TownRoot: town}}
			d.prefixRegistryFn = func() *session.PrefixRegistry { return session.NewPrefixRegistry() }
			got, err := (&patrolScanHost{d: d}).sandboxSeatWorkBead("myr", "mycat")
			if tc.wantErr {
				if err == nil || got != "" {
					t.Fatalf("sandboxSeatWorkBead = %q, %v; want \"\", an error", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("sandboxSeatWorkBead = %q, %v; want %q, nil", got, err, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireSeatHookStates holds seatRecordHook to the hook the seat's
// own facts name (gt-6go2d3): "" for a finished turn, whose work bead is the
// work it submitted; the work bead for a working seat that names one, else its
// slung bead; and "" for a recorded turn or a silent record that names no work
// bead. No agent bead is an input, so none can supply the answer.
func TestAgentBeadRetireSeatHookStates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		facts seatfacts.Facts
		want  string
	}{
		{name: "a finished turn names no hook",
			facts: seatfacts.Facts{TurnState: string(beads.AgentStateDone), WorkBead: "gt-submitted"},
			want:  ""},
		{name: "a working seat with a slung bead answers the slung bead",
			facts: seatfacts.Facts{SlungBead: "gt-slung"},
			want:  "gt-slung"},
		{name: "a working seat with a work bead answers the work bead",
			facts: seatfacts.Facts{SlungBead: "gt-slung", WorkBead: "gt-work"},
			want:  "gt-work"},
		{name: "a recorded turn naming no work bead answers nothing",
			facts: seatfacts.Facts{TurnState: string(beads.AgentStateStuck)},
			want:  ""},
		{name: "a silent record answers nothing",
			want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := seatRecordHook(tc.facts); got != tc.want {
				t.Fatalf("seatRecordHook(%+v) = %q; want %q", tc.facts, got, tc.want)
			}
		})
	}
}

// TestAgentBeadRetireSeatHookRecordOnly: a recorded stuck turn that names no
// work bead and no slung bead answers an empty hook, whatever the agent bead
// holds (gt-3wo8n6). seatAgentFields is the caller that used to fall back to
// the agent bead's hook_bead, so it is read here with a bead that still names
// one.
func TestAgentBeadRetireSeatHookRecordOnly(t *testing.T) {
	t.Parallel()
	f := newSeatEndFake(t)
	f.seatFields.HookBead = "gt-agent-hook"
	f.seedAgent()
	if _, err := intent.Update(f.town, endRecordSeat, func(r *intent.Record) error {
		r.TurnState = string(beads.AgentStateStuck)
		r.ExitType = done.ExitEscalated
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fields, err := f.host.seatAgentFields(endRig, endPolecat)
	if err != nil {
		t.Fatalf("seatAgentFields: %v", err)
	}
	if fields == nil {
		t.Fatal("seatAgentFields answered nil for a seat with an agent bead")
	}
	if fields.HookBead != "" {
		t.Fatalf("seatAgentFields HookBead = %q; want empty, since the record names no work bead", fields.HookBead)
	}
}

// TestAgentBeadRetireSeatHookSilentRecord drives a silent intent record through
// seatAgentFields (gt-3wo8n6): the record names no hook, so the agent bead's
// hook_bead never answers one, while the bead's other fields stand. A silent
// record with no agent bead answers nil, not an error.
func TestAgentBeadRetireSeatHookSilentRecord(t *testing.T) {
	t.Parallel()
	t.Run("a silent record answers the bead's other fields and no hook", func(t *testing.T) {
		t.Parallel()
		f := newSeatEndFake(t)
		f.seatFields.HookBead = "gt-agent-hook"
		f.seatFields.CleanupStatus = string(polecat.CleanupUnpushed)
		f.seatFields.Agent = endSandboxIn
		f.seatFields.Branch = endBranch
		f.seatFields.ActiveMR = "gt-mr1"
		f.seatFields.PushFailed = true
		f.seatFields.MRFailed = true
		f.seedAgent()

		fields, err := f.host.seatAgentFields(endRig, endPolecat)
		if err != nil {
			t.Fatalf("seatAgentFields: %v", err)
		}
		if fields == nil {
			t.Fatal("seatAgentFields answered nil for a seat with an agent bead")
		}
		if fields.HookBead != "" {
			t.Fatalf("seatAgentFields HookBead = %q; want empty on a silent record", fields.HookBead)
		}
		if fields.CleanupStatus != string(polecat.CleanupUnpushed) ||
			fields.Agent != endSandboxIn || fields.Branch != endBranch ||
			fields.ActiveMR != "gt-mr1" || !fields.PushFailed || !fields.MRFailed {
			t.Fatalf("seatAgentFields = %+v; want the bead's other fields unchanged", fields)
		}
	})
	t.Run("a silent record with no agent bead is nil", func(t *testing.T) {
		t.Parallel()
		f := newSeatEndFake(t)
		fields, err := f.host.seatAgentFields(endRig, endPolecat)
		if err != nil {
			t.Fatalf("seatAgentFields: %v", err)
		}
		if fields != nil {
			t.Fatalf("seatAgentFields = %+v; want nil for a silent record with no agent bead", fields)
		}
	})
}
