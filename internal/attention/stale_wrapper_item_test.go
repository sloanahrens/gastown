package attention

import (
	"strings"
	"testing"
)

// TestStaleWrapperItem pins one item per case of a wrapper the town cannot
// match to its build, the current build raising none (gt-rdzf9x).
func TestStaleWrapperItem(t *testing.T) {
	t.Parallel()

	const rev = "0123456789abcdef0123456789abcdef01234567"
	const fix = "fix: run gt-wrap install (docs/design/gt-in-container-cutover.md)"
	const unstamped = "the recorded Mac wrapper revision is unstamped, so the installed wrapper cannot be judged; " + fix
	for _, tc := range []struct {
		name, key, summary string
		reading            WrapperReading
		want               bool
	}{
		{"no revision", "stale-wrapper:unrecorded", "no wrapper revision is recorded, so the installed Mac wrapper cannot be judged; " + fix, WrapperReading{}, true},
		{"unknown", "stale-wrapper:unstamped", unstamped, WrapperReading{Revision: "unknown"}, true},
		{"not hex", "stale-wrapper:unstamped", unstamped, WrapperReading{Revision: strings.Repeat("g", 40)}, true},
		{"truncated", "stale-wrapper:unstamped", unstamped, WrapperReading{Revision: rev[:39]}, true},
		{"missing and unstamped", "stale-wrapper:unstamped", unstamped, WrapperReading{Revision: "unknown", Missing: true}, true},
		{"missing", "stale-wrapper:0123456789ab", "the recorded Mac wrapper commit 0123456789ab is missing from the town's repository; " + fix, WrapperReading{Revision: rev, Missing: true}, true},
		{"behind", "stale-wrapper:0123456789ab", "the Mac wrapper at 0123456789ab is 3 wrapper-source commits behind the town's build; " + fix, WrapperReading{Revision: rev, Behind: 3}, true},
		{"current", "", "", WrapperReading{Revision: rev}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			item, ok := StaleWrapperItem(tc.reading)
			if ok != tc.want {
				t.Fatalf("StaleWrapperItem(%+v) reports %v, want %v", tc.reading, ok, tc.want)
			}
			if !tc.want {
				if item != (Item{}) {
					t.Errorf("item = %+v, want the zero Item when the build is current", item)
				}
				return
			}
			if item.Key != tc.key || item.Kind != KindStaleWrapper || item.Severity != SeverityMedium || item.Summary != tc.summary {
				t.Errorf("item = %+v, want key %q, kind %q, severity %q, summary %q",
					item, tc.key, KindStaleWrapper, SeverityMedium, tc.summary)
			}
			rule := RuleFor(item)
			if f, found := Flags(rule); !found || !f.Wake || f.Handled != HandledOperatorAction {
				t.Errorf("Flags(RuleFor(item)) = %+v (found %v), want operator_action that wakes", f, found)
			}
			if got := RuleOwner(rule); got != OwnerOverseer {
				t.Errorf("RuleOwner(%q) = %q, want %q", rule, got, OwnerOverseer)
			}
		})
	}

	// The key never holds the count: however far main moves, one installed
	// wrapper raises one item.
	one, okOne := StaleWrapperItem(WrapperReading{Revision: rev, Behind: 1})
	many, okMany := StaleWrapperItem(WrapperReading{Revision: rev, Behind: 12})
	if !okOne || !okMany || one.Key != many.Key {
		t.Errorf("keys %q and %q (raised %v and %v), want the same key with the count kept out", one.Key, many.Key, okOne, okMany)
	}
}
