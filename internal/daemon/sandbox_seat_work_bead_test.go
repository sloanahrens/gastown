package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/intent"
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
// sandbox seat's end makes (gt-w9bzv1): the record's work bead when it names
// one, the agent bead's hook whenever it does not — a recorded turn included,
// since work_bead is written only at submission — and an error, never the hook,
// for a record that cannot be read. A turn that ended done names no hook at all:
// its work bead is the work it submitted (gt-cfv8te).
func TestAgentBeadRetireSeatWorkBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, agentHook, want string
		record                *intent.Record
		malformed, wantErr    bool
	}{
		{name: "a record with a work bead answers it over the agent bead's hook",
			record: &intent.Record{WorkBead: "gt-record"}, agentHook: "gt-agent-hook", want: "gt-record"},
		{name: "a finished record with no work bead and no hook answers empty",
			record: &intent.Record{TurnState: string(beads.AgentStateDone), ExitType: done.ExitCompleted}},
		{name: "a finished turn's submitted work bead is not a hook",
			record:    &intent.Record{TurnState: string(beads.AgentStateDone), ExitType: done.ExitCompleted, WorkBead: "gt-submitted"},
			agentHook: "gt-agent-hook", want: ""},
		{name: "a recorded turn keeps the hook on the agent bead",
			record:    &intent.Record{TurnState: string(beads.AgentStateStuck), ExitType: done.ExitEscalated},
			agentHook: "gt-agent-hook", want: "gt-agent-hook"},
		{name: "a seat with no intent facts answers the agent bead's hook",
			agentHook: "gt-agent-hook", want: "gt-agent-hook"},
		{name: "a record that cannot be read is an error, never the hook",
			malformed: true, agentHook: "gt-agent-hook", wantErr: true},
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
			got, err := (&patrolScanHost{d: d}).sandboxSeatWorkBead("myr", "mycat", tc.agentHook)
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
