package csrapprove_test

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

// TestMain holds the unit tier's run checks: these tests write no files and
// start no process.
func TestMain(m *testing.M) {
	os.Exit(unittier.Main(m))
}
