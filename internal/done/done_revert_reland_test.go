package done

import (
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// revertOfThisBead is a revert's subject naming the bead it re-lands (gt-ohe0hs).
const revertOfThisBead = "revert: the update swap stops moving trackerd (reverts bf16010ad, gt-ohe0hs)"

// TestRelandedMergesPassesARevertNamingTheBead (rows 1, 5): no waiver, empty report, printed line.
func TestRelandedMergesPassesARevertNamingTheBead(t *testing.T) {
	t.Parallel()
	report := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: "3144f334e000", Paths: []string{"trackerd.go"}}}}
	for _, subject := range []string{revertOfThisBead, `Revert "update: trackerd move (gt-ohe0hs)"`} {
		g := fakeRevertGit{subjects: map[string]string{"3144f334e000": subject}}
		got, err := revertedMergesReport(g, detected(report, nil), "origin/main", revertWaiver{bead: "gt-ohe0hs"})
		if err != nil || len(got.Reverted) != 0 {
			t.Errorf("%q: re-landing refused or still listed: err=%v, reverted=%d", subject, err, len(got.Reverted))
		}
	}
	g := fakeRevertGit{subjects: map[string]string{"3144f334e000": revertOfThisBead}}
	want := "  re-landing 3144f334 " + revertOfThisBead + " (names gt-ohe0hs)\n"
	if got := relandingLine(g, git.RevertedMerge{Commit: "3144f334e000"}, "gt-ohe0hs"); got != want {
		t.Errorf("re-landing line = %q, want %q", got, want)
	}
}

// TestRelandedMergesRefusesWhatIsNotARevertOfTheBead (rows 2, 3, 4, 7, 8): refused.
func TestRelandedMergesRefusesWhatIsNotARevertOfTheBead(t *testing.T) {
	t.Parallel()
	report := git.RevertReport{Reverted: []git.RevertedMerge{{Commit: "3144f334e000", Paths: []string{"trackerd.go"}}}}
	cases := []struct {
		name    string
		subject string // "" leaves the subject unreadable
		bead    string
	}{
		{"a revert naming another bead", revertOfThisBead, "gt-other"},
		{"a non-revert naming the bead", "add gt-ohe0hs reader", "gt-ohe0hs"},
		{"the bead inside a longer id", "revert: x (reverts bf16010ad, gt-ohe0hsx)", "gt-ohe0hs"},
		{"the bead after a longer id", "revert: x (reverts bf16010ad, xgt-ohe0hs)", "gt-ohe0hs"},
		{"an unreadable subject", "", "gt-ohe0hs"},
		{"an empty waiver bead", revertOfThisBead, ""},
	}
	for _, tc := range cases {
		subjects := map[string]string{}
		if tc.subject != "" {
			subjects["3144f334e000"] = tc.subject
		}
		g := fakeRevertGit{subjects: subjects}
		if _, err := revertedMergesReport(g, detected(report, nil), "origin/main", revertWaiver{bead: tc.bead}); err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		}
	}
}

// TestRelandedMergesRefusesOnlyTheEntriesNotRelanded (row 6): the refusal lists only the other commit.
func TestRelandedMergesRefusesOnlyTheEntriesNotRelanded(t *testing.T) {
	t.Parallel()
	g := fakeRevertGit{subjects: map[string]string{
		"aaaaaaaaaaaa": "merged: other work",
		"bbbbbbbbbbbb": revertOfThisBead,
	}}
	report := git.RevertReport{Reverted: []git.RevertedMerge{
		{Commit: "bbbbbbbbbbbb", Paths: []string{"trackerd.go"}},
		{Commit: "aaaaaaaaaaaa", Paths: []string{"keep.txt"}},
	}}
	_, err := revertedMergesReport(g, detected(report, nil), "origin/main", revertWaiver{bead: "gt-ohe0hs"})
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

// twoLogGit holds the target's and the branch's histories; DetectRevertedMergesFrom lists the target's only, so detect never reports a branch commit.
type twoLogGit struct {
	fakeRevertGit
	targetLog, branchLog []string
}

func (g twoLogGit) detect() func() (git.RevertReport, error) {
	return func() (git.RevertReport, error) {
		var r git.RevertReport
		for _, c := range g.targetLog {
			r.Reverted = append(r.Reverted, git.RevertedMerge{Commit: c, Paths: []string{"reader.go"}})
		}
		return r, nil
	}
}

// TestRelandedMergesReadsOnlyTheTargetsHistory (rework, major): a branch-authored
// revert names its own bead but is never an entry, so it waives nothing; the same revert on the target re-lands.
func TestRelandedMergesReadsOnlyTheTargetsHistory(t *testing.T) {
	t.Parallel()
	// Case A fails if a later change feeds branch commits to relandedMerges.
	caseA := twoLogGit{fakeRevertGit: fakeRevertGit{subjects: map[string]string{
		"c000c0000000": "add reader (gt-b)", "b000b0000000": "revert: undo C (gt-b)"}},
		targetLog: []string{"c000c0000000"}, branchLog: []string{"b000b0000000"}}
	if _, err := revertedMergesReport(caseA, caseA.detect(), "origin/main", revertWaiver{bead: "gt-b"}); err == nil {
		t.Error("case A: a branch-authored revert waived the guard")
	}
	caseB := twoLogGit{fakeRevertGit: fakeRevertGit{subjects: map[string]string{
		"d000d0000000": "revert: undo C (gt-b)"}}, targetLog: []string{"d000d0000000"}}
	if _, err := revertedMergesReport(caseB, caseB.detect(), "origin/main", revertWaiver{bead: "gt-b"}); err != nil {
		t.Errorf("case B: a revert merged on the target was refused: %v", err)
	}
}
