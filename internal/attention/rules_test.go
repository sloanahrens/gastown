package attention

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// itemsForRules is one item per rule id the kinds can raise: the disk kinds
// raise two rules each, keyed by the item.
func itemsForRules() []Item {
	var out []Item
	for _, k := range Kinds() {
		if k == KindHostDisk {
			out = append(out, Item{Kind: k, Key: RuleHostDiskWarn}, Item{Kind: k, Key: RuleHostDiskCrit})
			continue
		}
		if k == KindHostNodeDisk {
			out = append(out, Item{Kind: k, Key: RuleHostNodeDiskWarn}, Item{Kind: k, Key: RuleHostNodeDiskCrit})
			continue
		}
		// A job-overdue item is its key's: the wake key raises the wake rule, the
		// rest raise the info rule.
		if k == KindJobOverdue {
			out = append(out, Item{Kind: k, Key: jobOverdueWakePrefix + "dolt_gc"}, Item{Kind: k, Key: "job-overdue:dolt_gc"})
			continue
		}
		out = append(out, Item{Kind: k, Key: "k:" + string(k)})
	}
	return out
}

func TestEveryRuleHasFlags(t *testing.T) {
	t.Parallel()
	raised := map[string]bool{}
	for _, it := range itemsForRules() {
		rule := RuleFor(it)
		if rule == "" {
			t.Errorf("kind %q has no rule id", it.Kind)
			continue
		}
		raised[rule] = true
		if _, ok := Flags(rule); !ok {
			t.Errorf("rule %q (kind %q) has no row in the flags table", rule, it.Kind)
		}
	}
	for _, rule := range Rules() {
		if !raised[rule] {
			t.Errorf("flags table row %q is raised by no kind", rule)
		}
	}
}

func TestRuleFlagsAssignments(t *testing.T) {
	t.Parallel()
	wake := []string{
		RuleLandingStuck, RuleQueueStuck, RuleRedMain, RuleRejectedTwice, RuleReviewRejected,
		RuleTierSweepRed, RuleEscalation, RuleSlotHeld, RuleSlotDeadHolder, RulePolecatStall, RuleBDSlow,
		RuleHostDiskCrit, RuleHostMemLow, RuleHostForgejoDown,
		RuleQuestionNew, RuleQuestionAnswered, RuleDispatchIdle, RuleDispatchEmpty,
		RuleIdleUnderHold,
		RuleDeployFailed,
		RuleReviewBacklog,
		RuleDeployPairReady,
		RuleSandboxSeatKept,
		RuleSandboxPending,
	}
	for _, r := range wake {
		f, _ := Flags(r)
		if !f.Wake || f.Handled != HandledOperatorAction {
			t.Errorf("%s = %+v, want operator_action and wake", r, f)
		}
	}
	for _, r := range []string{RuleHostDiskWarn, RuleHostProbe, RuleRiskPath, RuleQuestionStale, RuleOverseerSilent} {
		f, _ := Flags(r)
		if f.Wake || f.Handled != HandledInfo {
			t.Errorf("%s = %+v, want info and no wake", r, f)
		}
	}
	if f, _ := Flags(RuleOverrunStopped); f.Wake || f.Handled != HandledSelfHealed {
		t.Errorf("%s = %+v, want self_healed and no wake", RuleOverrunStopped, f)
	}
	for _, r := range []string{RuleTierSweepStarved, RulePostLandUnknown, RuleDeployPairUnreadable} {
		if f, _ := Flags(r); f.Wake || f.Handled != HandledOperatorAction {
			t.Errorf("%s = %+v, want operator_action and no wake", r, f)
		}
	}
}

func TestRuleIDsAreDistinctAndDotted(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, r := range Rules() {
		if !strings.Contains(r, ".") || strings.ContainsAny(r, " :") {
			t.Errorf("rule id %q is not a stable dotted id", r)
		}
		if seen[r] {
			t.Errorf("duplicate rule id %q", r)
		}
		seen[r] = true
	}
}

func TestTransitionCarriesRuleFlags(t *testing.T) {
	t.Parallel()
	stuck := Item{Key: "landing-stuck:gastown:gt-abc", Kind: KindLandingStuck, Severity: SeverityHigh, Summary: "gt-abc in flight 40m"}
	raised := Reconcile(State{}, []Item{stuck}, Acks{}, reconcileNow)
	e := raised.Events[0]
	if e.Rule != RuleLandingStuck || e.Handled != HandledOperatorAction || !e.Wake {
		t.Errorf("raised = %+v, want landing.stuck_inflight, operator_action, wake", e)
	}
	cleared := Reconcile(raised.State, nil, Acks{}, reconcileNow).Events[0]
	if cleared.State != EventCleared || cleared.Rule != RuleLandingStuck || cleared.Handled != HandledInfo || cleared.Wake {
		t.Errorf("cleared = %+v, want the rule, info, no wake", cleared)
	}
}

