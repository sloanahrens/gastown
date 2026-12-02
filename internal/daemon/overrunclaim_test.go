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

// stopOverrunClaim seeds bead as the seat's open claim, corrupts the record when
// asked, runs the overrun stop, and returns the record, its state and the log.
func stopOverrunClaim(t *testing.T, bead string, corrupt bool) (intent.Record, overrunState, string, error) {
	t.Helper()
	d, buf := newOverrunDaemon(t, false)
	d.clock = clockwork.NewFakeClockAt(overrunSlung.Add(21 * time.Minute))
	iseat := intent.Seat{Rig: stopSeat.Rig, Role: constants.RolePolecat, Name: stopSeat.Polecat}
	if err := intent.RecordClaim(d.config.TownRoot, iseat, "deepseek-flash", bead, "gt sling", overrunSlung); err != nil {
		t.Fatal(err)
	}
	if corrupt {
		if err := os.WriteFile(iseat.Path(d.config.TownRoot), []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d.runOverrunGuard(newOverrunFake(21*time.Minute, stopSeat).seams())
	rec, err := intent.ReadPath(iseat.Path(d.config.TownRoot))
	st, serr := readOverrunState(d.config.TownRoot, stopSeat.Bead)
	if serr != nil {
		t.Fatal(serr)
	}
	return rec, st, buf.String(), err
}

// TestOverrunClaimCleared: the hand-back gives the seat's claim on the bead back.
func TestOverrunClaimCleared(t *testing.T) {
	t.Parallel()
	rec, _, _, err := stopOverrunClaim(t, stopSeat.Bead, false)
	if err != nil || rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Fatalf("record = %+v (err %v), want the claim cleared", rec, err)
	}
}

// TestOverrunClaimOther: another bead's claim stays and the stop still finishes.
func TestOverrunClaimOther(t *testing.T) {
	t.Parallel()
	rec, st, _, err := stopOverrunClaim(t, "gt-other", false)
	if err != nil || rec.SlungBead != "gt-other" || st.StoppedAt.IsZero() {
		t.Fatalf("record = %+v (err %v), stop = %+v, want the claim kept and the stop finished", rec, err, st)
	}
}

// TestOverrunClaimError: an unreadable record is reported and leaves the stop pending.
func TestOverrunClaimError(t *testing.T) {
	t.Parallel()
	_, st, log, rerr := stopOverrunClaim(t, stopSeat.Bead, true)
	if !strings.Contains(log, "claim on "+stopSeat.Bead+" not given back") {
		t.Fatalf("log does not report the failed clear:\n%s", log)
	}
	if rerr == nil || !st.StoppedAt.IsZero() {
		t.Fatalf("record read err = %v, stop = %+v, want the record unreadable and the stop pending", rerr, st)
	}
}
