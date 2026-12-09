package git

import (
	"slices"
	"strings"
	"testing"
)

// TestGrepFilesAtRevParse: a -z listing comes back sorted and without duplicates
// with the rev prefix stripped, empty output is an empty list, and a record
// without the prefix is an error, never a path left out.
func TestGrepFilesAtRevParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, out string
		want      []string
		wantErr   bool
	}{
		{"sorted and de-duplicated", "HEAD:b.txt\x00HEAD:a.txt\x00HEAD:b.txt\x00", []string{"a.txt", "b.txt"}, false},
		{"empty output", "", []string{}, false},
		{"record without the prefix", "HEAD:a.txt\x00other.txt\x00", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseGrepFiles([]byte(tc.out), "HEAD")
			if (err != nil) != tc.wantErr || (err == nil && !slices.Equal(got, tc.want)) {
				t.Fatalf("parseGrepFiles = %v, %v; want %v, wantErr %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestGrepFilesAtRevRefusesBadInput: an empty rev, a rev beginning with "-", no
// needle, an empty needle, and a needle holding a newline or NUL are each
// refused before git runs.
func TestGrepFilesAtRevRefusesBadInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		rev     string
		needles []string
	}{
		{"empty rev", "", []string{"needle"}},
		{"rev begins with -", "-rev", []string{"needle"}},
		{"no needle", "HEAD", nil},
		{"empty needle", "HEAD", []string{""}},
		{"needle with a newline", "HEAD", []string{"a\nb"}},
		{"needle with a NUL", "HEAD", []string{"a\x00b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(nil)
			got, err := newTestGit(t, s).GrepFilesAtRev(tc.rev, tc.needles...)
			if err == nil || got != nil {
				t.Fatalf("GrepFilesAtRev = %v, %v; want an error and no list", got, err)
			}
			if calls := s.sent(); len(calls) != 0 {
				t.Errorf("GrepFilesAtRev ran git: %q", calls)
			}
		})
	}
}

// TestGrepFilesAtRevArgv pins the exact argv: each needle is the argument of
// its own -e, and the rev is followed by "--" so a rev that is also a path is
// never read as one.
func TestGrepFilesAtRevArgv(t *testing.T) {
	t.Parallel()
	const call = "grep -l -z -F -e needle -e other HEAD --"
	s := newScripted(map[string]reply{call: ok("HEAD:b.txt\x00HEAD:a.txt\x00")})
	got, err := newTestGit(t, s).GrepFilesAtRev("HEAD", "needle", "other")
	if err != nil {
		t.Fatalf("GrepFilesAtRev: %v", err)
	}
	if calls := s.sent(); !slices.Equal(calls, []string{call}) {
		t.Errorf("GrepFilesAtRev ran %q, want exactly %q", calls, call)
	}
	if want := []string{"a.txt", "b.txt"}; !slices.Equal(got, want) {
		t.Errorf("GrepFilesAtRev = %v, want %v", got, want)
	}
}

// TestGrepFilesAtRevFail drives the branch that wraps a git grep failure other
// than no match; the real git behavior is the integration test's.
func TestGrepFilesAtRevFail(t *testing.T) {
	t.Parallel()
	s := newScripted(map[string]reply{"grep -l -z -F -e needle HEAD --": fail(128, "fatal: bad revision")})
	got, err := newTestGit(t, s).GrepFilesAtRev("HEAD", "needle")
	if err == nil || got != nil {
		t.Fatalf("GrepFilesAtRev = %v, %v; want an error and no list", got, err)
	}
	if !strings.Contains(err.Error(), "git grep -l -z -F") {
		t.Errorf("error %q does not name git grep -l -z -F", err)
	}
	s.noUnscripted(t)
}
