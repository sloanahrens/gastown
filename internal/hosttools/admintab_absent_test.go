package hosttools

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// adminTabDirExists reports whether internal/admintab exists under root. A stat
// error other than a missing directory is returned, never read as absent.
func adminTabDirExists(root string) (bool, error) {
	_, err := os.Stat(filepath.Join(root, "internal", "admintab"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// TestAdminTabPackageIsGone keeps the admin tab watcher out of gt: the package
// internal/admintab lives in the devops repository now (gt-dofguc).
func TestAdminTabPackageIsGone(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	exists, err := adminTabDirExists(root)
	if err != nil {
		t.Fatalf("stat internal/admintab under %s: %v", root, err)
	}
	if exists {
		t.Errorf("%s/internal/admintab exists; the admin tab watcher lives in devops now", root)
	}
}
