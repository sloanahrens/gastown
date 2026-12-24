package land

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/steveyegge/gastown/internal/testpolicy"
)

// samePattern returns an error naming both patterns when they differ.
func samePattern(a, b *regexp.Regexp) error {
	if a.String() == b.String() {
		return nil
	}
	return fmt.Errorf("finding-line patterns differ: %q and %q", a, b)
}

// TestSamePattern checks samePattern on differing and matching patterns.
func TestSamePattern(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, a, b, wantErr string }{
		{"differing", `^a:`, `^b:`, `finding-line patterns differ: "^a:" and "^b:"`},
		{"matching", `^a:`, `^a:`, ""},
	} {
		got := ""
		if err := samePattern(regexp.MustCompile(tc.a), regexp.MustCompile(tc.b)); err != nil {
			got = err.Error()
		}
		if got != tc.wantErr {
			t.Fatalf("%s: samePattern(%q, %q) error = %q, want %q", tc.name, tc.a, tc.b, got, tc.wantErr)
		}
	}
}

// TestFindingLinePatternMatchesTheExcerpt fails when the two patterns differ.
func TestFindingLinePatternMatchesTheExcerpt(t *testing.T) {
	t.Parallel()
	if err := samePattern(testpolicy.FindingLineRE, fileLineRE); err != nil {
		t.Fatal(err)
	}
}
