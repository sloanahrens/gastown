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

// childPath is the PATH for the recipe's make: the stub dirs, then /usr/bin and
// /bin, which the Makefile's parse-time uname and date need.
func childPath(stubs ...string) string {
	dirs := append(append([]string{}, stubs...), "/usr/bin", "/bin")
	return strings.Join(dirs, string(os.PathListSeparator))
}

func TestCheckInstallPathChildPathKeepsSystemDirs(t *testing.T) {
	t.Parallel()
	got := childPath("/a", "/b")
	want := strings.Join([]string{"/a", "/b", "/usr/bin", "/bin"}, string(os.PathListSeparator))
	if got != want {
		t.Fatalf("childPath(2 stubs) = %q, want %q", got, want)
	}
}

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
