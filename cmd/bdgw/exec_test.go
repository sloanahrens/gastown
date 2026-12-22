package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

// bdStandIn returns bd-standin, a symlink to this test binary in a 0o700
// TempDir, under which name TestMain acts as bd for the Executor.
func bdStandIn(t *testing.T) string {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "bd-standin")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// TestBdgwStandIn: the given line lands on the stand-in's stderr, the given status is its exit.
func TestBdgwStandIn(t *testing.T) {
	t.Parallel()
	standin := bdStandIn(t)
	const line = "Error resolving gt-x: no issue found"
	for _, status := range []int{0, 3} {
		var stderr bytes.Buffer
		//testpolicy:allow no-subprocess — the stand-in must be a process of its own: the Executor starts it as bd, so its stderr and status are the assertion
		cmd := exec.Command(standin, line, strconv.Itoa(status))
		cmd.Stderr = &stderr
		if err := cmd.Run(); cmd.ProcessState == nil {
			t.Fatalf("run the stand-in: %v", err)
		}
		if code, got := cmd.ProcessState.ExitCode(), stderr.String(); code != status || got != line+"\n" {
			t.Errorf("exit status %d and stderr %q, want %d and %q", code, got, status, line+"\n")
		}
	}
}

// frameRunner answers a call with the frames it was given, as the executor
// would after bd ran.
type frameRunner struct {
	req     bdgateway.Request
	frames  []bdgateway.Frame
	err     error
	tailErr error
	calls   int
}

func (r *frameRunner) Exec(ctx context.Context, req bdgateway.Request, stdin io.Reader, frames io.Writer) error {
	r.calls++
	r.req = req
	if r.err != nil {
		return r.err
	}
	for _, f := range r.frames {
		if err := bdgateway.WriteFrame(frames, f); err != nil {
			return err
		}
	}
	return r.tailErr
}

