package makegate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestCheckInstallPathScriptIsGone holds the port: the shell test is deleted,
// and TestIntegrationCheckInstallPath runs its cases. It has no build tag, so
// the untagged tier runs it too, and it fails while the script is on disk.
func TestCheckInstallPathScriptIsGone(t *testing.T) {
	t.Parallel()
	script := filepath.Join(modroot.Root(t), "scripts", "check-install-path_test.sh")
	_, err := os.Stat(script)
	switch {
	case err == nil:
		t.Fatal("scripts/check-install-path_test.sh still exists: the port deletes it")
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatalf("stat scripts/check-install-path_test.sh: %v", err)
	}
}
