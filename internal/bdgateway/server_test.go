package bdgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// gatewayPolicy is the policy the handler tests drive: a read verb, the two
// reads with a large-rig cap, the write verbs create and update and an admin verb.
const gatewayPolicy = `{
	"refused_flags": ["db"],
	"verbs": [
		{"path": "show", "class": "read"},
		{"path": "list", "class": "read"},
		{"path": "ready", "class": "read"},
		{"path": "create", "class": "write"},
		{"path": "update", "class": "write"},
		{"path": "config set", "class": "admin"}
	]
}`

const (
	testReadToken     = "read-token-0123456789abcdef0123456789"
	testDaemonToken   = "daemon-token-0123456789abcdef01234567"
	testOperatorToken = "operator-token-0123456789abcdef012345"
)

// fixedCaps is a CapCounters a test reads directly: a gateway test that does not
// exercise the cap serves this snapshot.
type fixedCaps struct{ snap CapSnapshot }

func (f fixedCaps) CapStats() CapSnapshot { return f.snap }

// newTestGateway builds a Gateway from real pieces: a token directory holding
// one token per class, the gateway policy, the given store, a call log in its
// own directory and runner, and cap counters at zero.
func newTestGateway(t *testing.T, store *WorkspaceStore, log *CallLog, runner CallRunner) *Gateway {
	t.Helper()
	return newTestGatewayWithCaps(t, store, log, runner, fixedCaps{})
}

func newTestGatewayWithCaps(t *testing.T, store *WorkspaceStore, log *CallLog, runner CallRunner, caps CapCounters) *Gateway {
	t.Helper()
	g, err := NewGateway(GatewayOptions{
		Auth:       testAuthenticator(t),
		Policy:     mustPolicy(t),
		Workspaces: store,
		Log:        log,
		Runner:     runner,
		Caps:       caps,
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return g
}

func testAuthenticator(t *testing.T) *Authenticator {
	t.Helper()
	dir := t.TempDir()
	for name, token := range map[string]string{
		"read.dash.token":     testReadToken,
		"daemon.dipper.token": testDaemonToken,
		"operator.mac.token":  testOperatorToken,
	} {
		writeToken(t, dir, name, token)
	}
	auth, err := NewAuthenticator(dir)
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	return auth
}

func writeToken(t *testing.T, dir, name, token string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(token), 0o600); err != nil {
		t.Fatalf("write token %s: %v", name, err)
	}
}

func mustPolicy(t *testing.T) *Policy {
	t.Helper()
	p, err := ParsePolicy(strings.NewReader(gatewayPolicy))
	if err != nil {
		t.Fatalf("ParsePolicy: %v", err)
	}
	return p
}

func newTestCallLogWithDir(t *testing.T, dir string) *CallLog {
	t.Helper()
	log, err := NewCallLog(CallLogOptions{
		Dir:          dir,
		Policy:       mustPolicy(t),
		BeadPrefixes: []string{"gt", "hq"},
	})
	if err != nil {
		t.Fatalf("NewCallLog: %v", err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return log
}

func newTestCallLog(t *testing.T) *CallLog {
	t.Helper()
	return newTestCallLogWithDir(t, t.TempDir())
}

// mustStore is an empty, loadable workspace store: a fresh volume before the
// first push.
func mustStore(t *testing.T) *WorkspaceStore {
	t.Helper()
	store, err := OpenWorkspaceStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWorkspaceStore: %v", err)
	}
	return store
}

// execRequest builds POST /v1/exec with a head line and the stdin that follows.
func execRequest(t *testing.T, token string, head Request, stdin string) *http.Request {
	t.Helper()
	body, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("marshal head: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, execPath, strings.NewReader(string(body)+"\n"+stdin))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Gt-Caller", "daemon.spec-tick")
	return req
}

// TestBdgwServeEndToEnd drives one request through the whole stack: the HTTP
// handler, the authenticator, the policy, the executor and its fake bd, and the
// call log. The fake bd is injected at the executor's runner, so no process
// starts and the test is in-process.
func TestBdgwServeEndToEnd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := OpenWorkspaceStore(root)
	if err != nil {
		t.Fatalf("OpenWorkspaceStore: %v", err)
	}
	doc := WorkspaceDocument{Files: map[string]string{
		"gastown/.beads/metadata.json": "{}",
		".beads/routes.jsonl":          `{"prefix":"gt","path":"gastown/.beads"}`,
	}}
	doc.ManifestSHA = WorkspaceManifest(doc.Files)
	if _, err := store.Put(doc); err != nil {
		t.Fatalf("Put: %v", err)
	}

	proc := newExitedFake(3, "out\n", "err\n")
	runner := &fakeRunner{queue: []Process{proc}, bound: waitCtx(t)}
	exec := newTestExecutor(t, root, runner)
	logDir := t.TempDir()
	log := newTestCallLogWithDir(t, logDir)
	g := newTestGateway(t, store, log, exec)

	req := execRequest(t, testReadToken, Request{
		Argv: []string{"show", "gt-abc"},
		Env:  map[string]string{"BD_ACTOR": "town/crew/dipper"},
		Rig:  "gastown",
	}, "the body")
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(WorkspaceHashHeader); got != doc.ManifestSHA {
		t.Errorf("%s = %q, want %q", WorkspaceHashHeader, got, doc.ManifestSHA)
	}
	frames := readFrames(t, rec.Body.Bytes())
	if got := streamOf(frames, FrameStdout); got != "out\n" {
		t.Errorf("stdout frames = %q, want %q", got, "out\n")
	}
	if got := streamOf(frames, FrameStderr); got != "err\n" {
		t.Errorf("stderr frames = %q, want %q", got, "err\n")
	}
	if got, err := frames[len(frames)-1].ExitStatus(); err != nil || got != 3 {
		t.Errorf("exit status = %d (%v), want 3", got, err)
	}

	// The call reached the executor as bd's argv, in the rig's directory and
	// with BEADS_DIR under the pushed workspace.
	if len(runner.calls) != 1 {
		t.Fatalf("starts = %d, want 1", len(runner.calls))
	}
	call := runner.calls[0]
	if got := strings.Join(call.argv, " "); got != "show gt-abc" {
		t.Errorf("bd argv = %q, want %q", got, "show gt-abc")
	}
	if want := filepath.Join(root, "gastown", ".beads"); envMap(call.env)["BEADS_DIR"] != want {
		t.Errorf("BEADS_DIR = %q, want %q", envMap(call.env)["BEADS_DIR"], want)
	}
	if got := envMap(call.env)["BD_ACTOR"]; got != "town/crew/dipper" {
		t.Errorf("BD_ACTOR = %q, want the caller's", got)
	}
	if got, closed := proc.stdin.contents(); got != "the body" || !closed {
		t.Errorf("bd stdin = %q closed=%v, want the request body closed", got, closed)
	}

	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	lines := readLines(t, filepath.Join(logDir, DefaultCallLogName))
	if len(lines) != 1 {
		t.Fatalf("call log lines = %d, want 1", len(lines))
	}
	var entry struct {
		Class    string `json:"class"`
		Caller   string `json:"caller"`
		Verb     string `json:"verb"`
		ExitCode int    `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("decode call log line: %v", err)
	}
	if entry.Class != "read" || entry.Caller != "daemon.spec-tick" || entry.Verb != "show" || entry.ExitCode != 3 {
		t.Errorf("call log entry = %+v, want class read, caller daemon.spec-tick, verb show, exit 3", entry)
	}

	// The same policy refuses a verb it does not list, and the token decides
	// which class the caller is.
	if code := postExec(t, g, testReadToken, Request{Argv: []string{"sql"}}); code != http.StatusForbidden {
		t.Errorf("unlisted verb status = %d, want 403", code)
	}
	if code := postExec(t, g, testReadToken, Request{Argv: []string{"create", "--title=x"}, Env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}}); code != http.StatusForbidden {
		t.Errorf("write verb with a read token status = %d, want 403", code)
	}
	if code := postExec(t, g, "not-a-token", Request{Argv: []string{"show"}}); code != http.StatusUnauthorized {
		t.Errorf("bad token status = %d, want 401", code)
	}
	if code := postExec(t, g, "", Request{Argv: []string{"show"}}); code != http.StatusUnauthorized {
		t.Errorf("no token status = %d, want 401", code)
	}
}

// TestTickEffCallRecordCPU: a served call's log line carries cpu_ms from the
// executor's result, equal to the bd child's user plus system time, and a
// refused call's line carries none.
func TestTickEffCallRecordCPU(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := OpenWorkspaceStore(root)
	if err != nil {
		t.Fatalf("OpenWorkspaceStore: %v", err)
	}
	doc := WorkspaceDocument{Files: map[string]string{
		"gastown/.beads/metadata.json": "{}",
		".beads/routes.jsonl":          `{"prefix":"gt","path":"gastown/.beads"}`,
	}}
	doc.ManifestSHA = WorkspaceManifest(doc.Files)
	if _, err := store.Put(doc); err != nil {
		t.Fatalf("Put: %v", err)
	}

	proc := newExitedFake(0, "", "")
	proc.cpuUser, proc.cpuSys, proc.cpuKnown = 30*time.Millisecond, 20*time.Millisecond, true
	runner := &fakeRunner{queue: []Process{proc}, bound: waitCtx(t)}
	exec := newTestExecutor(t, root, runner)
	logDir := t.TempDir()
	log := newTestCallLogWithDir(t, logDir)
	g := newTestGateway(t, store, log, exec)

	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("served call status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}

	if status := postExec(t, g, testReadToken, Request{Argv: []string{"sql"}}); status != http.StatusForbidden {
		t.Fatalf("refused call status = %d, want 403", status)
	}

	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	lines := readLines(t, filepath.Join(logDir, DefaultCallLogName))
	if len(lines) != 2 {
		t.Fatalf("call log lines = %d, want 2", len(lines))
	}
	var served, refused struct {
		Refusal string `json:"refusal"`
		CPUMS   *int64 `json:"cpu_ms"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &served); err != nil {
		t.Fatalf("decode served call line: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &refused); err != nil {
		t.Fatalf("decode refused call line: %v", err)
	}
	if served.Refusal != "" {
		t.Fatalf("first line is a refusal (%q), want the served call", served.Refusal)
	}
	if served.CPUMS == nil {
		t.Fatal("served call line carries no cpu_ms")
	}
	if got := *served.CPUMS; got != 50 {
		t.Errorf("served call cpu_ms = %d, want 50 (30 user + 20 system)", got)
	}
	if refused.Refusal == "" {
		t.Fatal("second line is not a refusal, want the refused call")
	}
	if refused.CPUMS != nil {
		t.Errorf("refused call cpu_ms = %d, want none", *refused.CPUMS)
	}
}

// TestTickEffCallRecordNoChild: a call whose bd child fails to start logs one
// record with no cpu_ms — no child ran to measure — and keeps the error it
// carried before cpu_ms existed: the 125 ending and no error text, since the
// gateway's cause stays in the error frame the caller reads.
func TestTickEffCallRecordNoChild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store, err := OpenWorkspaceStore(root)
	if err != nil {
		t.Fatalf("OpenWorkspaceStore: %v", err)
	}
	doc := WorkspaceDocument{Files: map[string]string{"gastown/.beads/metadata.json": "{}", ".beads/routes.jsonl": `{"prefix":"gt","path":"gastown/.beads"}`}}
	doc.ManifestSHA = WorkspaceManifest(doc.Files)
	if _, err := store.Put(doc); err != nil {
		t.Fatalf("Put: %v", err)
	}

	runner := &fakeRunner{err: errors.New("the machine gave up")}
	exec := newTestExecutor(t, root, runner)
	logDir := t.TempDir()
	log := newTestCallLogWithDir(t, logDir)
	g := newTestGateway(t, store, log, exec)

	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("start-failed call status = %d, want 200: the error frame begins the stream; body %s", rec.Code, rec.Body.String())
	}
	frames := readFrames(t, rec.Body.Bytes())
	if len(frames) == 0 {
		t.Fatalf("frames = 0, want the start failure's error and exit frames")
	}
	refusal, err := frames[0].GatewayError()
	if err != nil || refusal.Code != CodeStartFailed || refusal.Message != messageStartFailed {
		t.Errorf("error frame = %+v (%v), want the start failure %q unchanged", refusal, err, messageStartFailed)
	}

	lines := closedCallLines(t, log, logDir)
	if len(lines) != 1 {
		t.Fatalf("call log lines = %d, want 1", len(lines))
	}
	e := decodeEntry(t, lines[0])
	if e.CPUMS != nil {
		t.Errorf("start-failed call cpu_ms = %d, want none: no child ran to measure", *e.CPUMS)
	}
	if e.ExitCode != ExitRefused || e.Error != "" {
		t.Errorf("call log line = %+v, want exit %d and no error text", e, ExitRefused)
	}
}

