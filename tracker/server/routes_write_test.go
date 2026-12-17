package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/tracker/api"
	"github.com/steveyegge/gastown/tracker/store"
)

// writeStub records what each write method received; any other method panics
// on the nil embedded interface, which a test shows as a failure.
type writeStub struct {
	store.Store
	create   func(ctx context.Context, p api.CreateParams) (api.Issue, error)
	update   func(ctx context.Context, id string, patch api.UpdatePatch, g api.Guard) error
	claim    func(ctx context.Context, id string) error
	release  func(ctx context.Context, id string) error
	transfer func(ctx context.Context, id, status, assignee string) error
	close    func(ctx context.Context, ids []string, reason string, force bool) error
	del      func(ctx context.Context, ids []string) error
	config   func(ctx context.Context, key, value string) error
}

func (s writeStub) CreateIssue(ctx context.Context, p api.CreateParams) (api.Issue, error) {
	return s.create(ctx, p)
}

func (s writeStub) UpdateIssue(ctx context.Context, id string, p api.UpdatePatch, g api.Guard) error {
	return s.update(ctx, id, p, g)
}

func (s writeStub) Claim(ctx context.Context, id string) error { return s.claim(ctx, id) }

func (s writeStub) Release(ctx context.Context, id string) error { return s.release(ctx, id) }

func (s writeStub) Transfer(ctx context.Context, id, status, assignee string) error {
	return s.transfer(ctx, id, status, assignee)
}

func (s writeStub) CloseIssues(ctx context.Context, ids []string, reason string, force bool) error {
	return s.close(ctx, ids, reason, force)
}

func (s writeStub) DeleteIssues(ctx context.Context, ids []string) error { return s.del(ctx, ids) }

func (s writeStub) ConfigSet(ctx context.Context, key, value string) error {
	return s.config(ctx, key, value)
}

