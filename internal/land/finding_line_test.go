package land

import (
	"testing"

	"github.com/steveyegge/gastown/internal/testpolicy"
)

// TestFindingLinePatternMatchesTheExcerpt fails when the pattern testpolicy recognizes a finding line with and the rejection excerpt's fileLineRE drift apart, which would silently drop violation lines from the rejection note.
func TestFindingLinePatternMatchesTheExcerpt(t *testing.T) {
	t.Parallel()
	if got, want := testpolicy.FindingLineRE.String(), fileLineRE.String(); got != want {
		t.Errorf("testpolicy.FindingLineRE = %q, the rejection excerpt's fileLineRE = %q", got, want)
	}
}
