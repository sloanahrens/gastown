package done

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/land"
)

// TestRejectedAttemptsFromNotes pins what the guard reads out of a bead's
// notes: the branch, MR id and one-line reason of each rejection.
func TestRejectedAttemptsFromNotes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		notes string
		want  []rejectedAttempt
	}{
		{
			name:  "no notes",
			notes: "",
			want:  nil,
		},
		{
			name:  "notes without a rejection",
			notes: "Found the flake: a leaked env var.\nBranch: polecat/zircon/gt-other",
			want:  nil,
		},
		{
			name: "single rejection",
			notes: `MERGE REJECTION (attempt 1): lint - docs-lint finding unaddressed
Branch: polecat/topaz/gt-glfh+mudjlvex
Target: main
MR: gt-wisp-v8j9`,
			want: []rejectedAttempt{{
				branch:  "polecat/topaz/gt-glfh+mudjlvex",
				mrID:    "gt-wisp-v8j9",
				summary: "(attempt 1): lint - docs-lint finding unaddressed",
				kind:    "lint",
			}},
		},
		{
			name: "each rejection contributes its own attempt",
			notes: `MERGE REJECTION (attempt 1): build - go build failed
Branch: polecat/a/gt-one+s1
Target: main
MR: gt-wisp-1
MERGE REJECTION (attempt 2): tests - gate red
Branch: polecat/b/gt-one+s2
Target: main
MR: gt-wisp-2`,
			want: []rejectedAttempt{
				{branch: "polecat/a/gt-one+s1", mrID: "gt-wisp-1", summary: "(attempt 1): build - go build failed", kind: "build"},
				{branch: "polecat/b/gt-one+s2", mrID: "gt-wisp-2", summary: "(attempt 2): tests - gate red", kind: "tests"},
			},
		},
		{
			name: "the same MR recorded twice is one attempt",
			notes: `MERGE REJECTION (attempt 1): tests - gate red
Branch: polecat/zircon/gt-test
Target: main
MR: gt-wisp-1
MERGE REJECTION (attempt 1): tests - gate red
Branch: polecat/zircon/gt-test
Target: main
MR: gt-wisp-1`,
			want: []rejectedAttempt{{
				branch:  "polecat/zircon/gt-test",
				mrID:    "gt-wisp-1",
				summary: "(attempt 1): tests - gate red",
				kind:    "tests",
			}},
		},
		{
			name: "a later Branch: or MR: line in appended prose is not a rejection",
			notes: `MERGE REJECTION (attempt 1): tests - gate red
Branch: polecat/zircon/gt-test
Target: main
MR: gt-wisp-1
Cleanup: witness reclaimed the sandbox
Branch: polecat/zircon/gt-unrelated
MR: gt-wisp-999`,
			want: []rejectedAttempt{{
				branch:  "polecat/zircon/gt-test",
				mrID:    "gt-wisp-1",
				summary: "(attempt 1): tests - gate red",
				kind:    "tests",
			}},
		},
		{
			name: "refs/heads/ prefix and surrounding quotes are normalized away",
			notes: `MERGE REJECTION (attempt 1): tests - gate red
Branch: "refs/heads/polecat/zircon/gt-test"
Target: main
MR: "gt-wisp-1"`,
			want: []rejectedAttempt{{
				branch:  "polecat/zircon/gt-test",
				mrID:    "gt-wisp-1",
				summary: "(attempt 1): tests - gate red",
				kind:    "tests",
			}},
		},
		{
			name:  "a rejection naming no MR cannot be checked against",
			notes: "MERGE REJECTION (attempt 1): lint - unaddressed\nBranch: polecat/zircon/gt-test",
			want:  nil,
		},
		{
			name:  "the target tip a gate rejection recorded is read",
			notes: rejectionNoteAt("gate", "abc123"),
			want: []rejectedAttempt{{
				branch:    rejectedBranch,
				mrID:      "gt-wisp-v8j9",
				summary:   "(attempt 1): gate - gate refused the merged tree",
				kind:      "gate",
				targetTip: "abc123",
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := distinctAttempts(rejectionBlocksFromNotes(tc.notes))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("distinctAttempts = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// fakeReworkGit is the guard's view of a clone as a table: HEAD's sha and the
// patch-id each tip carries against the target. A tip with no entry is one the
// clone does not hold, so MergeBase fails on it as real git does. Patch-id
// itself (base-invariant, whitespace-sensitive) is git's to get right; the
// integration test runs these scenarios against real repositories.
type fakeReworkGit struct {
	head     string
	patchIDs map[string]string // tip sha -> patch-id against the target
	// targetTip is what the target ref resolves to now; empty is a target the
	// clone cannot read.
	targetTip string
}

func (g fakeReworkGit) Rev(ref string) (string, error) {
	switch {
	case ref == "HEAD" && g.head != "":
		return g.head, nil
	case ref == "origin/main" && g.targetTip != "":
		return g.targetTip, nil
	}
	return "", fmt.Errorf("fatal: ambiguous argument %q", ref)
}

func (g fakeReworkGit) MergeBase(target, sha string) (string, error) {
	if _, ok := g.patchIDs[sha]; !ok {
		return "", fmt.Errorf("fatal: Not a valid commit name %s", sha)
	}
	return "base-of-" + sha, nil
}

func (g fakeReworkGit) PatchIDVerbatim(base, head string) (string, error) {
	return g.patchIDs[head], nil
}

const (
	rejectedBranch = "polecat/zircon/gt-test"
	rejectedTip    = "rejected-tip"
	rejectedDiff   = "patch-rejected"
)

// reworkWith is a clone whose HEAD carries diff, next to the rejected tip.
func reworkWith(diff string) fakeReworkGit {
	return fakeReworkGit{head: "rework-tip", patchIDs: map[string]string{
		rejectedTip:  rejectedDiff,
		"rework-tip": diff,
	}}
}

// rejectionNotes is the refinery's rejection record for one attempt: the format
// deadWorkerRecoveryRequest writes into the source bead's notes.
func rejectionNotes(branch, mrID string) string {
	return "MERGE REJECTION (attempt 1): lint - docs-lint finding unaddressed\n" +
		"Branch: " + branch + "\nTarget: main\nMR: " + mrID + "\n"
}

// tipsOf is the MR-bead side of the check in tests: the commit_sha each MR
// recorded when it was submitted.
func tipsOf(m map[string]string) func(string) (string, bool) {
	return func(mrID string) (string, bool) {
		sha, ok := m[mrID]
		return sha, ok
	}
}

// The tip the rejected MR recorded, never the branch ref: gt done pushes the
// branch on every submit, so the ref is this attempt's own content by the time
// the guard runs.
var rejectedMR = tipsOf(map[string]string{"gt-wisp-v8j9": rejectedTip})

// TestReportUnchangedSinceRejection_RefusesTheRejectedDiff is gt-0jzd5: a
// rework whose diff is the rejected one is refused whatever produced it — no
// commit at all, a rebase onto a newer target, or the same change on a fresh
// branch.
func TestReportUnchangedSinceRejection_RefusesTheRejectedDiff(t *testing.T) {
	t.Parallel()
	for name, g := range map[string]fakeReworkGit{
		"no commit since the rejection": {head: rejectedTip, patchIDs: map[string]string{rejectedTip: rejectedDiff}},
		"a rebase or a new branch":      reworkWith(rejectedDiff),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := reportUnchangedSinceRejection(g, rejectionNotes(rejectedBranch, "gt-wisp-v8j9"), "gt-0jzd5", "origin/main", rejectedMR, nil)
			if err == nil {
				t.Fatal("the rejected diff was accepted")
			}
			if !strings.Contains(err.Error(), "no change since the rejection: address the findings first") {
				t.Errorf("refusal does not name the reason: %v", err)
			}
			if !strings.Contains(err.Error(), "gt-wisp-v8j9") {
				t.Errorf("refusal does not name the rejected MR: %v", err)
			}
		})
	}
}

// TestReportUnchangedSinceRejection_AllowsAChangedDiff is the control: any
// change to the content, a whitespace-only fix included (gt-2colr), submits.
func TestReportUnchangedSinceRejection_AllowsAChangedDiff(t *testing.T) {
	t.Parallel()
	if err := reportUnchangedSinceRejection(reworkWith("patch-fixed"), rejectionNotes(rejectedBranch, "gt-wisp-v8j9"), "gt-0jzd5", "origin/main", rejectedMR, nil); err != nil {
		t.Fatalf("a rework that changed the content was refused: %v", err)
	}
}

// TestReportUnchangedSinceRejection_PassesWhatItCannotJudge covers every input
// that is no evidence of an unchanged diff: refusing on one strands a polecat
// with no way to clear the guard.
func TestReportUnchangedSinceRejection_PassesWhatItCannotJudge(t *testing.T) {
	t.Parallel()
	unchanged := reworkWith(rejectedDiff)
	unchanged.patchIDs["other-tip"] = "patch-other"
	cases := []struct {
		name  string
		g     fakeReworkGit
		notes string
		tips  func(string) (string, bool)
	}{
		{"notes without a rejection", unchanged, "Findings: look at the do_flush helper.\n", tipsOf(nil)},
		{"a rejection of other content", unchanged, rejectionNotes("polecat/zircon/gt-other+s1", "gt-wisp-1"), tipsOf(map[string]string{"gt-wisp-1": "other-tip"})},
		{"no record of the MR", unchanged, rejectionNotes(rejectedBranch, "gt-wisp-v8j9"), tipsOf(nil)},
		{"a record with no sha", unchanged, rejectionNotes(rejectedBranch, "gt-wisp-v8j9"), tipsOf(map[string]string{"gt-wisp-v8j9": ""})},
		{"a tip that is not an object in this clone", unchanged, rejectionNotes(rejectedBranch, "gt-wisp-v8j9"), tipsOf(map[string]string{"gt-wisp-v8j9": "0000000000000000000000000000000000000001"})},
		{"HEAD does not resolve", fakeReworkGit{patchIDs: unchanged.patchIDs}, rejectionNotes(rejectedBranch, "gt-wisp-v8j9"), rejectedMR},
		{"an unknown Land Head:", unchanged, landRejection("gate", "1111111111111111111111111111111111111111"), tipsOf(nil)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := reportUnchangedSinceRejection(tc.g, tc.notes, "gt-0jzd5", "origin/main", tc.tips, nil); err != nil {
				t.Fatalf("the guard refused input it cannot judge: %v", err)
			}
		})
	}
}

// landRejection is the note Land() writes on the work bead: the rejected tip on
// a Head: line and the work bead (not an MR wisp) on the MR: line.
func landRejection(kind, head string) string {
	return land.FormatRejectionNote(land.RejectionNote{
		Kind: kind, Reason: "rejected", Branch: rejectedBranch, Target: "main", MR: "gt-0jzd5", Head: head,
	})
}

// TestReportUnchangedSinceRejection_ReadsLandsHeadLine: the guard takes the tip
// from Head: directly, so an unchanged resubmission after a Land rejection is
// refused with no MR record to look up (ADR 0004).
func TestReportUnchangedSinceRejection_ReadsLandsHeadLine(t *testing.T) {
	t.Parallel()
	notes := landRejection("gate", rejectedTip)
	noMRs := tipsOf(map[string]string{})
	if err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), notes, "gt-0jzd5", "origin/main", noMRs, nil); err == nil {
		t.Fatal("an unchanged resubmission after a Land rejection was accepted")
	}
	if err := reportUnchangedSinceRejection(reworkWith("patch-fixed"), notes, "gt-0jzd5", "origin/main", noMRs, nil); err != nil {
		t.Fatalf("a changed resubmission was refused: %v", err)
	}
}