func writeServer(t *testing.T, st store.Store) *httptest.Server {
	t.Helper()
	s := New(Config{Auth: fakeAuth{"good-token": "town/crew/dipper", "admin-token": "town/daemon", "proxy-token": "town/proxy"}, Health: fakeHealth{}, SchemaLevel: 3, Store: st})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// tokenFor is the token a write route takes in these tests: delete is
// admin-only, every other write takes a seat.
func tokenFor(path string) string {
	if path == "/v1/issues:delete" {
		return "admin-token"
	}
	return "good-token"
}

func writeCall(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	return writeCallAs(t, "good-token", method, url, body)
}

// writeCallAs sends a write with tok, a seat token unless the test names the
// admin one.
func writeCallAs(t *testing.T, tok, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set(api.SchemaHeader, "3")
	resp, err := writeHTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// writeHTTP bounds every request, so a handler that hangs fails the test fast,
// and owns its transport with keep-alives off: httptest's Server.Close closes
// http.DefaultTransport's idle connections, so a sibling's cleanup could drop
// the connection under an in-flight write, and a write is not retried
// (gt-djzxe, gt-vcgnd).
var writeHTTP = &http.Client{
	Timeout:   5 * time.Second,
	Transport: &http.Transport{DisableKeepAlives: true},
}

const tokenActor = "town/crew/dipper"

func okStub() writeStub {
	return writeStub{
		create:   func(context.Context, api.CreateParams) (api.Issue, error) { return api.Issue{ID: "gt-new"}, nil },
		update:   func(context.Context, string, api.UpdatePatch, api.Guard) error { return nil },
		claim:    func(context.Context, string) error { return nil },
		release:  func(context.Context, string) error { return nil },
		transfer: func(context.Context, string, string, string) error { return nil },
		close:    func(context.Context, []string, string, bool) error { return nil },
		del:      func(context.Context, []string) error { return nil },
		config:   func(context.Context, string, string) error { return nil },
	}
}

// A sibling test's cleanup calls httptest.Server.Close, which closes
// http.DefaultTransport's idle connections -- including the one this test's next
// write would be handed -- and a write that loses its connection is not retried
// (gt-djzxe). So writeHTTP holds no connection between requests: after a
// sibling's cleanup it still opens a fresh one for each write (gt-ivx7r).
func TestASiblingServersCleanupCannotBreakTheWriteClient(t *testing.T) {
	t.Parallel()
	var conns atomic.Int64
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ts.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	ts.Start()
	t.Cleanup(ts.Close)
	sibling := writeServer(t, okStub())
	write := func(i int) {
		t.Helper()
		if code, body := writeCall(t, "POST", ts.URL, `{"title":"t"}`); code != http.StatusNoContent {
			t.Fatalf("write %d = %d %q, want 204", i, code, body)
		}
	}
	write(0)
	sibling.Close() // exactly what the sibling test's t.Cleanup(ts.Close) does
	write(1)
	write(2)
	if got := conns.Load(); got != 3 {
		t.Errorf("three writes after a sibling's cleanup opened %d connections, want 3 (no connection survives the cleanup for reuse)", got)
	}
}

// Unit tier: httptest, stub store, no Postgres; milliseconds per case.
func TestCreateUsesTheTokensActorAnswers201AndPassesTheParams(t *testing.T) {
	t.Parallel()
	var got api.CreateParams
	var ctxActor string
	st := okStub()
	st.create = func(ctx context.Context, p api.CreateParams) (api.Issue, error) {
		got, ctxActor = p, api.ActorFrom(ctx)
		return api.Issue{ID: "gt-new", Title: p.Title}, nil
	}
	ts := writeServer(t, st)
	code, body := writeCall(t, "POST", ts.URL+"/v1/issues", `{"title":"t","rig":"gt","priority":2,"actor":"mallory","labels":["x"]}`)
	if code != 201 || !strings.Contains(body, `"id":"gt-new"`) {
		t.Fatalf("create = %d %q, want 201 with the issue", code, body)
	}
	if got.Actor != tokenActor || ctxActor != tokenActor {
		t.Errorf("actor = %q (params) / %q (context), want the token's %q and not the body's mallory", got.Actor, ctxActor, tokenActor)
	}
	if got.Title != "t" || got.Rig != "gt" || got.Priority != 2 || len(got.Labels) != 1 {
		t.Errorf("params = %+v, want the body passed through", got)
	}
}

func TestUpdateUsesTheTokensActorTheIDAndTheGuardAnswers204(t *testing.T) {
	t.Parallel()
	var id string
	var patch api.UpdatePatch
	var guard api.Guard
	var ctxActor string
	st := okStub()
	st.update = func(ctx context.Context, i string, p api.UpdatePatch, g api.Guard) error {
		id, patch, guard, ctxActor = i, p, g, api.ActorFrom(ctx)
		return nil
	}
	ts := writeServer(t, st)
	code, body := writeCall(t, "PATCH", ts.URL+"/v1/issues/gt-abc", `{"patch":{"title":"new","actor":"mallory"},"guard":{"if_assignee":"me"}}`)
	if code != 204 || body != "" {
		t.Fatalf("update = %d %q, want 204 and no body", code, body)
	}
	if id != "gt-abc" || patch.Actor != tokenActor || ctxActor != tokenActor || patch.Title == nil || *patch.Title != "new" || guard.IfAssignee == nil || *guard.IfAssignee != "me" {
		t.Errorf("got id=%q patch=%+v guard=%+v ctxActor=%q", id, patch, guard, ctxActor)
	}
}

// A seat's PATCH that reassigns an issue another actor holds reaches the store
// with the seat's identity, and the store's refusal answers 409 guard_failed
// naming the holder. The holder rule itself is in the store's contract cases.
func TestReassignOfAHeldIssueReachesTheStoreAsTheSeatAnd409sItsRefusal(t *testing.T) {
	t.Parallel()
	var scope api.Scope
	var ctxActor string
	st := okStub()
	st.update = func(ctx context.Context, _ string, p api.UpdatePatch, _ api.Guard) error {
		scope, ctxActor = api.ScopeFrom(ctx), api.ActorFrom(ctx)
		if p.Assignee != nil {
			return api.GuardFailed(`gt-abc is held by "alice"; only the holder can reassign it`)
		}
		return nil
	}
	ts := writeServer(t, st)
	code, body := writeCall(t, "PATCH", ts.URL+"/v1/issues/gt-abc", `{"patch":{"assignee":"dipper"}}`)
	if e := decodeErr(t, body); code != 409 || e.Kind != api.KindGuardFailed || !strings.Contains(e.Message, `held by "alice"`) {
		t.Errorf("seat reassign = %d %q, want 409 guard_failed naming the holder", code, body)
	}
	if ctxActor != tokenActor || scope != api.ScopeSeat {
		t.Errorf("store saw actor %q scope %q, want %q seat", ctxActor, scope, tokenActor)
	}
}

// The admin token reaches the store with admin scope, so the store can let the
// daemon recover a dead holder's bead.
func TestReassignByTheAdminTokenReachesTheStoreWithAdminScope(t *testing.T) {
	t.Parallel()
	var scope api.Scope
	st := okStub()
	st.update = func(ctx context.Context, _ string, _ api.UpdatePatch, _ api.Guard) error {
		scope = api.ScopeFrom(ctx)
		return nil
	}
	ts := writeServer(t, st)
	if code, body := writeCallAs(t, "admin-token", "PATCH", ts.URL+"/v1/issues/gt-abc", `{"patch":{"assignee":"dipper"},"guard":{"if_assignee":"alice"}}`); code != 204 || body != "" {
		t.Fatalf("admin reassign = %d %q, want 204", code, body)
	}
	if scope != api.ScopeAdmin {
		t.Errorf("store saw scope %q, want admin", scope)
	}
}

func TestAssignRoutesUseTheTokenActorAndAnswer204(t *testing.T) {
	t.Parallel()
	type call struct{ verb, id, status, assignee, actor string }
	var got []call
	st := okStub()
	st.claim = func(ctx context.Context, id string) error {
		got = append(got, call{"claim", id, "", "", api.ActorFrom(ctx)})
		return nil
	}
	st.release = func(ctx context.Context, id string) error {
		got = append(got, call{"release", id, "", "", api.ActorFrom(ctx)})
		return nil
	}
	st.transfer = func(ctx context.Context, id, status, assignee string) error {
		got = append(got, call{"transfer", id, status, assignee, api.ActorFrom(ctx)})
		return nil
	}
	ts := writeServer(t, st)
	for _, r := range []struct{ path, body string }{
		{"/v1/issues/gt-a/claim", ""},
		{"/v1/issues/gt-a/release", ""},
		{"/v1/issues/gt-a/transfer", `{"status":"hooked","assignee":"bob"}`},
	} {
		if code, body := writeCall(t, "POST", ts.URL+r.path, r.body); code != http.StatusNoContent || body != "" {
			t.Errorf("POST %s = %d %q, want 204 and no body", r.path, code, body)
		}
	}
	want := []call{
		{"claim", "gt-a", "", "", tokenActor},
		{"release", "gt-a", "", "", tokenActor},
		{"transfer", "gt-a", "hooked", "bob", tokenActor},
	}
	if !slices.Equal(got, want) {
		t.Errorf("store calls = %+v, want %+v", got, want)
	}
}

// Unit tier: a transfer body is checked before the store, so a malformed seat
// address or a close in disguise is a 400 and never a write.
func TestTransferRefusesAMalformedBodyBeforeTheStore(t *testing.T) {
	t.Parallel()
	called := false
	st := okStub()
	st.transfer = func(context.Context, string, string, string) error {
		called = true
		return nil
	}
	ts := writeServer(t, st)
	bodies := map[string]string{
		"no assignee":         `{"status":"open"}`,
		"a padded assignee":   `{"assignee":" bob"}`,
		"two assignees":       `{"assignee":"bob carol"}`,
		"a close in disguise": `{"assignee":"bob","status":"closed"}`,
	}
	bodies["an oversized assignee"] = `{"assignee":"` + strings.Repeat("a", api.MaxAssigneeLen+1) + `"}`
	for name, body := range bodies {
		code, resp := writeCall(t, "POST", ts.URL+"/v1/issues/gt-a/transfer", body)
		if e := decodeErr(t, resp); code != http.StatusBadRequest || e.Kind != api.KindInvalid {
			t.Errorf("%s = %d %q, want 400 invalid", name, code, resp)
		}
	}
	if called {
		t.Errorf("the store was called with a malformed transfer body")
	}
}

func TestCloseAndDeletePassTheirArgumentsAndAnswer204(t *testing.T) {
	t.Parallel()
	var closeIDs, delIDs []string
	var reason string
	var force bool
	st := okStub()
	st.close = func(_ context.Context, ids []string, r string, f bool) error {
		closeIDs, reason, force = ids, r, f
		return nil
	}
	st.del = func(_ context.Context, ids []string) error { delIDs = ids; return nil }
	ts := writeServer(t, st)
	// the admin token: a force close needs one (gt-gk7ga)
	if code, body := writeCallAs(t, "admin-token", "POST", ts.URL+"/v1/issues:close", `{"ids":["gt-a","gt-b"],"reason":"done","force":true}`); code != 204 || body != "" {
		t.Errorf("close = %d %q, want 204", code, body)
	}
	if code, body := writeCallAs(t, "admin-token", "POST", ts.URL+"/v1/issues:delete", `{"ids":["gt-c"]}`); code != 204 || body != "" {
		t.Errorf("delete = %d %q, want 204", code, body)
	}
	if len(closeIDs) != 2 || reason != "done" || !force || len(delIDs) != 1 || delIDs[0] != "gt-c" {
		t.Errorf("close got %v %q %v, delete got %v", closeIDs, reason, force, delIDs)
	}
}

// A seat token cannot delete, whatever the issue: the refusal is 403 and the
// store never sees the call. The admin token reaches the store.
func TestDeleteRefusesASeatTokenBeforeTheStore(t *testing.T) {
	t.Parallel()
	var calls int
	st := okStub()
	st.del = func(context.Context, []string) error { calls++; return nil }
	ts := writeServer(t, st)
	if code, body := writeCallAs(t, "good-token", "POST", ts.URL+"/v1/issues:delete", `{"ids":["gt-c"]}`); code != 403 || decodeErr(t, body).Kind != api.KindForbidden {
		t.Errorf("seat delete = %d %q, want 403 forbidden", code, body)
	}
	if calls != 0 {
		t.Errorf("the store saw a refused seat delete %d times, want none", calls)
	}
	if code, body := writeCallAs(t, "admin-token", "POST", ts.URL+"/v1/issues:delete", `{"ids":["gt-c"]}`); code != 204 || body != "" {
		t.Errorf("admin delete = %d %q, want 204", code, body)
	}
	if calls != 1 {
		t.Errorf("the store saw the admin delete %d times, want 1", calls)
	}
}

const forceCloseRefusal = "force close needs a proxy or admin token"

// The force flag skips the close fences (pinned, assigned elsewhere, open
// children, open blockers), so a seat token cannot set it: the request is
// refused before the store, naming the scope, and the proxy and admin tokens'
// reach the store (gt-gk7ga, gt-qr8pe).
func TestForceCloseNeedsProxyOrAdmin(t *testing.T) {
	t.Parallel()
	var calls int
	var force bool
	st := okStub()
	st.close = func(_ context.Context, _ []string, _ string, f bool) error {
		calls++
		force = f
		return nil
	}
	ts := writeServer(t, st)
	code, body := writeCall(t, "POST", ts.URL+"/v1/issues:close", `{"ids":["gt-a"],"force":true}`)
	if e := decodeErr(t, body); code != 403 || e.Kind != api.KindForbidden || e.Message != forceCloseRefusal {
		t.Errorf("seat force close = %d %q, want 403 forbidden %q", code, body, forceCloseRefusal)
	}
	if calls != 0 {
		t.Fatalf("the store saw a refused seat force close %d times, want none", calls)
	}
	if code, body := writeCallAs(t, "admin-token", "POST", ts.URL+"/v1/issues:close", `{"ids":["gt-a"],"force":true}`); code != 204 || body != "" {
		t.Errorf("admin force close = %d %q, want 204", code, body)
	}
	if calls != 1 || !force {
		t.Errorf("the store saw %d closes with force=%v, want one close with force", calls, force)
	}
}

// A patch that sets status closed with force is the close verb's force flag by
// another route, and meets the same fence before the store.
func TestPatchForceCloseNeedsProxyOrAdmin(t *testing.T) {
	t.Parallel()
	var calls int
	var got api.UpdatePatch
	st := okStub()
	st.update = func(_ context.Context, _ string, p api.UpdatePatch, _ api.Guard) error {
		calls++
		got = p
		return nil
	}
	ts := writeServer(t, st)
	body := `{"patch":{"status":"closed","force":true}}`
	code, gotBody := writeCall(t, "PATCH", ts.URL+"/v1/issues/gt-a", body)
	if e := decodeErr(t, gotBody); code != 403 || e.Kind != api.KindForbidden || e.Message != forceCloseRefusal {
		t.Errorf("seat force close by patch = %d %q, want 403 forbidden %q", code, gotBody, forceCloseRefusal)
	}
	if calls != 0 {
		t.Fatalf("the store saw a refused seat force patch %d times, want none", calls)
	}
	if code, body := writeCallAs(t, "admin-token", "PATCH", ts.URL+"/v1/issues/gt-a", body); code != 204 || body != "" {
		t.Errorf("admin force close by patch = %d %q, want 204", code, body)
	}
	if calls != 1 || !got.Force || got.Status == nil || *got.Status != "closed" {
		t.Errorf("the store saw %d patches, want one closing with force", calls)
	}
}

// A proxy token force closes and reassigns a held issue, and the store sees its
// scope on both; a seat is refused the close before the store (the seat's
// reassign is the store's refusal, in the contract cases). A proxy token still
// gets a 403 on the admin routes, delete and the config write, and the store
// never sees either (gt-qr8pe).
func TestProxyTokenForceClosesAndReassignsButNotAdminRoutes(t *testing.T) {
	t.Parallel()
	var closeScope, reassignScope api.Scope
	var closeForce bool
	var deletes, configs int
	st := okStub()
	st.config = func(context.Context, string, string) error { configs++; return nil }
	st.close = func(ctx context.Context, _ []string, _ string, f bool) error {
		closeScope, closeForce = api.ScopeFrom(ctx), f
		return nil
	}
	st.update = func(ctx context.Context, _ string, _ api.UpdatePatch, _ api.Guard) error {
		reassignScope = api.ScopeFrom(ctx)
		return nil
	}
	st.del = func(context.Context, []string) error { deletes++; return nil }
	ts := writeServer(t, st)
	if code, body := writeCallAs(t, "proxy-token", "POST", ts.URL+"/v1/issues:close", `{"ids":["gt-a"],"reason":"done","force":true}`); code != 204 || body != "" {
		t.Errorf("proxy force close = %d %q, want 204", code, body)
	}
	if closeScope != api.ScopeProxy || !closeForce {
		t.Errorf("store saw close scope %q force %v, want proxy with force", closeScope, closeForce)
	}
	if code, body := writeCallAs(t, "proxy-token", "PATCH", ts.URL+"/v1/issues/gt-a", `{"patch":{"assignee":"dipper"},"guard":{"if_assignee":"alice"}}`); code != 204 || body != "" {
		t.Errorf("proxy reassign = %d %q, want 204", code, body)
	}
	if reassignScope != api.ScopeProxy {
		t.Errorf("store saw reassign scope %q, want proxy", reassignScope)
	}
	if code, body := writeCallAs(t, "proxy-token", "POST", ts.URL+"/v1/issues:delete", `{"ids":["gt-c"]}`); code != 403 || decodeErr(t, body).Kind != api.KindForbidden {
		t.Errorf("proxy delete = %d %q, want 403 forbidden", code, body)
	}
	if deletes != 0 {
		t.Errorf("the store saw a refused proxy delete %d times, want none", deletes)
	}
	if code, body := writeCallAs(t, "proxy-token", "PUT", ts.URL+"/v1/config/k", `{"value":"v"}`); code != 403 || decodeErr(t, body).Kind != api.KindForbidden {
		t.Errorf("proxy config set = %d %q, want 403 forbidden", code, body)
	}
	if configs != 0 {
		t.Errorf("the store saw a refused proxy config set %d times, want none", configs)
	}
}

// Without force a seat closes as it always has, on every route that can close:
// the refusal is only about the flag.
func TestCloseWithoutForceUnchanged(t *testing.T) {
	t.Parallel()
	for _, tok := range []string{"good-token", "admin-token"} {
		t.Run("close verb "+tok, func(t *testing.T) {
			t.Parallel()
			var calls int
			var force bool
			st := okStub()
			st.close = func(_ context.Context, _ []string, _ string, f bool) error {
				calls++
				force = f
				return nil
			}
			ts := writeServer(t, st)
			if code, body := writeCallAs(t, tok, "POST", ts.URL+"/v1/issues:close", `{"ids":["gt-a"]}`); code != 204 || body != "" {
				t.Errorf("close as %s = %d %q, want 204", tok, code, body)
			}
			if calls != 1 || force {
				t.Errorf("close as %s reached the store %d times with force=%v, want once without force", tok, calls, force)
			}
		})
		t.Run("patch "+tok, func(t *testing.T) {
			t.Parallel()
			var calls int
			st := okStub()
			st.update = func(_ context.Context, _ string, p api.UpdatePatch, _ api.Guard) error {
				if p.Status == nil || *p.Status != "closed" {
					t.Errorf("the patch reached the store without status closed")
				}
				calls++
				return nil
			}
			ts := writeServer(t, st)
			if code, body := writeCallAs(t, tok, "PATCH", ts.URL+"/v1/issues/gt-a", `{"patch":{"status":"closed"}}`); code != 204 || body != "" {
				t.Errorf("patch as %s = %d %q, want 204", tok, code, body)
			}
			if calls != 1 {
				t.Errorf("patch as %s reached the store %d times, want once", tok, calls)
			}
		})
	}
}

func TestWriteRoutesMapStoreErrorsToStatusAndKind(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		status int
		kind   api.Kind
		leak   string
	}{
		"guard failed": {api.GuardFailed("assignee changed"), 409, api.KindGuardFailed, ""},
		"not found":    {api.NotFound("gt-x"), 404, api.KindNotFound, ""},
		"conflict":     {api.Conflict("open children"), 409, api.KindConflict, ""},
		"invalid":      {api.Invalid("empty title"), 400, api.KindInvalid, ""},
		"internal":     {context.DeadlineExceeded, 503, api.KindUnavailable, "deadline"},
	} {
		fail := func() error { return tc.err }
		st := writeStub{
			create:   func(context.Context, api.CreateParams) (api.Issue, error) { return api.Issue{}, fail() },
			update:   func(context.Context, string, api.UpdatePatch, api.Guard) error { return fail() },
			claim:    func(context.Context, string) error { return fail() },
			release:  func(context.Context, string) error { return fail() },
			transfer: func(context.Context, string, string, string) error { return fail() },
			close:    func(context.Context, []string, string, bool) error { return fail() },
			del:      func(context.Context, []string) error { return fail() },
		}
		ts := writeServer(t, st)
		for _, r := range []struct{ method, path, body string }{
			{"POST", "/v1/issues", `{"title":"t"}`}, {"PATCH", "/v1/issues/gt-a", `{"patch":{},"guard":{}}`},
			{"POST", "/v1/issues:close", `{"ids":["gt-a"]}`}, {"POST", "/v1/issues:delete", `{"ids":["gt-a"]}`},
			{"POST", "/v1/issues/gt-a/claim", ""}, {"POST", "/v1/issues/gt-a/release", ""},
			{"POST", "/v1/issues/gt-a/transfer", `{"assignee":"bob"}`},
		} {
			code, body := writeCallAs(t, tokenFor(r.path), r.method, ts.URL+r.path, r.body)
			if e := decodeErr(t, body); code != tc.status || e.Kind != tc.kind {
				t.Errorf("%s %s %s: %d %q, want %d %s", name, r.method, r.path, code, body, tc.status, tc.kind)
			}
			if tc.leak != "" && strings.Contains(body, tc.leak) {
				t.Errorf("%s %s: the response leaks the cause: %q", name, r.path, body)
			}
		}
	}
}

func TestWriteRoutesRefuseEmptyAndUnknownFieldBodies(t *testing.T) {
	t.Parallel()
	ts := writeServer(t, writeStub{})
	for _, r := range []struct{ method, path string }{
		{"POST", "/v1/issues"}, {"PATCH", "/v1/issues/gt-a"}, {"POST", "/v1/issues:close"}, {"POST", "/v1/issues:delete"},
		{"POST", "/v1/issues/gt-a/transfer"},
	} {
		for name, body := range map[string]string{"empty": "", "unknown field": `{"surprise":1}`, "not json": `{`, "trailing data": `{}{}`} {
			code, resp := writeCallAs(t, tokenFor(r.path), r.method, ts.URL+r.path, body)
			if e := decodeErr(t, resp); code != 400 || e.Kind != api.KindInvalid {
				t.Errorf("%s %s %s = %d %q, want 400 invalid", r.method, r.path, name, code, resp)
			}
		}
	}
}

func TestEveryWriteRouteNeedsAToken(t *testing.T) {
	t.Parallel()
	ts := writeServer(t, okStub())
	for _, r := range []struct{ method, path, body string }{
		{"POST", "/v1/issues", `{"title":"t"}`}, {"PATCH", "/v1/issues/gt-a", `{"patch":{},"guard":{}}`},
		{"POST", "/v1/issues:close", `{"ids":["gt-a"]}`}, {"POST", "/v1/issues:delete", `{"ids":["gt-a"]}`},
		{"POST", "/v1/issues/gt-a/claim", ""}, {"POST", "/v1/issues/gt-a/release", ""},
		{"POST", "/v1/issues/gt-a/transfer", `{"assignee":"bob"}`},
	} {
		req, _ := http.NewRequest(r.method, ts.URL+r.path, strings.NewReader(r.body))
		req.Header.Set(api.SchemaHeader, "3")
		resp, err := writeHTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("%s %s without a token = %d, want 401", r.method, r.path, resp.StatusCode)
		}
	}
}

