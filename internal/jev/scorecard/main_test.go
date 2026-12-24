package scorecard

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
)

// TestMain runs the scorecard under the hermetic harness: the attention,
// progress, stale and submission adapters read beads, so this package's tests
// can reach bd and must not touch live town state.
func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m))
}