// A rejection the diff did not cause is not a reason to refuse the same diff
// (gt-ol9r8): the change-set is identical and correct, and nothing in it can be
// edited to answer a push that did not land or a bead-state refusal. Only the
// classes that judge the content (gate, review, tests, ...) and an unclassified
// rejection keep the refusal.
func TestReportUnchangedSinceRejection_OnlyDiffCausedKindsRefuse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind   string
		refuse bool
	}{
		{"gate", true},
		{"review", true},
		{"tests", true},
		{"editorial", true},
		{"", true},
		{"some_future_kind", true},
		{"conflict", false},
		{"not_pushed", false},
		{"empty", false},
		{"policy", false},
	}
	for _, tc := range cases {
		t.Run("kind="+tc.kind, func(t *testing.T) {
			t.Parallel()
			err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), landRejection(tc.kind, rejectedTip), "gt-0jzd5", "origin/main", tipsOf(nil), nil)
			if tc.refuse && err == nil {
				t.Fatalf("an unchanged resubmission after a %q rejection was accepted", tc.kind)
			}
			if !tc.refuse && err != nil {
				t.Fatalf("an unchanged resubmission after a %q rejection, which the diff did not cause, was refused: %v", tc.kind, err)
			}
		})
	}
}

// Each attempt is judged on its own class: a diff-caused rejection of this
// exact diff still refuses when a later attempt was rejected for a reason the
// diff did not cause.
func TestReportUnchangedSinceRejection_EarlierDiffCausedRejectionStillRefuses(t *testing.T) {
	t.Parallel()
	notes := land.FormatRejectionNote(land.RejectionNote{
		Attempt: 1, Kind: "gate", Reason: "gate red", Branch: rejectedBranch, Target: "main",
		MR: "gt-0jzd5", Head: rejectedTip,
	}) + "\n" + land.FormatRejectionNote(land.RejectionNote{
		Attempt: 2, Kind: "not_pushed", Reason: "head not on origin", Branch: rejectedBranch, Target: "main",
		MR: "gt-0jzd5", Head: "1111111111111111111111111111111111111111",
	})
	if err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), notes, "gt-0jzd5", "origin/main", tipsOf(nil), nil); err == nil {
		t.Fatal("a later non-diff rejection lifted the refusal for an earlier gate rejection of the same diff")
	}
}

