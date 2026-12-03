package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// runNoBeadStop seeds stopSeat's claim, corrupts the record when asked, and runs
// the overrun stop against a fake that counts agent bead resets.
func runNoBeadStop(t *testing.T, corrupt bool) (*Daemon, *overrunFake, intent.Seat, string) {
	t.Helper()
	d, buf := newOverrunDaemon(t, false)
	d.clock = clockwork.NewFakeClockAt(overrunSlung.Add(21 * time.Minute))
	iseat := intent.Seat{Rig: stopSeat.Rig, Role: constants.RolePolecat, Name: stopSeat.Polecat}
	if err := intent.RecordClaim(d.config.TownRoot, iseat, "deepseek-flash", stopSeat.Bead, "gt sling", overrunSlung); err != nil {
		t.Fatal(err)
	}
	if corrupt {
		if err := os.WriteFile(iseat.Path(d.config.TownRoot), []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := newOverrunFake(21*time.Minute, stopSeat)
	d.runOverrunGuard(f.seams())
	return d, f, iseat, buf.String()
}

// TestOverrunNoBead: the release clears the record's claim and writes no bead.
func TestOverrunNoBead(t *testing.T) {
	t.Parallel()
	d, f, iseat, _ := runNoBeadStop(t, false)
	if len(f.agentBeadsReset) != 0 {
		t.Errorf("agent bead reset for %q, want none", f.agentBeadsReset)
	}
	rec, err := intent.ReadPath(iseat.Path(d.config.TownRoot))
	if err != nil || rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Errorf("record = %+v (err %v), want the claim cleared", rec, err)
	}
	if st, err := readOverrunState(d.config.TownRoot, stopSeat.Bead); err != nil || st.StoppedAt.IsZero() {
		t.Errorf("state %+v (err %v), want the release finished", st, err)
	}
}

// TestOverrunNoBeadError: a failed claim clear is reported as a failed release
// and leaves the stop pending; once the record is readable the next tick
// finishes the release.
func TestOverrunNoBeadError(t *testing.T) {
	t.Parallel()
	d, f, iseat, log := runNoBeadStop(t, true)
	if !strings.Contains(log, "claim on "+stopSeat.Bead+" not given back after the hand-back") {
		t.Errorf("log does not report the failed release:\n%s", log)
	}
	if st, _ := readOverrunState(d.config.TownRoot, stopSeat.Bead); !st.StoppedAt.IsZero() {
		t.Errorf("state %+v, want the stop pending", st)
	}
	if err := os.Remove(iseat.Path(d.config.TownRoot)); err != nil {
		t.Fatal(err)
	}
	if err := intent.RecordClaim(d.config.TownRoot, iseat, "deepseek-flash", stopSeat.Bead, "gt sling", overrunSlung); err != nil {
		t.Fatal(err)
	}
	f.seats, f.calls, f.now = nil, nil, f.now.Add(time.Minute)
	d.runOverrunGuard(f.seams())
	if st, _ := readOverrunState(d.config.TownRoot, stopSeat.Bead); st.StoppedAt.IsZero() {
		t.Errorf("state %+v, want the release finished", st)
	}
}
