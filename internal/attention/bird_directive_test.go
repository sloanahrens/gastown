package attention

import (
	"slices"
	"testing"
)

// TestBirdDirectiveItem pins one key per bird, the :unreadable key for an entry
// whose updated_at cannot be read, and a summary naming the bird (gt-0r15s5).
func TestBirdDirectiveItem(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ bird, key, summary string }{
		{"owl", "bird-directives:owl",
			"owl has not proved it read the current build rules; record the sha256 of gt directive show polecat --rig gastown"},
		{"bat (updated_at unreadable)", "bird-directives:bat:unreadable",
			"bat has not proved it read the current build rules: its updated_at is unreadable; record the sha256 of gt directive show polecat --rig gastown"},
	} {
		if item := BirdDirectiveItem(tc.bird); item.Key != tc.key || item.Summary != tc.summary {
			t.Errorf("BirdDirectiveItem(%q) = key %q summary %q, want key %q summary %q",
				tc.bird, item.Key, item.Summary, tc.key, tc.summary)
		}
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
