package daemon

import (
	"fmt"
	"slices"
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
	rec := overrunStopSandboxRecord(clone)
	f := newOverrunSeatGitFixture(t, rec, nil, "")
	var calls []overrunSandboxGitCall
	f.d.sandboxGitRunnerFn = func(string, session.SandboxRecord) (func(dir string, args ...string) ([]byte, error), error) {
		return func(dir string, args ...string) ([]byte, error) {
			calls = append(calls, overrunSandboxGitCall{dir: dir, args: append([]string(nil), args...)})
			switch {
			case len(args) > 0 && args[0] == "diff":
				return []byte("1\t0\tinternal/foo.go\x00"), nil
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
	if refused := sandboxRefusedCalls(*rec, calls); len(refused) != 0 {
		t.Fatalf("the size count issued calls the sandbox refuses or that ran outside the clone %q: %v", clone, refused)
	}
}

// sandboxRefusedCalls returns the whole argument list of every recorded call
// the sandbox runner refuses, or that ran outside rec's clone (gt-3ez4cf).
func sandboxRefusedCalls(rec session.SandboxRecord, calls []overrunSandboxGitCall) []string {
	var refused []string
	for _, c := range calls {
		if c.dir != rec.WorkDir || session.SandboxGitRefusal(rec, c.dir, c.args) != nil {
			refused = append(refused, fmt.Sprintf("%q", c.args))
		}
	}
	return refused
}

// TestOverrunSizeCountSandboxRunsOnlyAllowedCallsRefusesAVerb drives the
// helper's failing branch on a refused verb and an allowed call (gt-3ez4cf).
func TestOverrunSizeCountSandboxRunsOnlyAllowedCallsRefusesAVerb(t *testing.T) {
	t.Parallel()
	const clone = "/sandbox/gt/gastown/polecats/capable/gastown"
	rec := overrunStopSandboxRecord(clone)
	refused := overrunSandboxGitCall{dir: clone, args: []string{"gc"}}
	allowed := overrunSandboxGitCall{dir: clone, args: []string{"status"}}
	got := sandboxRefusedCalls(*rec, []overrunSandboxGitCall{allowed, refused})
	want := []string{fmt.Sprintf("%q", refused.args)}
	if !slices.Equal(got, want) {
		t.Fatalf("sandboxRefusedCalls = %v, want %v: only the refused verb's call", got, want)
	}
}

// A call outside the clone is flagged like a refusal (gt-3ez4cf).
func TestOverrunSizeCountSandboxRunsOnlyAllowedCallsFlagsACallOutsideTheClone(t *testing.T) {
	t.Parallel()
	rec := overrunStopSandboxRecord("/sandbox/gt/gastown/polecats/capable/gastown")
	got := sandboxRefusedCalls(*rec, []overrunSandboxGitCall{{dir: "/elsewhere", args: []string{"status"}}})
	if len(got) != 1 {
		t.Fatalf("sandboxRefusedCalls = %v, want the call outside the clone flagged", got)
	}
}
