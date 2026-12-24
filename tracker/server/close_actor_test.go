package server

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store/storetest"
)

// holder holds gt-held; gt-free is held by nobody.
const holder = "town/crew/overseer"

// closeRecorder keeps each close's actor and scope; the fake keeps no events.
type closeRecorder struct {
	*storetest.Fake
	calls []api.Identity
}

func (c *closeRecorder) CloseIssues(ctx context.Context, ids []string, reason string, force bool) error {
	c.calls = append(c.calls, api.Identity{Actor: api.ActorFrom(ctx), Scope: api.ScopeFrom(ctx)})
	return c.Fake.CloseIssues(ctx, ids, reason, force)
}

func newCloseFake(t *testing.T) *closeRecorder {
	t.Helper()
	f := storetest.NewFake()
	for _, p := range []api.CreateParams{{ID: "gt-held", Title: "held", Assignee: holder}, {ID: "gt-free", Title: "free"}} {
		if _, err := f.CreateIssue(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return &closeRecorder{Fake: f}
}

func statusOf(t *testing.T, st *closeRecorder, id string) string {
	t.Helper()
	got, err := st.GetIssues(t.Context(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return got[id].Status
}

// A proxy naming the holder and a seat naming itself close as that actor. A
// seat naming another gets 403 and a blank name 400 before the store; the
// holder check runs inside the store, so a proxy naming a non-holder gets its
// 409 conflict. Every refused close leaves the issue open.
func TestCloseIssuesNamedActor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tok, id, body, msg, status string
		code                             int
		kind                             api.Kind
		want                             []api.Identity
	}{
		{"a proxy naming the holder closes as that name", "proxy-token", "gt-held", `{"ids":["gt-held"],"actor":"` + holder + `"}`, "", "closed", 204, "", []api.Identity{{Actor: holder, Scope: api.ScopeProxy}}},
		{"a seat naming its own actor closes as itself", "good-token", "gt-free", `{"ids":["gt-free"],"actor":"town/crew/dipper"}`, "", "closed", 204, "", []api.Identity{{Actor: "town/crew/dipper", Scope: api.ScopeSeat}}},
		{"a seat naming another actor is refused 403", "good-token", "gt-held", `{"ids":["gt-held"],"actor":"` + holder + `"}`, "", "open", 403, api.KindForbidden, nil},
		{"a proxy naming a non-holder gets the assigned-to conflict", "proxy-token", "gt-held", `{"ids":["gt-held"],"actor":"town/crew/alice"}`, "not to town/crew/alice", "open", 409, api.KindConflict, []api.Identity{{Actor: "town/crew/alice", Scope: api.ScopeProxy}}},
		{"a blank actor is refused as bad input", "proxy-token", "gt-free", `{"ids":["gt-free"],"actor":"  "}`, "", "open", 400, api.KindInvalid, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := newCloseFake(t)
			code, body := writeCallAs(t, tc.tok, "POST", writeServer(t, st).URL+"/v1/issues:close", tc.body)
			if tc.kind == "" {
				if code != tc.code || body != "" {
					t.Fatalf("close = %d %q, want %d", code, body, tc.code)
				}
			} else if e := decodeErr(t, body); code != tc.code || e.Kind != tc.kind || !strings.Contains(e.Message, tc.msg) {
				t.Errorf("close = %d %q, want %d %s naming %q", code, body, tc.code, tc.kind, tc.msg)
			}
			if !slices.Equal(st.calls, tc.want) {
				t.Errorf("store saw closes %+v, want %+v", st.calls, tc.want)
			}
			if got := statusOf(t, st, tc.id); got != tc.status {
				t.Errorf("%s status = %q, want %q", tc.id, got, tc.status)
			}
		})
	}
}
