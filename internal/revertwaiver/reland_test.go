package revertwaiver

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

// Moved from internal/done: none. Its TestRelandedMerges* rows reach the rule via revertedMergesReport.

const relandCommit, relandTarget, relandBead = "3144f334e000", "origin/main", "gt-ohe0hs"

const relandRevert = "revert: the update swap stops moving trackerd (reverts bf16010ad, gt-ohe0hs)"

// relandReads returns the git reads over subjects and ancestors, and the log of
// isAncestor calls. A commit missing from subjects is unreadable.
func relandReads(subjects map[string]string, ancestors map[string]bool, ancestryErr error) (func(string) (string, error), func(string, string) (bool, error), *[][2]string) {
	var calls [][2]string
	subject := func(c string) (string, error) {
		if s, ok := subjects[c]; ok {
			return s, nil
		}
		return "", errors.New("subject unreadable")
	}
	isAncestor := func(a, d string) (bool, error) {
		calls = append(calls, [2]string{a, d})
		return ancestors[a], ancestryErr
	}
	return subject, isAncestor, &calls
}

// TestRelandRules pins the cases of the re-landing rule. Ancestry is asked
// only for a subject that passes the prefix and bead tests, once: IsAncestor(commit, target).
func TestRelandRules(t *testing.T) {
	t.Parallel()
	asked := [][2]string{{relandCommit, relandTarget}}
	onTarget := map[string]bool{relandCommit: true}
	cases := []struct {
		name         string
		subjects     map[string]string
		bead         string
		ancestors    map[string]bool
		ancestryErr  error
		wantRelanded bool
		wantCalls    [][2]string
	}{
		{"1 a revert naming the bead on the target", map[string]string{relandCommit: relandRevert}, relandBead, onTarget, nil, true, asked},
		{"2 a revert not an ancestor of the target", map[string]string{relandCommit: relandRevert}, relandBead, nil, nil, false, asked},
		{"3 an ancestry error", map[string]string{relandCommit: relandRevert}, relandBead, onTarget, errors.New("merge-base failed"), false, asked},
		{"4 another bead", map[string]string{relandCommit: relandRevert}, "gt-other", onTarget, nil, false, nil},
		{"5 a non-revert naming the bead", map[string]string{relandCommit: "add " + relandBead + " reader"}, relandBead, onTarget, nil, false, nil},
		{"6 a longer id on either side", map[string]string{relandCommit: "revert: x (reverts bf16010ad, gt-ohe0hsx, xgt-ohe0hs)"}, relandBead, onTarget, nil, false, nil},
		{"7 git's own revert subject", map[string]string{relandCommit: `Revert "update: trackerd move (gt-ohe0hs)"`}, relandBead, onTarget, nil, true, asked},
		{"8 an unreadable subject", nil, relandBead, onTarget, nil, false, nil},
		{"9 an empty bead", map[string]string{relandCommit: relandRevert}, "", onTarget, nil, false, nil},
		{"10 a child id named by its own revert", map[string]string{relandCommit: "revert: x (reverts bf16010ad, gt-ohe0hs.2)"}, "gt-ohe0hs.2", onTarget, nil, true, asked},
		{"11 a child id not named by a revert of the parent", map[string]string{relandCommit: relandRevert}, "gt-ohe0hs.2", onTarget, nil, false, nil},
		{"12 a parent id not named by a revert of the child", map[string]string{relandCommit: "revert: x (reverts bf16010ad, gt-ohe0hs.2)"}, relandBead, onTarget, nil, false, nil},
		{"13 an id followed by a sentence period", map[string]string{relandCommit: "revert: x (reverts bf16010ad, gt-ohe0hs.)"}, relandBead, onTarget, nil, true, asked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject, isAncestor, calls := relandReads(tc.subjects, tc.ancestors, tc.ancestryErr)
			in := []git.RevertedMerge{{Commit: relandCommit}}
			kept, relanded := Reland(in, tc.bead, relandTarget, subject, isAncestor)
			wantKept, wantRelanded := in, []git.RevertedMerge(nil)
			if tc.wantRelanded {
				wantKept, wantRelanded = nil, in
			}
			if !reflect.DeepEqual(kept, wantKept) || !reflect.DeepEqual(relanded, wantRelanded) {
				t.Errorf("kept=%v relanded=%v, want kept=%v relanded=%v", kept, relanded, wantKept, wantRelanded)
			}
			if !slices.Equal(*calls, tc.wantCalls) {
				t.Errorf("isAncestor calls = %q, want %q", *calls, tc.wantCalls)
			}
		})
	}
}

// TestRelandSplitsAMixedSetInOrder pins the mixed set: each list keeps input order,
// and ancestry is asked only for the two reverts.
func TestRelandSplitsAMixedSetInOrder(t *testing.T) {
	t.Parallel()
	const c1, c2, c3 = "aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc"
	subject, isAncestor, calls := relandReads(
		map[string]string{c1: relandRevert, c2: "merged: other work", c3: relandRevert},
		map[string]bool{c1: true, c3: true}, nil)
	in := []git.RevertedMerge{{Commit: c1}, {Commit: c2}, {Commit: c3}}
	kept, relanded := Reland(in, relandBead, relandTarget, subject, isAncestor)
	wantKept, wantRelanded := []git.RevertedMerge{{Commit: c2}}, []git.RevertedMerge{{Commit: c1}, {Commit: c3}}
	if !reflect.DeepEqual(kept, wantKept) || !reflect.DeepEqual(relanded, wantRelanded) {
		t.Errorf("kept=%v relanded=%v, want kept=%v relanded=%v", kept, relanded, wantKept, wantRelanded)
	}
	if want := [][2]string{{c1, relandTarget}, {c3, relandTarget}}; !slices.Equal(*calls, want) {
		t.Errorf("isAncestor calls = %q, want %q", *calls, want)
	}
}
