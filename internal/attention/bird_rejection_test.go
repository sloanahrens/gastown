package attention

import (
	"slices"
	"testing"
)

// TestBirdRejectionItemLine pins the three-rejection floor and the strict 15%
// line: exactly 15% (3 of 20) raises nothing (gt-r38lj7).
func TestBirdRejectionItemLine(t *testing.T) {
	t.Parallel()

	three := []string{"gt-a", "gt-b", "gt-c"}
	for _, tc := range []struct {
		name      string
		approvals int
		rejected  []string
		want      bool
	}{
		{"3 of 8 raises", 5, three, true},
		{"1 of 4 is under the floor", 3, three[:1], false},
		{"2 of 8 is under the floor", 6, three[:2], false},
		{"3 of 20 is exactly 15%", 17, three, false},
	} {
		if _, ok := BirdRejectionItem("gt-bird", tc.approvals, tc.rejected); ok != tc.want {
			t.Errorf("%s: ok = %v, want %v", tc.name, ok, tc.want)
		}
	}
}

// TestBirdRejectionItemSummary pins the summary: the bird, the window, the
// counts and three distinct beads when one bead was rejected twice (gt-r38lj7).
func TestBirdRejectionItemSummary(t *testing.T) {
	t.Parallel()

	item, _ := BirdRejectionItem("gt-bird", 4, []string{"gt-a", "gt-a", "gt-b", "gt-c"})
	const want = "bird gt-bird: 4 of 8 om review verdicts rejected in the last 7 days, over the 15% line; rejected beads, newest first: gt-a, gt-b, gt-c"
	if item.Summary != want {
		t.Errorf("Summary = %q, want %q", item.Summary, want)
	}
}

// TestBirdRejectionRule pins the kind's rule, flags and owner: listed, bird.rejections,
// not waking, overseer-owned (gt-r38lj7).
func TestBirdRejectionRule(t *testing.T) {
	t.Parallel()

	if !slices.Contains(Kinds(), KindBirdRejections) || RuleFor(Item{Kind: KindBirdRejections}) != RuleBirdRejections {
		t.Errorf("kind %q is not listed under rule %q", KindBirdRejections, RuleBirdRejections)
	}
	if f, _ := Flags(RuleBirdRejections); f != flagsAsk {
		t.Errorf("Flags(%q) = %+v, want flagsAsk", RuleBirdRejections, f)
	}
	if got := RuleOwner(RuleBirdRejections); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleBirdRejections, got, OwnerOverseer)
	}
}