// newExecFixture builds the policy, call log and config execCall needs.
func newExecFixture(t *testing.T) (*bdgateway.Policy, *bdgateway.CallLog, *execConfig) {
	t.Helper()
	verbsPath := filepath.Join(t.TempDir(), "verbs.json")
	writeFile(t, verbsPath, cmdPolicy, 0o644)
	policy, err := bdgateway.LoadPolicyFile(verbsPath)
	if err != nil {
		t.Fatalf("LoadPolicyFile: %v", err)
	}
	logDir := t.TempDir()
	ec := newExecConfig()
	ec.verbsPath = verbsPath
	ec.logDir = logDir
	log, err := ec.callLog(policy)
	if err != nil {
		t.Fatalf("callLog: %v", err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return policy, log, ec
}

// TestBdgwExec: one call from argv and stdin becomes bd's streams and exit
// status, for a caller already inside the container, through the same policy,
// executor and call log the HTTP gateway uses.
func TestBdgwExec(t *testing.T) {
	t.Parallel()
	policy, log, ec := newExecFixture(t)
	ec.rig = "gastown"
	ec.cwd = "gastown/crew/dipper"
	ec.timeoutMS = 120000
	ec.caller = "mac.sloan-shell"

	runner := &frameRunner{frames: []bdgateway.Frame{
		{Kind: bdgateway.FrameStdout, Payload: []byte("hello\n")},
		{Kind: bdgateway.FrameStderr, Payload: []byte("warn\n")},
		{Kind: bdgateway.FrameExit, Payload: []byte("4")},
	}}
	var stdout, stderr bytes.Buffer
	env := map[string]string{"BD_ACTOR": "town/crew/dipper", "HOME": "/root", "SECRET": "x"}
	status := execCall(context.Background(), policy, log, runner, ec, []string{"show", "gt-abc"}, env,
		strings.NewReader("body"), &stdout, &stderr)

	if status != 4 {
		t.Errorf("status = %d, want bd's 4", status)
	}
	if stdout.String() != "hello\n" || stderr.String() != "warn\n" {
		t.Errorf("streams = %q / %q, want bd's own", stdout.String(), stderr.String())
	}
	if runner.calls != 1 {
		t.Errorf("executor calls = %d, want 1", runner.calls)
	}
	if got := runner.req.Rig; got != "gastown" {
		t.Errorf("rig = %q, want gastown", got)
	}
	if got := runner.req.Cwd; got != "gastown/crew/dipper" {
		t.Errorf("cwd = %q, want the town-relative directory", got)
	}
	if got := runner.req.TimeoutMS; got != 30000 {
		t.Errorf("timeout_ms = %d, want the read cap 30000", got)
	}
	if got, ok := runner.req.Env["BD_ACTOR"]; !ok || got != "town/crew/dipper" {
		t.Errorf("env does not keep BD_ACTOR")
	}
	for _, name := range []string{"HOME", "SECRET"} {
		if _, ok := runner.req.Env[name]; ok {
			t.Errorf("env carries %s, which the gateway never takes from a caller", name)
		}
	}

	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ec.logDir, bdgateway.DefaultCallLogName))
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"class":"operator"`) || !strings.Contains(line, `"caller":"mac.sloan-shell"`) ||
		!strings.Contains(line, `"exit_code":4`) || !strings.Contains(line, `"verb":"show"`) {
		t.Errorf("call log line = %s, want class operator, caller mac.sloan-shell, verb show, exit 4", line)
	}
	// The acting agent is the caller's BD_ACTOR, and a read verb's call is
	// marked read.
	if !strings.Contains(line, `"actor":"town/crew/dipper"`) || !strings.Contains(line, `"write":false`) {
		t.Errorf("call log line = %s, want actor town/crew/dipper and write false", line)
	}
}

// TestBdgwExecStderrHeadThroughThePump: the real Executor runs the stand-in as
// bd, its stderr pump keeps the first line, and bdgw exec's call log line
// carries it with the exit status, as the HTTP handler's line does (gt-hbhi39).
// The stand-in exits with its second argument and writes its third to stderr.
const stderrToken = "stderr-head-7f3"

func TestBdgwExecStderrHeadThroughThePump(t *testing.T) {
	t.Parallel()
	//testpolicy:allow no-subprocess — the Executor's contract is spawning bd, and the stand-in is the fake bd: hermetic, no network and no repository
	policy, log, ec := newExecFixture(t)
	workspace := t.TempDir()
	if err := os.Mkdir(filepath.Join(workspace, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	runner, err := bdgateway.New(bdgateway.Options{
		Binary: bdStandIn(t), WorkspaceRoot: workspace, Home: t.TempDir(), Path: "/usr/bin",
		DoltHost: "dolt.invalid", DoltPort: "1",
	})
	if err != nil {
		t.Fatalf("bdgateway.New: %v", err)
	}
	var stderr bytes.Buffer
	status := execCall(context.Background(), policy, log, runner, ec, []string{"show", "1", stderrToken},
		map[string]string{}, nil, io.Discard, &stderr)
	if status != 1 {
		t.Errorf("status = %d, want the stand-in's 1; stderr %q", status, stderr.String())
	}
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ec.logDir, bdgateway.DefaultCallLogName))
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"exit_code":1`) || !strings.Contains(line, `"error":"`+stderrToken+`"`) {
		t.Errorf("call log line = %s, want exit 1 and error naming the stand-in's stderr line", line)
	}
}

// TestBdgwExecWriteMark: a write verb's call is marked write on bdgw exec's
// line, as the HTTP handler's line marks it.
func TestBdgwExecWriteMark(t *testing.T) {
	t.Parallel()
	policy, log, ec := newExecFixture(t)
	runner := &frameRunner{frames: []bdgateway.Frame{{Kind: bdgateway.FrameExit, Payload: []byte("0")}}}
	var stdout, stderr bytes.Buffer
	status := execCall(context.Background(), policy, log, runner, ec, []string{"create", "--title=x"}, map[string]string{},
		strings.NewReader(""), &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want bd's 0; stderr %s", status, stderr.String())
	}
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ec.logDir, bdgateway.DefaultCallLogName))
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"verb":"create"`) || !strings.Contains(line, `"write":true`) {
		t.Errorf("call log line = %s, want verb create and write true", line)
	}
}

// TestBdgwExecActorFlag: bdgw exec's call line names the actor the call's
// --actor flag gives, ahead of the caller's BD_ACTOR, as the HTTP handler's line
// does.
func TestBdgwExecActorFlag(t *testing.T) {
	t.Parallel()
	policy, log, ec := newExecFixture(t)
	runner := &frameRunner{frames: []bdgateway.Frame{{Kind: bdgateway.FrameExit, Payload: []byte("0")}}}
	var stdout, stderr bytes.Buffer
	status := execCall(context.Background(), policy, log, runner, ec, []string{"show", "--actor", "forged", "gt-abc"},
		map[string]string{"BD_ACTOR": "town/crew/dipper"}, strings.NewReader(""), &stdout, &stderr)
	if status != 0 {
		t.Fatalf("status = %d, want bd's 0; stderr %s", status, stderr.String())
	}
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ec.logDir, bdgateway.DefaultCallLogName))
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"actor":"forged"`) {
		t.Errorf("call log line = %s, want actor forged", line)
	}
}

