package attention

import (
	"errors"
	"slices"
	"testing"
)

// TestOMRubricItems: one low item per rig whose rubric omits a default om criterion; clean rigs raise nothing.
func TestOMRubricItems(t *testing.T) {
	t.Parallel()

	rigs := map[string]OMRubricRead{
		"beads":   {Raw: []byte(`{"threshold":0.75}`)},
		"devops":  {Raw: []byte(`{"rubric":[{"name":"fail-open-branch"}]}`)},
		"gastown": {Raw: []byte(`{"rubric":[{"name":"fail-open-branch"},{"name":"alarming-branch"}]}`)},
		"mango":   {Raw: []byte(`{"rubric":[]}`)},
	}
	want := []Item{
		{Key: RuleOMRubric + ":devops", Kind: KindOMRubric, Severity: SeverityLow, Rig: "devops", Summary: "devops: .om.json rubric omits alarming-branch; om does not grade these classes there"},
		{Key: RuleOMRubric + ":mango", Kind: KindOMRubric, Severity: SeverityLow, Rig: "mango", Summary: "mango: .om.json rubric omits fail-open-branch, alarming-branch; om does not grade these classes there"},
	}
	if got := OMRubricItems(rigs); !slices.Equal(got, want) {
		t.Fatalf("OMRubricItems = %+v, want %+v", got, want)
	}
	if f, ok := Flags(RuleOMRubric); !ok || f != flagsAsk {
		t.Errorf("Flags(%q) = %+v (present %v), want flagsAsk", RuleOMRubric, f, ok)
	}
}

// TestOMRubricItemsUnreadable: failed read or invalid JSON raises an item, never a clean rig.
func TestOMRubricItemsUnreadable(t *testing.T) {
	t.Parallel()

	for name, read := range map[string]OMRubricRead{
		"read failed":  {Err: errors.New("permission denied")},
		"invalid json": {Raw: []byte(`{"rubric":`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			items := OMRubricItems(map[string]OMRubricRead{"bad": read, "good": {Raw: []byte(`{}`)}})
			if len(items) != 1 || items[0].Rig != "bad" || items[0].Summary != "bad: .om.json could not be read; om's defaults there cannot be checked" {
				t.Fatalf("OMRubricItems = %+v, want one unreadable item for rig bad", items)
			}
		})
	}
}