func TestRejectionKindFromSummary(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"(attempt 1): gate - gate failed on the merged tree": "gate",
		"(attempt 2): Not_Pushed - head not on origin":       "not_pushed",
		"(attempt 1): lint - docs - lint":                    "lint",
		"(attempt 1): gate failed on the merged tree":        "",
		"(attempt 1): head is not reachable - tip abc":       "",
		"(attempt 1): ":     "",
		"no attempt header": "",
	}
	for summary, want := range cases {
		if got := rejectionKindFromSummary(summary); got != want {
			t.Errorf("rejectionKindFromSummary(%q) = %q, want %q", summary, got, want)
		}
	}
}

// rejectionNoteAt is the note Land() writes for a refusal of the given class
// whose merged tree was built on targetTip, through the same formatter.
func rejectionNoteAt(kind, targetTip string) string {
	return land.FormatRejectionNote(land.RejectionNote{
		Attempt: 1, Kind: kind, Reason: kind + " refused the merged tree", Branch: rejectedBranch,
		Target: "main", MR: "gt-wisp-v8j9", TargetTip: targetTip,
	})
}

// TestRejectionUnchanged_GateRejectionLiftsOnMovedTarget: an identical diff that
// a gate rejected is resubmittable once the target has moved past the tip the
// gate ran on, because the gate judges the merged tree (gt-xzu8hp). Every other
// shape of the same diff still refuses.
func TestRejectionUnchanged_GateRejectionLiftsOnMovedTarget(t *testing.T) {
	t.Parallel()
	const recorded, moved = "target-then", "target-now"
	cases := []struct {
		name   string
		notes  string
		target string
		refuse bool
	}{
		{"gate rejection, target moved", rejectionNoteAt("gate", recorded), moved, false},
		{"gate rejection, target not moved", rejectionNoteAt("gate", recorded), recorded, true},
		{"gate rejection with no recorded target tip, target moved", rejectionNoteAt("gate", ""), moved, true},
		{"review rejection, target moved", rejectionNoteAt("review", recorded), moved, true},
		{"review rejection, target not moved", rejectionNoteAt("review", recorded), recorded, true},
		{"a later review of the same MR, target moved", rejectionNoteAt("gate", recorded) + "\n" + rejectionNoteAt("review", recorded), moved, true},
		{"a review of the same MR, then a later gate of it, target moved", rejectionNoteAt("review", recorded) + "\n" + rejectionNoteAt("gate", recorded), moved, true},
		// A later rejection of other content says nothing about this diff, so it
		// does not stop the gate's lift (the lift keys on the block that names it).
		{"a gate of the same MR, then a later review of another diff, target moved", rejectionNoteAt("gate", recorded) + "\n" +
			"MERGE REJECTION (attempt 2): review - review refused\nBranch: polecat/zircon/gt-other\nTarget: main\nMR: gt-wisp-2\n", moved, false},
		{"a gate of the same MR, then a later conflict that names no content, target moved", rejectionNoteAt("gate", recorded) + "\n" +
			"MERGE REJECTION (attempt 2): conflict - rebase conflict\nBranch: polecat/zircon/gt-test\nTarget: main\n", moved, false},
		{"a gate of the same MR, then a later conflict that names no content, target not moved", rejectionNoteAt("gate", recorded) + "\n" +
			"MERGE REJECTION (attempt 2): conflict - rebase conflict\nBranch: polecat/zircon/gt-test\nTarget: main\n", recorded, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := reworkWith(rejectedDiff)
			g.targetTip = tc.target
			err := reportUnchangedSinceRejection(g, tc.notes, "gt-0jzd5", "origin/main", rejectedMR, nil)
			if !tc.refuse {
				if err != nil {
					t.Fatalf("an identical diff rejected by a gate was refused after the target moved: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "no change since the rejection") {
				t.Fatalf("an identical diff was not refused: %v", err)
			}
		})
	}
}

// TestReportUnchangedSinceRejection_GateRefusalAsksForAGreenGate: a gate refused
// this diff, so the refusal tells the agent to make the gate pass, not to
// address findings that a gate run never produced.
func TestReportUnchangedSinceRejection_GateRefusalAsksForAGreenGate(t *testing.T) {
	t.Parallel()
	const recorded = "target-then"
	g := reworkWith(rejectedDiff)
	g.targetTip = recorded
	err := reportUnchangedSinceRejection(g, rejectionNoteAt("gate", recorded), "gt-0jzd5", "origin/main", rejectedMR, nil)
	if err == nil {
		t.Fatal("an identical diff a gate rejected was accepted with the target where the gate ran")
	}
	if !strings.Contains(err.Error(), "make the gate pass first") {
		t.Errorf("gate refusal does not ask for a green gate: %v", err)
	}
	if strings.Contains(err.Error(), "address the findings") {
		t.Errorf("gate refusal asks to address findings: %v", err)
	}
}

// TestRejectionUnchanged_UnreadableTargetRefuses: when the lift could apply but
// the target cannot be read, the guard returns an error and never an allow.
func TestRejectionUnchanged_UnreadableTargetRefuses(t *testing.T) {
	t.Parallel()
	g := reworkWith(rejectedDiff) // targetTip empty: origin/main does not resolve
	err := reportUnchangedSinceRejection(g, rejectionNoteAt("gate", "target-then"), "gt-0jzd5", "origin/main", rejectedMR, nil)
	if err == nil {
		t.Fatal("an unreadable target let an identical diff through")
	}
	if !strings.Contains(err.Error(), "could not read origin/main") {
		t.Errorf("refusal does not name the unreadable target: %v", err)
	}
}

// reviewRejection is the note a review rejection writes: the rejected head and
// the findings it refused.
func reviewRejection(attempt int, head string, findings []land.Finding) string {
	return land.FormatRejectionNote(land.RejectionNote{
		Attempt: attempt, Kind: "review", Reason: "om requested changes", Branch: rejectedBranch,
		Target: "main", MR: "gt-wisp-v8j9", Head: head, Findings: findings,
	})
}

// TestUnchangedRejection_SettledReviewRejectionPasses: an identical head after a
// review rejection passes once every finding it recorded is settled (gt-2ci4n4).
// A rework whose only answer is a rebuttal then submits.
func TestUnchangedRejection_SettledReviewRejectionPasses(t *testing.T) {
	t.Parallel()
	notes := reviewRejection(1, rejectedTip, []land.Finding{
		{ID: "f-1", Severity: "major", Path: "a.go", Line: 3},
		{ID: "f-2", Severity: "info", Path: "b.go", Line: 9},
	})
	settled := func(string) bool { return true }
	if err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), notes, "gt-2ci4n4", "origin/main", rejectedMR, settled); err != nil {
		t.Fatalf("an identical head with every review finding settled was refused: %v", err)
	}
}

