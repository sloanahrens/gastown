package cmd

import (
	"errors"
	"maps"
	"testing"

	"github.com/steveyegge/gastown/internal/presubmit"
)

// podEngineDocPinning is an inventory row whose File column presubmit.PinnedFiles reads as a pin.
const podEngineDocPinning = "## The inventory\n\n" +
	"| File | Function | Line | Source | Asks the engine for | Disposition | Evidence |\n" +
	"| --- | --- | --- | --- | --- | --- | --- |\n" +
	"| `internal/daemon/tier_sweep.go` | `sweepTier` | 12 | `exec.Command(\"docker\", \"ps\")` | containers | mac-job | the tier loop |\n"

// docReadFails is fakeRiskTree whose read of the pod-engine document fails.
type docReadFails struct{ fakeRiskTree }

func (f docReadFails) ShowFileAtRev(ref, path string) (string, error) {
	if path == presubmit.PodEngineDoc {
		return "", errors.New("fatal: unable to read blob")
	}
	return f.fakeRiskTree.ShowFileAtRev(ref, path)
}

// TestSpecTargetTreePinnedBy checks the PinnedBy fill: the document read at the
// tree's ref pins its Go files, and an absent or unreadable document pins nothing
// with no error on the tree (gt-g3axjd.3).
func TestSpecTargetTreePinnedBy(t *testing.T) {
	t.Parallel()
	const ref = "origin/main"
	refs := fakeTree{ref: {"internal/cmd/spec.go", "internal/daemon/tier_sweep.go"}}
	wantFiles := map[string]struct{}{"internal/cmd/spec.go": {}, "internal/daemon/tier_sweep.go": {}}
	withDoc := fakeRiskTree{fakeTree: refs, content: map[string]string{ref + ":" + presubmit.PodEngineDoc: podEngineDocPinning}}
	tests := []struct {
		name       string
		reader     treeReader
		wantPinned map[string]string
	}{
		{name: "a ref holding the document pins its Go file", reader: withDoc, wantPinned: map[string]string{"internal/daemon/tier_sweep.go": presubmit.PodEngineDoc}},
		{name: "a ref without the document pins nothing", reader: fakeRiskTree{fakeTree: refs}, wantPinned: map[string]string{}},
		{name: "a read error other than absent pins nothing", reader: docReadFails{fakeRiskTree{fakeTree: refs}}, wantPinned: map[string]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := specTargetTree(rigAt(t), func(string) treeReader { return tc.reader })
			if target.Err != "" || target.RiskGlobsErr != "" {
				t.Fatalf("Err = %q, RiskGlobsErr = %q; want no error on the tree", target.Err, target.RiskGlobsErr)
			}
			if target.Branch != "main" || len(target.RiskGlobs) != 0 {
				t.Errorf("Branch = %q, RiskGlobs = %q; want main and no risk globs", target.Branch, target.RiskGlobs)
			}
			if !maps.Equal(target.Files, wantFiles) {
				t.Errorf("Files = %v, want %v", target.Files, wantFiles)
			}
			if target.PinnedBy == nil || !maps.Equal(target.PinnedBy, tc.wantPinned) {
				t.Errorf("PinnedBy = %v, want %v", target.PinnedBy, tc.wantPinned)
			}
		})
	}
}
