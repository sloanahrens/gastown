package beads

import (
	"reflect"
	"testing"
)

func TestUpdateOptionsMetadataEditsSplitsAndUnsetsTheBothKey(t *testing.T) {
	t.Parallel()
	edits, unset, err := MetadataEdits([]string{"retry=2", "note=a=b", "both=1"}, []string{"gone", "both"})
	if err != nil {
		t.Fatalf("MetadataEdits: %v", err)
	}
	if want := map[string]string{"retry": "2", "note": "a=b"}; !reflect.DeepEqual(edits, want) {
		t.Errorf("sets = %v, want %v: a value runs past its first =, and a key named in both is unset, not set", edits, want)
	}
	if want := []string{"gone", "both"}; !reflect.DeepEqual(unset, want) {
		t.Errorf("unsets = %v, want %v", unset, want)
	}
}

func TestUpdateOptionsMetadataEditsRefusesABadKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ set, unset []string }{
		"a set pair with no =":         {set: []string{"retry=2", "bare"}},
		"a set pair with an empty key": {set: []string{"=v"}},
		"an empty unset key":           {unset: []string{""}},
	} {
		if _, _, err := MetadataEdits(tc.set, tc.unset); err == nil {
			t.Errorf("MetadataEdits with %s = nil error, want a refusal", name)
		}
	}
}

func TestUpdateOptionsCheckAcceptanceGuardNeedsAcceptance(t *testing.T) {
	t.Parallel()
	text := "- [x] one"
	if err := CheckAcceptanceGuard(UpdateOptions{IfAcceptance: "d"}); err == nil {
		t.Error("a guard with no Acceptance = nil, want a refusal")
	}
	if err := CheckAcceptanceGuard(UpdateOptions{IfAcceptance: "d", Acceptance: &text}); err != nil {
		t.Errorf("a guard with Acceptance = %v, want nil", err)
	}
}
