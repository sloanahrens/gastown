package store

import (
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
)

// TestUpdateMayReassign drives the reassignment decision in updateInTx: a
// holder's claim is taken only by a scope that may act for others, and the
// unit tier has no database, so the decision is tested here and the call site
// by the contract rows in tracker/contract/cases_update.go.
func TestUpdateMayReassign(t *testing.T) {
	t.Parallel() // unit tier: pure
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name   string
		next   *string
		holder string
		actor  string
		scope  api.Scope
		want   bool
	}{
		{"a patch that does not reassign", nil, "alice", "bob", api.ScopeSeat, true},
		{"the holder reassigns its own issue", str("bob"), "alice", "alice", api.ScopeSeat, true},
		{"an unheld issue is assigned by a seat", str("bob"), "", "bob", api.ScopeSeat, true},
		{"an unchanged assignee is kept by a seat that is not the holder", str("alice"), "alice", "bob", api.ScopeSeat, true},
		{"a seat that is not the holder is refused", str("bob"), "alice", "carol", api.ScopeSeat, false},
		{"a proxy takes a held issue", str("bob"), "alice", "town/proxy", api.ScopeProxy, true},
		{"an admin takes a held issue", str("bob"), "alice", "town/daemon", api.ScopeAdmin, true},
	} {
		if got := mayReassign(tc.next, tc.holder, tc.actor, tc.scope); got != tc.want {
			t.Errorf("%s: mayReassign = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAppendNote(t *testing.T) {
	t.Parallel() // unit tier: pure
	for _, tc := range []struct{ have, add, want string }{
		{"", "first", "first"},
		{"first", "second", "first\nsecond"},
		{"first\n", "second", "first\nsecond"},
		{"first", "", "first"},
	} {
		if got := appendNote(tc.have, tc.add); got != tc.want {
			t.Errorf("appendNote(%q, %q) = %q, want %q", tc.have, tc.add, got, tc.want)
		}
	}
}

func TestBuiltinStatuses(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"open", "in_progress", "closed", "deferred", "hooked"} {
		if !isBuiltinStatus(s) {
			t.Errorf("%q should be a built-in status", s)
		}
	}
	for _, s := range []string{"", "Open", "done", "wip", "staged_ready"} {
		if isBuiltinStatus(s) {
			t.Errorf("%q is not a built-in status (custom ones live in tracker.custom_statuses)", s)
		}
	}
}
