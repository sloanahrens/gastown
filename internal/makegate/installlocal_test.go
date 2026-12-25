package makegate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestInstallLocalScriptIsGone holds the port: the integration tests above run
// the shell test's cases, and this untagged check fails while the script exists.
func TestInstallLocalScriptIsGone(t *testing.T) {
	t.Parallel()
	script := filepath.Join(modroot.Root(t), "scripts", "install-local_test.sh")
	_, err := os.Stat(script)
	switch {
	case err == nil:
		t.Fatal("scripts/install-local_test.sh still exists: the port deletes it")
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatalf("stat scripts/install-local_test.sh: %v", err)
	}
}
