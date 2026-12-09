package rehearsal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestRehearsalExecRunRefusesWithoutProcess drives the refusal branches that
// start no process: an empty argv, and a program that is not on PATH, which
// fails to resolve before anything runs. The real exit-status path is in the
// integration tier.
func TestRehearsalExecRunRefusesWithoutProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		argv   []string
		wantIn string
		notIn  string
	}{
		{name: "empty argv", argv: nil, wantIn: "empty argv"},
		{
			name:   "program not on PATH names its first two words",
			argv:   []string{"no-such-rehearsal-program", "subcommand", "--token=sekret"},
			wantIn: "run no-such-rehearsal-program subcommand",
			notIn:  "sekret",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := ExecRun(context.Background(), tc.argv)
			if err == nil {
				t.Fatalf("ExecRun(%q) = %q, want an error", tc.argv, out)
			}
			if out != nil {
				t.Errorf("ExecRun output on error = %q, want nil", out)
			}
			if !strings.Contains(err.Error(), tc.wantIn) {
				t.Errorf("ExecRun error = %q, want it to name %q", err, tc.wantIn)
			}
			if tc.notIn != "" && strings.Contains(err.Error(), tc.notIn) {
				t.Errorf("ExecRun error = %q, want no argv past the second word (%q)", err, tc.notIn)
			}
			var runErr *RunError
			if errors.As(err, &runErr) {
				t.Errorf("ExecRun error = %T, want a plain error: no process started", err)
			}
		})
	}
}

// TestTailLine covers the last non-empty line, trimmed, "" for blank input, and the rune-safe cut.
func TestTailLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stderr, want string }{
		{"the last non-empty line, trimmed", "first\n  second  \n\n", "second"},
		{"empty stderr", "", ""},
		{"all blank lines", "  \n\t\n", ""},
		// 100 three-byte runes: a plain 200-byte cut splits one, so the tail keeps 66 whole runes.
		{"a 300-byte line is cut to 200 bytes on a rune boundary", strings.Repeat("€", 100) + "\n", strings.Repeat("€", 66)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tailLine([]byte(tc.stderr)); got != tc.want {
				t.Errorf("tailLine(%q) = %q, want %q", tc.stderr, got, tc.want)
			}
		})
	}
}

// TestBdDirectory splits the rig directory off a bd -C argv; any other argv
// comes back unchanged with an empty dir, so ExecRun runs it where it always ran.
func TestBdDirectory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		argv     []string
		wantDir  string
		wantRest []string
	}{
		{name: "bd -C names the rig directory", argv: []string{"bd", "-C", "rehearsal", "create"}, wantDir: "rehearsal", wantRest: []string{"bd", "create"}},
		{name: "bd without -C is unchanged", argv: []string{"bd", "show"}, wantRest: []string{"bd", "show"}},
		{name: "another program with -C is unchanged", argv: []string{"gt", "-C", "x"}, wantRest: []string{"gt", "-C", "x"}},
		{name: "a trailing bd -C has no directory", argv: []string{"bd", "-C"}, wantRest: []string{"bd", "-C"}},
		{name: "bd -C with an empty directory is unchanged", argv: []string{"bd", "-C", "", "create"}, wantRest: []string{"bd", "-C", "", "create"}},
		{name: "an empty argv is unchanged", argv: nil, wantRest: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, rest := bdDirectory(tc.argv)
			if dir != tc.wantDir {
				t.Errorf("bdDirectory(%q) dir = %q, want %q", tc.argv, dir, tc.wantDir)
			}
			if !slices.Equal(rest, tc.wantRest) {
				t.Errorf("bdDirectory(%q) argv = %q, want %q", tc.argv, rest, tc.wantRest)
			}
		})
	}
}
