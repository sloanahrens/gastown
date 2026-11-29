package squashrehearsal

import (
	"errors"
	"strings"
	"testing"
)

// brokenWriter refuses every write with its error.
type brokenWriter struct{ err error }

func (w brokenWriter) Write([]byte) (int, error) { return 0, w.err }

// TestSquashRehearseReport holds Report to its exit code and line for a failed
// run, a clean run, and a clean run whose line cannot be printed.
func TestSquashRehearseReport(t *testing.T) {
	t.Parallel()
	const path = "scratch/record.jsonl"
	runErr := errors.New("squash: relation not found")
	var out, errOut strings.Builder
	if code := Report(&out, &errOut, path, runErr); code != 1 {
		t.Fatalf("failed run: code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), path) || !strings.Contains(errOut.String(), runErr.Error()) || out.Len() != 0 {
		t.Fatalf("failed run: stdout %q, stderr %q, want stderr holding the record path and error and no stdout", out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Report(&out, &errOut, path, nil); code != 0 {
		t.Fatalf("clean run: code = %d, want 0", code)
	}
	if want := "clean: record " + path + "\n"; out.String() != want || errOut.Len() != 0 {
		t.Fatalf("clean run: stdout %q, stderr %q, want stdout %q and no stderr", out.String(), errOut.String(), want)
	}
	if code := Report(brokenWriter{errors.New("broken pipe")}, &errOut, path, nil); code != 1 {
		t.Fatalf("clean run whose line cannot be printed: code = %d, want 1", code)
	}
}
