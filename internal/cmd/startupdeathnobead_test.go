package cmd

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// A session that dies during startup frees the seat on the intent record and
// writes no agent bead: the claim clear is the only release. Driven through
// paneAfterStart, the path the spawn takes; the spawn's stores record every bd
// call they would make, and the step must make none.
func TestStartupDeathNoBead(t *testing.T) {
	t.Parallel()
	s, town := startupDeathClaimed(t, "gt-nad3h")
	calls := &seatCallLog{}
	s.stores = slingStores{opts: []beads.Option{beads.WithDirRunner(calls.run)}}

	_, err := paneAfterStart("gt-capable",
		func(string) (string, error) { return "", errors.New("can't find pane") },
		func(time.Duration) {},
		func() {},
		s.startupDeathRollback(nil, town, startupDeathFixedClock))

	if err == nil || !strings.Contains(err.Error(), "can't find pane") {
		t.Fatalf("paneAfterStart = %v, want the pane error as the cause", err)
	}
	rec, rerr := intent.Read(town, startupDeathSeat())
	if rerr != nil || rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Errorf("record = %+v, error %v; want the claim given back", rec, rerr)
	}
	if got := calls.recorded(); len(got) != 0 {
		t.Errorf("bd calls %v, want none: the step writes no agent bead", got)
	}
}

// A claim clear that fails is reported as the failed release it is, joined to
// the startup-death cause.
func TestStartupDeathNoBeadError(t *testing.T) {
	t.Parallel()
	s, town := startupDeathClaimed(t, "gt-nad3h")
	if err := os.WriteFile(startupDeathSeat().Path(town), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("corrupting the record: %v", err)
	}
	err := s.startupDeathRollback(nil, town, startupDeathFixedClock)(startupDeathCause)
	if !errors.Is(err, startupDeathCause) || !strings.Contains(err.Error(), "giving back the claim on gt-nad3h failed: malformed intent record") {
		t.Fatalf("rollback = %v, want the cause and the failed release's message", err)
	}
}
