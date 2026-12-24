package done

import (
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// relandCommit is the merged revert the rows undo, and relandSubject is its
// subject: a revert naming relandBead, the bead being submitted.
const (
	relandCommit  = "3144f334e000"
	relandSubject = "revert: the update swap stops moving trackerd (reverts bf16010ad, gt-ohe0hs)"
	relandBead    = "gt-ohe0hs"
)

// relandFake answers one undone commit's subject and ancestry. An empty subject
// leaves the subject unreadable; ancestors names the commits reported on the
// target.
func relandFake(subject string, ancestors map[string]bool) fakeRevertGit {
	var subjects map[string]string
	if subject != "" {
		subjects = map[string]string{relandCommit: subject}
	}
	return fakeRevertGit{
		subjects:      subjects,
		fakeAncestors: &fakeAncestors{ancestors: ancestors},
	}
}

// relandReport is one undone commit, enough to carry every row.
func relandReport() git.RevertReport {
	return git.RevertReport{Reverted: []git.RevertedMerge{{Commit: relandCommit, Paths: []string{"trackerd.go"}}}}
}

// TestRelandedMergesAcceptsARevertOfTheBeadMergedOnTheTarget pins row 1: a branch
// whose only undone commit is a revert merged on the target and naming the bead
// passes with no waiver, the re-landing line is printed, and git is asked
// IsAncestor(commit, target) exactly once. The call arguments pin the direction.
// Not parallel: it swaps os.Stdout to read the printed line.
//
//testpolicy:allow parallel — captures the process-wide stdout the re-landing line is printed to
func TestRelandedMergesAcceptsARevertOfTheBeadMergedOnTheTarget(t *testing.T) {
	g := relandFake(relandSubject, map[string]bool{relandCommit: true})
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatalf("temp stdout: %v", err)
	}
	old := os.Stdout
	os.Stdout = f                      //testpolicy:allow no-global-swap — the re-landing line is printed to the process's os.Stdout
	defer func() { os.Stdout = old }() //testpolicy:allow no-global-swap — restores stdout for later tests

	got, reportErr := revertedMergesReport(io.Discard, g, detected(relandReport(), nil), "origin/main", revertWaiver{bead: relandBead})
	if closeErr := f.Close(); closeErr != nil {
		t.Fatalf("close stdout: %v", closeErr)
	}
	if reportErr != nil || len(got.Reverted) != 0 {
		t.Errorf("re-landing refused or still listed: err=%v, reverted=%d", reportErr, len(got.Reverted))
	}
	out, readErr := os.ReadFile(f.Name())
	if readErr != nil {
		t.Fatalf("read stdout: %v", readErr)
	}
	want := "  re-landing " + ShortSHA(relandCommit) + " " + relandSubject + " (names " + relandBead + ")\n"
	if !strings.Contains(string(out), want) {
		t.Errorf("output does not hold the re-landing line %q:\n%s", want, out)
	}
	if wantCalls := [][2]string{{relandCommit, "origin/main"}}; !slices.Equal(g.ancestorCalls, wantCalls) {
		t.Errorf("IsAncestor calls = %q, want exactly %q", g.ancestorCalls, wantCalls)
	}
}

// TestRelandedMergesKeepsWhatIsNotARevertOfTheBeadMergedOnTheTarget pins rows
// 2-6 and 9-10: each is refused. A revert not on the target — including one
// authored on the branch — waives nothing, and ancestry is asked only after the
// subject rules pass.
func TestRelandedMergesKeepsWhatIsNotARevertOfTheBeadMergedOnTheTarget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		subject     string // "" leaves the subject unreadable
		bead        string
		ancestors   map[string]bool
		ancestorErr error
		wantCalls   [][2]string
	}{
		{"a revert not on the target (authored on the branch)", relandSubject, relandBead, nil, nil,
			[][2]string{{relandCommit, "origin/main"}}},
		{"an ancestry error", relandSubject, relandBead, map[string]bool{relandCommit: true}, errors.New("merge-base failed"),
			[][2]string{{relandCommit, "origin/main"}}},
		{"a revert naming another bead", relandSubject, "gt-other", map[string]bool{relandCommit: true}, nil, nil},
		{"a non-revert naming the bead", "add " + relandBead + " reader", relandBead, map[string]bool{relandCommit: true}, nil, nil},
		{"the bead inside a longer id", "revert: x (reverts bf16010ad, " + relandBead + "x)", relandBead, map[string]bool{relandCommit: true}, nil, nil},
		{"the bead after a longer id", "revert: x (reverts bf16010ad, x" + relandBead + ")", relandBead, map[string]bool{relandCommit: true}, nil, nil},
		{"an unreadable subject", "", relandBead, map[string]bool{relandCommit: true}, nil, nil},
		{"an empty bead", relandSubject, "", map[string]bool{relandCommit: true}, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := relandFake(tc.subject, tc.ancestors)
			g.ancestorErr = tc.ancestorErr
			if _, err := revertedMergesReport(io.Discard, g, detected(relandReport(), nil), "origin/main", revertWaiver{bead: tc.bead}); err == nil {
				t.Errorf("%s: accepted, want refused", tc.name)
			}
			if !slices.Equal(g.ancestorCalls, tc.wantCalls) {
				t.Errorf("%s: IsAncestor calls = %q, want %q", tc.name, g.ancestorCalls, tc.wantCalls)
			}
		})
	}
}

// TestRelandedMergesAcceptsGitsOwnRevertSubject pins row 7: git's `Revert "..."`
// form naming the bead on the target is a re-landing too.
func TestRelandedMergesAcceptsGitsOwnRevertSubject(t *testing.T) {
	t.Parallel()
	g := relandFake(`Revert "update: trackerd move (gt-ohe0hs)"`, map[string]bool{relandCommit: true})
	got, err := revertedMergesReport(io.Discard, g, detected(relandReport(), nil), "origin/main", revertWaiver{bead: relandBead})
	if err != nil || len(got.Reverted) != 0 {
		t.Errorf("git's own revert subject: refused or still listed: err=%v, reverted=%d", err, len(got.Reverted))
	}
}

// TestRelandedMergesRefusesOnlyTheEntriesNotRelanded pins row 8: a mixed set is
// refused, and the refusal lists only the entries that are not re-landed.
func TestRelandedMergesRefusesOnlyTheEntriesNotRelanded(t *testing.T) {
	t.Parallel()
	g := fakeRevertGit{
		subjects: map[string]string{
			"aaaaaaaaaaaa": "merged: other work",
			"bbbbbbbbbbbb": relandSubject,
		},
		fakeAncestors: &fakeAncestors{ancestors: map[string]bool{"bbbbbbbbbbbb": true}},
	}
	report := git.RevertReport{Reverted: []git.RevertedMerge{
		{Commit: "bbbbbbbbbbbb", Paths: []string{"trackerd.go"}},
		{Commit: "aaaaaaaaaaaa", Paths: []string{"keep.txt"}},
	}}
	_, err := revertedMergesReport(io.Discard, g, detected(report, nil), "origin/main", revertWaiver{bead: relandBead})
	if err == nil {
		t.Fatal("a branch that also undoes other merged work was accepted")
	}
	if !strings.Contains(err.Error(), "aaaaaaaa merged: other work") {
		t.Errorf("refusal does not list the commit that is not re-landed:\n%s", err)
	}
	if strings.Contains(err.Error(), "bbbbbbbb") || strings.Contains(err.Error(), "undoes: trackerd.go") {
		t.Errorf("refusal lists the re-landed commit:\n%s", err)
	}
}
