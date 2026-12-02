package daemon

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// The supervisor host no longer mirrors a seat's hold onto its agent bead
// (gt-a2u8ad): a supervisor action writes the intent record, which is the
// seat's state, and calls no agent-bead method. The retired mirror built its
// own beads client, so a test cannot hand it a fake; instead the town's
// .beads is a regular file, which makes any agent-bead write fail at the
// agent-bead lock, before bd can run, and the supervisor logs the attempt.
// That log line is the record of the call the bead removed, so this test runs
// in-process and a mirror attempt turns it red.
func TestAgentBeadRetireSupervisorNoMirror(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	if err := os.WriteFile(filepath.Join(town, ".beads"), []byte("no store here"), 0o644); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	clk := newFixedClock()
	d := &Daemon{
		config:           &Config{TownRoot: town},
		logger:           log.New(&logs, "", 0),
		tmux:             newFakeTmux(clk),
		clock:            clk,
		notifier:         notifyfake.New(),
		bdPath:           filepath.Join(town, "bd"),
		prefixRegistryFn: rigPrefixes("gastown"),
		restartSeatFn:    func(supervisor.Seat) error { return nil },
	}
	seat := supervisor.SeatFor("gastown", "polecat", "ace")

	// The restart that exhausts the budget freezes the seat: that is the
	// action the daemon used to mirror onto the agent bead.
	for i := 0; i < supervisor.DefaultBudget; i++ {
		if err := d.sup().Restart(seat, "dead", "daemon"); err != nil {
			t.Fatalf("restart %d of the budget = %v, want it to run", i+1, err)
		}
	}
	if err := d.sup().Restart(seat, "dead", "daemon"); !errors.Is(err, supervisor.ErrBudgetExhausted) {
		t.Fatalf("the restart past the budget = %v, want ErrBudgetExhausted", err)
	}

	rec, err := intent.Read(town, supervisor.IntentSeat(seat))
	if err != nil {
		t.Fatalf("reading the seat's intent record: %v", err)
	}
	if !rec.Frozen || rec.PausedBy != "supervisor" {
		t.Errorf("record after the exhausted budget = frozen %v paused by %q, want the supervisor's freeze",
			rec.Frozen, rec.PausedBy)
	}
	if got := logs.String(); strings.Contains(got, "agent-bead mirror") {
		t.Errorf("the supervisor attempted the retired agent-bead mirror; its log:\n%s", got)
	}
}
