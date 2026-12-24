package attention

import (
	"slices"
	"testing"
)

// TestBirdDirectiveItemEmpty pins that an empty list raises no item (gt-0r15s5).
func TestBirdDirectiveItemEmpty(t *testing.T) {
	t.Parallel()

	if _, ok := BirdDirectiveItem(nil); ok {
		t.Errorf("BirdDirectiveItem(nil) raised an item, want none")
	}
}

// TestBirdDirectiveItemSummary pins the count, the sorted names and that the
// caller's slice keeps its order (gt-0r15s5).
func TestBirdDirectiveItemSummary(t *testing.T) {
	t.Parallel()

	birds := []string{"gt-zed", "gt-amy"}
	item, ok := BirdDirectiveItem(birds)
	const want = "2 birds have not proved they read the current build rules: gt-amy, gt-zed"
	if !ok || item.Summary != want {
		t.Errorf("Summary = %q (ok %v), want %q", item.Summary, ok, want)
	}
	if !slices.Equal(birds, []string{"gt-zed", "gt-amy"}) {
		t.Errorf("caller's slice reordered to %v", birds)
	}
}

// TestBirdDirectiveRule pins the kind's rule, flags and owner: listed under
// bird.directives, not waking, overseer-owned (gt-0r15s5).
func TestBirdDirectiveRule(t *testing.T) {
	t.Parallel()

	if !slices.Contains(Kinds(), KindBirdDirectives) || RuleFor(Item{Kind: KindBirdDirectives}) != RuleBirdDirectives {
		t.Errorf("kind %q is not listed under rule %q", KindBirdDirectives, RuleBirdDirectives)
	}
	if f, _ := Flags(RuleBirdDirectives); f != flagsAsk {
		t.Errorf("Flags(%q) = %+v, want flagsAsk", RuleBirdDirectives, f)
	}
	if got := RuleOwner(RuleBirdDirectives); got != OwnerOverseer {
		t.Errorf("RuleOwner(%q) = %q, want %q", RuleBirdDirectives, got, OwnerOverseer)
	}
}
