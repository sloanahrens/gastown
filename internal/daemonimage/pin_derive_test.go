package daemonimage

import (
	"path/filepath"
	"testing"
)

// derivedRoot is the module root the fixture's go list lines are under.
const derivedRoot = "/src/devops"

// derivedGoList is the captured output of `go list -deps -f '{{.Dir}}'` for the
// devops tools in a fixture module. It mixes the module's own directories with
// the standard library, a module in the module cache, another checkout, and a
// sibling whose path has the root as a string prefix but not as a directory.
// pkg/patrol appears twice.
const derivedGoList = `/usr/local/go/src/fmt
/src/devops/internal/ledgerdb
/home/u/go/pkg/mod/github.com/x/y@v1.2.0/errs
/src/devops/pkg/patrol
/src/devops/cmd/reporter
/src/devops/pkg/patrol
/src/devops
/src/devopsx/pkg/patrol
/src/other/pkg/tool
/src/devops/cmd/cloudcheck
/usr/local/go/src/internal/fmtsort
`

func TestDerivedInputPathsFromGoListOutput(t *testing.T) {
	t.Parallel()
	wantDirs(t, derivedInputPaths(derivedGoList, derivedRoot),
		[]string{"internal/ledgerdb", "pkg/patrol", "cmd/reporter", ".", "cmd/cloudcheck"})
}

func TestDerivedInputsDropOtherModulesAndStdlib(t *testing.T) {
	t.Parallel()
	for _, dir := range derivedInputPaths(derivedGoList, derivedRoot) {
		if !filepath.IsLocal(dir) {
			t.Errorf("derived %q is outside the module: stdlib or another module was kept", dir)
		}
	}
}

// TestDerivedAndStaticInputListsAgree checks that every derived directory is
// covered by PinInputPaths("devops"): a directory the static list lacks is named,
// in order, and a list that covers them all names nothing (gt-tjfeqp).
func TestDerivedAndStaticInputListsAgree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		derived []string
		want    []string
	}{
		{"covered", []string{"cmd/reporter", "internal/ledgerdb", "pkg/patrol/sub", "cmd/cloudcheck"}, nil},
		{"lacks one", []string{"cmd/reporter", "internal/newthing", "pkg/patrol"}, []string{"internal/newthing"}},
		{"names each gap in order", []string{"pkg/other", "cmd/reporter", "cmd/zeta"}, []string{"pkg/other", "cmd/zeta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantDirs(t, missingFromInputList(tc.derived, nil), tc.want)
		})
	}
}

// TestMissingFromInputListHonorsTheWalksGaps: a derived directory the closure
// walk found is covered and not reported missing, and a directory the walk did
// not find is still reported, because only the walk's blind spots are missing
// from the count (gt-7nzntm).
func TestMissingFromInputListHonorsTheWalksGaps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		derived []string
		extra   []string
		want    []string
	}{
		{"a directory the walk found is covered", []string{"internal/newthing", "cmd/reporter"}, []string{"internal/newthing"}, nil},
		{"a directory the walk did not find is still named", []string{"internal/newthing", "pkg/zeta"}, []string{"internal/newthing"}, []string{"pkg/zeta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantDirs(t, missingFromInputList(tc.derived, tc.extra), tc.want)
		})
	}
}
