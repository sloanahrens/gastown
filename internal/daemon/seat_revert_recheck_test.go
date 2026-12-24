package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// TestSeatRevertRecheck (gt-5iig45): each row is one case. The answer is "" only
// when nothing reverted or the labeled bead names every reverted path.
func TestSeatRevertRecheck(t *testing.T) {
	t.Parallel()
	const a, b, label = "internal/old/a.go", "internal/old/b.go", "deletes-by-spec"
	const named, someOnly = "Delete internal/old/a.go and internal/old/b.go.", "Delete internal/old/a.go."
	const refusedAcross = "submitted branch reverts merged work the bead does not waive, across "
	const target = "refs/remotes/origin/main"
	both := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: "abc1234", Paths: []string{a, b}}}}
	bead := func(desc string, labels ...string) *beads.Issue {
		return &beads.Issue{Description: desc, Labels: labels}
	}
	cases := []struct {
		name   string
		report git.RevertReport
		err    error
		issue  *beads.Issue
		want   string
	}{
		{"nothing reverted", git.RevertReport{}, nil, bead(named, label), ""},
		{"labeled, names every path", both, nil, bead(named, label), ""},
		{"labeled, names some", both, nil, bead(someOnly, label), refusedAcross + "1 path(s): " + b},
		{"unlabeled, names every path", both, nil, bead(named), refusedAcross + "2 path(s): " + a + ", " + b},
		{"detection error", git.RevertReport{}, errors.New("git merge-base failed"), bead(named, label),
			"the revert check could not run, so the branch is refused: git merge-base failed"},
		{"nil issue", both, nil, nil, refusedAcross + "2 path(s): " + a + ", " + b},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := seatRevertRecheck(func() (git.RevertReport, error) { return tc.report, tc.err }, tc.issue, &fakeSeatRevertGit{}, target, func(string) {})
			if got != tc.want {
				t.Errorf("seatRevertRecheck() = %q, want %q", got, tc.want)
			}
		})
	}
}

// fakeSeatRevertGit answers subjects and ancestry from its maps (nil answers "no")
// and records each ancestry question in asked.
type fakeSeatRevertGit struct {
	subjects map[string]string
	onTarget map[string]bool
	asked    []string
}

func (f *fakeSeatRevertGit) CommitSubject(rev string) (string, error) {
	return f.subjects[rev], nil
}

func (f *fakeSeatRevertGit) IsAncestor(ancestor, descendant string) (bool, error) {
	f.asked = append(f.asked, ancestor)
	return f.onTarget[ancestor], nil
}

// TestSeatRevertRecheckRevertNote (gt-nsdfjq): the Note reaches the log and the refusal is unchanged.
func TestSeatRevertRecheckRevertNote(t *testing.T) {
	t.Parallel()
	const target = "refs/remotes/origin/main"
	const note = "the revert check was bounded to the last 2000 commits of origin/main, because the commits since this branch was cut could not be counted"
	full := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: "abc1234", Paths: []string{"internal/old/a.go"}}}}
	bounded := git.RevertReport{Reverted: full.Reverted, Note: note}
	issue := &beads.Issue{ID: "gt-b", Description: "Delete the trackerd files."}
	var logged []string
	want := seatRevertRecheck(func() (git.RevertReport, error) { return full, nil }, issue, &fakeSeatRevertGit{}, target, func(string) {})
	got := seatRevertRecheck(func() (git.RevertReport, error) { return bounded, nil }, issue, &fakeSeatRevertGit{}, target, func(n string) { logged = append(logged, n) })
	if want == "" || got != want {
		t.Errorf("seatRevertRecheck() with a Note = %q, want the full read's %q", got, want)
	}
	if len(logged) != 1 || logged[0] != note {
		t.Errorf("logged %q, want the Note once", logged)
	}
}

// TestSeatRevertRecheckRelanded (gt-dkufgx): a revert naming the labeled bead and
// on the target is re-landed; every other reverted entry is kept and judged.
func TestSeatRevertRecheckRelanded(t *testing.T) {
	t.Parallel()
	const target = "refs/remotes/origin/main"
	const commit, other = "bf16010ad", "0a1b2c3d"
	const a, b = "internal/old/a.go", "internal/old/b.go"
	const subject = "revert: undo the trackerd move (reverts bf16010ad, gt-b)"
	const refusedAcross = "submitted branch reverts merged work the bead does not waive, across "
	one := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: commit, Paths: []string{a}}}}
	mixed := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: commit, Paths: []string{a}}, {Commit: other, Paths: []string{b}}}}
	named := map[string]string{commit: subject}
	onTarget := map[string]bool{commit: true}
	bead := func(id string, labels ...string) *beads.Issue {
		return &beads.Issue{ID: id, Description: "Delete the trackerd files.", Labels: labels}
	}
	cases := []struct {
		name     string
		report   git.RevertReport
		subjects map[string]string
		onTarget map[string]bool
		issue    *beads.Issue
		want     string
		unasked  bool // no ancestry question may be asked
	}{
		{"re-landed on target, names the bead", one, named, onTarget, bead("gt-b"), "", false},
		{"not on target, authored on the branch", one, named, nil, bead("gt-b"), refusedAcross + "1 path(s): " + a, false},
		{"names another bead", one, named, onTarget, bead("gt-c"), refusedAcross + "1 path(s): " + a, true},
		{"re-landed beside a path the bead does not name", mixed,
			map[string]string{commit: subject, other: "revert: the other change"}, onTarget,
			bead("gt-b", revertwaiver.Label), refusedAcross + "1 path(s): " + b, false},
		{"nil issue", one, named, onTarget, nil, refusedAcross + "1 path(s): " + a, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := &fakeSeatRevertGit{subjects: tc.subjects, onTarget: tc.onTarget}
			got := seatRevertRecheck(func() (git.RevertReport, error) { return tc.report, nil }, tc.issue, g, target, func(string) {})
			if got != tc.want {
				t.Errorf("seatRevertRecheck() = %q, want %q", got, tc.want)
			}
			if tc.unasked && len(g.asked) > 0 {
				t.Errorf("seatRevertRecheck() asked the target about %q, want no ancestry question", g.asked)
			}
		})
	}
}
