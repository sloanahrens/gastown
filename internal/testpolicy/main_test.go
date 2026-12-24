package testpolicy

import (
	"os"
	"testing"

	"github.com/steveyegge/gastown/internal/testutil/unittier"
)

// policyFindings holds the violations TestPolicy reports; afterRun writes them after the tests.
var policyFindings findingStore

func TestMain(m *testing.M) {
	os.Exit(afterRun(func() int { return unittier.Main(m) }, &policyFindings, os.Stdout))
}