// postExec runs one exec request and returns its status.
func postExec(t *testing.T, g *Gateway, token string, head Request) int {
	t.Helper()
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, token, head, ""))
	return rec.Code
}

// stubRunner is the CallRunner seam: it records the request it was given and
// answers with err, writing an exit frame when err is nil.
type stubRunner struct {
	err  error
	req  Request
	ran  bool
	exit int
}

func (s *stubRunner) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	s.ran = true
	s.req = req
	if s.err != nil {
		return s.err
	}
	return WriteFrame(frames, ExitFrame(s.exit))
}

// silentRunner returns without writing a frame: a runner that broke the frame
// contract without reporting an error.
type silentRunner struct{}

func (silentRunner) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	return nil
}

// TestBdgwServerRefusals drives every refusal the handler answers before a
// stream begins, and every status it maps an executor refusal to. Each row
// fails if its branch is removed.
func TestBdgwServerRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		runner  error
		noFrame bool
		token   string
		head    *Request
		method  string
		path    string
		want    int
	}{
		{name: "no token", token: "", head: &Request{Argv: []string{"show"}}, want: http.StatusUnauthorized},
		{name: "bad token", token: "wrong", head: &Request{Argv: []string{"show"}}, want: http.StatusUnauthorized},
		{name: "unlisted verb", token: testReadToken, head: &Request{Argv: []string{"sql"}}, want: http.StatusForbidden},
		{name: "write verb on a read token", token: testReadToken, head: &Request{Argv: []string{"create"}, Env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}}, want: http.StatusForbidden},
		{name: "refused flag", token: testReadToken, head: &Request{Argv: []string{"show", "--db", "/x"}}, want: http.StatusForbidden},
		{name: "stdin over the cap", token: testReadToken, runner: ErrStdinTooLarge, head: &Request{Argv: []string{"show"}}, want: http.StatusRequestEntityTooLarge},
		{name: "concurrency cap", token: testReadToken, runner: ErrTooManyCalls, head: &Request{Argv: []string{"show"}}, want: http.StatusTooManyRequests},
		{name: "bad rig", token: testReadToken, runner: ErrBadRig, head: &Request{Argv: []string{"show"}}, want: http.StatusBadRequest},
		{name: "cwd outside", token: testReadToken, runner: ErrCwdOutsideWorkspace, head: &Request{Argv: []string{"show"}}, want: http.StatusBadRequest},
		{name: "no workspace", token: testReadToken, runner: ErrNoWorkspace, head: &Request{Argv: []string{"show"}}, want: http.StatusBadRequest},
		{name: "bad timeout", token: testReadToken, runner: ErrBadTimeout, head: &Request{Argv: []string{"show"}}, want: http.StatusBadRequest},
		{name: "env not allowed", token: testReadToken, runner: ErrEnvNotAllowed, head: &Request{Argv: []string{"show"}}, want: http.StatusBadRequest},
		{name: "unconfigured", token: testReadToken, runner: ErrUnconfigured, head: &Request{Argv: []string{"show"}}, want: http.StatusInternalServerError},
		{name: "runner returned no frame", token: testReadToken, noFrame: true, head: &Request{Argv: []string{"show"}}, want: http.StatusInternalServerError},
		{name: "client gone", token: testReadToken, runner: ErrClientGone, head: &Request{Argv: []string{"show"}}, want: statusClientClosed},
		{name: "unknown failure", token: testReadToken, runner: errors.New("disk on fire"), head: &Request{Argv: []string{"show"}}, want: http.StatusInternalServerError},
		{name: "wrong method", token: testReadToken, method: http.MethodGet, path: execPath, want: http.StatusMethodNotAllowed},
		{name: "unknown path", token: testReadToken, method: http.MethodGet, path: "/v2/exec", want: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var runner CallRunner = &stubRunner{err: tc.runner}
			if tc.noFrame {
				runner = silentRunner{}
			}
			g := newTestGateway(t, mustStore(t), newTestCallLog(t), runner)
			rec := httptest.NewRecorder()
			if tc.method != "" {
				req := httptest.NewRequest(tc.method, tc.path, nil)
				if tc.token != "" {
					req.Header.Set("Authorization", "Bearer "+tc.token)
				}
				g.ServeHTTP(rec, req)
			} else {
				g.ServeHTTP(rec, execRequest(t, tc.token, *tc.head, ""))
			}
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want >= 400 {
				var payload ErrorPayload
				if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload.Code == "" {
					t.Errorf("refusal body = %q (%v), want a code and message", rec.Body.String(), err)
				}
			}
		})
	}
}

// TestServeExecHeldEdit: an operator text edit of a bead a seat holds is refused
// for a caller that is not the holder and names no --if-assignee, and never reaches
// bd. The holder, a matching --if-assignee and a daemon token run it, the daemon
// token sends no read for the daemon itself, a crew actor reaching with the daemon
// token is checked like an operator, and a failed read lets the edit run and logs the read.
func TestServeExecHeldEdit(t *testing.T) {
	t.Parallel()
	held := []Frame{{Kind: FrameStdout, Payload: []byte(`[{"id":"gt-x","status":"hooked","assignee":"a"}]`)}, ExitFrame(0)}
	crewHeld := []Frame{{Kind: FrameStdout, Payload: []byte(`[{"id":"gt-x","status":"hooked","assignee":"town/crew/a"}]`)}, ExitFrame(0)}
	readErr := []Frame{{Kind: FrameError, Payload: []byte(`{"code":"held","message":"no"}`)}, ExitFrame(1)}
	tests := []struct {
		name, token, actor   string
		argv                 []string
		show                 []Frame
		wantStatus           int
		wantUpdate, wantShow bool
		wantLog              []string
	}{
		{"an operator non-holder is refused", testOperatorToken, "b", []string{"update", "gt-x", "--description=y"}, held, http.StatusForbidden, false, true, nil},
		{"the holder runs it", testOperatorToken, "a", []string{"update", "gt-x", "--description=y"}, held, http.StatusOK, true, true, nil},
		{"a matching --if-assignee runs it", testOperatorToken, "b", []string{"update", "gt-x", "--description=y", "--if-assignee=a"}, held, http.StatusOK, true, true, nil},
		{"the daemon token runs it with no read", testDaemonToken, "b", []string{"update", "gt-x", "--description=y"}, held, http.StatusOK, true, false, nil},
		{"a crew non-holder with the daemon token is refused", testDaemonToken, "town/crew/b", []string{"update", "gt-x", "--description=y"}, crewHeld, http.StatusForbidden, false, true, nil},
		{"the crew holder with the daemon token runs it", testDaemonToken, "town/crew/a", []string{"update", "gt-x", "--description=y"}, crewHeld, http.StatusOK, true, true, nil},
		{"a crew --if-assignee with the daemon token runs it", testDaemonToken, "town/crew/b", []string{"update", "gt-x", "--description=y", "--if-assignee=town/crew/a"}, crewHeld, http.StatusOK, true, true, nil},
		{"the daemon actor with the daemon token runs it with no read", testDaemonToken, "daemon", []string{"update", "gt-x", "--description=y"}, crewHeld, http.StatusOK, true, false, nil},
		{"a failed read runs it and logs the read", testOperatorToken, "b", []string{"update", "gt-x", "--description=y"}, readErr, http.StatusOK, true, true, []string{"heldedit: reading gt-x: bd show gt-x: no; the edit is not checked"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &framesRunner{reply: func(req Request) ([]Frame, error) {
				if req.Argv[0] == "show" {
					return tt.show, nil
				}
				return []Frame{ExitFrame(0)}, nil
			}}
			g := newTestGateway(t, mustStore(t), newTestCallLog(t), r)
			var logged []string
			g.heldEditLogf = func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			}
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, tt.token, Request{Argv: tt.argv, Env: map[string]string{"BD_ACTOR": tt.actor}}, ""))
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			var updates, shows int
			for _, c := range r.calls {
				switch c.Argv[0] {
				case "update":
					updates++
				case "show":
					shows++
				}
			}
			if (updates == 1) != tt.wantUpdate || (shows > 0) != tt.wantShow {
				t.Fatalf("update calls = %d, show calls = %d; want update run %t, show sent %t", updates, shows, tt.wantUpdate, tt.wantShow)
			}
			if !slices.Equal(logged, tt.wantLog) {
				t.Fatalf("logged %q; want %q", logged, tt.wantLog)
			}
		})
	}
}

// TestBdgwInternalFailureHidesDetail: a failure inside the gateway is a 500 whose
// body names the failure in fixed words, never the error text the executor or the
// host wrote, so a caller cannot read host paths or the bd binary from a refusal.
func TestBdgwInternalFailureHidesDetail(t *testing.T) {
	t.Parallel()
	const detail = "no bd binary at /opt/secret/bd"
	cases := []struct {
		name   string
		runner error
	}{
		{name: "unknown failure", runner: errors.New("disk on fire: " + detail)},
		{name: "unconfigured", runner: fmt.Errorf("%w: %s", ErrUnconfigured, detail)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, calls := newCapturingCallLog(t)
			g := newTestGateway(t, mustStore(t), log, &stubRunner{err: tc.runner})
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), detail) {
				t.Errorf("body %q echoes the internal error detail", rec.Body.String())
			}
			var payload ErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("body %q is not an error payload: %v", rec.Body.String(), err)
			}
			if payload.Code != codeInternal || payload.Message != "the gateway failed the call" {
				t.Errorf("payload = %+v, want code %q and the fixed message", payload, codeInternal)
			}
			// The operator still gets the cause: the call log keeps the full error.
			entries := calls()
			if len(entries) != 1 || !strings.Contains(entries[0].Error, detail) || entries[0].ExitCode != ExitRefused {
				t.Errorf("call log = %+v, want one refused call carrying the detail", entries)
			}
		})
	}
}

// TestBdgwNoFrameIsLogged: a runner that returns without a frame or an error is a
// 500 for the caller, and the call log records that cause for the operator.
func TestBdgwNoFrameIsLogged(t *testing.T) {
	t.Parallel()
	log, calls := newCapturingCallLog(t)
	g := newTestGateway(t, mustStore(t), log, silentRunner{})
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}
	entries := calls()
	if len(entries) != 1 || entries[0].Error != noFrameMessage || entries[0].ExitCode != ExitRefused {
		t.Errorf("call log = %+v, want one refused call with the no-frame cause", entries)
	}
}

// newCapturingCallLog is a call log that keeps its lines in memory instead of on
// disk. The returned func closes the log and returns the entries it stored, so
// it reads what the writer wrote, never a line still queued.
func newCapturingCallLog(t *testing.T) (*CallLog, func() []entry) {
	t.Helper()
	var lines [][]byte
	hook := func(line []byte) error {
		lines = append(lines, append([]byte(nil), line...))
		return nil
	}
	l, err := newCallLog(testOptions(t), hook)
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, func() []entry {
		if err := l.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		entries := make([]entry, 0, len(lines))
		for _, line := range lines {
			var e entry
			if err := json.Unmarshal(line, &e); err != nil {
				t.Fatalf("call log line %q: %v", line, err)
			}
			entries = append(entries, e)
		}
		return entries
	}
}

