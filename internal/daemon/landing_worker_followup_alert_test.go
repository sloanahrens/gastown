package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
)

// TestFollowupBackpressureAlertSurvivesARestart: the day's record is the alert
// clock's entry under the town, not the closure's memory, so a daemon restart
// (a new closure on the same town) raises nothing inside the day and raises
// again once the day is up (gt-eyxn3n). Without the clock the second closure
// starts with no record and raises at once.
func TestFollowupBackpressureAlertSurvivesARestart(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	clk := clockwork.NewFakeClockAt(now)
	d.clock = clk

	d.followupBackpressureAlert("gastown")("40 om-followup beads are open")
	if got := rec.Escalations(); len(got) != 1 {
		t.Fatalf("escalations before the restart = %+v, want one", got)
	}

	// The restart: a new closure on the same town, with no memory of the raise.
	clk.Advance(followupBackpressureAlertEvery - time.Hour)
	d.followupBackpressureAlert("gastown")("40 om-followup beads are open")
	if got := rec.Escalations(); len(got) != 1 {
		t.Fatalf("escalations after the restart, inside 24 hours = %+v, want still one", got)
	}

	clk.Advance(time.Hour)
	d.followupBackpressureAlert("gastown")("40 om-followup beads are open")
	if got := rec.Escalations(); len(got) != 2 {
		t.Fatalf("escalations after 24 hours = %+v, want two", got)
	}
}

// TestFollowupBackpressureAlertLogsAStampThatFailed: a day that cannot be
// recorded is logged, and the item still goes out because it is the only record
// of what the bound held back (gt-eyxn3n). The town root is a file, so the
// clock directory cannot be created beneath it.
func TestFollowupBackpressureAlertLogsAStampThatFailed(t *testing.T) {
	t.Parallel()
	d, rec := daemonWithRecorder(t)
	blocker := filepath.Join(t.TempDir(), "town-is-a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing the blocker: %v", err)
	}
	d.config.TownRoot = blocker
	var out lockedBuffer
	d.logger = log.New(&out, "", 0)
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))

	d.followupBackpressureAlert("gastown")("40 om-followup beads are open")

	if !strings.Contains(out.String(), "the follow-up backpressure day was not recorded") {
		t.Errorf("log = %q, want the stamp failure named", out.String())
	}
	if got := rec.Escalations(); len(got) != 1 {
		t.Errorf("escalations = %+v, want the item raised despite the stamp failure", got)
	}
}
