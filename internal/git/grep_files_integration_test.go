//go:build integration

package git

import (
	"slices"
	"strings"
	"testing"
)

// grepFilesRepo commits two files holding needle and one that does not on main;
// the second also holds "-needle", a pattern that would read as an option, and
// a file named like the branch would read as a path without the "--".
func grepFilesRepo(t *testing.T) string {
	t.Helper()
	dir := initTestRepo(t)
	addedWrite(t, dir, "a.txt", "needle here\n")
	addedWrite(t, dir, "b.txt", "-needle\nneedle\n")
	addedWrite(t, dir, "c.txt", "nothing\n")
	addedWrite(t, dir, fixtureMainBranch, "revfile-hit\n")
	addedGit(t, dir, "add", "-A")
	addedGit(t, dir, "commit", "-q", "-m", "add files")
	return dir
}

// TestIntegrationGrepFilesAtRev: the two files holding a needle are exactly what
// comes back, a needle no file holds is an empty list and no error (git grep's
// exit 1), a rev that does not resolve is an error naming the command, and a
// needle beginning with "-" is matched as text, not taken as an option. A rev
// that is also a file name still reads as the rev, not the path.
func TestIntegrationGrepFilesAtRev(t *testing.T) {
	t.Parallel()
	g := NewGit(grepFilesRepo(t))
	cases := []struct {
		name, rev, needle string
		want              []string
		wantErr           bool
	}{
		{"two files hold the needle", fixtureMainBranch, "needle", []string{"a.txt", "b.txt"}, false},
		{"no file holds the needle", fixtureMainBranch, "absent", []string{}, false},
		{"rev does not resolve", "no-such-rev", "needle", nil, true},
		{"needle beginning with - is text", fixtureMainBranch, "-needle", []string{"b.txt"}, false},
		{"rev is also a file name", fixtureMainBranch, "revfile-hit", []string{fixtureMainBranch}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := g.GrepFilesAtRev(tc.rev, tc.needle)
			if (err != nil) != tc.wantErr || (err == nil && !slices.Equal(got, tc.want)) {
				t.Fatalf("GrepFilesAtRev(%q, %q) = %v, %v; want %v, wantErr %v", tc.rev, tc.needle, got, err, tc.want, tc.wantErr)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "git grep") {
				t.Errorf("error %q does not name git grep", err)
			}
		})
	}
}
