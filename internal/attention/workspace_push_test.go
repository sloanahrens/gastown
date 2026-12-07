package attention

import (
	"strings"
	"testing"
)

// TestBDGatewayWorkspacePushRegistered pins the rule's kind, rule, flags and
// owner before anything raises it (gt-20kvvn).
func TestBDGatewayWorkspacePushRegistered(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindBDGatewayWorkspacePush
	}
	if !listed {
		t.Errorf("Kinds() does not list %q", KindBDGatewayWorkspacePush)
	}
	if got := RuleFor(Item{Kind: KindBDGatewayWorkspacePush}); got != RuleBDGatewayWorkspacePush {
		t.Errorf("RuleFor(%q) = %q, want %q", KindBDGatewayWorkspacePush, got, RuleBDGatewayWorkspacePush)
	}
	if f, ok := Flags(RuleBDGatewayWorkspacePush); !ok || f != flagsWake {
		t.Errorf("Flags(%q) = %+v (found %v), want flagsWake", RuleBDGatewayWorkspacePush, f, ok)
	}
	// RuleOwner falls back to the overseer, so the row itself is read.
	if owner, ok := ruleOwners[RuleBDGatewayWorkspacePush]; !ok || owner != OwnerOverseer {
		t.Errorf("ruleOwners[%q] = %q (present %v), want %q", RuleBDGatewayWorkspacePush, owner, ok, OwnerOverseer)
	}
}

// TestWorkspacePushItems is the empty-to-none and first-line-only contract
// (gt-20kvvn).
func TestWorkspacePushItems(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		last    string
		carries string
		misses  string
		raises  bool
	}{
		{"no error", "", "", "", false},
		{"one line", "workspace push refused: rig copies drifted", "workspace push refused: rig copies drifted", "", true},
		{"multi line", "workspace push refused: rig copies drifted\ndolt: table not found", "workspace push refused: rig copies drifted", "dolt: table not found", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			items := WorkspacePushItems(tc.last)
			if !tc.raises {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 {
				t.Fatalf("items = %+v, want one", items)
			}
			it := items[0]
			if it.Kind != KindBDGatewayWorkspacePush || it.Severity != SeverityMedium || it.Key != RuleBDGatewayWorkspacePush {
				t.Errorf("item = %+v, want a medium %q item keyed %q", it, KindBDGatewayWorkspacePush, RuleBDGatewayWorkspacePush)
			}
			if !strings.Contains(it.Summary, tc.carries) {
				t.Errorf("Summary = %q, want it to carry %q", it.Summary, tc.carries)
			}
			if tc.misses != "" && strings.Contains(it.Summary, tc.misses) {
				t.Errorf("Summary = %q, want it not to carry %q", it.Summary, tc.misses)
			}
		})
	}
}
