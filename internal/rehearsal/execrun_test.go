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

// TestTailLine covers the last non-empty line, trimmed, "" for blank input, the
// cut that keeps the start of a long line, and the scrub that runs before it.
func TestTailLine(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("ab", 20) // a 40-hex Forgejo-shaped seat token
	// A long line the scrubber keeps: a lower-case slug of one-letter segments.
	// A long run of letters or digits is key-shaped, so the scrubber would
	// replace it with a marker before the cut; the slug is not.
	first := strings.Repeat("a-", 50) // 100 bytes
	mid := strings.Repeat("m-", 50)   // 100 bytes
	last := strings.Repeat("z-", 50)  // 100 bytes
	for _, tc := range []struct{ name, stderr, want string }{
		{"the last non-empty line, trimmed", "first\n  second  \n\n", "second"},
		{"empty stderr", "", ""},
		{"all blank lines", "  \n\t\n", ""},
		// The first 200 bytes, not the last: the result is the first and mid
		// runs, with no z from the line's end.
		{"a 300-byte line keeps its first 200 bytes, not its last", first + mid + last, first + mid},
		// A plain 200-byte cut splits a three-byte rune, so it backs up to 199
		// bytes: the initial A plus 66 whole euro signs.
		{"a multi-byte line is cut on a rune boundary", "A" + strings.Repeat("€", 100), "A" + strings.Repeat("€", 66)},
		{"an Authorization header's token is redacted", "Authorization: token " + token, "Authorization: [REDACTED:auth-header]"},
		{"a credential-named assignment's token is redacted", "FORGEJO_TOKEN=" + token, "FORGEJO_TOKEN=[REDACTED:assignment]"},
		// A bare 40-hex run right after the credential word "token" is key
		// material, so the scrubber replaces it instead of keeping it as a
		// commit id.
		{"a 40-hex token after the word token is redacted", "remote: invalid token " + token, "remote: invalid token [REDACTED:long-token]"},
		// The same 40-hex run with no credential word before it reads as a
		// commit id, so the scrubber keeps it. The row states that gap on
		// purpose: a change to the scrubber's rule shows up here.
		{"a bare 40-hex run with no credential word is kept", "fatal: bad object " + token, "fatal: bad object " + token},
		// The token starts before the 200-byte cut and ends past it; the scrub
		// runs first, so it is redacted whole and no token half remains.
		{"a token straddling the 200-byte cut is redacted before the cut",
			strings.Repeat("x-", 79) + "x FORGEJO_TOKEN=" + token,
			strings.Repeat("x-", 79) + "x FORGEJO_TOKEN=[REDACTED:assignment]"},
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