// TestUnchangedRejection_UnsettledReviewRejectionRefuses: an unanswered id, a
// rejection that lists no id, a gate rejection, and no settled callback (nil
// keeps the refusal) each leave the identical head refused.
func TestUnchangedRejection_UnsettledReviewRejectionRefuses(t *testing.T) {
	t.Parallel()
	findings := []land.Finding{
		{ID: "f-1", Severity: "major", Path: "a.go", Line: 3},
		{ID: "f-2", Severity: "info", Path: "b.go", Line: 9},
	}
	always := func(string) bool { return true }
	cases := []struct {
		name    string
		notes   string
		settled func(string) bool
	}{
		{"one finding not settled", reviewRejection(1, rejectedTip, findings), func(id string) bool { return id == "f-1" }},
		{"the rejection lists no finding id", reviewRejection(1, rejectedTip, nil), always},
		{"a gate rejection is not review", rejectionNoteAt("gate", ""), always},
		{"no settled callback", reviewRejection(1, rejectedTip, findings), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), tc.notes, "gt-2ci4n4", "origin/main", rejectedMR, tc.settled)
			if err == nil || !strings.Contains(err.Error(), "no change since the rejection") {
				t.Fatalf("an identical head with an unanswered review rejection was not refused: %v", err)
			}
		})
	}
}

