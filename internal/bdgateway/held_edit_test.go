package bdgateway

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// TestHeldEditCheck: an operator text edit of a hooked or in_progress bead is refused
// unless the actor is its assignee or the call names it with --if-assignee=, and a
// failed read lets the call through with one log line. A daemon call, an update that
// edits no text, and a bead with no assignee pass; the daemon call and the no-text
// update never read the bead.
func TestHeldEditCheck(t *testing.T) {
	t.Parallel()
	const refusal = "bead gt-abc1 is hooked and held by a: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=a, attached with = as one word (a separate --if-assignee <assignee> is not read as the guard)"
	const progRefusal = "bead gt-prog1 is in_progress and held by a: comment on it instead of editing its text; an edit passes as the assignee or with --if-assignee=a, attached with = as one word (a separate --if-assignee <assignee> is not read as the guard)"
	tests := []struct {
		name, actor string
		argv        []string
		want        string
		wantLogs    []string
		class       TokenClass
		noRead      bool
	}{
		{"another actor", "b", []string{"update", "gt-abc1", "--description=x"}, refusal, nil, TokenOperator, false},
		{"the assignee", "a", []string{"update", "gt-abc1", "--description=x"}, "", nil, TokenOperator, false},
		{"a matching --if-assignee", "b", []string{"update", "gt-abc1", "--description=x", "--if-assignee=a"}, "", nil, TokenOperator, false},
		{"attached -d", "b", []string{"update", "gt-abc1", "-dx"}, refusal, nil, TokenOperator, false},
		{"a read error", "b", []string{"update", "gt-zzz9", "--description=x"}, "", []string{"heldedit: reading gt-zzz9: not found; the edit is not checked"}, TokenOperator, false},
		{"an in_progress bead", "b", []string{"update", "gt-prog1", "--description=x"}, progRefusal, nil, TokenOperator, false},
		{"an open bead with no assignee", "b", []string{"update", "gt-open1", "--description=x"}, "", nil, TokenOperator, false},
		{"a daemon-class call", "b", []string{"update", "gt-abc1", "--description=x"}, "", nil, TokenDaemon, true},
		{"an update with no text flag", "b", []string{"update", "gt-abc1", "--status=open"}, "", nil, TokenOperator, true},
		{"an in_progress bead with no assignee", "b", []string{"update", "gt-idle1", "--description=x"}, "", nil, TokenOperator, false},
		{"a hooked bead with no assignee", "b", []string{"update", "gt-idle2", "--description=x"}, "", nil, TokenOperator, false},
		{"--body-file=- on a hooked bead", "b", []string{"update", "gt-abc1", "--body-file=-"}, refusal, nil, TokenOperator, false},
	}
	beads := map[string]heldBead{
		"gt-abc1":  {Status: "hooked", Assignee: "a"},
		"gt-prog1": {Status: "in_progress", Assignee: "a"},
		"gt-open1": {Status: "open"},
		"gt-idle1": {Status: "in_progress"},
		"gt-idle2": {Status: "hooked"},
	}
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
			reads := 0
			counted := func(id string) (heldBead, error) { reads++; return read(id) }
			got := heldEditCheck(tt.argv[0], tt.argv, tt.class, tt.actor, counted, logf)
			if got != tt.want || !slices.Equal(logged, tt.wantLogs) {
				t.Fatalf("heldEditCheck(%q, actor %q) = %q, logged %q; want %q and logged %q", tt.argv, tt.actor, got, logged, tt.want, tt.wantLogs)
			}
			if tt.noRead && reads > 0 {
				t.Fatalf("heldEditCheck(%q) read %d beads; want none", tt.argv, reads)
			}
		})
	}
}

// TestParseHeldBead: each shape bd show --json prints yields the bead's status and
// assignee, a missing assignee reads as empty, and a bad or non-string field is an error.
func TestParseHeldBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in string
		want     heldBead
		wantErr  bool
	}{
		{"an array", `[{"status":"hooked","assignee":"a"}]`, heldBead{"hooked", "a"}, false},
		{"a bare object", `{"status":"in_progress","assignee":"a"}`, heldBead{"in_progress", "a"}, false},
		{"a wrapped array", `{"schema_version":1,"data":[{"status":"hooked","assignee":"a"}]}`, heldBead{"hooked", "a"}, false},
		{"a wrapped object", `{"schema_version":1,"data":{"status":"hooked","assignee":"a"}}`, heldBead{"hooked", "a"}, false},
		{"no assignee", `[{"status":"open"}]`, heldBead{Status: "open"}, false},
		{"a plain object with schema_version and no data", `{"schema_version":1,"status":"hooked","assignee":"a"}`, heldBead{"hooked", "a"}, false},
		{"invalid JSON", `[{"status":`, heldBead{}, true},
		{"an empty array", `[]`, heldBead{}, true},
		{"a number", `42`, heldBead{}, true},
		{"a non-string status", `[{"status":5}]`, heldBead{}, true},
		{"a non-string assignee", `{"status":"hooked","assignee":5}`, heldBead{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseHeldBead([]byte(tt.in))
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseHeldBead(%s) error = %v; want error %t", tt.in, err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("parseHeldBead(%s) = %+v; want %+v", tt.in, got, tt.want)
			}
		})
	}
}
