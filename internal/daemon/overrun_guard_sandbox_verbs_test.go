package daemon

import (
	"testing"

	"github.com/steveyegge/gastown/internal/session"
)

// TestOverrunSizeCountSandboxRunsOnlyAllowedCalls records every git argument
// list the overrun guard's size count issues through a sandbox seat's handle,
// so the bead that follows can hold each one to session.SandboxGitRefusal: a
// verb AddedLinesSince adds later must be allowed, or it silently turns the
// size tripwire off for every sandbox seat (gt-6q3coq).
func TestOverrunSizeCountSandboxRunsOnlyAllowedCalls(t *testing.T) {
	t.Parallel()
	const clone = "/sandbox/gt/gastown/polecats/capable/gastown"
	f := newOverrunSeatGitFixture(t, overrunStopSandboxRecord(clone), nil, "")
	var calls []overrunSandboxGitCall
	f.d.sandboxGitRunnerFn = func(string, session.SandboxRecord) (func(dir string, args ...string) ([]byte, error), error) {
		return func(dir string, args ...string) ([]byte, error) {
			calls = append(calls, overrunSandboxGitCall{dir: dir, args: append([]string(nil), args...)})
			switch {
			case len(args) > 0 && args[0] == "diff":
				return []byte("1\t0\tinternal/foo.go\n"), nil
			case len(args) > 0 && args[0] == "--literal-pathspecs":
				return []byte("scratch/notes.txt\x001\n"), nil
			}
			// The untracked listing: one path, so the grep batch runs.
			return []byte("scratch/notes.txt\x00"), nil
		}, nil
	}

	if _, err := f.d.overrunProdSeams().addedLines(stopSeat); err != nil {
		t.Fatalf("addedLines: %v", err)
	}
	if len(calls) < 3 {
		t.Fatalf("recorded in-sandbox git calls = %d %v, want at least 3: the tracked diff, the untracked listing and the grep batch", len(calls), calls)
	}
}