// TestUnchangedRejection_SecondRejectionOfSameContentRefuses: a second review
// rejection of the same content means the reviewer already weighed the answers,
// so even fully settled findings no longer lift the refusal.
func TestUnchangedRejection_SecondRejectionOfSameContentRefuses(t *testing.T) {
	t.Parallel()
	notes := reviewRejection(1, rejectedTip, []land.Finding{{ID: "f-1", Severity: "major", Path: "a.go", Line: 3}}) +
		"\n" + reviewRejection(2, rejectedTip, []land.Finding{{ID: "f-2", Severity: "minor", Path: "c.go", Line: 7}})
	settled := func(string) bool { return true }
	err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), notes, "gt-2ci4n4", "origin/main", rejectedMR, settled)
	if err == nil || !strings.Contains(err.Error(), "no change since the rejection") {
		t.Fatalf("an identical head after a second review rejection was not refused: %v", err)
	}
}

// TestUnchangedRejection_UnreadableFindingLineRefuses: a "- id:" line the guard
// cannot read is not one the settled check can cover, so a block holding one
// stays refused even when every id it can read is settled (gt-2ci4n4). The
// empty id writes the unreadable line; f-2 is readable and settled.
func TestUnchangedRejection_UnreadableFindingLineRefuses(t *testing.T) {
	t.Parallel()
	notes := reviewRejection(1, rejectedTip, []land.Finding{
		{ID: "", Severity: "major", Path: "a.go", Line: 3},
		{ID: "f-2", Severity: "info", Path: "b.go", Line: 9},
	})
	settled := func(string) bool { return true }
	err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), notes, "gt-2ci4n4", "origin/main", rejectedMR, settled)
	if err == nil || !strings.Contains(err.Error(), "no change since the rejection") {
		t.Fatalf("an identical head with an unreadable finding line was not refused: %v", err)
	}
}