// TestBdgwExecLineOmitsProven: a local exec call holds no token, so its line
// leaves the proven key out.
func TestBdgwExecLineOmitsProven(t *testing.T) {
	t.Parallel()
	policy, log, ec := newExecFixture(t)
	runner := &frameRunner{frames: []bdgateway.Frame{{Kind: bdgateway.FrameExit, Payload: []byte("0")}}}
	var stdout, stderr bytes.Buffer
	if status := execCall(context.Background(), policy, log, runner, ec, []string{"show", "gt-abc"},
		map[string]string{}, strings.NewReader(""), &stdout, &stderr); status != 0 {
		t.Fatalf("status = %d, want bd's 0; stderr %s", status, stderr.String())
	}
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ec.logDir, bdgateway.DefaultCallLogName))
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	if !strings.Contains(line, `"verb":"show"`) || strings.Contains(line, `"proven"`) {
		t.Errorf("call log line = %s, want the show call and no proven key", line)
	}
}

// TestBdgwExecRefusals: a verb the policy refuses, and a call the executor
// refuses before bd starts, both exit 125 with the reason on stderr; a gateway
// error frame is shown and the exit frame's status still passes through.
func TestBdgwExecRefusals(t *testing.T) {
	t.Parallel()
	policy, log, ec := newExecFixture(t)
	cases := []struct {
		name       string
		argv       []string
		runner     *frameRunner
		wantStatus int
		wantErr    string
		wantCalls  int
	}{
		{
			name:       "unlisted verb",
			argv:       []string{"sql"},
			runner:     &frameRunner{},
			wantStatus: exitRefused,
			wantErr:    "verb not allowlisted",
		},
		{
			name:       "executor refusal",
			argv:       []string{"show"},
			runner:     &frameRunner{err: bdgateway.ErrNoWorkspace},
			wantStatus: exitRefused,
			wantErr:    "workspace is not present",
			wantCalls:  1,
		},
		{
			name: "gateway error frame",
			argv: []string{"show"},
			runner: &frameRunner{frames: []bdgateway.Frame{
				{Kind: bdgateway.FrameError, Payload: []byte(`{"code":"timeout","message":"bd did not finish"}`)},
				{Kind: bdgateway.FrameExit, Payload: []byte("124")},
			}},
			wantStatus: 124,
			wantErr:    "timeout: bd did not finish",
			wantCalls:  1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := execCall(context.Background(), policy, log, tc.runner, ec, tc.argv, nil,
				strings.NewReader(""), &stdout, &stderr)
			if status != tc.wantStatus {
				t.Errorf("status = %d, want %d", status, tc.wantStatus)
			}
			if !strings.Contains(stderr.String(), tc.wantErr) {
				t.Errorf("stderr = %q, want it to name %q", stderr.String(), tc.wantErr)
			}
			if tc.runner.calls != tc.wantCalls {
				t.Errorf("executor calls = %d, want %d", tc.runner.calls, tc.wantCalls)
			}
		})
	}
}

// rawRunner writes bytes that are not a frame, standing in for a runner that
// broke the frame contract.
type rawRunner struct{ payload []byte }

func (r rawRunner) Exec(ctx context.Context, req bdgateway.Request, stdin io.Reader, frames io.Writer) error {
	_, err := frames.Write(r.payload)
	return err
}

// failingWriter is a stream of the caller's that is gone: every write fails.
type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) { return 0, errors.New("stream closed") }

// TestBdgwExecStreamFailures: a frame the sink cannot turn into bd's streams,
// or that is not a frame at all, ends the call as a refusal through the same
// execCall the command runs, never as a success.
func TestBdgwExecStreamFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		runner bdgateway.CallRunner
		stdout io.Writer
		stderr io.Writer
	}{
		{
			name:   "unreadable frame",
			runner: rawRunner{payload: []byte("not a frame")},
		},
		{
			name:   "stdout gone",
			runner: &frameRunner{frames: []bdgateway.Frame{{Kind: bdgateway.FrameStdout, Payload: []byte("out\n")}}},
			stdout: failingWriter{},
		},
		{
			name:   "stderr gone",
			runner: &frameRunner{frames: []bdgateway.Frame{{Kind: bdgateway.FrameStderr, Payload: []byte("err\n")}}},
			stderr: failingWriter{},
		},
		{
			name:   "exit frame without a status",
			runner: &frameRunner{frames: []bdgateway.Frame{{Kind: bdgateway.FrameExit, Payload: []byte("x")}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy, log, ec := newExecFixture(t)
			var stdout, stderr bytes.Buffer
			out := tc.stdout
			if out == nil {
				out = &stdout
			}
			errOut := tc.stderr
			if errOut == nil {
				errOut = &stderr
			}
			status := execCall(context.Background(), policy, log, tc.runner, ec, []string{"show"}, nil,
				strings.NewReader(""), out, errOut)
			if status != exitRefused {
				t.Errorf("status = %d, want the refusal %d", status, exitRefused)
			}
		})
	}
}

