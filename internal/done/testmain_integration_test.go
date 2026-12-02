//go:build integration

package done

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
)

// TestMain runs the integration tier under the hermetic harness; the unit
// tier's TestMain (hermetic_main_test.go) is the non-integration build. These
// tests drive real git repositories and the real gt binary, not bd. A test that
// needs a bd puts this binary on PATH under the name bd with fakeBDDirEnv set;
// serveFakeBD answers the calls there instead of starting the suite.
func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeBDDirEnv); dir != "" {
		os.Exit(serveFakeBD(dir, os.Args[1:]))
	}
	os.Exit(testutil.HermeticMain(m))
}
