package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/daemon"
)

// trimReleaseRun executes the command the binary runs over findTown and returns
// its output and error.
func trimReleaseRun(findTown func() (string, error), arg string) (string, error) {
	var out bytes.Buffer
	cmd := newDaemonTrimReleaseCmd(findTown)
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{arg})
	err := cmd.Execute()
	return out.String(), err
}

// TestDaemonTrimReleaseWritesTheRequest: a good argument writes the empty file
// at the daemon's path and prints both statements, and a second write succeeds.
func TestDaemonTrimReleaseWritesTheRequest(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	findTown := func() (string, error) { return townRoot, nil }
	want := "Released the cache trim of gastown/gt-shared-cache at the daemon's next trim pass.\n" +
		"A claim that is not parked is unaffected.\n"
	for run := 1; run <= 2; run++ {
		out, err := trimReleaseRun(findTown, "gastown/gt-shared-cache")
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if out != want {
			t.Errorf("run %d output = %q, want %q", run, out, want)
		}
		info, err := os.Stat(daemon.CacheTrimUnparkPath(townRoot, "gastown", "gt-shared-cache"))
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			t.Fatalf("run %d request = %v, %v; want an empty regular file at the daemon's path", run, info, err)
		}
	}
}

// TestDaemonTrimReleaseRefusesAMalformedArgument: an argument that is not two
// DNS-1123 labels joined by one slash errors naming the form, prints nothing and
// writes nothing.
func TestDaemonTrimReleaseRefusesAMalformedArgument(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"no-slash", "a/b/c", "/b", "a/", "A/b", "a/B", "a/b_1", "a b/c", strings.Repeat("a", 64) + "/b"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			out, err := trimReleaseRun(func() (string, error) { return townRoot, nil }, arg)
			if err == nil || !strings.Contains(err.Error(), "<namespace>/<claim>") {
				t.Fatalf("error = %v, want one naming <namespace>/<claim>", err)
			}
			if code := exitCodeForError(err); code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if out != "" {
				t.Errorf("output = %q, want nothing", out)
			}
			if entries, readErr := os.ReadDir(townRoot); readErr != nil || len(entries) != 0 {
				t.Errorf("town entries after a malformed argument = %v, %v; want none", entries, readErr)
			}
		})
	}
}

// TestDaemonTrimReleaseReportsAFailedWrite: a request that cannot be written is
// an error naming its cause, and the command prints nothing.
func TestDaemonTrimReleaseReportsAFailedWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		setup    func(t *testing.T, townRoot string)
		wantText string
	}{
		{"request directory is a file", func(t *testing.T, townRoot string) {
			if err := os.WriteFile(filepath.Join(townRoot, ".runtime"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, "create the release request directory"},
		{"request path is a directory", func(t *testing.T, townRoot string) {
			if err := os.MkdirAll(daemon.CacheTrimUnparkPath(townRoot, "gastown", "gt-shared-cache"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "write the release request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			tc.setup(t, townRoot)
			out, err := trimReleaseRun(func() (string, error) { return townRoot, nil }, "gastown/gt-shared-cache")
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want one naming %q", err, tc.wantText)
			}
			if code := exitCodeForError(err); code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if out != "" {
				t.Errorf("output = %q, want nothing", out)
			}
		})
	}
}

// TestDaemonTrimReleaseReportsAFailedTownLookup: a town that cannot be found is
// an error carrying its cause, and nothing is written.
func TestDaemonTrimReleaseReportsAFailedTownLookup(t *testing.T) {
	t.Parallel()
	missing := errors.New("no town here")
	out, err := trimReleaseRun(func() (string, error) { return "", missing }, "gastown/gt-shared-cache")
	if !errors.Is(err, missing) {
		t.Fatalf("error = %v, want the lookup's cause", err)
	}
	if code := exitCodeForError(err); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if out != "" {
		t.Errorf("output = %q, want nothing", out)
	}
}