// newRawCallLog is a call log that keeps each line as written, so a test can
// check what reached the log's file rather than what an entry decodes to. The
// returned func closes the log before it reads.
func newRawCallLog(t *testing.T) (*CallLog, func() []string) {
	t.Helper()
	var lines []string
	hook := func(line []byte) error {
		lines = append(lines, strings.TrimSpace(string(line)))
		return nil
	}
	l, err := newCallLog(testOptions(t), hook)
	if err != nil {
		t.Fatalf("newCallLog: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, func() []string {
		if err := l.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		return lines
	}
}

// TestBdgwCapRefusalIsLogged: a call the executor refuses at the concurrency cap
// is answered 429 with code too_many_calls, and the call log keeps one refused
// line for it with the class, caller and verb the 500 refusal's line carries.
func TestBdgwCapRefusalIsLogged(t *testing.T) {
	t.Parallel()
	log, calls := newCapturingCallLog(t)
	g := newTestGateway(t, mustStore(t), log, &stubRunner{err: ErrTooManyCalls})
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429; body %s", rec.Code, rec.Body.String())
	}
	var payload ErrorPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body %q is not an error payload: %v", rec.Body.String(), err)
	}
	if payload.Code != codeTooManyCalls {
		t.Errorf("code = %q, want %q", payload.Code, codeTooManyCalls)
	}
	entries := calls()
	if len(entries) != 1 {
		t.Fatalf("call log = %+v, want one line for the refusal", entries)
	}
	if e := entries[0]; e.ExitCode != ExitRefused || e.Class != "read" || e.Caller != "daemon.spec-tick" || e.Verb != "show" {
		t.Errorf("call log line = %+v, want ExitRefused with the class, caller and verb", e)
	}
}

// TestBdgwCapRefusalLeavesCallStats: the line a cap refusal writes moves none of
// the counters GET /v1/stats serves, since the gateway served no call; the
// executor's too_many_calls is where a refusal is counted.
func TestBdgwCapRefusalLeavesCallStats(t *testing.T) {
	t.Parallel()
	log, calls := newCapturingCallLog(t)
	g := newTestGateway(t, mustStore(t), log, &stubRunner{err: ErrTooManyCalls})
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429; body %s", rec.Code, rec.Body.String())
	}
	if got := log.Stats(); got.Calls != 0 || got.Errors != 0 || got.Dropped != 0 || len(got.Verbs) != 0 {
		t.Errorf("Stats = %+v, want every counter at zero", got)
	}
	if entries := calls(); len(entries) != 1 {
		t.Errorf("call log = %+v, want the refused line still written", entries)
	}
}

// TestBdgwCapRefusalLogsNoFlagValueOrStdin: the cap refusal's line keeps the
// same fields as the 500 refusal's and carries neither a flag's value nor any
// stdin, whatever the caller sent.
func TestBdgwCapRefusalLogsNoFlagValueOrStdin(t *testing.T) {
	t.Parallel()
	const secretDir = "/secret/workspace-dir"
	const secretStdin = "sk-live-abcdef123456"

	capLog, capLines := newRawCallLog(t)
	g := newTestGateway(t, mustStore(t), capLog, &stubRunner{err: ErrTooManyCalls})
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show", "-C", secretDir}}, secretStdin))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429; body %s", rec.Code, rec.Body.String())
	}

	failLog, failLines := newRawCallLog(t)
	fail := newTestGateway(t, mustStore(t), failLog, &stubRunner{err: errors.New("disk on fire")})
	fail.ServeHTTP(httptest.NewRecorder(), execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))

	capLine := capLines()
	failLine := failLines()
	if len(capLine) != 1 || len(failLine) != 1 {
		t.Fatalf("call log = %d and %d lines, want one each", len(capLine), len(failLine))
	}
	for _, secret := range []string{secretDir, secretStdin} {
		if strings.Contains(capLine[0], secret) {
			t.Errorf("cap refusal line %q carries %q", capLine[0], secret)
		}
	}
	// The flag's name is logged, its value is not.
	var line entry
	if err := json.Unmarshal([]byte(capLine[0]), &line); err != nil {
		t.Fatalf("cap refusal line %q: %v", capLine[0], err)
	}
	if len(line.Flags) != 1 || line.Flags[0] != "-C" {
		t.Errorf("flags = %v, want only -C", line.Flags)
	}
	// The 500 refusal's fields, plus the reason code the cap refusal names:
	// nothing rides along unseen.
	capKeys := keys(decodeLine(t, capLine[0]))
	if got, want := slices.DeleteFunc(capKeys, func(k string) bool { return k == "refusal" }), keys(decodeLine(t, failLine[0])); !reflect.DeepEqual(got, want) {
		t.Errorf("cap line fields besides refusal = %v, want the 500 line's %v", got, want)
	}
	if got := decodeLine(t, capLine[0])["refusal"]; got != codeTooManyCalls {
		t.Errorf("cap line refusal = %v, want %s", got, codeTooManyCalls)
	}
}

// TestBdgwTimeoutCap: the head's timeout_ms is narrowed to the class maximum
// before it reaches the executor, and a zero or negative one is left for the
// executor's default and its refusal.
func TestBdgwTimeoutCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
		env  map[string]string
		ms   int
		want int
	}{
		{name: "read under the cap", argv: []string{"show"}, ms: 1000, want: 1000},
		{name: "read over the cap", argv: []string{"show"}, ms: 120000, want: 30000},
		{name: "list keeps its large cap", argv: []string{"list"}, ms: 120000, want: 120000},
		{name: "list over its large cap", argv: []string{"list"}, ms: 600000, want: 120000},
		{name: "ready keeps its large cap", argv: []string{"ready"}, ms: 120000, want: 120000},
		{name: "write over the cap", argv: []string{"create"}, env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}, ms: 120000, want: 60000},
		{name: "zero is the executor's default", argv: []string{"show"}, ms: 0, want: 0},
		{name: "negative is the executor's refusal", argv: []string{"show"}, ms: -5, want: -5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubRunner{exit: 0}
			g := newTestGateway(t, mustStore(t), newTestCallLog(t), stub)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, testDaemonToken, Request{Argv: tc.argv, Env: tc.env, TimeoutMS: tc.ms}, ""))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if !stub.ran {
				t.Fatal("the runner did not run")
			}
			if stub.req.TimeoutMS != tc.want {
				t.Errorf("timeout_ms = %d, want %d", stub.req.TimeoutMS, tc.want)
			}
		})
	}
}

// TestBdgwReadyReasons: Ready names each dependency it can see missing, so a
// gateway built without one refuses rather than serving with the check off.
func TestBdgwReadyReasons(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		g    *Gateway
		want string
	}{
		{name: "no authenticator", g: &Gateway{policy: mustPolicy(t), workspaces: mustStore(t)}, want: "no token loader"},
		{name: "no token table", g: &Gateway{auth: &Authenticator{}, policy: mustPolicy(t), workspaces: mustStore(t)}, want: "no token table is loaded"},
		{name: "no verbs file", g: &Gateway{auth: testAuthenticator(t), workspaces: mustStore(t)}, want: "no verbs file"},
		{name: "no workspace store", g: &Gateway{auth: testAuthenticator(t), policy: mustPolicy(t)}, want: "no workspace is loaded"},
		{name: "no workspace loaded", g: &Gateway{auth: testAuthenticator(t), policy: mustPolicy(t), workspaces: mustStore(t)}, want: "no workspace is loaded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.g.Ready()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Ready = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// loadedGatewayWithProbe builds a gateway whose pieces are all loaded, with the
// given Dolt probe wired, so Ready answers nil and only the probe can refuse.
func loadedGatewayWithProbe(t *testing.T, probe func(context.Context) error) *Gateway {
	t.Helper()
	store := mustStore(t)
	pushWorkspace(t, store, map[string]string{"gastown/.beads/metadata.json": "{}"})
	g, err := NewGateway(GatewayOptions{
		Auth:       testAuthenticator(t),
		Policy:     mustPolicy(t),
		Workspaces: store,
		Log:        newTestCallLog(t),
		Runner:     &stubRunner{exit: 0},
		Caps:       fixedCaps{},
		DoltProbe:  probe,
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return g
}

// getReady drives GET /readyz with a read token and returns the recorder.
func getReady(t *testing.T, g *Gateway) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, readyPath, nil)
	req.Header.Set("Authorization", "Bearer "+testReadToken)
	g.ServeHTTP(rec, req)
	return rec
}

// TestGatewayReadyDoltServe: /readyz is 200 when the Dolt probe answers and 503
// naming Dolt, in a fixed message, when it fails. A call and Ready itself never
// touch the probe, so only readiness reports the Dolt reason.
func TestGatewayReadyDoltServe(t *testing.T) {
	t.Parallel()
	probeErr := errors.New("dial tcp 127.0.0.1:3307: connect: connection refused")
	cases := []struct {
		name    string
		probe   func(context.Context) error
		want    int
		message string
		// notInBody is text the probe's error carries that the body must not:
		// the readiness body names no endpoint.
		notInBody string
	}{
		{name: "dolt answers", probe: func(context.Context) error { return nil }, want: http.StatusOK},
		{name: "dolt unreachable", probe: func(context.Context) error { return probeErr }, want: http.StatusServiceUnavailable,
			message: doltUnreachableMessage, notInBody: "127.0.0.1:3307"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := getReady(t, loadedGatewayWithProbe(t, tc.probe))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.message == "" {
				return
			}
			var payload ErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("body %q is not an error payload: %v", rec.Body.String(), err)
			}
			if payload.Message != tc.message {
				t.Errorf("message = %q, want %q", payload.Message, tc.message)
			}
			if tc.notInBody != "" && strings.Contains(rec.Body.String(), tc.notInBody) {
				t.Errorf("body %q carries %q, want it left out", rec.Body.String(), tc.notInBody)
			}
		})
	}

	// The probe's budget belongs to the handler, not the dialer: the request's
	// context has already ended here, so a handler that waits for the probe
	// hangs instead of refusing.
	t.Run("a probe that ignores its context is bounded", func(t *testing.T) {
		t.Parallel()
		blocked := make(chan struct{})
		t.Cleanup(func() { close(blocked) })
		g := loadedGatewayWithProbe(t, func(context.Context) error {
			<-blocked
			return nil
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, readyPath, nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+testReadToken)
		g.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503; body %s", rec.Code, rec.Body.String())
		}
		var payload ErrorPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("body %q is not an error payload: %v", rec.Body.String(), err)
		}
		if payload.Message != doltUnreachableMessage {
			t.Errorf("message = %q, want %q", payload.Message, doltUnreachableMessage)
		}
	})

	// The Dolt reason belongs to /readyz alone: a call and the Ready check must
	// not run the probe, or a slow dial would land in every push path.
	t.Run("only readiness probes", func(t *testing.T) {
		t.Parallel()
		var calls int
		g := loadedGatewayWithProbe(t, func(context.Context) error {
			calls++
			return probeErr
		})
		if err := g.Ready(); err != nil {
			t.Fatalf("Ready = %v, want nil with every piece loaded", err)
		}
		if code := postExec(t, g, testReadToken, Request{Argv: []string{"show"}}); code != http.StatusOK {
			t.Fatalf("call status = %d, want 200", code)
		}
		if calls != 0 {
			t.Errorf("the probe ran %d times outside /readyz, want 0", calls)
		}
	})
}

// TestGatewayReadyDoltNil: with no probe wired, readiness is exactly what it was
// before the probe existed: 200 when the pieces are loaded, and the workspace
// reason still first when they are not.
func TestGatewayReadyDoltNil(t *testing.T) {
	t.Parallel()
	if rec := getReady(t, loadedGatewayWithProbe(t, nil)); rec.Code != http.StatusOK {
		t.Fatalf("loaded gateway status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	g := newTestGateway(t, mustStore(t), newTestCallLog(t), &stubRunner{exit: 0})
	rec := getReady(t, g)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unloaded workspace status = %d, want 503; body %s", rec.Code, rec.Body.String())
	}
	var payload ErrorPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body %q is not an error payload: %v", rec.Body.String(), err)
	}
	if !strings.Contains(payload.Message, "no workspace is loaded") {
		t.Errorf("message = %q, want the workspace reason", payload.Message)
	}
}

