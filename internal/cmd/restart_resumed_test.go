package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/polecat"
)

// stuckRecord is a seat record whose last turn ended stuck on its slung bead.
const stuckRecord = `{"desired":"run","agent":"deepseek-flash","slung_bead":"gt-abc","turn_state":"stuck","exit_type":"ESCALATED"}`

// stuckTurn writes stuckRecord for seat under town.
func stuckTurn(t *testing.T, town string, seat intent.Seat) {
	t.Helper()
	path := seat.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, stuckRecord)
}

// TestRestartResumedMarks: a successful restart clears the stuck turn, so the
// record reads as resumed rather than as the session that died (gt-hzl57b).
func TestRestartResumedMarks(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), polecatIntentSeat("gastown", "nux")
	stuckTurn(t, town, seat)
	if err := restartPolecatOnSlungAgent(&recordingStarter{}, noBackend, town, "gastown", "nux", polecat.SessionStartOptions{}); err != nil {
		t.Fatalf("restartPolecatOnSlungAgent: %v", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if rec.TurnState != "" || rec.ExitType != "" || !rec.TurnEndedAt.IsZero() {
		t.Fatalf("record after the restart = %+v, want no turn state", rec)
	}
}

// TestRestartResumedFailedStart: a start that fails marks nothing.
func TestRestartResumedFailedStart(t *testing.T) {
	t.Parallel()
	town, seat := t.TempDir(), polecatIntentSeat("gastown", "nux")
	stuckTurn(t, town, seat)
	startErr := errors.New("tmux refused the session")
	if err := restartPolecatOnSlungAgent(&failingStarter{err: startErr}, noBackend, town, "gastown", "nux", polecat.SessionStartOptions{}); !errors.Is(err, startErr) {
		t.Fatalf("restart error = %v, want the starter's error", err)
	}
	rec, err := intent.Read(town, seat)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if rec.TurnState != "stuck" || rec.ExitType != "ESCALATED" {
		t.Fatalf("record after the failed start = %+v, want the stuck turn", rec)
	}
}

type failingStarter struct{ err error }

func (f *failingStarter) Start(string, polecat.SessionStartOptions) error { return f.err }

// TestRestartResumedMarkError: a mark that fails warns, naming the seat, and
// still returns nil because the session already started (gt-hzl57b). Not
// parallel: it swaps os.Stderr.
//
//testpolicy:allow parallel — captures the process stderr the warning goes to
func TestRestartResumedMarkError(t *testing.T) {
	town, seat := t.TempDir(), polecatIntentSeat("gastown", "nux")
	path := seat.Path(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, "{not json") // unreadable, so the mark fails
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp stderr: %v", err)
	}
	old := os.Stderr
	os.Stderr = f                      //testpolicy:allow no-global-swap — the warning goes to process stderr
	defer func() { os.Stderr = old }() //testpolicy:allow no-global-swap — restores stderr for later tests
	s := &recordingStarter{}
	restartErr := restartPolecatOnSlungAgent(s, noBackend, town, "gastown", "nux", polecat.SessionStartOptions{})
	if err := f.Close(); err != nil {
		t.Fatalf("closing captured stderr: %v", err)
	}
	warned, readErr := os.ReadFile(f.Name())
	if restartErr != nil || !s.start || readErr != nil {
		t.Fatalf("restart = %v, Start ran %v, stderr read %v; want nil, true, nil", restartErr, s.start, readErr)
	}
	if !strings.Contains(string(warned), "gastown/nux") || !strings.Contains(string(warned), "could not mark") {
		t.Errorf("warning = %q, want one naming the seat and the failed mark", warned)
	}
}
