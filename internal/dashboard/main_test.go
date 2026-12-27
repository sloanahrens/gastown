package dashboard

import (
	"os"
	"runtime/debug"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

func TestMain(m *testing.M) {
	// The tests boot a dashboard page many times, and most of the package's
	// user CPU is garbage collection of the short-lived page state. A GC
	// percent of 400 lets the heap grow further between collections, and the
	// 900 MiB soft limit makes the runtime collect early instead of letting
	// peak memory grow without bound.
	debug.SetGCPercent(400)
	debug.SetMemoryLimit(900 << 20)
	os.Exit(unittier.Main(m))
}
