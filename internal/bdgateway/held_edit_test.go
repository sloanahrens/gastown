package bdgateway

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// TestHeldEditCheck: an operator text edit of a hooked bead is refused unless the
// actor is its assignee or the call names it with --if-assignee=, and a failed read
// lets the call through with one log line.
func TestHeldEditCheck(t *testing.T) {
	t.Parallel()
	const refusal = "bead gt-abc1 is hooked and held by a: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=a, attached with = as one word (a separate --if-assignee <assignee> is not read as the guard)"
	tests := []struct {
		name, actor string
		argv        []string
		want        string
		wantLogs    []string
	}{
		{"another actor", "b", []string{"update", "gt-abc1", "--description=x"}, refusal, nil},
		{"the assignee", "a", []string{"update", "gt-abc1", "--description=x"}, "", nil},
		{"a matching --if-assignee", "b", []string{"update", "gt-abc1", "--description=x", "--if-assignee=a"}, "", nil},
		{"attached -d", "b", []string{"update", "gt-abc1", "-dx"}, refusal, nil},
		{"a read error", "b", []string{"update", "gt-zzz9", "--description=x"}, "", []string{"heldedit: reading gt-zzz9: not found; the edit is not checked"}},
	}
	beads := map[string]heldBead{"gt-abc1": {Status: "hooked", Assignee: "a"}}
	read := func(id string) (heldBead, error) {
		b, ok := beads[id]
		if !ok {
			return heldBead{}, errors.New("not found")
		}
		return b, nil
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logged []string
			logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			got := heldEditCheck(tt.argv[0], tt.argv, TokenOperator, tt.actor, read, logf)
			if got != tt.want || !slices.Equal(logged, tt.wantLogs) {
				t.Fatalf("heldEditCheck(%q, actor %q) = %q, logged %q; want %q and logged %q", tt.argv, tt.actor, got, logged, tt.want, tt.wantLogs)
			}
		})
	}
}
