package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/session"
)

// A sandbox seat's end judges the seat from its intent record (gt-cfv8te):
// answered is polecat.AgentFieldsFromFacts with the sandbox record's branch,
// silent is the bead's answer, and unreadable is an error that keeps the seat.

var endRecordSeat = intent.Seat{Rig: endRig, Role: constants.RolePolecat, Name: endPolecat}

// seatEndCase is one end over a record built from edit.
type seatEndCase struct {
	edit            func(*intent.Record)
	noSandboxRecord bool
}

// runSeatEnd answers whether the end removed the seat and what it logged.
func runSeatEnd(t *testing.T, c seatEndCase) (bool, string) {
	t.Helper()
	f := newSeatEndFake(t)
	var logs strings.Builder
	f.host.d.logger = log.New(&logs, "", 0)
	if _, err := intent.Update(f.town, endRecordSeat, func(r *intent.Record) error {
		r.Agent, r.CleanupStatus, r.Desired = endSandboxIn, string(polecat.CleanupClean), intent.DesiredStop
		c.edit(r)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !c.noSandboxRecord {
		if err := session.WriteSandboxRecord(f.town, session.SandboxRecord{
			Session: f.host.sessionName(endRig, endPolecat), Rig: endRig, Polecat: endPolecat,
			Gateway: "k8s", Branch: endBranch,
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.seatDirs()
	landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
	return f.host.endFinishedSandboxSeat(endRig, endPolecat, landed), logs.String()
}

// TestSandboxSeatEndRecordDone: a landed, clean seat recorded only in its
// intent record is not kept for the work its finished turn submitted.
func TestSandboxSeatEndRecordDone(t *testing.T) {
	t.Parallel()
	removed, logs := runSeatEnd(t, seatEndCase{edit: func(r *intent.Record) {
		r.TurnState, r.WorkBead = string(beads.AgentStateDone), endBead
	}})
	if !removed {
		t.Fatalf("a landed, clean seat recorded only in its intent record was kept:\n%s", logs)
	}
}

// TestSandboxSeatEndRecordWorking: an open sling keeps the seat on its work bead.
func TestSandboxSeatEndRecordWorking(t *testing.T) {
	t.Parallel()
	removed, logs := runSeatEnd(t, seatEndCase{edit: func(r *intent.Record) {
		r.SlungBead, r.SlungAt, r.WorkBead = "gt-other1", testEpoch, endBead
	}})
	if removed {
		t.Fatal("a seat whose record is working was ended")
	}
	if want := "kept: hook_bead=" + endBead + " is still set"; !strings.Contains(logs, want) {
		t.Errorf("log does not name the hook (%q):\n%s", want, logs)
	}
}

// TestSandboxSeatEndRecordWorkBead: a seat whose record names the work bead is
// kept on it (gt-3wo8n6). The record alone answers the hook, so the seat is
// kept with no agent bead to carry one.
func TestSandboxSeatEndRecordWorkBead(t *testing.T) {
	t.Parallel()
	removed, logs := runSeatEnd(t, seatEndCase{edit: func(r *intent.Record) { r.WorkBead = endBead }})
	if removed {
		t.Fatal("a seat whose record names its work bead was ended")
	}
	if want := "kept: hook_bead=" + endBead + " is still set"; !strings.Contains(logs, want) {
		t.Errorf("log does not name the hook (%q):\n%s", want, logs)
	}
}

// TestSandboxSeatEndRecordNoAgent: a record that names no agent is not a
// sandbox seat, so the end keeps it as a tmux one with no keep reason (gt-42okop).
func TestSandboxSeatEndRecordNoAgent(t *testing.T) {
	t.Parallel()
	removed, logs := runSeatEnd(t, seatEndCase{
		edit: func(r *intent.Record) { r.Agent, r.WorkBead = "", endBead },
	})
	if removed {
		t.Fatal("a seat whose record names no agent was ended")
	}
	// A tmux seat keeps today's behavior silently (sandbox_seat_end.go): the
	// end writes no line at all, neither a keep reason nor a failure.
	if strings.TrimSpace(logs) != "" {
		t.Errorf("a record that names no agent is not a sandbox seat, so the end keeps it as a tmux one and logs nothing; log:\n%s", logs)
	}
}

// TestSandboxSeatEndRecordNoSandbox: an answered record with no sandbox record
// names no branch, so the landed seat is kept: the branch is the sandbox
// record's alone (gt-42okop).
func TestSandboxSeatEndRecordNoSandbox(t *testing.T) {
	t.Parallel()
	removed, logs := runSeatEnd(t, seatEndCase{noSandboxRecord: true,
		edit: func(r *intent.Record) { r.TurnState = string(beads.AgentStateDone) }})
	if removed {
		t.Fatal("a landed seat with no sandbox record was ended")
	}
	if want := "kept: branch=<missing>"; !strings.Contains(logs, want) {
		t.Errorf("log does not name %q:\n%s", want, logs)
	}
}

// TestSandboxSeatEndRecordUnreadable: a record that cannot be read is an error
// that keeps the seat, whether it is the intent record or the sandbox record.
func TestSandboxSeatEndRecordUnreadable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		path func(*seatEndFake) string
		seed func(*intent.Record)
		want string
	}{
		{"intent record", func(f *seatEndFake) string { return endRecordSeat.Path(f.town) },
			nil, "cannot read its intent record"},
		{"sandbox record", func(f *seatEndFake) string {
			return filepath.Join(session.SandboxRegistryDir(f.town), f.host.sessionName(endRig, endPolecat)+".json")
		}, func(r *intent.Record) { r.TurnState = string(beads.AgentStateDone) },
			"cannot read its sandbox record"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeatEndFake(t)
			var logs strings.Builder
			f.host.d.logger = log.New(&logs, "", 0)
			if tc.seed != nil {
				if _, err := intent.Update(f.town, endRecordSeat, func(r *intent.Record) error { tc.seed(r); return nil }); err != nil {
					t.Fatal(err)
				}
			}
			path := tc.path(f)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			landed := sandboxSeatLanding{BeadID: endBead, Branch: endBranch, Landed: true}
			if f.host.endFinishedSandboxSeat(endRig, endPolecat, landed) {
				t.Fatal("a seat whose record cannot be read was ended")
			}
			if !strings.Contains(logs.String(), tc.want) {
				t.Errorf("log does not name %q:\n%s", tc.want, logs.String())
			}
		})
	}
}
