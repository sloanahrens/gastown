package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// TestUpdateAcceptanceGuard drives the if_acceptance decision in updateInTx: a
// guard holds only over the digest of the text the row carries, and a refusal
// is api.ErrGuardFailed. The call under the row lock is covered by the contract
// rows in tracker/contract/cases_update.go.
func TestUpdateAcceptanceGuard(t *testing.T) {
	t.Parallel() // unit tier: pure
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name    string
		guard   *string
		current string
		refused bool
	}{
		{"no guard", nil, "box one", false},
		{"a digest of the text the row carries", str(api.AcceptanceDigest("box one")), "box one", false},
		{"a digest of the text before an amendment", str(api.AcceptanceDigest("box one")), "box one, amended", true},
		{"an empty row against the digest of empty text", str(api.AcceptanceDigest("")), "", false},
		{"an empty row against the digest of text", str(api.AcceptanceDigest("box one")), "", true},
		{"a guard that is not a digest", str("box one"), "box one", true},
	} {
		err := acceptanceGuard("gt-a", tc.guard, tc.current)
		if tc.refused != errors.Is(err, api.ErrGuardFailed) || (!tc.refused && err != nil) {
			t.Errorf("%s: acceptanceGuard = %v, want refused=%v", tc.name, err, tc.refused)
		}
	}
}

// TestUpdateRevisionGuard drives if_revision in updateInTx against a row at
// revision 1: the revision it read passes and writes, while a stale one and 0
// are refused as api.ErrGuardFailed and write nothing.
func TestUpdateRevisionGuard(t *testing.T) {
	t.Parallel() // unit tier: no database
	zero, one, two := int64(0), int64(1), int64(2)
	title := "renamed"
	for _, tc := range []struct {
		name    string
		guard   *int64
		refused bool
	}{
		{"no guard", nil, false},
		{"the revision the row carries", &one, false},
		{"a stale revision", &two, true},
		{"zero is a value", &zero, true},
	} {
		err := revisionGuard("gt-a", tc.guard, 1)
		joined := errors.Join(err, nil)
		if tc.refused != errors.Is(err, api.ErrGuardFailed) || tc.refused != errors.Is(joined, api.ErrGuardFailed) || (!tc.refused && (err != nil || joined != nil)) {
			t.Errorf("%s: revisionGuard = %v, joined = %v, want refused=%v", tc.name, err, joined, tc.refused)
		}
		tx := &guardTx{revision: 1}
		err = updateInTx(context.Background(), tx, "gt-a", api.UpdatePatch{Title: &title}, api.Guard{IfRevision: tc.guard})
		if tc.refused != errors.Is(err, api.ErrGuardFailed) || (!tc.refused && err != nil) || tc.refused != (tx.writes == 0) {
			t.Errorf("%s: updateInTx = %v, writes = %d, want refused=%v", tc.name, err, tx.writes, tc.refused)
		}
	}
}

