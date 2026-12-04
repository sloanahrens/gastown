package daemon

import (
	"fmt"

	"github.com/steveyegge/gastown/internal/buildpaths"
)

// pairReadyDiffer is the rig's bare clone as a range is read: the repository
// paths that differ between two commits. A clone that offers only HasObject and
// IsAncestor does not satisfy it, and the check then treats the range as
// unknown.
type pairReadyDiffer interface {
	DiffNameOnly(base, head string) ([]string, error)
}

// pairReadyBuildFree reports whether sha changes nothing `make build` reads
// since the running commit, so a green commit that only touches documentation
// or test sources needs no pair. A rig with no clone that can diff, a diff that
// cannot be read, and an empty range are all unknown: the answer is false and
// the deploy-pair-ready item is raised as before.
func pairReadyBuildFree(r pairReadyRig, running, sha string) (bool, error) {
	differ, ok := r.Git.(pairReadyDiffer)
	if !ok {
		return false, nil
	}
	paths, err := differ.DiffNameOnly(running, sha)
	if err != nil {
		return false, fmt.Errorf("diff %s..%s: %w", shortSHA(running), shortSHA(sha), err)
	}
	if len(paths) == 0 {
		return false, nil
	}
	for _, p := range paths {
		if buildpaths.AffectsBuild(p) {
			return false, nil
		}
	}
	return true, nil
}
