package beads

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestIssueCarriesOwnerInJSON: bd's JSON carries a bead's owner as an owner
// member, which decodes into Issue.Owner; an issue with no owner marshals with
// no owner key, as bd leaves the member out.
func TestIssueCarriesOwnerInJSON(t *testing.T) {
	t.Parallel()
	t.Run("decodes the owner bd prints", func(t *testing.T) {
		t.Parallel()
		var got Issue
		if err := json.Unmarshal([]byte(`{"id":"gt-a","owner":"town/crew/owner-man"}`), &got); err != nil {
			t.Fatalf("decoding bd's JSON: %v", err)
		}
		if got.Owner != "town/crew/owner-man" {
			t.Errorf("Owner = %q, want %q", got.Owner, "town/crew/owner-man")
		}
	})
	t.Run("marshals no owner key when there is none", func(t *testing.T) {
		t.Parallel()
		b, err := json.Marshal(Issue{ID: "gt-a"})
		if err != nil {
			t.Fatalf("encoding the issue: %v", err)
		}
		if strings.Contains(string(b), `"owner"`) {
			t.Errorf("marshaled issue = %s, want no owner key", b)
		}
	})
}
