package git

import (
	"slices"
	"strings"
	"testing"
)

// TestParseGrepFiles: a -z listing comes back sorted and without duplicates and
// with the rev prefix stripped, empty output is an empty list, and a record
// without the prefix is an error rather than a path left out.
func TestParseGrepFiles(t *testing.T) {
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
			if tc.wantErr != (err != nil) || (tc.wantErr && got != nil) {
				t.Fatalf("parseGrepFiles = %v, %v; want an error: %v", got, err, tc.wantErr)
			}
			if err == nil && !slices.Equal(got, tc.want) {
				t.Errorf("parseGrepFiles = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestGrepFilesAtRevRefusesBadInput: an empty rev, no needle, an empty needle,
// a needle with a newline, and a needle with a NUL are refused before git runs.
func TestGrepFilesAtRevRefusesBadInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		rev     string
		needles []string
	}{
		{"empty rev", "", []string{"needle"}},
		{"no needle", "HEAD", nil},
		{"empty needle", "HEAD", []string{""}},
		{"needle with a newline", "HEAD", []string{"a\nb"}},
		{"needle with a NUL", "HEAD", []string{"a\x00b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(nil)
			if got, err := newTestGit(t, s).GrepFilesAtRev(tc.rev, tc.needles...); err == nil || got != nil {
				t.Fatalf("GrepFilesAtRev = %v, %v; want an error and no list", got, err)
			}
			if calls := s.sent(); len(calls) != 0 {
				t.Errorf("GrepFilesAtRev ran git: %q", calls)
			}
		})
	}
}

// TestGrepFilesAtRev: two of three files hold the needle and only those two come
// back, a needle no file holds is an empty list and no error (git grep's exit
// 1), and a rev that does not resolve is an error naming the command. Each
// needle is the argument of its own -e, and the rev follows --end-of-options.
func TestGrepFilesAtRev(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		rev     string
		needles []string
		argv    string
		answer  reply
		want    []string
		wantErr bool
	}{
		{"two files hold the needle", "HEAD", []string{"needle"}, "grep -l -z -F -e needle --end-of-options HEAD", ok("HEAD:b.txt\x00HEAD:dir/a.txt\x00"), []string{"b.txt", "dir/a.txt"}, false},
		{"each needle gets its own -e", "HEAD", []string{"first", "second"}, "grep -l -z -F -e first -e second --end-of-options HEAD", ok("HEAD:c.txt\x00"), []string{"c.txt"}, false},
		{"no file holds the needle", "HEAD", []string{"absent"}, "grep -l -z -F -e absent --end-of-options HEAD", fail(1, ""), []string{}, false},
		{"rev does not resolve", "no-such-rev", []string{"needle"}, "grep -l -z -F -e needle --end-of-options no-such-rev", fail(128, "fatal: bad revision"), nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newScripted(map[string]reply{tc.argv: tc.answer})
			got, err := newTestGit(t, s).GrepFilesAtRev(tc.rev, tc.needles...)
			if !s.hasSent(tc.argv) {
				t.Fatalf("GrepFilesAtRev sent %q, want %q", s.sent(), tc.argv)
			}
			if tc.wantErr {
				if err == nil || got != nil || !strings.Contains(err.Error(), "git grep") {
					t.Fatalf("GrepFilesAtRev = %v, %v; want an error naming git grep", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GrepFilesAtRev: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("GrepFilesAtRev = %v, want %v", got, tc.want)
			}
		})
	}
}
