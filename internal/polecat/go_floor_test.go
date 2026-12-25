package polecat

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// TestGoFloorScriptTestIsGone holds the port: it fails while the shell test is on disk.
func TestGoFloorScriptTestIsGone(t *testing.T) {
	t.Parallel()
	script := filepath.Join(modroot.Root(t), "scripts", "polecat-go-floor_test.sh")
	if _, err := os.Stat(script); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scripts/polecat-go-floor_test.sh: stat = %v, want not exist", err)
	}
}