// A close or delete of no ids is a no-op the store answers (the Store
// contract: nothing to do is not an error); the handler passes it through.
func TestEmptyIDListsReachTheStoreAndAnswer204(t *testing.T) {
	t.Parallel()
	var closeCalls, delCalls int
	st := okStub()
	st.close = func(_ context.Context, ids []string, _ string, _ bool) error {
		closeCalls += 1 + len(ids)*0
		return nil
	}
	st.del = func(_ context.Context, ids []string) error { delCalls += 1 + len(ids)*0; return nil }
	ts := writeServer(t, st)
	for _, path := range []string{"/v1/issues:close", "/v1/issues:delete"} {
		if code, body := writeCallAs(t, tokenFor(path), "POST", ts.URL+path, `{"ids":[]}`); code != 204 || body != "" {
			t.Errorf("POST %s with no ids = %d %q, want 204", path, code, body)
		}
	}
	if closeCalls != 1 || delCalls != 1 {
		t.Errorf("store calls = close %d, delete %d, want 1 each: the handler does not decide what an empty list means", closeCalls, delCalls)
	}
}

// graphStub answers CreateGraph; any other method panics on the nil embedded interface.
type graphStub struct {
	store.Store
	create func(ctx context.Context, req api.GraphRequest) (api.GraphResult, error)
}

