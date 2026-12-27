//go:build !integration

package cmd

import (
	"os"
	"runtime/debug"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
)

// TestMain runs this package's non-integration tests under the hermetic
// harness (gt-lwi): GT_*/BD_* env scrubbed, HOME and town root redirected to a
// sandbox, Dolt ports poisoned so nothing reaches the production server, and
// workspace resolution refusing the live town. (The integration build has its
// own TestMain in integration_testmain_test.go.) The unit tier starts no bd
// and no tmux.
func TestMain(m *testing.M) {
	// Garbage collection is about 40% of this package's unit-test user CPU:
	// thousands of short-lived fixtures and decoded documents are allocated
	// across the test binary and collected by default at 100% heap growth.
	// Letting the heap grow to four times its live size between collections
	// and capping the process at 900 MiB replaces that CPU with memory kept
	// under the cap; every test still runs.
	debug.SetGCPercent(400)
	debug.SetMemoryLimit(900 << 20)
	prepareTestCommandTree() // tests then only read the tree
	sweepStaleGTBinaries()
	code := testutil.HermeticMain(m)
	removeBuiltGT()
	os.Exit(code)
}