// TestBdgwStatsAndWorkspace: the counters need a token, and the workspace takes
// a push only from a class that may write.
func TestBdgwStatsAndWorkspace(t *testing.T) {
	t.Parallel()
	store := mustStore(t)
	g := newTestGateway(t, store, newTestCallLog(t), &stubRunner{exit: 0})

	doc := WorkspaceDocument{Files: map[string]string{"gastown/.beads/metadata.json": "{}"}}
	doc.ManifestSHA = WorkspaceManifest(doc.Files)
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal document: %v", err)
	}

	cases := []struct {
		name  string
		token string
		want  int
	}{
		{name: "push as read", token: testReadToken, want: http.StatusForbidden},
		{name: "push as daemon", token: testDaemonToken, want: http.StatusOK},
		{name: "push as operator", token: testOperatorToken, want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, workspacePath, strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			g.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.want, rec.Body.String())
			}
			if got := rec.Header().Get(WorkspaceHashHeader); got == "" {
				t.Error("the response carries no workspace hash")
			}
		})
	}
	if !store.Loaded() {
		t.Error("the store did not load the pushed workspace")
	}
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, workspacePath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET workspace = %d, want 405", rec.Code)
	}

	stats := httptest.NewRecorder()
	g.ServeHTTP(stats, httptest.NewRequest(http.MethodGet, statsPath, nil))
	if stats.Code != http.StatusUnauthorized {
		t.Errorf("stats without a token = %d, want 401", stats.Code)
	}
	stats = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, statsPath, nil)
	req.Header.Set("Authorization", "Bearer "+testReadToken)
	g.ServeHTTP(stats, req)
	if stats.Code != http.StatusOK {
		t.Fatalf("stats = %d, want 200; body %s", stats.Code, stats.Body.String())
	}
	var got Stats
	if err := json.Unmarshal(stats.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
}

// exitByVerb answers each call with the exit status the test gave its verb.
type exitByVerb map[string]int

func (m exitByVerb) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	return WriteFrame(frames, ExitFrame(m[req.Argv[0]]))
}

// TestBdgwStatsCapFields: GET /v1/stats carries the call log's four counters with
// their values, and the executor's three cap counters beside them.
func TestBdgwStatsCapFields(t *testing.T) {
	t.Parallel()
	caps := fixedCaps{snap: CapSnapshot{TooManyCalls: 7, InFlight: 2, PeakInFlight: 9}}
	g := newTestGatewayWithCaps(t, mustStore(t), newTestCallLog(t), exitByVerb{"show": 0, "list": 1}, caps)
	for _, head := range []Request{{Argv: []string{"show"}}, {Argv: []string{"list"}}} {
		if code := postExec(t, g, testReadToken, head); code != http.StatusOK {
			t.Fatalf("a served call = %d, want 200", code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, statsPath, nil)
	req.Header.Set("Authorization", "Bearer "+testReadToken)
	g.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	// The counters are pointers, so a field the body dropped is nil rather than
	// the zero a reader could not tell from a real value.
	var got struct {
		Calls        *uint64           `json:"calls"`
		Errors       *uint64           `json:"errors"`
		Dropped      *uint64           `json:"dropped"`
		Verbs        map[string]uint64 `json:"verbs"`
		TooManyCalls *uint64           `json:"too_many_calls"`
		InFlight     *uint64           `json:"in_flight"`
		PeakInFlight *uint64           `json:"peak_in_flight"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	for _, f := range []struct {
		name string
		got  *uint64
		want uint64
	}{
		{"calls", got.Calls, 2},
		{"errors", got.Errors, 1},
		{"dropped", got.Dropped, 0},
		{"too_many_calls", got.TooManyCalls, 7},
		{"in_flight", got.InFlight, 2},
		{"peak_in_flight", got.PeakInFlight, 9},
	} {
		switch {
		case f.got == nil:
			t.Errorf("stats carries no %s", f.name)
		case *f.got != f.want:
			t.Errorf("%s = %d, want %d", f.name, *f.got, f.want)
		}
	}
	if got.Verbs["show"] != 1 || got.Verbs["list"] != 1 {
		t.Errorf("verbs = %v, want show and list counted once each", got.Verbs)
	}
}

// TestBdgwStatsCPUMS: GET /v1/stats serves cpu_ms_total, the sum of the counted
// calls' CPU time, beside the call, error, drop and verb counters it served
// before, which keep their values.
func TestBdgwStatsCPUMS(t *testing.T) {
	t.Parallel()
	g := newTestGateway(t, mustStore(t), newTestCallLog(t), &stubRunner{exit: 0})
	ten, twenty := int64(10), int64(20)
	g.log.Log(CallRecord{Class: "daemon", Caller: "a", Argv: []string{"show", "gt-a"}, CPUMS: &ten})
	g.log.Log(CallRecord{Class: "daemon", Caller: "b", Argv: []string{"list"}, CPUMS: &twenty})
	g.log.Log(CallRecord{Class: "daemon", Caller: "c", Argv: []string{"show", "gt-b"}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, statsPath, nil)
	req.Header.Set("Authorization", "Bearer "+testReadToken)
	g.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	// The counters are pointers, so a field the body dropped is nil rather than
	// the zero a reader could not tell from a real value.
	var got struct {
		CPUMSTotal *uint64           `json:"cpu_ms_total"`
		Calls      *uint64           `json:"calls"`
		Errors     *uint64           `json:"errors"`
		Dropped    *uint64           `json:"dropped"`
		Verbs      map[string]uint64 `json:"verbs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	for _, f := range []struct {
		name string
		got  *uint64
		want uint64
	}{
		{"cpu_ms_total", got.CPUMSTotal, 30},
		{"calls", got.Calls, 3},
		{"errors", got.Errors, 0},
		{"dropped", got.Dropped, 0},
	} {
		switch {
		case f.got == nil:
			t.Errorf("stats carries no %s", f.name)
		case *f.got != f.want:
			t.Errorf("%s = %d, want %d", f.name, *f.got, f.want)
		}
	}
	if got.Verbs["show"] != 2 || got.Verbs["list"] != 1 {
		t.Errorf("verbs = %v, want show twice and list once", got.Verbs)
	}
}

// TestServeCallsLogsReadFailure: a call log the endpoint cannot read answers
// the caller the fixed message, while the log it also serves keeps the cause
// with no host path, and no bd call ran to move a counter.
func TestServeCallsLogsReadFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// broken is the log path under the calls root made a directory, which
		// opens but cannot be read.
		broken string
	}{
		{name: "the root log", broken: DefaultCallLogName},
		{name: "a sibling pod log", broken: filepath.Join("other-pod", DefaultCallLogName)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			// The writing log is its own pod, so the broken path stays writable.
			log := newTestCallLogWithDir(t, filepath.Join(root, "pod-a"))
			g, err := NewGateway(GatewayOptions{
				Auth:       testAuthenticator(t),
				Policy:     mustPolicy(t),
				Workspaces: mustStore(t),
				Log:        log,
				CallsDir:   root,
				Runner:     exitByVerb{"show": 0},
				Caps:       fixedCaps{},
			})
			if err != nil {
				t.Fatalf("NewGateway: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(root, tc.broken), 0o700); err != nil {
				t.Fatalf("mkdir log path: %v", err)
			}
			rec := getCalls(t, g, testReadToken, "")
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
			}
			var refused ErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
				t.Fatalf("decode refusal: %v", err)
			}
			if refused.Code != codeInternal || refused.Message != callsLogUnreadableMessage {
				t.Errorf("refusal = %+v, want code %q and the fixed message", refused, codeInternal)
			}
			if strings.Contains(rec.Body.String(), root) {
				t.Errorf("body %q carries the log's path", rec.Body.String())
			}

			// Flush the refused line, repair the log, and serve it back.
			if err := log.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if err := os.RemoveAll(filepath.Join(root, tc.broken)); err != nil {
				t.Fatalf("repair log path: %v", err)
			}
			served := getCalls(t, g, testReadToken, "")
			if served.Code != http.StatusOK {
				t.Fatalf("served status = %d, want 200; body %s", served.Code, served.Body.String())
			}
			if strings.Contains(served.Body.String(), root) {
				t.Errorf("served body %q carries the log's host path", served.Body.String())
			}
			var body callsBody
			if err := json.Unmarshal(served.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode calls: %v", err)
			}
			if len(body.Calls) != 1 {
				t.Fatalf("served calls = %+v, want the one read-failure line", body.Calls)
			}
			line := body.Calls[0]
			if line.ExitCode != ExitRefused {
				t.Errorf("served exit code = %d, want the refused code", line.ExitCode)
			}
			if cause, ok := strings.CutPrefix(line.Error, callsLogReadFailurePrefix); !ok || cause == "" {
				t.Errorf("served error = %q, want the read cause after %q", line.Error, callsLogReadFailurePrefix)
			}
			// The counters describe bd calls; none ran.
			if stats := log.Stats(); stats.Calls != 0 || stats.Errors != 0 {
				t.Errorf("stats = calls %d, errors %d, want both 0", stats.Calls, stats.Errors)
			}
		})
	}
}

// brokenResponse is a client that stops reading after the first frame.
type brokenResponse struct {
	header  http.Header
	started bool
	status  int
}

func (b *brokenResponse) Header() http.Header {
	if b.header == nil {
		b.header = http.Header{}
	}
	return b.header
}

func (b *brokenResponse) WriteHeader(status int) { b.status = status }

func (b *brokenResponse) Write(p []byte) (int, error) {
	if b.started {
		return 0, errors.New("the client is gone")
	}
	b.started = true
	return len(p), nil
}

func (b *brokenResponse) Flush() {}

// stdoutThenExit writes output and an exit frame, as the executor does for a
// call that produced output.
type stdoutThenExit struct{}

func (stdoutThenExit) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	if err := WriteFrame(frames, Frame{Kind: FrameStdout, Payload: []byte("out\n")}); err != nil {
		return err
	}
	return WriteFrame(frames, ExitFrame(0))
}