func (s graphStub) CreateGraph(ctx context.Context, req api.GraphRequest) (api.GraphResult, error) {
	return s.create(ctx, req)
}

func TestCreateGraphPassesTheRequestAnswers201AndNeverNullIDs(t *testing.T) {
	t.Parallel()
	var got api.GraphRequest
	var ctxActor string
	ts := writeServer(t, graphStub{create: func(ctx context.Context, req api.GraphRequest) (api.GraphResult, error) {
		got, ctxActor = req, api.ActorFrom(ctx)
		return api.GraphResult{}, nil // a nil map from the store
	}})
	code, body := writeCall(t, "POST", ts.URL+"/v1/graphs",
		`{"rig":"gt","nodes":[{"key":"a","title":"A","ephemeral":true,"labels":["x"]},{"key":"b","title":"B","priority":1}],"edges":[{"from":"b","to":"a","type":"blocks"}]}`)
	if code != 201 || !strings.Contains(body, `"ids":{}`) {
		t.Fatalf("create graph = %d %q, want 201 and an empty ids object, not null", code, body)
	}
	if got.Rig != "gt" || len(got.Nodes) != 2 || got.Nodes[0].Key != "a" || !got.Nodes[0].Ephemeral || got.Nodes[1].Priority != 1 ||
		len(got.Edges) != 1 || got.Edges[0].From != "b" || got.Edges[0].Type != "blocks" {
		t.Errorf("the store got %+v, want the request passed through", got)
	}
	if ctxActor != tokenActor {
		t.Errorf("actor on the context = %q, want the token's %q", ctxActor, tokenActor)
	}
}

