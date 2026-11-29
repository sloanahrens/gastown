//go:build !integration

package squashrehearsal

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

// TestMain runs the unit tier under the unit-tier checks: the package's tests
// answer the Dolt seam with a fake and start no process.
func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}