// TestBdgwBrokenClientStream: when the caller stops reading after output began,
// the call is recorded as the gateway's failed call (125) rather than as a
// status bd chose, and the stream's status stays the 200 it already sent.
func TestBdgwBrokenClientStream(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	log := newTestCallLogWithDir(t, logDir)
	g := newTestGateway(t, mustStore(t), log, stdoutThenExit{})
	rec := &brokenResponse{}
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))

	if rec.status != http.StatusOK {
		t.Errorf("status = %d, want the 200 the stream began with", rec.status)
	}
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	lines := readLines(t, filepath.Join(logDir, DefaultCallLogName))
	if len(lines) != 1 {
		t.Fatalf("call log lines = %d, want 1", len(lines))
	}
	var entry struct {
		ExitCode int `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("decode call log line: %v", err)
	}
	if entry.ExitCode != 125 {
		t.Errorf("exit_code = %d, want 125: no exit frame reached the caller", entry.ExitCode)
	}
}

// lostReplyText is the fixed text the call log carries for a call that started
// but whose exit frame never reached the caller.
const lostReplyText = "the exit frame did not reach the caller: it stopped reading; the call may have run to its end, check before repeating"

// lostExitReply writes output and bd's stderr then the exit frame. The broken
// response stops reading at its second write, so no exit frame reaches the
// caller. Like the executor, it hands the frames sink bd's stderr start.
type lostExitReply struct{}

func (lostExitReply) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	if sink, ok := frames.(StderrHeadSink); ok {
		sink.SetStderrHead("bd: half a reply\n")
	}
	if err := WriteFrame(frames, Frame{Kind: FrameStdout, Payload: []byte("out\n")}); err != nil {
		return err
	}
	return WriteFrame(frames, Frame{Kind: FrameStderr, Payload: []byte("bd: half a reply\n")})
}

// TestServeLostExitFrame: a call that started but whose exit frame never reached
// the caller is logged as ExitRefused with the fixed lost-reply text, so the
// operator knows the call may have done its work before it is repeated. bd's
// stderr does not replace the text.
func TestServeLostExitFrame(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := newTestCallLogWithDir(t, dir)
	g := newTestGateway(t, mustStore(t), log, lostExitReply{})
	g.ServeHTTP(&brokenResponse{}, execRequest(t, testReadToken, Request{Argv: []string{"show", "gt-abc"}}, ""))

	lines := closedCallLines(t, log, dir)
	if len(lines) != 1 {
		t.Fatalf("call log lines = %d, want 1", len(lines))
	}
	e := decodeEntry(t, lines[0])
	if e.ExitCode != ExitRefused {
		t.Errorf("exit_code = %d, want %d: no exit frame reached the caller", e.ExitCode, ExitRefused)
	}
	if e.Error != lostReplyText {
		t.Errorf("error = %q, want the fixed lost-reply text %q", e.Error, lostReplyText)
	}
}

// stderrThenExit writes bd's stderr then the status bd chose, as a call bd
// itself failed does. Like the executor, it hands the frames sink the start of
// bd's stderr.
type stderrThenExit struct {
	stderr string
	exit   int
}

func (s stderrThenExit) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	if sink, ok := frames.(StderrHeadSink); ok {
		sink.SetStderrHead(s.stderr)
	}
	if err := WriteFrame(frames, Frame{Kind: FrameStderr, Payload: []byte(s.stderr)}); err != nil {
		return err
	}
	return WriteFrame(frames, ExitFrame(s.exit))
}

// TestServeLostExitFrameNone: a call with an exit frame, and a call the gateway
// refused before it started, keep their own error text and never carry the
// lost-reply text that says the exit frame went missing.
func TestServeLostExitFrameNone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		runner    CallRunner
		exitCode  int
		wantError string
	}{
		{name: "exit frame", runner: stderrThenExit{exit: 2}, exitCode: 2},
		{name: "exit frame with bd stderr", runner: stderrThenExit{stderr: "bd: no such bead\ndetail", exit: 1}, exitCode: 1, wantError: "bd: no such bead"},
		{name: "pre-start refusal", runner: &stubRunner{err: errors.New("no bd binary at /opt/x/bd")}, exitCode: ExitRefused, wantError: "no bd binary at /opt/x/bd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			log := newTestCallLogWithDir(t, dir)
			g := newTestGateway(t, mustStore(t), log, tc.runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show", "gt-abc"}}, ""))

			lines := closedCallLines(t, log, dir)
			if len(lines) != 1 {
				t.Fatalf("call log lines = %d, want 1", len(lines))
			}
			e := decodeEntry(t, lines[0])
			if e.ExitCode != tc.exitCode {
				t.Errorf("exit_code = %d, want %d", e.ExitCode, tc.exitCode)
			}
			if strings.Contains(e.Error, lostReplyText) {
				t.Errorf("error = %q carries the lost-reply text, want this call's own text", e.Error)
			}
			if e.Error != tc.wantError {
				t.Errorf("error = %q, want %q", e.Error, tc.wantError)
			}
		})
	}
}

// garbageRunner writes bytes that are not a frame, standing in for a runner
// that broke the frame contract.
type garbageRunner struct{}

func (garbageRunner) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	_, err := frames.Write([]byte("not a frame"))
	return err
}

// TestBdgwMalformedFrame: a runner's unwritable frame is refused with a 500, not
// read as a call that ran.
func TestBdgwMalformedFrame(t *testing.T) {
	t.Parallel()
	g := newTestGateway(t, mustStore(t), newTestCallLog(t), garbageRunner{})
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show"}}, ""))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}
	var payload ErrorPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload.Code != codeInternal {
		t.Errorf("body = %q (%v), want code %q", rec.Body.String(), err, codeInternal)
	}
}

// stderrFrame is one frame a test feeds httpFrames.Write.
type stderrFrame struct {
	kind    FrameKind
	payload string
}

// frameBytes returns the wire bytes WriteFrame produces for one frame, which is
// what httpFrames.Write reads in a single call.
func frameBytes(t *testing.T, kind FrameKind, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Kind: kind, Payload: payload}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	return buf.Bytes()
}

// oneByteStderrFrames splits s into one stderr frame per byte, the shortest
// frames a phrase can be delivered in.
func oneByteStderrFrames(s string) []stderrFrame {
	frames := make([]stderrFrame, 0, len(s))
	for i := 0; i < len(s); i++ {
		frames = append(frames, stderrFrame{FrameStderr, s[i : i+1]})
	}
	return frames
}

// TestCallConflictFrames: httpFrames reports a conflict for the two phrases bd
// writes when Dolt rolled the transaction back, in any case, also when the
// phrase is split across two or more stderr frames of any size, and only for
// stderr.
func TestCallConflictFrames(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write []stderrFrame
		want  bool
	}{
		{
			name:  "Error 1213 in one stderr frame",
			write: []stderrFrame{{FrameStderr, "bd: Error 1213 (40001): this transaction conflicts"}},
			want:  true,
		},
		{
			name:  "Error 1213 in upper case",
			write: []stderrFrame{{FrameStderr, "BD: ERROR 1213 (40001): this transaction conflicts"}},
			want:  true,
		},
		{
			name:  "serialization failure in upper case",
			write: []stderrFrame{{FrameStderr, "bd: SERIALIZATION FAILURE: this transaction conflicts"}},
			want:  true,
		},
		{
			name:  "serialization failure in mixed case",
			write: []stderrFrame{{FrameStderr, "bd: Serialization Failure: this transaction conflicts"}},
			want:  true,
		},
		{
			name: "Error 1213 split across two stderr frames",
			write: []stderrFrame{
				{FrameStderr, "bd: Error 12"},
				{FrameStderr, "13 (40001): this transaction conflicts"},
			},
			want: true,
		},
		{
			name: "serialization failure split across two stderr frames",
			write: []stderrFrame{
				{FrameStderr, "bd: serializ"},
				{FrameStderr, "ation failure: this transaction conflicts"},
			},
			want: true,
		},
		{
			name: "Error 1213 split across three stderr frames",
			write: []stderrFrame{
				{FrameStderr, "bd: Error 1"},
				{FrameStderr, "2"},
				{FrameStderr, "13 (40001): this transaction conflicts"},
			},
			want: true,
		},
		{
			name:  "serialization failure delivered one byte per stderr frame",
			write: oneByteStderrFrames("bd: serialization failure: this transaction conflicts"),
			want:  true,
		},
		{
			name: "serialization failure split around a frame shorter than the carry",
			write: []stderrFrame{
				{FrameStderr, "bd: serialization f"},
				{FrameStderr, "ail"},
				{FrameStderr, "ure: this transaction conflicts"},
			},
			want: true,
		},
		{
			name:  "other stderr",
			write: []stderrFrame{{FrameStderr, "bd: no such issue: gt-nope"}},
			want:  false,
		},
		{
			name:  "stdout carrying the phrase",
			write: []stderrFrame{{FrameStdout, "Error 1213 serialization failure"}},
			want:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &httpFrames{w: httptest.NewRecorder()}
			for _, w := range tt.write {
				if _, err := f.Write(frameBytes(t, w.kind, []byte(w.payload))); err != nil {
					t.Fatalf("Write: %v", err)
				}
			}
			if got := f.Conflict(); got != tt.want {
				t.Errorf("Conflict() = %v, want %v", got, tt.want)
			}
		})
	}
}

// assertFramesForwarded checks the recorder body decodes to exactly the frames a
// test wrote, unchanged, which is what the caller reads.
func assertFramesForwarded(t *testing.T, rec *httptest.ResponseRecorder, sent [][]byte) {
	t.Helper()
	frames := readFrames(t, rec.Body.Bytes())
	if len(frames) != len(sent) {
		t.Fatalf("forwarded frames = %d, want %d", len(frames), len(sent))
	}
	for i, p := range sent {
		if frames[i].Kind != FrameStderr || !bytes.Equal(frames[i].Payload, p) {
			t.Errorf("forwarded frame %d = kind %d, %d bytes, want stderr and the %d bytes written", i, frames[i].Kind, len(frames[i].Payload), len(p))
		}
	}
}

// TestCallConflictFramesBound: the scan stops after the first 64 KiB of stderr,
// and every frame still reaches the caller unchanged.
func TestCallConflictFramesBound(t *testing.T) {
	t.Parallel()

	t.Run("marker starting at the bound is not scanned", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		f := &httpFrames{w: rec}
		sent := [][]byte{
			bytes.Repeat([]byte{'a'}, conflictScanLimit),
			[]byte("bd: Error 1213 (40001): this transaction conflicts"),
		}
		for _, p := range sent {
			if _, err := f.Write(frameBytes(t, FrameStderr, p)); err != nil {
				t.Fatalf("Write: %v", err)
			}
		}
		if f.Conflict() {
			t.Error("Conflict() = true for a marker starting at the 64 KiB scan bound")
		}
		assertFramesForwarded(t, rec, sent)
	})

	t.Run("marker past the bound in the same frame is not scanned", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		f := &httpFrames{w: rec}
		oneFrame := append(bytes.Repeat([]byte{'a'}, conflictScanLimit), "bd: Error 1213 (40001)"...)
		if _, err := f.Write(frameBytes(t, FrameStderr, oneFrame)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if f.Conflict() {
			t.Error("Conflict() = true for a marker past the 64 KiB scan bound")
		}
		assertFramesForwarded(t, rec, [][]byte{oneFrame})
	})

	t.Run("marker ending at the bound is found", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		f := &httpFrames{w: rec}
		atEdge := append(bytes.Repeat([]byte{'a'}, conflictScanLimit-len("Error 1213")), "Error 1213"...)
		if _, err := f.Write(frameBytes(t, FrameStderr, atEdge)); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if !f.Conflict() {
			t.Error("Conflict() = false for a marker ending at the 64 KiB scan bound")
		}
		assertFramesForwarded(t, rec, [][]byte{atEdge})
	})
}

// conflictRunner is the CallRunner seam for a call whose bd wrote stderr: it
// writes stderr as one frame, then bd's exit.
type conflictRunner struct{ stderr string }

func (c conflictRunner) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	if err := WriteFrame(frames, Frame{Kind: FrameStderr, Payload: []byte(c.stderr)}); err != nil {
		return err
	}
	return WriteFrame(frames, ExitFrame(0))
}

// TestBdgwConflictIsLogged: a served call's line carries conflict true when bd's
// stderr held the Dolt commit conflict, and false when it did not, so the
// executor's frames reach the call log through POST /v1/exec.
func TestBdgwConflictIsLogged(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		stderr string
		want   bool
	}{
		{name: "conflict", stderr: "bd: Error 1213 (40001): this transaction conflicts", want: true},
		{name: "no conflict", stderr: "bd: something else went wrong", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, entries := newCapturingCallLog(t)
			g := newTestGateway(t, mustStore(t), log, conflictRunner{stderr: tc.stderr})
			if code := postExec(t, g, testReadToken, Request{Argv: []string{"show", "gt-a"}}); code != http.StatusOK {
				t.Fatalf("a served call = %d, want 200", code)
			}
			got := entries()
			if len(got) != 1 {
				t.Fatalf("got %d lines, want 1", len(got))
			}
			if got[0].Conflict != tc.want {
				t.Errorf("line conflict = %v, want %v", got[0].Conflict, tc.want)
			}
		})
	}
}

// newStderrTestGateway runs the HTTP handler, the policy, the real executor and
// a fake bd process, so a test reads the call log line the production path
// writes for a call bd ran.
func newStderrTestGateway(t *testing.T, proc Process) (*Gateway, func() []entry) {
	t.Helper()
	root := t.TempDir()
	store, err := OpenWorkspaceStore(root)
	if err != nil {
		t.Fatalf("OpenWorkspaceStore: %v", err)
	}
	doc := WorkspaceDocument{Files: map[string]string{
		"gastown/.beads/metadata.json": "{}",
		".beads/routes.jsonl":          `{"prefix":"gt","path":"gastown/.beads"}`,
	}}
	doc.ManifestSHA = WorkspaceManifest(doc.Files)
	if _, err := store.Put(doc); err != nil {
		t.Fatalf("Put: %v", err)
	}
	runner := &fakeRunner{queue: []Process{proc}, bound: waitCtx(t)}
	exec := newTestExecutor(t, root, runner)
	log, entries := newCapturingCallLog(t)
	return newTestGateway(t, store, log, exec), entries
}

// serveExecOnce runs one exec request against g and returns its recorder and
// the frames it streamed.
func serveExecOnce(t *testing.T, g *Gateway, head Request) (*httptest.ResponseRecorder, []Frame) {
	t.Helper()
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testReadToken, head, ""))
	return rec, readFrames(t, rec.Body.Bytes())
}

// TestCallLogStderrNamesBdsFirstLine: a call bd itself failed carries bd's
// first stderr line in its log line's error, and the caller still reads the
// full stderr, so a failing write is no longer silent (gt-hbhi39).
func TestCallLogStderrNamesBdsFirstLine(t *testing.T) {
	t.Parallel()
	const stderr = "Error resolving gt-x: no issue found\nsecond line\n"
	g, entries := newStderrTestGateway(t, newExitedFake(1, "", stderr))
	rec, frames := serveExecOnce(t, g, Request{Argv: []string{"show", "gt-x"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got, err := frames[len(frames)-1].ExitStatus(); err != nil || got != 1 {
		t.Fatalf("exit status = %d (%v), want 1", got, err)
	}
	if got := streamOf(frames, FrameStderr); got != stderr {
		t.Errorf("stderr frames = %q, want the full bd stderr %q", got, stderr)
	}
	got := entries()
	if len(got) != 1 {
		t.Fatalf("got %d log lines, want 1", len(got))
	}
	if got[0].ExitCode != 1 {
		t.Errorf("line exit_code = %d, want 1", got[0].ExitCode)
	}
	if want := "Error resolving gt-x: no issue found"; got[0].Error != want {
		t.Errorf("line error = %q, want bd's first stderr line %q", got[0].Error, want)
	}
}

// TestCallLogStderrKeepsExistingValues: a zero exit, a stdout-only failure and
// a gateway refusal keep the error value their line had before the stderr head
// was kept (gt-hbhi39).
func TestCallLogStderrKeepsExistingValues(t *testing.T) {
	t.Parallel()
	t.Run("a zero exit records no error", func(t *testing.T) {
		t.Parallel()
		g, entries := newStderrTestGateway(t, newExitedFake(0, "", "warning: nothing failed\n"))
		if code := postExec(t, g, testReadToken, Request{Argv: []string{"show", "gt-x"}}); code != http.StatusOK {
			t.Fatalf("status = %d, want 200", code)
		}
		got := entries()
		if len(got) != 1 {
			t.Fatalf("got %d log lines, want 1", len(got))
		}
		if got[0].Error != "" {
			t.Errorf("line error = %q for a zero exit, want empty", got[0].Error)
		}
	})
	t.Run("a stdout-only failure records no error", func(t *testing.T) {
		t.Parallel()
		g, entries := newStderrTestGateway(t, newExitedFake(1, "boom\n", ""))
		if code := postExec(t, g, testReadToken, Request{Argv: []string{"show", "gt-x"}}); code != http.StatusOK {
			t.Fatalf("status = %d, want 200", code)
		}
		got := entries()
		if len(got) != 1 {
			t.Fatalf("got %d log lines, want 1", len(got))
		}
		if got[0].ExitCode != 1 {
			t.Errorf("line exit_code = %d, want 1", got[0].ExitCode)
		}
		if got[0].Error != "" {
			t.Errorf("line error = %q for a failure with no stderr, want empty", got[0].Error)
		}
	})
	t.Run("a gateway refusal keeps its own error text", func(t *testing.T) {
		t.Parallel()
		log, entries := newCapturingCallLog(t)
		g := newTestGateway(t, mustStore(t), log, &stubRunner{err: errors.New("disk on fire")})
		if code := postExec(t, g, testReadToken, Request{Argv: []string{"show", "gt-x"}}); code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", code)
		}
		got := entries()
		if len(got) != 1 {
			t.Fatalf("got %d log lines, want 1", len(got))
		}
		if got[0].Error != "disk on fire" {
			t.Errorf("line error = %q, want the gateway's own text %q", got[0].Error, "disk on fire")
		}
	})
}

// TestCallLogStderrIsBoundedAndStripped: a long stderr with control characters
// logs at most the bounded first line, controls stripped, while the caller
// still reads every byte (gt-hbhi39).
func TestCallLogStderrIsBoundedAndStripped(t *testing.T) {
	t.Parallel()
	const escape, stripped = "\x1b[31m", "[31m"
	stderr := escape + strings.Repeat("x", 10000) + escape + "\nsecond line\n"
	g, entries := newStderrTestGateway(t, newExitedFake(1, "", stderr))
	rec, frames := serveExecOnce(t, g, Request{Argv: []string{"show", "gt-x"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := streamOf(frames, FrameStderr); got != stderr {
		t.Errorf("stderr frames lost bytes: got %d bytes, want %d", len(got), len(stderr))
	}
	got := entries()
	if len(got) != 1 {
		t.Fatalf("got %d log lines, want 1", len(got))
	}
	// The head is the first 256 bytes of stderr; the escape's control byte is
	// stripped, so the line is 255 bytes.
	want := stripped + strings.Repeat("x", 256-len(escape))
	if got[0].Error != want {
		t.Errorf("line error = %q (%d bytes), want the bounded first line %q (%d bytes)",
			got[0].Error, len(got[0].Error), want, len(want))
	}
	if len(got[0].Error) > maxErrorBytes {
		t.Errorf("line error is %d bytes, over the log's %d-byte bound", len(got[0].Error), maxErrorBytes)
	}
}

// TestBdgwNewGatewayRefusesUnwired refuses a gateway missing any piece by name.
func TestBdgwNewGatewayRefusesUnwired(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts GatewayOptions
		want string
	}{
		{name: "no auth", want: "authenticator"},
		{name: "no policy", want: "policy"},
		{name: "no workspace", want: "workspace store"},
		{name: "no log", want: "call log"},
		{name: "no runner", want: "call runner"},
		{name: "no cap counters", want: "cap counters"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := GatewayOptions{
				Auth:       testAuthenticator(t),
				Policy:     mustPolicy(t),
				Workspaces: mustStore(t),
				Log:        newTestCallLog(t),
				Runner:     &stubRunner{},
				Caps:       fixedCaps{},
			}
			switch i {
			case 0:
				opts.Auth = nil
			case 1:
				opts.Policy = nil
			case 2:
				opts.Workspaces = nil
			case 3:
				opts.Log = nil
			case 4:
				opts.Runner = nil
			case 5:
				opts.Caps = nil
			}
			_, err := NewGateway(opts)
			if !errors.Is(err, ErrUnconfigured) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewGateway = %v, want ErrUnconfigured naming %q", err, tc.want)
			}
		})
	}
}

// TestBdgwHealthAlwaysOK: /healthz answers 200 with no token and with a token
// the gateway does not know, since it only says the process serves.
func TestBdgwHealthAlwaysOK(t *testing.T) {
	t.Parallel()
	g := newTestGateway(t, mustStore(t), newTestCallLog(t), &stubRunner{})
	for _, token := range []string{"", "not-a-token"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, healthPath, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		g.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("healthz with token %q = %d, want 200", token, rec.Code)
		}
	}
}

// TestCallActorLineName: a call's line names the acting agent from BEADS_ACTOR,
// falls back to BD_ACTOR when that is empty, names none when neither is set, and
// truncates a value past the line's bound. Both log sites are covered: a call
// that ran, and one refused before bd started.
func TestCallActorLineName(t *testing.T) {
	t.Parallel()
	longActor := strings.Repeat("a", maxFieldBytes+32)
	cases := []struct {
		name    string
		env     map[string]string
		runner  CallRunner
		status  int
		want    string
		wantKey bool
	}{
		{
			name:    "BEADS_ACTOR",
			env:     map[string]string{"BEADS_ACTOR": "gastown/polecats/nux"},
			runner:  &stubRunner{},
			status:  http.StatusOK,
			want:    "gastown/polecats/nux",
			wantKey: true,
		},
		{
			name:    "BD_ACTOR fallback",
			env:     map[string]string{"BD_ACTOR": "town/crew/dipper"},
			runner:  &stubRunner{},
			status:  http.StatusOK,
			want:    "town/crew/dipper",
			wantKey: true,
		},
		{
			name:    "BEADS_ACTOR wins over BD_ACTOR",
			env:     map[string]string{"BEADS_ACTOR": "gastown/polecats/nux", "BD_ACTOR": "town/crew/dipper"},
			runner:  &stubRunner{},
			status:  http.StatusOK,
			want:    "gastown/polecats/nux",
			wantKey: true,
		},
		{
			name:   "neither set names no actor",
			env:    map[string]string{"BD_MACHINE": "mini"},
			runner: &stubRunner{},
			status: http.StatusOK,
		},
		{
			name:    "refused call names the actor",
			env:     map[string]string{"BEADS_ACTOR": "gastown/polecats/nux"},
			runner:  &stubRunner{err: errors.New("bd did not start")},
			status:  http.StatusInternalServerError,
			want:    "gastown/polecats/nux",
			wantKey: true,
		},
		{
			name:    "an over-long actor is truncated",
			env:     map[string]string{"BEADS_ACTOR": longActor},
			runner:  &stubRunner{},
			status:  http.StatusOK,
			want:    longActor[:maxFieldBytes],
			wantKey: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			g := newTestGateway(t, mustStore(t), log, tc.runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, testReadToken, Request{Argv: []string{"show", "gt-abc"}, Env: tc.env}, ""))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			entry := decodeLine(t, got[0])
			actor, ok := entry["actor"]
			if ok != tc.wantKey {
				t.Fatalf("actor key present = %v, want %v (line %q)", ok, tc.wantKey, got[0])
			}
			if ok && actor != tc.want {
				t.Errorf("actor = %v, want %q", actor, tc.want)
			}
		})
	}
}

// TestCallActorLineWrite: a call's line marks a read verb's call read and a
// write verb's call write, on a call that ran and on one refused before bd
// started. An admin verb is a write too, since only a read leaves the mark off.
func TestCallActorLineWrite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		token  string
		argv   []string
		env    map[string]string
		runner CallRunner
		status int
		want   bool
	}{
		{
			name:   "read verb",
			token:  testReadToken,
			argv:   []string{"show", "gt-abc"},
			runner: &stubRunner{},
			status: http.StatusOK,
			want:   false,
		},
		{
			name:   "write verb",
			token:  testDaemonToken,
			argv:   []string{"create", "--title=x"},
			env:    map[string]string{"BD_ACTOR": "gastown/polecats/nux"},
			runner: &stubRunner{},
			status: http.StatusOK,
			want:   true,
		},
		{
			name:   "admin verb",
			token:  testOperatorToken,
			argv:   []string{"config", "set", "k", "v"},
			env:    map[string]string{"BD_ACTOR": "gastown/polecats/nux"},
			runner: &stubRunner{},
			status: http.StatusOK,
			want:   true,
		},
		{
			name:   "refused write verb",
			token:  testDaemonToken,
			argv:   []string{"create", "--title=x"},
			env:    map[string]string{"BD_ACTOR": "gastown/polecats/nux"},
			runner: &stubRunner{err: errors.New("bd did not start")},
			status: http.StatusInternalServerError,
			want:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			g := newTestGateway(t, mustStore(t), log, tc.runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, tc.token, Request{Argv: tc.argv, Env: tc.env}, ""))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			entry := decodeLine(t, got[0])
			mark, ok := entry["write"]
			if !ok {
				t.Fatalf("line %q has no write field", got[0])
			}
			if mark != tc.want {
				t.Errorf("write = %v, want %v (line %q)", mark, tc.want, got[0])
			}
		})
	}
}

// TestCallActorArgv: a --actor in argv names the acting agent ahead of
// BEADS_ACTOR and BD_ACTOR, as bd ranks it. The value comes in either spelling,
// the last non-empty one wins, and an empty value, a trailing --actor and one
// after a bare -- are skipped, so the environment names the actor.
func TestCallActorArgv(t *testing.T) {
	t.Parallel()
	both := map[string]string{"BEADS_ACTOR": "gastown/polecats/nux", "BD_ACTOR": "town/crew/dipper"}
	cases := []struct {
		name string
		env  map[string]string
		argv []string
		want string
	}{
		{name: "--actor value wins over BEADS_ACTOR and BD_ACTOR", env: both, argv: []string{"--actor", "forged", "show", "gt-abc"}, want: "forged"},
		{name: "--actor=value wins over BEADS_ACTOR and BD_ACTOR", env: both, argv: []string{"--actor=forged", "show", "gt-abc"}, want: "forged"},
		{name: "last of two --actor flags wins", env: both, argv: []string{"--actor", "first", "--actor=second", "show"}, want: "second"},
		{name: "an empty value does not win", env: both, argv: []string{"--actor", "first", "--actor", "", "show"}, want: "first"},
		{name: "an empty --actor= is ignored", env: both, argv: []string{"--actor=", "show"}, want: "gastown/polecats/nux"},
		{name: "an empty separate value is ignored", env: both, argv: []string{"--actor", "", "show"}, want: "gastown/polecats/nux"},
		{name: "a trailing --actor is ignored", env: both, argv: []string{"show", "gt-abc", "--actor"}, want: "gastown/polecats/nux"},
		{name: "--actor after a bare -- is ignored", env: both, argv: []string{"show", "--", "--actor", "forged"}, want: "gastown/polecats/nux"},
		{name: "--actor= after a bare -- is ignored", env: both, argv: []string{"show", "--", "--actor=forged"}, want: "gastown/polecats/nux"},
		{name: "no flag falls back to BEADS_ACTOR", env: both, argv: []string{"show", "gt-abc"}, want: "gastown/polecats/nux"},
		{name: "a flag names the actor with no environment", argv: []string{"--actor", "forged", "show"}, want: "forged"},
		{name: "no flag and no environment names no actor", env: map[string]string{"BD_MACHINE": "mini"}, argv: []string{"show"}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := CallActor(tc.env, tc.argv); got != tc.want {
				t.Errorf("CallActor(argv %q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

// TestCallActorLineFlag: a call that names its actor with --actor logs that
// actor on the line of a call that ran, one the executor refused before bd
// started, and one the policy refused before anything ran.
func TestCallActorLineFlag(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		argv   []string
		runner error
		status int
	}{
		{name: "call that ran", argv: []string{"show", "--actor", "forged", "gt-abc"}, status: http.StatusOK},
		{name: "call the executor refused", argv: []string{"show", "--actor=forged", "gt-abc"}, runner: errors.New("bd did not start"), status: http.StatusInternalServerError},
		{name: "call the policy refused", argv: []string{"create", "--actor", "forged", "--title=x"}, status: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			g := newTestGateway(t, mustStore(t), log, &stubRunner{err: tc.runner})
			rec := httptest.NewRecorder()
			head := Request{Argv: tc.argv, Env: map[string]string{"BEADS_ACTOR": "gastown/polecats/nux"}}
			g.ServeHTTP(rec, execRequest(t, testReadToken, head, ""))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			entry := decodeLine(t, got[0])
			if actor, ok := entry["actor"]; !ok || actor != "forged" {
				t.Errorf("actor = %v (present %v), want forged (line %q)", actor, ok, got[0])
			}
		})
	}
}

// TestCallWrite: a read verb's call is not a write, and every other class is,
// including one the policy does not name.
func TestCallWrite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		class VerbClass
		want  bool
	}{
		{name: "read", class: ClassRead, want: false},
		{name: "write", class: ClassWrite, want: true},
		{name: "admin", class: ClassAdmin, want: true},
		{name: "class the policy does not name", class: VerbClass("bogus"), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := CallWrite(Verb{Class: tc.class}); got != tc.want {
				t.Errorf("CallWrite(%q verb) = %v, want %v", tc.class, got, tc.want)
			}
		})
	}
}

// TestActorlessWrite: a write verb that names no actor is actorless; naming one
// through any of the three placements clears it, and sql, sample and a read verb
// are never actorless writes.
func TestActorlessWrite(t *testing.T) {
	t.Parallel()
	writes := []struct {
		name string
		verb Verb
		argv []string
	}{
		{"update", Verb{Path: []string{"update"}, Class: ClassWrite}, []string{"update", "gt-abc"}},
		{"create", Verb{Path: []string{"create"}, Class: ClassWrite}, []string{"create", "--title=x"}},
		{"close", Verb{Path: []string{"close"}, Class: ClassWrite}, []string{"close", "gt-abc"}},
		{"comments add", Verb{Path: []string{"comments", "add"}, Class: ClassWrite}, []string{"comments", "add", "gt-abc", "hi"}},
	}
	for _, tc := range writes {
		t.Run(tc.name+"/no actor", func(t *testing.T) {
			t.Parallel()
			if !actorlessWrite(tc.verb, nil, tc.argv) {
				t.Errorf("actorlessWrite(%s, no actor) = false, want true", tc.name)
			}
		})
		for _, where := range actorPlacements {
			t.Run(tc.name+"/"+where, func(t *testing.T) {
				t.Parallel()
				req := headAsActor(tc.argv, where, "gastown/polecats/nux")
				if actorlessWrite(tc.verb, req.Env, req.Argv) {
					t.Errorf("actorlessWrite(%s, %s) = true, want false", tc.name, where)
				}
			})
		}
	}
	notActorless := []struct {
		name string
		verb Verb
		argv []string
	}{
		{"sql", Verb{Path: []string{"sql"}, Class: ClassWrite}, []string{"sql", "SELECT 1"}},
		{"sample", Verb{Path: []string{"sample", "add"}, Class: ClassWrite}, []string{"sample", "add"}},
		{"read", Verb{Path: []string{"show"}, Class: ClassRead}, []string{"show", "gt-abc"}},
	}
	for _, tc := range notActorless {
		t.Run(tc.name+"/no actor", func(t *testing.T) {
			t.Parallel()
			if actorlessWrite(tc.verb, nil, tc.argv) {
				t.Errorf("actorlessWrite(%s, no actor) = true, want false", tc.name)
			}
		})
	}
}

// TestServerActorlessWriteRefused: an update that names no actor is answered 403
// with a refusal naming BD_ACTOR and --actor, the executor does not run, and the
// line is a write refusal; the same call with BD_ACTOR set runs.
func TestServerActorlessWriteRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := newTestCallLogWithDir(t, dir)
	runner := &stubRunner{}
	g := newTestGateway(t, mustStore(t), log, runner)
	argv := []string{"update", "gt-abc", "--status=open"}
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testDaemonToken, Request{Argv: argv}, ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	var payload ErrorPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if payload.Code != codeForbidden || !strings.Contains(payload.Message, "BD_ACTOR") || !strings.Contains(payload.Message, "--actor") {
		t.Errorf("body = %+v, want code %q and a message naming BD_ACTOR and --actor", payload, codeForbidden)
	}
	if runner.ran {
		t.Error("the executor ran for a write that names no actor")
	}
	head := Request{Argv: argv, Env: map[string]string{"BD_ACTOR": "town/crew/dipper"}}
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, execRequest(t, testDaemonToken, head, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("status with BD_ACTOR = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if !runner.ran {
		t.Fatal("the executor did not run for a write that names BD_ACTOR")
	}
	lines := closedCallLines(t, log, dir)
	if len(lines) != 2 {
		t.Fatalf("call log = %q, want the refusal and the served call", lines)
	}
	e := decodeEntry(t, lines[0])
	if e.Write == nil || !*e.Write {
		t.Errorf("write = %v, want true in line %q", e.Write, lines[0])
	}
	if e.Refusal != codeForbidden || e.Verb != "update" || e.Class != "daemon" || e.ExitCode != ExitRefused {
		t.Errorf("call log line = %+v, want forbidden update refusal, class daemon, exit %d", e, ExitRefused)
	}
}

// actorPlacements are the three ways a call names its actor. CallActor reads each
// one, so each gets its own row.
var actorPlacements = []string{"BEADS_ACTOR", "BD_ACTOR", "--actor"}

// The read verb and the write verb the gateway policy allows, create.
var (
	showCall   = []string{"show", "gt-abc"}
	createCall = []string{"create", "--title=x"}
)

// headAsActor is a call of verb that names actor where: under that env key, or
// with --actor in argv after the verb's words.
func headAsActor(verb []string, where, actor string) Request {
	if where == "--actor" {
		return Request{Argv: append(append([]string{}, verb...), "--actor", actor)}
	}
	return Request{Argv: append([]string{}, verb...), Env: map[string]string{where: actor}}
}

// loadReservedOne loads a reserved-actor list that names reservedOne.
func loadReservedOne(t *testing.T) *ReservedActors {
	t.Helper()
	reserved, err := LoadReservedActors(writeReservedFile(t, `["`+reservedOne+`"]`))
	if err != nil {
		t.Fatalf("LoadReservedActors: %v", err)
	}
	return reserved
}

// newReservedTestGateway builds a Gateway as newTestGateway does, with reserved
// set through GatewayOptions. A nil reserved list reserves nothing.
func newReservedTestGateway(t *testing.T, reserved *ReservedActors, log *CallLog, runner CallRunner) *Gateway {
	t.Helper()
	g, err := NewGateway(GatewayOptions{
		Auth:       testAuthenticator(t),
		Policy:     mustPolicy(t),
		Workspaces: mustStore(t),
		Log:        log,
		Runner:     runner,
		Caps:       fixedCaps{},
		Reserved:   reserved,
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return g
}

// TestServerReservedActorRefused: a token below operator class that names a
// reserved actor in BEADS_ACTOR, BD_ACTOR or --actor is answered 403 with the
// reserved-actor message for a read and for a write verb, its line names the
// actor, the class and the refusal, and the executor does not run.
func TestServerReservedActorRefused(t *testing.T) {
	t.Parallel()
	type refusedCase struct {
		name  string
		token string
		class string
		verb  []string
		write bool
	}
	cases := []refusedCase{
		{"daemon read", testDaemonToken, "daemon", showCall, false},
		{"daemon write", testDaemonToken, "daemon", createCall, true},
		{"read token read", testReadToken, "read", showCall, false},
	}
	for _, tc := range cases {
		for _, where := range actorPlacements {
			t.Run(tc.name+" in "+where, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				log := newTestCallLogWithDir(t, dir)
				runner := &stubRunner{}
				g := newReservedTestGateway(t, loadReservedOne(t), log, runner)
				rec := httptest.NewRecorder()
				g.ServeHTTP(rec, execRequest(t, tc.token, headAsActor(tc.verb, where, reservedOne), ""))
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
				}
				var payload ErrorPayload
				if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
					t.Fatalf("body %q: %v", rec.Body.String(), err)
				}
				if payload.Code != codeForbidden || payload.Message != "actor is reserved to the operator" {
					t.Errorf("body = %+v, want code %q and the reserved-actor message", payload, codeForbidden)
				}
				if runner.ran {
					t.Errorf("the executor ran for reserved actor %s named in %s", reservedOne, where)
				}
				lines := closedCallLines(t, log, dir)
				if len(lines) != 1 {
					t.Fatalf("call log = %q, want one line for the refusal", lines)
				}
				e := decodeEntry(t, lines[0])
				if e.Write == nil {
					t.Fatalf("call log line %q has no write field", lines[0])
				}
				if e.Refusal != codeForbidden || e.Class != tc.class || e.Actor != reservedOne || e.Caller != "daemon.spec-tick" || *e.Write != tc.write {
					t.Errorf("call log line = %+v, want refusal forbidden, class %q, actor %q, write %t, and the caller", e, tc.class, reservedOne, tc.write)
				}
				if e.ExitCode != ExitRefused {
					t.Errorf("ExitCode = %d, want ExitRefused", e.ExitCode)
				}
			})
		}
	}
}

// TestServerReservedActorEverySourceRefused: bd resolves its actor from --actor
// and from both env names, so a reserved name in a source CallActor does not pick
// still refuses the call. Each row names an unlisted actor in the source
// CallActor picks and the reserved one in another source.
func TestServerReservedActorEverySourceRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		head Request
	}{
		{"reserved BEADS_ACTOR beside unlisted --actor", Request{Argv: []string{"show", "gt-abc", "--actor", unlistedOne}, Env: map[string]string{"BEADS_ACTOR": reservedOne}}},
		{"reserved BD_ACTOR beside unlisted --actor", Request{Argv: []string{"show", "gt-abc", "--actor", unlistedOne}, Env: map[string]string{"BD_ACTOR": reservedOne}}},
		{"reserved --actor beside unlisted --actor", Request{Argv: []string{"show", "gt-abc", "--actor", reservedOne, "--actor=" + unlistedOne}}},
		{"reserved BD_ACTOR beside unlisted BEADS_ACTOR", Request{Argv: []string{"show", "gt-abc"}, Env: map[string]string{"BEADS_ACTOR": unlistedOne, "BD_ACTOR": reservedOne}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &stubRunner{}
			g := newReservedTestGateway(t, loadReservedOne(t), newTestCallLog(t), runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, testDaemonToken, tc.head, ""))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
			}
			var payload ErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("body %q: %v", rec.Body.String(), err)
			}
			if payload.Code != codeForbidden || payload.Message != "actor is reserved to the operator" {
				t.Errorf("body = %+v, want the reserved-actor refusal, not the policy's", payload)
			}
			if runner.ran {
				t.Errorf("the executor ran for a call that names reserved actor %s", reservedOne)
			}
		})
	}
}

// TestServerReservedActorAllowed: the executor runs for an operator token naming
// a reserved actor in any placement and for a write, for a daemon token naming
// only unlisted actors in every source, for a daemon token naming an unlisted
// actor, and for a daemon token when the reserved list is nil.
func TestServerReservedActorAllowed(t *testing.T) {
	t.Parallel()
	type allowedCase struct {
		name     string
		token    string
		reserved *ReservedActors
		head     Request
	}
	var cases []allowedCase
	for _, where := range actorPlacements {
		cases = append(cases, allowedCase{"operator in " + where, testOperatorToken, loadReservedOne(t), headAsActor(showCall, where, reservedOne)})
	}
	cases = append(cases,
		allowedCase{"operator writes as a reserved actor", testOperatorToken, loadReservedOne(t), headAsActor(createCall, "--actor", reservedOne)},
		allowedCase{"daemon with an unlisted actor", testDaemonToken, loadReservedOne(t), headAsActor(showCall, "BEADS_ACTOR", unlistedOne)},
		allowedCase{"daemon with unlisted names in every source", testDaemonToken, loadReservedOne(t), Request{Argv: []string{"show", "gt-abc", "--actor", unlistedOne}, Env: map[string]string{"BEADS_ACTOR": unlistedOne, "BD_ACTOR": "unlisted-two"}}},
		allowedCase{"daemon with a nil list", testDaemonToken, nil, headAsActor(showCall, "BEADS_ACTOR", reservedOne)},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &stubRunner{}
			g := newReservedTestGateway(t, tc.reserved, newTestCallLog(t), runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, tc.token, tc.head, ""))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if !runner.ran {
				t.Errorf("the executor did not run for %s", tc.name)
			}
		})
	}
}

// authorPolicy is gatewayPolicy with the verbs the author check reads: comments
// add, where --author and -a name the author, and update and create, where -a is
// --assignee or the reserved check must not read it.
const authorPolicy = `{
	"refused_flags": ["db"],
	"verbs": [
		{"path": "show", "class": "read"},
		{"path": "create", "class": "write"},
		{"path": "update", "class": "write"},
		{"path": "comments add", "class": "write"}
	]
}`

// newAuthorTestGateway builds a Gateway under authorPolicy, so a call that reaches
// the reserved check is refused or allowed by that check and not by the policy.
// reservedOne is the reserved name.
func newAuthorTestGateway(t *testing.T, log *CallLog, runner CallRunner) *Gateway {
	t.Helper()
	policy, err := ParsePolicy(strings.NewReader(authorPolicy))
	if err != nil {
		t.Fatalf("ParsePolicy: %v", err)
	}
	g, err := NewGateway(GatewayOptions{
		Auth:       testAuthenticator(t),
		Policy:     policy,
		Workspaces: mustStore(t),
		Log:        log,
		Runner:     runner,
		Caps:       fixedCaps{},
		Reserved:   loadReservedOne(t),
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}
	return g
}

// TestServerReservedAuthorRefused: a token below operator class that names a
// reserved actor as the author a call writes as is answered 403 with the
// reserved-actor message, and the executor does not run. The author comes in
// --author in either spelling on any verb, and in -a on comments add, whatever
// root flags come before the command path. An event's --event-actor names the
// entity the event is caused by, and is refused the same way on any verb.
func TestServerReservedAuthorRefused(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		token string
		argv  []string
	}{
		{"daemon comments add --author", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "--author", reservedOne}},
		{"daemon comments add --author=", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "--author=" + reservedOne}},
		{"daemon comments add -a", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "-a", reservedOne}},
		{"daemon comments add -a attached", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "-a" + reservedOne}},
		{"daemon comments add -a=", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "-a=" + reservedOne}},
		{"daemon comments add -a after a root --actor", testDaemonToken, []string{"--actor", unlistedOne, "comments", "add", "gt-abc", "hi", "-a", reservedOne}},
		{"daemon create --author", testDaemonToken, []string{"create", "--title=x", "--author", reservedOne}},
		{"daemon create --type=event --event-actor", testDaemonToken, []string{"create", "--type=event", "--title=x", "--event-actor", reservedOne}},
		{"daemon create --type=event --event-actor=", testDaemonToken, []string{"create", "--type=event", "--title=x", "--event-actor=" + reservedOne}},
		{"read token show --author", testReadToken, []string{"show", "gt-abc", "--author", reservedOne}},
		{"read token show --author=", testReadToken, []string{"show", "gt-abc", "--author=" + reservedOne}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &stubRunner{}
			g := newAuthorTestGateway(t, newTestCallLog(t), runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, tc.token, Request{Argv: tc.argv, Env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}}, ""))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body %s", rec.Code, rec.Body.String())
			}
			var payload ErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("body %q: %v", rec.Body.String(), err)
			}
			if payload.Code != codeForbidden || payload.Message != "actor is reserved to the operator" {
				t.Errorf("body = %+v, want the reserved-actor refusal, not the policy's", payload)
			}
			if runner.ran {
				t.Errorf("the executor ran for a call that writes as reserved actor %s", reservedOne)
			}
		})
	}
}

// TestServerReservedAuthorAllowed: an operator token writes as a reserved author in
// either spelling, and a daemon token writes as an author that is not reserved.
// An operator token may record an event as a reserved actor, and a daemon token
// may record one caused by an actor that is not reserved.
func TestServerReservedAuthorAllowed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		token string
		argv  []string
	}{
		{"operator comments add --author", testOperatorToken, []string{"comments", "add", "gt-abc", "hi", "--author", reservedOne}},
		{"operator comments add -a", testOperatorToken, []string{"comments", "add", "gt-abc", "hi", "-a", reservedOne}},
		{"daemon comments add --author unlisted", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "--author", unlistedOne}},
		{"daemon comments add -a unlisted", testDaemonToken, []string{"comments", "add", "gt-abc", "hi", "-a", unlistedOne}},
		{"operator create --type=event --event-actor", testOperatorToken, []string{"create", "--type=event", "--title=x", "--event-actor", reservedOne}},
		{"daemon create --type=event --event-actor unlisted", testDaemonToken, []string{"create", "--type=event", "--title=x", "--event-actor", unlistedOne}},
		{"daemon create --type=event --event-actor= unlisted", testDaemonToken, []string{"create", "--type=event", "--title=x", "--event-actor=" + unlistedOne}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &stubRunner{}
			g := newAuthorTestGateway(t, newTestCallLog(t), runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, tc.token, Request{Argv: tc.argv, Env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}}, ""))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if !runner.ran {
				t.Errorf("the executor did not run for %s", tc.name)
			}
		})
	}
}

// TestServerReservedAuthorNotRefused: -a names the assignee in update and create,
// and a word after a bare -- is an operand, not a flag, so none of these calls is
// refused by the reserved check, and a daemon token runs each one.
func TestServerReservedAuthorNotRefused(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
	}{
		{"update -a names an assignee", []string{"update", "gt-abc", "-a", reservedOne}},
		{"create -a names an assignee", []string{"create", "--title=x", "-a", reservedOne}},
		{"comment text after a bare --", []string{"comments", "add", "gt-abc", "--", reservedOne}},
		{"--author after a bare --", []string{"comments", "add", "gt-abc", "--", "--author", reservedOne}},
		{"-a after a bare --", []string{"comments", "add", "gt-abc", "--", "-a", reservedOne}},
		{"--author after a bare -- on create", []string{"create", "--title=x", "--", "--author", reservedOne}},
		{"--event-actor after a bare -- on create", []string{"create", "--type=event", "--title=x", "--", "--event-actor", reservedOne}},
		{"--event-actor= after a bare -- on create", []string{"create", "--type=event", "--title=x", "--", "--event-actor=" + reservedOne}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &stubRunner{}
			g := newAuthorTestGateway(t, newTestCallLog(t), runner)
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, testDaemonToken, Request{Argv: tc.argv, Env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}}, ""))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if !runner.ran {
				t.Errorf("the executor did not run for %s", tc.name)
			}
		})
	}
}

// TestFlagActorsAndCallActorIgnoreAuthor: flagActors reads --actor alone, so an
// author flag names no actor, and CallActor keeps naming the call's own actor
// when the call writes a comment as another name.
func TestFlagActorsAndCallActorIgnoreAuthor(t *testing.T) {
	t.Parallel()
	flagCases := []struct {
		name string
		argv []string
		want []string
	}{
		{"--actor in either spelling, in order", []string{"--actor", "a", "--actor=b", "show"}, []string{"a", "b"}},
		{"empty --actor values are skipped", []string{"--actor", "", "--actor=", "show"}, nil},
		{"--actor after a bare -- is ignored", []string{"show", "--", "--actor", "x"}, nil},
		{"--author and -a name no actor", []string{"comments", "add", "gt-abc", "hi", "--author", reservedOne, "-a", reservedOne}, nil},
	}
	for _, tc := range flagCases {
		t.Run("flagActors "+tc.name, func(t *testing.T) {
			t.Parallel()
			if got := flagActors(tc.argv); !slices.Equal(got, tc.want) {
				t.Errorf("flagActors(argv %q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
	env := map[string]string{"BEADS_ACTOR": "gastown/polecats/nux"}
	callCases := []struct {
		name string
		argv []string
	}{
		{"--author on comments add", []string{"comments", "add", "gt-abc", "hi", "--author", reservedOne}},
		{"-a on comments add", []string{"comments", "add", "gt-abc", "hi", "-a", reservedOne}},
	}
	for _, tc := range callCases {
		t.Run("CallActor "+tc.name, func(t *testing.T) {
			t.Parallel()
			if got := CallActor(env, tc.argv); got != "gastown/polecats/nux" {
				t.Errorf("CallActor(argv %q) = %q, want the BEADS_ACTOR the call acts as", tc.argv, got)
			}
		})
	}
}

// TestServerProvenIsTokenIdentity: a call's line names the identity its token
// proves, whatever header and BEADS_ACTOR the caller wrote; those keep their own
// keys, so a forged value reads as a mismatch against proven.
func TestServerProvenIsTokenIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct{ token, want string }{
		{testReadToken, "read.dash"}, {testDaemonToken, "daemon.dipper"}, {testOperatorToken, "operator.mac"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			g := newTestGateway(t, mustStore(t), log, &stubRunner{})
			head := Request{Argv: []string{"show", "gt-abc"}, Env: map[string]string{"BEADS_ACTOR": "forged"}}
			// execRequest sends the header daemon.spec-tick, which no token proves.
			g.ServeHTTP(httptest.NewRecorder(), execRequest(t, tc.token, head, ""))
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			fields := decodeLine(t, got[0])
			if fields["proven"] != tc.want || fields["caller"] != "daemon.spec-tick" || fields["actor"] != "forged" {
				t.Errorf("line = %q, want proven %q beside the header caller and the forged actor", got[0], tc.want)
			}
		})
	}
}

// TestServerProvenRefusal: a refusal after a failed Authorize names the identity
// its token proves; a 401 authenticated no token, so its line omits the key.
func TestServerProvenRefusal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, token string
		argv        []string
		status      int
		want        string // empty: the line omits proven
	}{
		{"refused flag", testReadToken, []string{"show", "--db", "/x"}, http.StatusForbidden, "read.dash"},
		{"write verb on a read token", testReadToken, []string{"create"}, http.StatusForbidden, "read.dash"},
		{"no token", "", []string{"show"}, http.StatusUnauthorized, ""},
		{"bad token", "wrong", []string{"show"}, http.StatusUnauthorized, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log, lines := newRawCallLog(t)
			g := newTestGateway(t, mustStore(t), log, &stubRunner{})
			rec := httptest.NewRecorder()
			g.ServeHTTP(rec, execRequest(t, tc.token, Request{Argv: tc.argv, Env: map[string]string{"BD_ACTOR": "gastown/polecats/nux"}}, ""))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			got := lines()
			if len(got) != 1 {
				t.Fatalf("call log lines = %d, want 1: %q", len(got), got)
			}
			proven, ok := decodeLine(t, got[0])["proven"]
			if tc.want == "" && ok || tc.want != "" && proven != tc.want {
				t.Errorf("proven = %v (present %v), want %q (line %q)", proven, ok, tc.want, got[0])
			}
		})
	}
}