// fakeCommentsClient answers Comments; a non-nil err fails it.
type fakeCommentsClient struct {
	beads.Client
	comments []beads.Comment
	err      error
	read     bool
}

func (f *fakeCommentsClient) Comments(string) ([]beads.Comment, error) {
	f.read = true
	return f.comments, f.err
}

// TestUnchangedRejection_SettledByBeadComments: an identical head submits when
// the bead answers every finding with the overseer's REBUTTAL:, and stays
// refused for a seat's own answer, a failed comment read or unreadable operator
// settings; notes with no rejection read no comments. The refusal asks the seat
// for help (gt-bj73dv).
func TestUnchangedRejection_SettledByBeadComments(t *testing.T) {
	t.Parallel()
	findings := []land.Finding{{ID: "f-1", Severity: "major", Path: "a.go", Line: 3}, {ID: "f-2", Severity: "info", Path: "b.go", Line: 9}}
	rejected := reviewRejection(1, rejectedTip, findings)
	overseer := &fakeCommentsClient{comments: []beads.Comment{{Author: "town/crew/overseer", Text: "REBUTTAL: f-1 — held here"}, {Author: "town/crew/overseer", Text: "REBUTTAL: f-2 — checked"}}}
	seat := &fakeCommentsClient{comments: []beads.Comment{{Author: "gastown/polecats/emerald", Text: "REBUTTAL: f-1"}}}
	failing := &fakeCommentsClient{err: errors.New("bd unavailable")}
	badTown := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(config.TownSettingsPath(badTown)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.TownSettingsPath(badTown), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		notes   string
		bd      *fakeCommentsClient
		town    string
		refused bool
		read    bool
	}{
		{"every id rebutted by the overseer", rejected, overseer, "", false, true},
		{"a seat's own rebuttal", reviewRejection(1, rejectedTip, findings[:1]), seat, "", true, true},
		{"a failed comment read", reviewRejection(1, rejectedTip, findings[:1]), failing, "", true, true},
		{"an unreadable operator setting", rejected, &fakeCommentsClient{comments: overseer.comments}, badTown, true, true},
		{"notes with no rejection", "notes with no rejection", &fakeCommentsClient{}, "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settled := settledReviewFindings(tc.bd, "gt-bj73dv", tc.notes, tc.town)
			err := reportUnchangedSinceRejection(reworkWith(rejectedDiff), tc.notes, "gt-bj73dv", "origin/main", rejectedMR, settled)
			if (err != nil) != tc.refused {
				t.Fatalf("refused = %v, want %v (err: %v)", err != nil, tc.refused, err)
			}
			if tc.bd.read != tc.read {
				t.Fatalf("comments read = %v, want %v", tc.bd.read, tc.read)
			}
			if tc.refused && !strings.Contains(err.Error(), "ask for help") {
				t.Errorf("the refusal does not tell the seat to ask for help: %v", err)
			}
		})
	}
}