func TestCreateGraphMapsStoreErrorsAndRefusesBadBodies(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err    error
		status int
		kind   api.Kind
	}{
		"invalid":  {api.Invalid("a graph needs a rig"), 400, api.KindInvalid},
		"conflict": {api.Conflict("cycle"), 409, api.KindConflict},
		"missing":  {api.NotFound("gt-x"), 404, api.KindNotFound},
		"internal": {context.DeadlineExceeded, 503, api.KindUnavailable},
	} {
		ts := writeServer(t, graphStub{create: func(context.Context, api.GraphRequest) (api.GraphResult, error) { return api.GraphResult{}, tc.err }})
		code, body := writeCall(t, "POST", ts.URL+"/v1/graphs", `{"rig":"gt","nodes":[{"key":"a","title":"A"}]}`)
		if e := decodeErr(t, body); code != tc.status || e.Kind != tc.kind {
			t.Errorf("%s: %d %q, want %d %s", name, code, body, tc.status, tc.kind)
		}
	}
	ts := writeServer(t, graphStub{})
	for name, body := range map[string]string{"empty": "", "unknown field": `{"rig":"gt","surprise":1}`, "not json": `{`, "trailing data": `{}{}`,
		"unknown node field": `{"rig":"gt","nodes":[{"key":"a","title":"A","nope":1}]}`} {
		if code, resp := writeCall(t, "POST", ts.URL+"/v1/graphs", body); code != 400 {
			t.Errorf("%s = %d %q, want 400", name, code, resp)
		}
	}
}
