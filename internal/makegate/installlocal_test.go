package makegate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

// installLocalEnv is the make child's whole environment: these five entries and
// no variable of the developer's.
func installLocalEnv(path, goCache, goModCache, home, signDir string) []string {
	return []string{
		"PATH=" + path,
		"GOCACHE=" + goCache,
		"GOMODCACHE=" + goModCache,
		"HOME=" + home,
		"INSTALL_GT_SIGN_DIR=" + signDir,
	}
}

// TestInstallLocalEnvIsTheNamedList pins installLocalEnv to its five names.
func TestInstallLocalEnvIsTheNamedList(t *testing.T) {
	t.Parallel()
	got := installLocalEnv("/usr/bin:/bin", "/cache/build", "/cache/mod", "/work/home", "/work/sign")
	want := []string{
		"PATH=/usr/bin:/bin",
		"GOCACHE=/cache/build",
		"GOMODCACHE=/cache/mod",
		"HOME=/work/home",
		"INSTALL_GT_SIGN_DIR=/work/sign",
	}
	if !slices.Equal(got, want) {
		t.Errorf("installLocalEnv = %q, want %q", got, want)
	}
}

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
