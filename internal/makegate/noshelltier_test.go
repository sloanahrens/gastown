package makegate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestMakefileCallsNoShellTier holds the shell tier's retirement: the Makefile
// names no shelltier runner and holds no SHELL_TESTS variable.
// Mutation: restore a shelltier or SHELL_TESTS line in the Makefile, and this
// is red.
func TestMakefileCallsNoShellTier(t *testing.T) {
	t.Parallel()
	root := modroot.Root(t)
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("read the Makefile: %v", err)
	}
	for i, line := range strings.Split(string(makefile), "\n") {
		for _, word := range []string{"shelltier", "SHELL_TESTS"} {
			if strings.Contains(line, word) {
				t.Errorf("Makefile:%d names %s: %s", i+1, word, line)
			}
		}
	}
}

// TestShellTierPackageAndLastScriptAreGone holds the other half of the shell
// tier's retirement: the shelltier package and the last shell test are deleted.
// Mutation: restore internal/shelltier or deploy/k8s/kind/kind_test.sh, and
// the matching case is red.
func TestShellTierPackageAndLastScriptAreGone(t *testing.T) {
	t.Parallel()
	root := modroot.Root(t)
	for _, rel := range []string{"internal/shelltier", "deploy/k8s/kind/kind_test.sh"} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		switch {
		case err == nil:
			t.Errorf("%s still exists: the shell tier and its last shell test are deleted", rel)
		case !errors.Is(err, fs.ErrNotExist):
			t.Errorf("stat %s: %v", rel, err)
		}
	}
}
