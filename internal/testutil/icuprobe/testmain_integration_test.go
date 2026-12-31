//go:build integration

package icuprobe

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil"
)

// TestMain runs the integration tier under the hermetic harness, matching the
// isolation the moved tests had under internal/cmd's TestMain.
func TestMain(m *testing.M) {
	os.Exit(testutil.HermeticMain(m))
}
