package server

import (
	"context"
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

// A proxy naming the holder closes the held issue as that actor; every other
// named close is refused, and gt-held stays open.
func TestCloseIssuesNamedActor(t *testing.T) {
	t.Parallel()
	t.Run("proxy names the holder and the store is handed that name", func(t *testing.T) {
		t.Parallel()
		st := newCloseFake(t)
		if code, body := writeCallAs(t, "proxy-token", "POST", writeServer(t, st).URL+"/v1/issues:close", `{"ids":["gt-held"],"actor":"`+holder+`"}`); code != 204 || body != "" {
			t.Fatalf("proxy close as the holder = %d %q, want 204", code, body)
		}
		if got := statusOf(t, st, "gt-held"); got != "closed" {
			t.Errorf("gt-held status = %q, want closed", got)
		}
		if want := (api.Identity{Actor: holder, Scope: api.ScopeProxy}); len(st.calls) != 1 || st.calls[0] != want {
			t.Errorf("store saw closes %+v, want one as %+v", st.calls, want)
		}
	})
	for _, tc := range []struct {
		name, tok, body, msg string
		code                 int
		kind                 api.Kind
	}{
		{"a seat naming another actor is refused 403", "good-token", `{"ids":["gt-held"],"actor":"` + holder + `"}`, "", 403, api.KindForbidden},
		{"a proxy naming a non-holder gets the assigned-to conflict", "proxy-token", `{"ids":["gt-held"],"actor":"town/crew/alice"}`, "not to town/crew/alice", 409, api.KindConflict},
		{"a blank actor is refused as bad input", "proxy-token", `{"ids":["gt-free"],"actor":"  "}`, "", 400, api.KindInvalid},
	} {
		t.Run(tc.name+" before the store", func(t *testing.T) {
			t.Parallel()
			st := newCloseFake(t)
			code, body := writeCallAs(t, tc.tok, "POST", writeServer(t, st).URL+"/v1/issues:close", tc.body)
			if e := decodeErr(t, body); code != tc.code || e.Kind != tc.kind || !strings.Contains(e.Message, tc.msg) || len(st.calls) != 0 {
				t.Errorf("close = %d %q with %d store calls, want %d %s naming %q and none", code, body, len(st.calls), tc.code, tc.kind, tc.msg)
			}
			if got := statusOf(t, st, "gt-held"); got != "open" {
				t.Errorf("gt-held status = %q, want open", got)
			}
		})
	}
}
