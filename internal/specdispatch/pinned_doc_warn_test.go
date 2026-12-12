package specdispatch

import (
	"strings"
	"testing"
)

// podEngineDocPath is the document the pinned-doc warning names in these tests.
const podEngineDocPath = "docs/design/pod-engine.md"

// pinnedDocTree is the inventory of a branch whose pod-engine document pins each
// given Go file by line, and which holds those files.
func pinnedDocTree(files ...string) *TargetTree {
	tree := &TargetTree{Branch: "main", Files: map[string]struct{}{}, PinnedBy: map[string]string{}}
	for _, f := range files {
		tree.Files[f] = struct{}{}
		tree.PinnedBy[f] = podEngineDocPath
	}
	return tree
}

// A bead whose Constraints edit a pinned Go file and do not name the document
// earns one WARN line naming the document, the file and the test to add
// (gt-g3axjd.1).
func TestPinnedDocWarnsForAnEditedPinnedFile(t *testing.T) {
	t.Parallel()
	const file = "internal/daemon/tier_sweep.go"
	got := pinnedDocWarnings("Edit "+file+".", pinnedDocTree(file))
	if len(got) != 1 {
		t.Fatalf("pinnedDocWarnings = %q, want one line", got)
	}
	for _, want := range []string{podEngineDocPath, file, "go test ./internal/podengine"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("line = %q, want it to name %q", got[0], want)
		}
	}
}

// A bead that names the document, or says the cited lines do not move, gets no
// warning (gt-g3axjd.1).
func TestPinnedDocQuietWhenTheDocumentIsNamedOrLinesStay(t *testing.T) {
	t.Parallel()
	const file = "internal/daemon/tier_sweep.go"
	tests := []struct {
		name        string
		constraints string
	}{
		{name: "names the document", constraints: "Edit " + file + " and " + podEngineDocPath + "."},
		{name: "says the cited lines do not move", constraints: "Edit " + file + ". The cited lines do not move."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pinnedDocWarnings(tc.constraints, pinnedDocTree(file)); got != nil {
				t.Errorf("pinnedDocWarnings = %q, want none", got)
			}
		})
	}
}

// A reference-only path, a path no document pins, a nil tree, an error tree and
// an empty pinned set each get no warning (gt-g3axjd.1).
func TestPinnedDocQuietForReadOnlyUnpinnedAndNoTree(t *testing.T) {
	t.Parallel()
	const file = "internal/daemon/tier_sweep.go"
	errTree := pinnedDocTree(file)
	errTree.Err = "cannot read main"
	tests := []struct {
		name        string
		constraints string
		tree        *TargetTree
	}{
		{name: "reference-only path", constraints: "See " + file + " for the tier sweep.", tree: pinnedDocTree(file)},
		{name: "path the document does not pin", constraints: "Edit internal/daemon/other.go.", tree: pinnedDocTree(file)},
		{name: "nil tree", constraints: "Edit " + file + ".", tree: nil},
		{name: "error tree", constraints: "Edit " + file + ".", tree: errTree},
		{name: "empty pinned set", constraints: "Edit " + file + ".", tree: &TargetTree{Files: map[string]struct{}{}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pinnedDocWarnings(tc.constraints, tc.tree); got != nil {
				t.Errorf("pinnedDocWarnings = %q, want none", got)
			}
		})
	}
}

// The warning is advice: the lint's route is the same with it and without it,
// and the one line is added to the warnings the lint reports (gt-g3axjd.1).
func TestPinnedDocLeavesTheRouteAlone(t *testing.T) {
	t.Parallel()
	const file = "internal/daemon/tier_sweep.go"
	s := gateCoversSpec("Edit "+file+".", "make gate", file)
	plain := Lint(s, defaultTemplate())
	s.Target.PinnedBy = map[string]string{file: podEngineDocPath}
	pinned := Lint(s, defaultTemplate())
	if pinned.Route != plain.Route {
		t.Errorf("Route = %s, want %s: the pinned-doc warning changed the route", pinned.Route, plain.Route)
	}
	if len(pinned.Warnings) != len(plain.Warnings)+1 {
		t.Fatalf("Warnings = %q, want the one pinned-doc line added to %q", pinned.Warnings, plain.Warnings)
	}
	found := false
	for _, w := range pinned.Warnings {
		if strings.Contains(w, podEngineDocPath) && strings.Contains(w, file) {
			found = true
		}
	}
	if !found {
		t.Errorf("Warnings = %q, want a line naming %s and %s", pinned.Warnings, podEngineDocPath, file)
	}
}