// TestBdgwExecLostExitFrame: a call whose stream began but whose exit frame
// never arrived is not a success. exec exits with the refusal status and the
// call log records it, as the HTTP handler records 125 for the same ending.
func TestBdgwExecLostExitFrame(t *testing.T) {
	t.Parallel()
	policy, log, ec := newExecFixture(t)
	runner := &frameRunner{
		frames:  []bdgateway.Frame{{Kind: bdgateway.FrameStdout, Payload: []byte("out\n")}},
		tailErr: bdgateway.ErrClientGone,
	}
	var stdout, stderr bytes.Buffer
	status := execCall(context.Background(), policy, log, runner, ec, []string{"show"}, nil,
		strings.NewReader(""), &stdout, &stderr)
	if status != exitRefused {
		t.Errorf("status = %d, want %d: a call with no exit frame is not a success", status, exitRefused)
	}
	if !strings.Contains(stderr.String(), "without an exit frame") {
		t.Errorf("stderr = %q, want it to name the lost exit frame", stderr.String())
	}
	if err := log.Close(); err != nil {
		t.Fatalf("log.Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ec.logDir, bdgateway.DefaultCallLogName))
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	if !strings.Contains(string(data), `"exit_code":125`) {
		t.Errorf("call log = %s, want exit 125", strings.TrimSpace(string(data)))
	}
}

// rawFrame is one frame's bytes exactly as the wire carries them, for a frame
// the codec refuses to write.
func rawFrame(kind bdgateway.FrameKind, payload string) []byte {
	return append([]byte{byte(kind), 0, 0, 0, byte(len(payload))}, payload...)
}

// splitRunner writes one stdout frame, then each raw frame as its own write, so
// the sink reads the malformed frame as the stream's next frame.
type splitRunner struct{ raw [][]byte }

func (r splitRunner) Exec(ctx context.Context, req bdgateway.Request, stdin io.Reader, frames io.Writer) error {
	if err := bdgateway.WriteFrame(frames, bdgateway.Frame{Kind: bdgateway.FrameStdout, Payload: []byte("out\n")}); err != nil {
		return err
	}
	for _, raw := range r.raw {
		if _, err := frames.Write(raw); err != nil {
			return err
		}
	}
	return nil
}

// TestBdgwExecMalformedFrame: a frame the codec cannot read ends the stream as a
// refusal, and exec says that a malformed frame ended it, without echoing the
// frame's payload. An error frame and an exit frame are both covered.
func TestBdgwExecMalformedFrame(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "error frame that is not JSON", raw: rawFrame(bdgateway.FrameError, "nope")},
		{name: "exit frame that is not a status", raw: rawFrame(bdgateway.FrameExit, "nope")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy, log, ec := newExecFixture(t)
			var stdout, stderr bytes.Buffer
			status := execCall(context.Background(), policy, log, splitRunner{raw: [][]byte{tc.raw}}, ec,
				[]string{"show"}, nil, strings.NewReader(""), &stdout, &stderr)
			if status != exitRefused {
				t.Errorf("status = %d, want %d: a stream ended by a malformed frame is not a success", status, exitRefused)
			}
			if !strings.Contains(stderr.String(), "malformed frame") {
				t.Errorf("stderr = %q, want it to name the malformed frame", stderr.String())
			}
			if strings.Contains(stderr.String(), "nope") {
				t.Errorf("stderr = %q, want the frame's payload kept out of it", stderr.String())
			}
		})
	}
}

// TestBdgwExecEnv: the process environment becomes the request's env map, with
// an entry that names no value dropped rather than half-read.
func TestBdgwExecEnv(t *testing.T) {
	t.Parallel()
	got := callerEnv([]string{"BD_ACTOR=a", "PATH=/bin", "no-value", "=nameless"})
	want := map[string]string{"BD_ACTOR": "a", "PATH": "/bin"}
	if len(got) != len(want) {
		t.Fatalf("env = %d entries, want %d", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("env[%q] = an unexpected value, want %q", k, v)
		}
	}
}