func TestEventNewFieldsRoundTrip(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	want := Event{
		TS: reconcileNow, Class: KindRedMain, Severity: SeverityHigh, Text: "main is red",
		Key: "red-main:gastown", State: EventNew, Rule: RuleRedMain, Handled: HandledOperatorAction, Wake: true,
	}
	if err := AppendEvents(town, []Event{want}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEvents(town)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].TS.Equal(want.TS) {
		t.Fatalf("events = %+v", got)
	}
	got[0].TS = want.TS
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("round trip = %+v, want %+v", got[0], want)
	}
	raw, err := os.ReadFile(EventsPath(town))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"rule":"main.red"`, `"handled":"operator_action"`, `"wake":true`} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("events.jsonl line lacks %s: %s", field, raw)
		}
	}
}

func TestEventWithoutNewFieldsReadsAsInfo(t *testing.T) {
	t.Parallel()
	line := `{"ts":"2026-09-30T13:53:00Z","class":"polecat-stall","severity":"low","text":"opal silent 40m","key":"stall:gastown/opal","state":"new"}`
	var e Event
	if err := json.Unmarshal([]byte(line), &e); err != nil {
		t.Fatal(err)
	}
	if e.Rule != "" || e.Wake || e.EffectiveHandled() != HandledInfo {
		t.Errorf("legacy line = %+v, want no rule, info, no wake", e)
	}
	if e.Key != "stall:gastown/opal" || e.State != EventNew {
		t.Errorf("legacy line lost its fields: %+v", e)
	}
}

// TestImagePinDurabilityDeadLayerKind is the image pin kinds' place in the
// tables, as one row per kind: each is listed for readers, resolves to a rule
// of its own, and carries the severity class of the unreadable read the patrol
// raises it beside. A kind missing from Kinds() is skipped by the rules and
// owners checks, and a rule with no flags row has no class at all (gt-kyomsc).
func TestImagePinDurabilityDeadLayerKind(t *testing.T) {
	t.Parallel()

	listed := make(map[Kind]bool, len(Kinds()))
	for _, k := range Kinds() {
		listed[k] = true
	}
	want, ok := Flags(RuleImagePinsUnreadable)
	if !ok {
		t.Fatalf("Flags(%q) has no row, so there is no severity class to match", RuleImagePinsUnreadable)
	}

	for _, tc := range []struct {
		name     string
		kind     Kind
		wantRule string
	}{
		{"stale", KindImagePinsStale, RuleImagePinsStale},
		{"unreadable", KindImagePinsUnreadable, RuleImagePinsUnreadable},
		{"refresh stuck", KindImagePinsRefreshStuck, RuleImagePinsRefreshStuck},
		{"dead layer", KindImagePinsDeadLayer, RuleImagePinsDeadLayer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !listed[tc.kind] {
				t.Errorf("Kinds() does not list %q, so readers and the rule check skip it", tc.kind)
			}
			item := Item{Kind: tc.kind, Key: string(tc.kind) + ":pin"}
			if got := RuleFor(item); got != tc.wantRule {
				t.Fatalf("RuleFor(%q) = %q, want %q", tc.kind, got, tc.wantRule)
			}
			got, ok := Flags(tc.wantRule)
			if !ok {
				t.Fatalf("Flags(%q) has no row", tc.wantRule)
			}
			if got != want {
				t.Errorf("Flags(%q) = %+v, want the unreadable read's class %+v", tc.wantRule, got, want)
			}
		})
	}
}

// TestSeatOOMKindIsTheOverseers is the seat-oom kind's place in the tables: a
// row per kind, mapped to its own rule that the owner table gives to the
// overseer (gt-68u2wx).
func TestSeatOOMKindIsTheOverseers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		kind     Kind
		wantRule string
	}{
		{KindSeatOOM, RuleSeatOOM},
	} {
		if got := RuleFor(Item{Kind: tc.kind, Key: "seat-oom:seat"}); got != tc.wantRule {
			t.Fatalf("RuleFor(%q) = %q, want %q", tc.kind, got, tc.wantRule)
		}
		if owner, ok := ruleOwners[tc.wantRule]; !ok || owner != OwnerOverseer {
			t.Errorf("the owner table gives %q to %q (row present %v), want %q", tc.wantRule, owner, ok, OwnerOverseer)
		}
	}
}

// TestBeadEventsHeavyKind pins the heavy-writer and unreadable-count kinds in
// the kind, rule, owner and flags tables (gt-0ark2i, gt-ic48c4).
func TestBeadEventsHeavyKind(t *testing.T) {
	t.Parallel()
	listed := map[Kind]bool{}
	for _, k := range Kinds() {
		listed[k] = true
	}
	for _, tc := range []struct {
		name     string
		kind     Kind
		wantRule string
	}{
		{"bead-events-heavy", KindBeadEventsHeavy, RuleBeadEventsHeavy},
		{"events-weight-unreadable", KindEventsWeightUnreadable, RuleEventsWeightUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := RuleFor(Item{Kind: tc.kind, Key: "gt/gt-1"})
			f, ok := Flags(got)
			if !listed[tc.kind] || got != tc.wantRule || !ok || f != flagsAsk || RuleOwner(got) != OwnerOverseer {
				t.Fatalf("%s: listed %v, rule %q, flags %+v (%v), owner %q; want listed, %q, %+v, %q",
					tc.name, listed[tc.kind], got, f, ok, RuleOwner(got), tc.wantRule, flagsAsk, OwnerOverseer)
			}
		})
	}
}

// TestDispatchEmptyRuleIsRegistered: a dispatch-empty item resolves to the
// literal rule dispatch.empty, which wakes the overseer and has its own
// overseer owner row; Kinds() lists the kind so the rule and owner checks
// include it (gt-0a2nq3).
func TestDispatchEmptyRuleIsRegistered(t *testing.T) {
	t.Parallel()

	listed := false
	for _, k := range Kinds() {
		listed = listed || k == KindDispatchEmpty
	}
	if !listed {
		t.Errorf("Kinds() does not list %q, so readers and the rule checks skip it", KindDispatchEmpty)
	}

	rule := RuleFor(Item{Kind: KindDispatchEmpty, Key: "dispatch-empty:spec"})
	if rule != "dispatch.empty" {
		t.Fatalf("RuleFor(dispatch-empty item) = %q, want %q", rule, "dispatch.empty")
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
