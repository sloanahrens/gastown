package attention

import "testing"

// TestLandingQueuedKindResolvesToItsRuleAndOwner: a landing-queued item
// resolves to the literal rule landing.queued, which wakes the overseer and
// has its own overseer owner row; Kinds() lists the kind so the rule and
// owner checks include it (gt-oveazq).
func TestLandingQueuedKindResolvesToItsRuleAndOwner(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindLandingQueued
	}
	if !listed {
		t.Errorf("Kinds() does not list %q, so readers and the rule checks skip it", KindLandingQueued)
	}

	rule := RuleFor(Item{Kind: KindLandingQueued, Key: "landing-queued:gastown"})
	if rule != "landing.queued" {
		t.Fatalf("RuleFor(landing-queued item) = %q, want %q", rule, "landing.queued")
	}
	if f, ok := Flags(rule); !ok || !f.Wake || f.Handled != HandledOperatorAction {
		t.Errorf("Flags(%s) = %+v, %t, want operator_action and wake", rule, f, ok)
	}
	if owner, ok := ruleOwners[rule]; !ok || owner != OwnerOverseer {
		t.Errorf("ruleOwners[%q] = %q (present %t), want %q", rule, owner, ok, OwnerOverseer)
	}
	if owner := RuleOwner(rule); owner != OwnerOverseer {
		t.Errorf("RuleOwner(%s) = %q, want %q", rule, owner, OwnerOverseer)
	}
}
