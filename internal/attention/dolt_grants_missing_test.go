package attention

import "testing"

// TestDoltGrantsMissingKindResolvesToItsRule: a dolt-grants-missing item
// resolves to dolt.grants_missing. A kind left out of the rule table resolves
// to "", and a queue row with no rule carries no class for any reader (gt-eoujs9).
func TestDoltGrantsMissingKindResolvesToItsRule(t *testing.T) {
	t.Parallel()

	it := Item{Kind: KindDoltGrantsMissing, Key: doltGrantsMissingKeyForTest}
	if got := RuleFor(it); got != RuleDoltGrantsMissing {
		t.Errorf("RuleFor(%q) = %q, want %q", KindDoltGrantsMissing, got, RuleDoltGrantsMissing)
	}
}

// TestDoltGrantsMissingRuleAsksLikeTheDoltImageRule: a missing grant is for the
// overseer's next look, not a wake, so it carries the same ask flags as the
// Dolt image rule, and the overseer owns it. The owner row is read directly
// rather than through RuleOwner, whose fallback is the overseer and would hide
// a missing row (gt-eoujs9).
func TestDoltGrantsMissingRuleAsksLikeTheDoltImageRule(t *testing.T) {
	t.Parallel()

	got, ok := Flags(RuleDoltGrantsMissing)
	if !ok {
		t.Fatalf("Flags(%q) has no row", RuleDoltGrantsMissing)
	}
	want, ok := Flags(RuleDoltImageBehind)
	if !ok {
		t.Fatalf("Flags(%q) has no row", RuleDoltImageBehind)
	}
	if got != want {
		t.Errorf("Flags(%q) = %+v, want the flags of %q: %+v", RuleDoltGrantsMissing, got, RuleDoltImageBehind, want)
	}
	if owner, ok := ruleOwners[RuleDoltGrantsMissing]; !ok || owner != OwnerOverseer {
		t.Errorf("ruleOwners[%q] = %q (present %v), want %q", RuleDoltGrantsMissing, owner, ok, OwnerOverseer)
	}
}

// TestDoltGrantsMissingKindIsListed: Kinds() lists dolt-grants-missing. A kind
// missing from Kinds() is skipped by the rule and owner checks and by every
// reader that walks the full set (gt-eoujs9).
func TestDoltGrantsMissingKindIsListed(t *testing.T) {
	t.Parallel()

	for _, k := range Kinds() {
		if k == KindDoltGrantsMissing {
			return
		}
	}
	t.Errorf("Kinds() does not list %q, so readers and the rule checks skip it", KindDoltGrantsMissing)
}

// doltGrantsMissingKeyForTest is any non-empty item key: the rule mapping reads
// only the kind.
const doltGrantsMissingKeyForTest = "dolt-grants-missing:bdgwsql"