// TestUpdateMayRewriteDescription: a seat-scope polecat or malformed seat path may not change a description; unchanged, absent, crew, empty scope, proxy and admin pass.
func TestUpdateMayRewriteDescription(t *testing.T) {
	t.Parallel() // unit tier: pure
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name    string
		next    *string
		current string
		actor   string
		scope   api.Scope
		want    bool
	}{
		{"a polecat seat changing the description", str("after"), "before", "gastown/polecats/furiosa", api.ScopeSeat, false},
		{"a seat actor whose path is not three segments", str("after"), "before", "town/crew", api.ScopeSeat, false},
		{"a polecat seat with four path segments", str("after"), "before", "gastown/polecats/furiosa/extra", api.ScopeSeat, false},
		{"a seat actor with an empty middle segment", str("after"), "before", "a//b", api.ScopeSeat, false},
		{"a seat actor with an empty last segment", str("after"), "before", "town/crew/", api.ScopeSeat, false},
		{"a polecat seat sending the unchanged description", str("before"), "before", "gastown/polecats/furiosa", api.ScopeSeat, true},
		{"a patch with no description", nil, "before", "gastown/polecats/furiosa", api.ScopeSeat, true},
		{"a crew seat changing the description", str("after"), "before", "town/crew/seagull", api.ScopeSeat, true},
		{"an empty scope changing the description", str("after"), "before", "gastown/polecats/furiosa", "", true},
		{"a proxy changing the description", str("after"), "before", "gastown/polecats/furiosa", api.ScopeProxy, true},
		{"an admin changing the description", str("after"), "before", "gastown/polecats/furiosa", api.ScopeAdmin, true},
	} {
		if got := mayRewriteDescription(tc.next, tc.current, tc.actor, tc.scope); got != tc.want {
			t.Errorf("%s: mayRewriteDescription = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// guardTx serves the row lockIssue reads and counts writes; the nil pgx.Tx panics on any other statement.
type guardTx struct {
	pgx.Tx
	description string
	acceptance  string
	revision    int64
	writes      int
}

func (g *guardTx) QueryRow(context.Context, string, ...any) pgx.Row { return g }
func (g *guardTx) Scan(dest ...any) error {
	*dest[0].(*string), *dest[1].(*string), *dest[4].(*string) = "title", g.description, "open"
	*dest[2].(*string), *dest[3].(*string), *dest[5].(*string) = g.acceptance, "", ""
	*dest[6].(*int), *dest[7].(*bool) = 0, false
	// dest[9] is defer_until, left NULL.
	*dest[10].(*[]byte) = []byte("{}")
	*dest[11].(*int64) = g.revision
	return nil
}
func (g *guardTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	g.writes++
	return pgconn.CommandTag{}, nil
}

// updateInTx refuses a polecat seat's description change from the context actor, not patch.Actor, before any write.
func TestUpdateRefusesPolecatDescriptionBeforeWriting(t *testing.T) {
	t.Parallel() // unit tier: no database
	after := "after"
	ctx := api.WithIdentity(context.Background(), api.Identity{Actor: "gastown/polecats/furiosa", Scope: api.ScopeSeat})
	tx := &guardTx{}
	err := updateInTx(ctx, tx, "gt-a", api.UpdatePatch{Description: &after, Actor: "town/crew/seagull"}, api.Guard{})
	if !errors.Is(err, api.ErrGuardFailed) {
		t.Errorf("updateInTx = %v, want api.ErrGuardFailed", err)
	}
}

// TestUpdateTickOnlyAcceptance drives the seat acceptance rule through
// updateInTx: only crew and an empty scope rewrite criteria without ticking.
func TestUpdateTickOnlyAcceptance(t *testing.T) {
	t.Parallel() // unit tier: no database
	const b = "- [ ] one\n- [x] two"
	for _, tc := range []struct {
		name, desc, cur, next, actor string
		scope                        api.Scope
		refused                      bool
	}{
		{"tick", "", b, "- [x] one\n- [x] two", "gastown/polecats/furiosa", api.ScopeSeat, false},
		{"reworded", "", b, "- [x] one!\n- [x] two", "gastown/polecats/furiosa", api.ScopeSeat, true},
		{"added", "", b, "- [x] one\n- [x] two\n- [ ] three", "gastown/polecats/furiosa", api.ScopeSeat, true},
		{"unticked", "", b, "- [ ] one\n- [ ] two", "gastown/polecats/furiosa", api.ScopeSeat, true},
		{"malformed actor", "", b, "- [ ] new", "town/crew", api.ScopeSeat, true},
		{"a//b actor", "", b, "- [ ] new", "a//b", api.ScopeSeat, true},
		{"crew rewrites", "", b, "- [ ] new", "town/crew/seagull", api.ScopeSeat, false},
		{"empty scope rewrites", "", b, "- [ ] new", "gastown/polecats/furiosa", "", false},
		{"blank field ticks section", "x\n\n## Acceptance\n- [ ] one\n", "", "- [x] one", "gastown/polecats/furiosa", api.ScopeSeat, false},
		{"blank field refuses other", "x\n\n## Acceptance\n- [ ] one\n", "", "- [ ] other", "gastown/polecats/furiosa", api.ScopeSeat, true},
	} {
		tx := &guardTx{description: tc.desc, acceptance: tc.cur}
		ctx := api.WithIdentity(context.Background(), api.Identity{Actor: tc.actor, Scope: tc.scope})
		err := updateInTx(ctx, tx, "gt-a", api.UpdatePatch{Acceptance: &tc.next}, api.Guard{})
		if tc.refused != errors.Is(err, api.ErrGuardFailed) || (!tc.refused && err != nil) || tc.refused != (tx.writes == 0) {
			t.Errorf("%s: updateInTx = %v, writes = %d, want refused %v", tc.name, err, tx.writes, tc.refused)
		}
	}
}

// TestDescriptionAcceptance reads the Acceptance section as gt does: a heading
// inside a fenced code block is body text, so it neither opens nor ends a section.
func TestDescriptionAcceptance(t *testing.T) {
	t.Parallel() // unit tier: pure
	for _, tc := range []struct{ name, desc, want string }{
		{"fenced heading inside the section", "## Acceptance\n- [ ] one\n```\n## example\nmore\n```\n- [ ] two", "- [ ] one\n```\n## example\nmore\n```\n- [ ] two"},
		{"fenced acceptance example before the heading", "```\n## Acceptance\nexample\n```\n\n## Acceptance\n- [ ] one", "- [ ] one"},
		{"tilde fence inside the section", "## Acceptance\n~~~\n## code\n~~~\n- [ ] one", "~~~\n## code\n~~~\n- [ ] one"},
		{"a different marker does not close the fence", "## Acceptance\n~~~\n```\n## example\n~~~\n- [ ] one", "~~~\n```\n## example\n~~~\n- [ ] one"},
		{"inline backticks are not a fence", "## Acceptance\n```inline```\n## Notes\n- [ ] one", "```inline```"},
	} {
		if got := descriptionAcceptance(tc.desc); got != tc.want {
			t.Errorf("%s: descriptionAcceptance = %q, want %q", tc.name, got, tc.want)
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
	for _, s := range []string{"open", "in_progress", "blocked", "closed", "deferred", "hooked"} {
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

func TestMetadataChanges(t *testing.T) {
	t.Parallel() // unit tier: pure
	cur := map[string]json.RawMessage{"retry": json.RawMessage(`"1"`), "legacy": json.RawMessage(`{"a":1}`)}
	for _, tc := range []struct {
		patch api.UpdatePatch
		want  []string
	}{
		{api.UpdatePatch{SetMetadata: map[string]string{"k": "v", "retry": "2"}}, []string{"k", "retry"}},
		{api.UpdatePatch{SetMetadata: map[string]string{"retry": "1"}}, nil},
		{api.UpdatePatch{SetMetadata: map[string]string{"legacy": "x"}}, []string{"legacy"}},
		{api.UpdatePatch{UnsetMetadata: []string{"retry", "never"}}, []string{"retry"}},
	} {
		if got := metadataChanges(cur, tc.patch); !slices.Equal(got, tc.want) {
			t.Errorf("metadataChanges(%+v) = %v, want %v", tc.patch, got, tc.want)
		}
	}
}

func TestMetadataJSON(t *testing.T) {
	t.Parallel() // unit tier: pure
	cur := map[string]json.RawMessage{"legacy": json.RawMessage(`{"a":1}`), "gone": json.RawMessage(`"x"`)}
	got, err := metadataJSON(cur, api.UpdatePatch{SetMetadata: map[string]string{"k": "v"}, UnsetMetadata: []string{"gone", "never"}})
	if want := `{"k":"v","legacy":{"a":1}}`; err != nil || got != want {
		t.Errorf("metadataJSON = %q, %v, want %s: unrelated keys are kept as stored", got, err, want)
	}
	if _, err := metadataJSON(map[string]json.RawMessage{"bad": json.RawMessage(`{`)}, api.UpdatePatch{}); err == nil {
		t.Error("metadataJSON of an invalid stored value = nil error, want one")
	}
	for _, b := range []string{`[1]`, `{`, `"s"`} {
		if _, err := parseMetadata([]byte(b)); err == nil {
			t.Errorf("parseMetadata(%s) = nil error, want one: a stored value that is not an object is refused", b)
		}
	}
}

func TestValidateMetadataPatch(t *testing.T) {
	t.Parallel() // unit tier: pure
	for _, tc := range []struct {
		patch api.UpdatePatch
		bad   bool
	}{
		{api.UpdatePatch{SetMetadata: map[string]string{"": "v"}}, true},
		{api.UpdatePatch{UnsetMetadata: []string{""}}, true},
		{api.UpdatePatch{SetMetadata: map[string]string{"k": "v"}, UnsetMetadata: []string{"k"}}, true},
	} {
		if err := validatePatch(tc.patch); (err != nil) != tc.bad || (tc.bad && !errors.Is(err, api.ErrInvalid)) {
			t.Errorf("validatePatch(%+v) = %v, want invalid %v", tc.patch, err, tc.bad)
		}
	}
}
