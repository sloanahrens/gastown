package bdgateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// TestExecutorPathMapping: rig and cwd select the directory bd runs in and the
// BEADS_DIR it reads, and a cwd that leaves the workspace or a rig that is not
// a local relative path is refused before any process starts.
func TestExecutorPathMapping(t *testing.T) {
	t.Parallel()
	root := testWorkspace(t)
	cases := []struct {
		name      string
		rig       string
		cwd       string
		wantDir   string
		wantBeads string
		wantErr   error
	}{
		{
			name: "rig and a crew directory", rig: "gastown", cwd: "gastown/crew/dipper",
			wantDir:   filepath.Join(root, "gastown", "crew", "dipper"),
			wantBeads: filepath.Join(root, "gastown", ".beads"),
		},
		{
			name: "rig with no cwd", rig: "gastown",
			wantDir:   root,
			wantBeads: filepath.Join(root, "gastown", ".beads"),
		},
		{
			name:      "town call",
			wantDir:   root,
			wantBeads: filepath.Join(root, ".beads"),
		},
		{name: "cwd is the parent", rig: "gastown", cwd: "..", wantErr: ErrCwdOutsideWorkspace},
		{name: "cwd escapes upward", rig: "gastown", cwd: "gastown/../../elsewhere", wantErr: ErrCwdOutsideWorkspace},
		{name: "cwd is absolute", rig: "gastown", cwd: "/gastown", wantErr: ErrCwdOutsideWorkspace},
		{name: "rig has an empty element", rig: "gastown//crew", wantErr: ErrBadRig},
		{name: "rig is the parent", rig: "..", wantErr: ErrBadRig},
		{name: "rig leaves the workspace", rig: "../x", wantErr: ErrBadRig},
		{name: "rig is absolute", rig: "/abs", wantErr: ErrBadRig},
		{name: "rig is the current directory", rig: ".", wantErr: ErrBadRig},
		{name: "rig climbs out between elements", rig: "a/../../x", wantErr: ErrBadRig},
		{name: "rig has no workspace", rig: "elsewhere", wantErr: ErrNoWorkspace},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			e := newTestExecutor(t, root, runner)
			var out bytes.Buffer
			err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: tc.rig, Cwd: tc.cwd}, nil, &out)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Exec = %v, want %v", err, tc.wantErr)
				}
				if got := len(runner.records()); got != 0 {
					t.Errorf("runner started %d calls, want 0", got)
				}
				if out.Len() != 0 {
					t.Errorf("a refusal before the process wrote frames: %q", out.Bytes())
				}
				return
			}
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			call := runner.only(t)
			if call.dir != tc.wantDir {
				t.Errorf("bd's directory = %q, want %q", call.dir, tc.wantDir)
			}
			if got := envMap(call.env)["BEADS_DIR"]; got != tc.wantBeads {
				t.Errorf("BEADS_DIR = %q, want %q", got, tc.wantBeads)
			}
			if fi, err := os.Stat(call.dir); err != nil || !fi.IsDir() {
				t.Errorf("bd's directory %q is not a directory: %v", call.dir, err)
			}
		})
	}

	t.Run("a multi-element rig resolves its own nested tree", func(t *testing.T) {
		root := testWorkspace(t)
		beads := filepath.Join(root, "om", "mayor", "rig", ".beads")
		if err := os.MkdirAll(beads, 0o755); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{}
		e := newTestExecutor(t, root, runner)
		if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "om/mayor/rig"}, nil, io.Discard); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		call := runner.only(t)
		if call.dir != root {
			t.Errorf("bd's directory = %q, want %q", call.dir, root)
		}
		if got := envMap(call.env)["BEADS_DIR"]; got != beads {
			t.Errorf("BEADS_DIR = %q, want %q", got, beads)
		}
	})

	t.Run("a symbolic link at an element of a multi-element rig", func(t *testing.T) {
		// Every element below the root is the rig's own path, so a link at any
		// of them is refused as a bad rig before bd starts.
		for _, link := range []string{"om", "om/mayor", "om/mayor/rig"} {
			t.Run(link, func(t *testing.T) {
				root := t.TempDir()
				if err := os.MkdirAll(filepath.Join(root, filepath.Dir(link)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), filepath.Join(root, link)); err != nil {
					t.Fatal(err)
				}
				runner := &fakeRunner{}
				e := newTestExecutor(t, root, runner)
				err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "om/mayor/rig"}, nil, io.Discard)
				if !errors.Is(err, ErrBadRig) {
					t.Fatalf("Exec = %v, want ErrBadRig", err)
				}
				if got := len(runner.records()); got != 0 {
					t.Errorf("runner started %d calls, want 0", got)
				}
			})
		}
	})

	t.Run("a rig element that is not a path", func(t *testing.T) {
		// A NUL byte cannot name an element, so the workspace walk refuses the
		// rig instead of handing it to bd as if the element had been checked.
		runner := &fakeRunner{}
		e := newTestExecutor(t, t.TempDir(), runner)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "a\x00b/x"}, nil, io.Discard)
		if !errors.Is(err, ErrNoWorkspace) {
			t.Fatalf("Exec = %v, want ErrNoWorkspace", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
	})

	t.Run("a beads path that is not a directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "gastown"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "gastown", ".beads"), []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{}
		e := newTestExecutor(t, root, runner)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard)
		if !errors.Is(err, ErrNoWorkspace) {
			t.Fatalf("Exec = %v, want ErrNoWorkspace", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
	})

	t.Run("a cwd behind a symbolic link", func(t *testing.T) {
		// A local path can still leave the tree through a link, so a link below
		// the root is refused before it reaches bd's directory.
		root := testWorkspace(t)
		if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{}
		e := newTestExecutor(t, root, runner)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", Cwd: "escape"}, nil, io.Discard)
		if !errors.Is(err, ErrCwdOutsideWorkspace) {
			t.Fatalf("Exec = %v, want ErrCwdOutsideWorkspace", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
	})

	t.Run("a beads path behind a symbolic link", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.MkdirAll(filepath.Join(outside, ".beads"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "gastown"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, ".beads"), filepath.Join(root, "gastown", ".beads")); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{}
		e := newTestExecutor(t, root, runner)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard)
		if !errors.Is(err, ErrNoWorkspace) {
			t.Fatalf("Exec = %v, want ErrNoWorkspace", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
	})

	t.Run("a cwd that is not a path", func(t *testing.T) {
		// A NUL byte cannot name anything, so the walk itself refuses it
		// instead of handing it to bd.
		runner := &fakeRunner{}
		e := newTestExecutor(t, testWorkspace(t), runner)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", Cwd: "a\x00b"}, nil, io.Discard)
		if !errors.Is(err, ErrNoWorkspace) {
			t.Fatalf("Exec = %v, want ErrNoWorkspace", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
	})

	t.Run("a cwd the workspace cannot hold", func(t *testing.T) {
		// A regular file where the caller's directory would be created makes
		// MkdirAll fail the way a read-only workspace volume would.
		root := testWorkspace(t)
		if err := os.WriteFile(filepath.Join(root, "gastown", "crew"), []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{}
		e := newTestExecutor(t, root, runner)
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", Cwd: "gastown/crew/dipper"}, nil, io.Discard)
		if !errors.Is(err, ErrNoWorkspace) {
			t.Fatalf("Exec = %v, want ErrNoWorkspace", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
	})
}

// TestExecutorExit: bd's stdout and stderr come back as their frames, in order
// within each stream, and the exit status the process ended with is the last
// frame's.
func TestExecutorExit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		stdout string
		stderr string
	}{
		{name: "zero", status: 0},
		{name: "status three", status: 3, stdout: "out\n", stderr: "err\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{queue: []Process{newExitedFake(tc.status, tc.stdout, tc.stderr)}}
			e := newTestExecutor(t, testWorkspace(t), runner)
			var out bytes.Buffer
			if err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}, nil, &out); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			frames := readFrames(t, out.Bytes())
			if len(frames) == 0 {
				t.Fatal("no frames")
			}
			last := frames[len(frames)-1]
			if last.Kind != FrameExit {
				t.Fatalf("last frame kind = %d, want the exit frame", last.Kind)
			}
			if got, err := last.ExitStatus(); err != nil || got != tc.status {
				t.Errorf("exit status = %d (%v), want %d", got, err, tc.status)
			}
			if got := streamOf(frames, FrameStdout); got != tc.stdout {
				t.Errorf("stdout frames = %q, want %q", got, tc.stdout)
			}
			if got := streamOf(frames, FrameStderr); got != tc.stderr {
				t.Errorf("stderr frames = %q, want %q", got, tc.stderr)
			}
		})
	}
}

// TestExecutorTimeout: a call that outlives its timeout kills the process
// group, names the timeout in an error frame and ends with the design's 124,
// and the refusal does not repeat the caller's argv, which can hold free text.
func TestExecutorTimeout(t *testing.T) {
	t.Parallel()
	proc := newBlockingFake("")
	runner := &fakeRunner{queue: []Process{proc}}
	e := newTestExecutor(t, testWorkspace(t), runner)
	var out bytes.Buffer
	err := e.Exec(context.Background(), Request{
		Argv:      []string{"create", "a private bead title"},
		Rig:       "gastown",
		TimeoutMS: 20,
	}, nil, &out)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Exec = %v, want ErrTimeout", err)
	}
	if !proc.wasKilled() {
		t.Error("the process group was not killed")
	}
	frames := readFrames(t, out.Bytes())
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want the error frame and the exit frame", len(frames))
	}
	refusal, err := frames[0].GatewayError()
	if err != nil {
		t.Fatalf("error frame: %v", err)
	}
	if refusal.Code != CodeTimeout {
		t.Errorf("refusal code = %q, want %q", refusal.Code, CodeTimeout)
	}
	if strings.Contains(refusal.Message, "private bead title") {
		t.Errorf("the refusal repeats the caller's text: %q", refusal.Message)
	}
	if status, err := frames[1].ExitStatus(); err != nil || status != 124 {
		t.Errorf("exit status = %d (%v), want 124", status, err)
	}
}

// TestExecutorTimeoutKillFails: a kill that fails is carried in the returned
// error beside the timeout, so a call that could not stop bd does not read as
// one that did.
func TestExecutorTimeoutKillFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("the group would not die")
	proc := newBlockingFake("")
	proc.killErr = boom
	e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}})
	err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 20}, nil, io.Discard)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Exec = %v, want ErrTimeout", err)
	}
	if !errors.Is(err, boom) {
		t.Errorf("Exec = %v, want the failed kill in the error", err)
	}
}

// TestExecutorStdinHeld: a body bd never reads is bounded by the call's own
// end the same way its output is, so a write nobody will take cannot hold the
// call past its timeout.
func TestExecutorStdinHeld(t *testing.T) {
	t.Parallel()
	proc := newBlockingFake("")
	proc.heldStdin = newHeldStdin(waitCtx(t))
	e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}})
	err := e.Exec(context.Background(), Request{
		Argv:      []string{"create", "-"},
		Rig:       "gastown",
		TimeoutMS: 20,
	}, bytes.NewReader(bytes.Repeat([]byte("x"), 1024)), io.Discard)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Exec = %v, want ErrTimeout", err)
	}
	if !proc.wasKilled() {
		t.Error("the process group was not killed")
	}
}

// TestExecutorHeldOpen: bd has ended, but a process it left behind still holds
// its stdout open. The call ends at its deadline instead of waiting for a pipe
// nobody will close, and bd's own status does not turn that ending into a
// success. A kill that failed is carried in the error beside the timeout.
func TestExecutorHeldOpen(t *testing.T) {
	t.Parallel()
	proc := func(t *testing.T, killErr error) *fakeProcess {
		p := newFakeProcess(0, "", "", nil)
		p.stdout = newHeldReader(waitCtx(t))
		p.killErr = killErr
		return p
	}
	boom := errors.New("the group would not die")
	for _, tc := range []struct {
		name      string
		killErr   error
		wantInErr error
	}{
		{name: "bd ended before the kill", killErr: os.ErrProcessDone},
		{name: "the kill that failed", killErr: boom, wantInErr: boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{proc(t, tc.killErr)}})
			var out bytes.Buffer
			err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown", TimeoutMS: 20}, nil, &out)
			if !errors.Is(err, ErrTimeout) {
				t.Fatalf("Exec = %v, want ErrTimeout", err)
			}
			if tc.wantInErr != nil && !errors.Is(err, tc.wantInErr) {
				t.Errorf("Exec = %v, want the failed kill in the error", err)
			}
			frames := readFrames(t, out.Bytes())
			if len(frames) != 2 {
				t.Fatalf("frames = %+v, want the error frame and the exit frame", frames)
			}
			if refusal, err := frames[0].GatewayError(); err != nil || refusal.Code != CodeTimeout {
				t.Errorf("error frame = %+v (%v), want code %q", refusal, err, CodeTimeout)
			}
			if status, err := frames[1].ExitStatus(); err != nil || status != 124 {
				t.Errorf("exit status = %d (%v), want 124", status, err)
			}
		})
	}
}

// TestExecutorDeadlineWinsStatus: bd exits with a status of its own at the
// deadline the gateway killed it at. The call is the timeout, not the status:
// the ending is recorded before the kill so it cannot be replaced by bd's
// answer afterwards.
func TestExecutorDeadlineWinsStatus(t *testing.T) {
	t.Parallel()
	zero := 0
	proc := newBlockingFake("")
	proc.killStatus = &zero
	e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}})
	var out bytes.Buffer
	err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 20}, nil, &out)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Exec = %v, want ErrTimeout rather than bd's zero status", err)
	}
	frames := readFrames(t, out.Bytes())
	if len(frames) != 2 {
		t.Fatalf("frames = %+v, want the error frame and the exit frame", frames)
	}
	if refusal, err := frames[0].GatewayError(); err != nil || refusal.Code != CodeTimeout {
		t.Errorf("error frame = %+v (%v), want code %q", refusal, err, CodeTimeout)
	}
	if status, err := frames[1].ExitStatus(); err != nil || status != 124 {
		t.Errorf("exit status = %d (%v), want 124", status, err)
	}
}

// TestExecutorKillFailed: a bd that survives the kill's grace ends the call at
// once with ErrKillFailed beside the call's own ending, named with bd's pid,
// rather than holding Exec past the deadline.
func TestExecutorKillFailed(t *testing.T) {
	t.Parallel()
	boom := errors.New("the group would not die")
	proc := func(t *testing.T, killErr error) *fakeProcess {
		p := newBlockingFake("")
		p.stubborn = true
		p.killErr = killErr
		return p
	}
	newExecutor := func(t *testing.T, runner *fakeRunner) *Executor {
		runner.bound = waitCtx(t)
		e, err := New(Options{
			Binary:        "/opt/bd/bd",
			WorkspaceRoot: testWorkspace(t),
			Home:          "/home/bdgw",
			Path:          "/usr/local/bin:/usr/bin:/bin",
			DoltHost:      "gt-dolt",
			DoltPort:      "3307",
			KillGrace:     20 * time.Millisecond,
			runner:        runner,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return e
	}

	t.Run("the deadline and a kill that failed", func(t *testing.T) {
		e := newExecutor(t, &fakeRunner{queue: []Process{proc(t, boom)}})
		var out bytes.Buffer
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 20}, nil, &out)
		if !errors.Is(err, ErrKillFailed) {
			t.Fatalf("Exec = %v, want ErrKillFailed", err)
		}
		if !errors.Is(err, ErrTimeout) {
			t.Errorf("Exec = %v, want the timeout ending in the error", err)
		}
		if !errors.Is(err, boom) {
			t.Errorf("Exec = %v, want the failed kill in the error", err)
		}
		if !strings.Contains(err.Error(), "4242") {
			t.Errorf("Exec = %v, want bd's pid", err)
		}
		frames := readFrames(t, out.Bytes())
		if len(frames) != 2 {
			t.Fatalf("frames = %+v, want the error frame and the exit frame", frames)
		}
		if refusal, err := frames[0].GatewayError(); err != nil || refusal.Code != CodeTimeout {
			t.Errorf("error frame = %+v (%v), want code %q", refusal, err, CodeTimeout)
		}
		if status, err := frames[1].ExitStatus(); err != nil || status != 124 {
			t.Errorf("exit status = %d (%v), want 124", status, err)
		}
	})

	t.Run("the client's cancel", func(t *testing.T) {
		runner := &fakeRunner{queue: []Process{proc(t, nil)}, started: make(chan struct{})}
		e := newExecutor(t, runner)
		ctx, cancel := context.WithCancel(context.Background())
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- e.Exec(ctx, Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &out) }()
		select {
		case <-runner.started:
		case <-waitCtx(t).Done():
			t.Fatal("bd was not started within the test's bound")
		}
		cancel()
		var err error
		select {
		case err = <-done:
		case <-waitCtx(t).Done():
			t.Fatal("Exec did not return within the test's bound")
		}
		if !errors.Is(err, ErrKillFailed) {
			t.Fatalf("Exec = %v, want ErrKillFailed", err)
		}
		if !errors.Is(err, ErrClientGone) {
			t.Errorf("Exec = %v, want the client's ending in the error", err)
		}
		frames := readFrames(t, out.Bytes())
		if len(frames) != 2 {
			t.Fatalf("frames = %+v, want the error frame and the exit frame", frames)
		}
		if refusal, err := frames[0].GatewayError(); err != nil || refusal.Code != CodeCanceled {
			t.Errorf("error frame = %+v (%v), want code %q", refusal, err, CodeCanceled)
		}
		if status, err := frames[1].ExitStatus(); err != nil || status != 124 {
			t.Errorf("exit status = %d (%v), want 124", status, err)
		}
	})

	t.Run("a kill that never reached bd", func(t *testing.T) {
		e := newExecutor(t, &fakeRunner{queue: []Process{proc(t, os.ErrProcessDone)}})
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 20}, nil, io.Discard)
		if !errors.Is(err, ErrKillFailed) {
			t.Fatalf("Exec = %v, want ErrKillFailed", err)
		}
		if !strings.Contains(err.Error(), "did not reach") {
			t.Errorf("Exec = %v, want the kill that did not reach bd named", err)
		}
	})
}

// TestExecutorDisconnect: a client that cancels the request, or one whose
// stream breaks mid-call, still gets bd's process group killed, and the
// executor names the client as the reason.
func TestExecutorDisconnect(t *testing.T) {
	t.Parallel()
	t.Run("canceled context", func(t *testing.T) {
		proc := newBlockingFake("")
		runner := &fakeRunner{queue: []Process{proc}, started: make(chan struct{})}
		e := newTestExecutor(t, testWorkspace(t), runner)
		ctx, cancel := context.WithCancel(context.Background())
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- e.Exec(ctx, Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &out) }()
		select {
		case <-runner.started:
		case <-waitCtx(t).Done():
			t.Fatal("bd was not started within the test's bound")
		}
		cancel()
		var err error
		select {
		case err = <-done:
		case <-waitCtx(t).Done():
			t.Fatal("Exec did not return within the test's bound")
		}
		if !errors.Is(err, ErrClientGone) {
			t.Fatalf("Exec = %v, want ErrClientGone", err)
		}
		if !proc.wasKilled() {
			t.Error("the process group was not killed")
		}
		frames := readFrames(t, out.Bytes())
		if len(frames) != 2 {
			t.Fatalf("frames = %d, want the error frame and the exit frame", len(frames))
		}
		refusal, err := frames[0].GatewayError()
		if err != nil || refusal.Code != CodeCanceled {
			t.Errorf("error frame = %+v (%v), want code %q", refusal, err, CodeCanceled)
		}
		if status, err := frames[1].ExitStatus(); err != nil || status != 124 {
			t.Errorf("exit status = %d (%v), want 124", status, err)
		}
	})
	t.Run("canceled before the call", func(t *testing.T) {
		// The client ended the request before it arrived: no process starts and
		// no frames are written, since there is no bd for the kill to reach.
		runner := &fakeRunner{}
		e := newTestExecutor(t, testWorkspace(t), runner)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var out bytes.Buffer
		err := e.Exec(ctx, Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &out)
		if !errors.Is(err, ErrClientGone) {
			t.Fatalf("Exec = %v, want ErrClientGone", err)
		}
		if got := len(runner.records()); got != 0 {
			t.Errorf("runner started %d calls, want 0", got)
		}
		if out.Len() != 0 {
			t.Errorf("a refusal before the process wrote frames: %q", out.Bytes())
		}
	})
	t.Run("broken stream", func(t *testing.T) {
		proc := newBlockingFake("out that cannot be written\n")
		e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}})
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, failingWriter{})
		if !errors.Is(err, ErrClientGone) {
			t.Fatalf("Exec = %v, want ErrClientGone", err)
		}
		if !proc.wasKilled() {
			t.Error("the process group was not killed")
		}
	})
	t.Run("the exit frame cannot be written", func(t *testing.T) {
		// A process that writes nothing, so the exit frame is the first and
		// only write the client's broken stream refuses.
		e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{newExitedFake(0, "", "")}})
		err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, failingWriter{})
		if !errors.Is(err, ErrClientGone) {
			t.Fatalf("Exec = %v, want ErrClientGone", err)
		}
	})
}

// TestExecutorEndings: a start that fails, a wait that fails and a process
// that ended on a signal each write the gateway's error frame and the design's
// 125, and each names its cause in the returned error.
func TestExecutorEndings(t *testing.T) {
	t.Parallel()
	boom := errors.New("the machine gave up")
	cases := []struct {
		name     string
		runner   *fakeRunner
		wantCode string
		wantErr  error
	}{
		{
			name:     "start fails",
			runner:   &fakeRunner{err: boom},
			wantCode: CodeStartFailed,
			wantErr:  boom,
		},
		{
			name:     "wait fails",
			runner:   &fakeRunner{queue: []Process{newFakeProcess(0, "", "", boom)}},
			wantCode: CodeWaitFailed,
			wantErr:  boom,
		},
		{
			name:     "ended on a signal",
			runner:   &fakeRunner{queue: []Process{newFakeProcess(-1, "", "", nil)}},
			wantCode: CodeSignaled,
			wantErr:  ErrSignaled,
		},
		{
			// bd's output cannot be read back, which is the gateway's failure
			// rather than bd's, so it names the read and kills the group.
			name:     "the output cannot be read",
			runner:   &fakeRunner{queue: []Process{newUnreadableFake(boom)}},
			wantCode: CodeWaitFailed,
			wantErr:  errRead,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestExecutor(t, testWorkspace(t), tc.runner)
			var out bytes.Buffer
			err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}, nil, &out)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Exec = %v, want %v", err, tc.wantErr)
			}
			frames := readFrames(t, out.Bytes())
			if len(frames) != 2 {
				t.Fatalf("frames = %d, want the error frame and the exit frame", len(frames))
			}
			refusal, err := frames[0].GatewayError()
			if err != nil || refusal.Code != tc.wantCode {
				t.Errorf("error frame = %+v (%v), want code %q", refusal, err, tc.wantCode)
			}
			if status, err := frames[1].ExitStatus(); err != nil || status != 125 {
				t.Errorf("exit status = %d (%v), want 125", status, err)
			}
			// The cause stays on the operator's side: the frame the caller reads
			// never carries its text, only the failure's name.
			if strings.Contains(refusal.Message, boom.Error()) {
				t.Errorf("the caller's error frame %q carries the internal cause %q", refusal.Message, boom.Error())
			}
		})
	}
}

// immediateAfter is the timer seam for a test whose slot wait must refuse at
// once: its channel already holds a value, so the wait sees the timer fired
// before it starts, and its stop reports that the timer had already fired.
func immediateAfter(time.Duration) (<-chan time.Time, func() bool) {
	fired := make(chan time.Time, 1)
	fired <- time.Time{}
	return fired, func() bool { return false }
}

// TestExecutorCap: with every slot taken the next call is refused by name
// before a process starts, and the slot a call held is released when it ends.
func TestExecutorCap(t *testing.T) {
	t.Parallel()
	proc := newBlockingFake("")
	runner := &fakeRunner{queue: []Process{proc}, started: make(chan struct{}), bound: waitCtx(t)}
	e, err := New(Options{
		Binary:        "/opt/bd/bd",
		WorkspaceRoot: testWorkspace(t),
		Home:          "/home/bdgw",
		Path:          "/usr/bin:/bin",
		DoltHost:      "gt-dolt",
		DoltPort:      "3307",
		MaxConcurrent: 1,
		runner:        runner,
		after:         immediateAfter,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var first bytes.Buffer
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &first)
	}()
	select {
	case <-runner.started:
	case <-waitCtx(t).Done():
		t.Fatal("bd was not started within the test's bound")
	}

	var second bytes.Buffer
	err = e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &second)
	if !errors.Is(err, ErrTooManyCalls) {
		t.Fatalf("the call over the cap = %v, want ErrTooManyCalls", err)
	}
	if got := len(runner.records()); got != 1 {
		t.Errorf("runner started %d calls, want 1", got)
	}
	if second.Len() != 0 {
		t.Errorf("the refused call wrote frames: %q", second.Bytes())
	}
	if got := e.CapStats().TooManyCalls; got != 1 {
		t.Errorf("too_many_calls after one refusal = %d, want 1", got)
	}

	proc.finish(0)
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("the call holding the slot: %v", err)
		}
	case <-waitCtx(t).Done():
		t.Fatal("the call holding the slot did not return within the test's bound")
	}
}

// TestExecutorCapStatsNoSlots: an executor with no slots answers zeros rather
// than panicking, since a typed nil can still reach the stats route.
func TestExecutorCapStatsNoSlots(t *testing.T) {
	t.Parallel()
	var typedNil *Executor
	for name, e := range map[string]*Executor{"typed nil": typedNil, "zero value": {}} {
		if got := e.CapStats(); got != (CapSnapshot{}) {
			t.Errorf("%s: CapStats = %+v, want zeros", name, got)
		}
	}
}

// TestExecutorPeakInFlight: the peak is the highest number of calls in flight
// at once, and the count in flight returns to zero once they end.
func TestExecutorPeakInFlight(t *testing.T) {
	t.Parallel()
	const calls = 3
	runner := &capRunner{bound: waitCtx(t), started: make(chan struct{}, calls)}
	e, err := New(Options{
		Binary:        "/opt/bd/bd",
		WorkspaceRoot: testWorkspace(t),
		Home:          "/home/bdgw",
		Path:          "/usr/bin:/bin",
		DoltHost:      "gt-dolt",
		DoltPort:      "3307",
		MaxConcurrent: calls,
		runner:        runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	done := make(chan error, calls)
	for i := 0; i < calls; i++ {
		go func() {
			done <- e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, io.Discard)
		}()
		select {
		case <-runner.started:
		case <-waitCtx(t).Done():
			t.Fatal("a call was not started within the test's bound")
		}
	}
	if got := e.CapStats(); got.InFlight != calls || got.PeakInFlight != calls {
		t.Errorf("with %d calls running, in flight = %d and peak = %d, want %d and %d",
			calls, got.InFlight, got.PeakInFlight, calls, calls)
	}

	runner.finishAll(0)
	for i := 0; i < calls; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("call %d: %v", i, err)
			}
		case <-waitCtx(t).Done():
			t.Fatal("a call did not return within the test's bound")
		}
	}
	if got := e.CapStats(); got.InFlight != 0 || got.PeakInFlight != calls {
		t.Errorf("after the calls ended, in flight = %d and peak = %d, want 0 and %d",
			got.InFlight, got.PeakInFlight, calls)
	}
}

// capRunner starts every call on a process that ends only when the test
// finishes it, and signals each start, so a test can hold several calls in
// flight at once.
type capRunner struct {
	mu      sync.Mutex
	procs   []*fakeProcess
	bound   context.Context
	started chan struct{}
}

func (r *capRunner) Start(string, []string, []string, string) (Process, error) {
	p := newBlockingFake("")
	p.bound = r.bound
	r.mu.Lock()
	r.procs = append(r.procs, p)
	r.mu.Unlock()
	r.started <- struct{}{}
	return p, nil
}

func (r *capRunner) finishAll(status int) {
	r.mu.Lock()
	procs := slices.Clone(r.procs)
	r.mu.Unlock()
	for _, p := range procs {
		p.finish(status)
	}
}

// TestExecutorStdinCap: a body over the cap is refused before the process
// starts, a body at the cap reaches bd byte for byte, and a broken body is
// reported rather than started.
func TestExecutorStdinCap(t *testing.T) {
	t.Parallel()
	boom := errors.New("the body broke")
	cases := []struct {
		name     string
		stdin    io.Reader
		wantErr  error
		wantBody string
	}{
		{name: "exactly at the cap", stdin: bytes.NewReader(bytes.Repeat([]byte("x"), MaxStdinBytes)), wantBody: strings.Repeat("x", MaxStdinBytes)},
		{name: "over the cap", stdin: bytes.NewReader(bytes.Repeat([]byte("x"), MaxStdinBytes+1)), wantErr: ErrStdinTooLarge},
		{name: "broken body", stdin: errorReader{err: boom}, wantErr: boom},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proc := newExitedFake(0, "", "")
			runner := &fakeRunner{queue: []Process{proc}}
			e := newTestExecutor(t, testWorkspace(t), runner)
			var out bytes.Buffer
			err := e.Exec(context.Background(), Request{Argv: []string{"create", "-"}, Rig: "gastown"}, tc.stdin, &out)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Exec = %v, want %v", err, tc.wantErr)
				}
				if got := len(runner.records()); got != 0 {
					t.Errorf("runner started %d calls, want 0", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if got, closed := proc.stdin.contents(); got != tc.wantBody || !closed {
				t.Errorf("bd's stdin = %d bytes (closed %v), want %d bytes closed", len(got), closed, len(tc.wantBody))
			}
		})
	}
}

// TestExecutorEnv: bd's environment is the computed half plus the caller's
// allowlisted keys, and every other key is refused rather than dropped, so a
// caller cannot aim bd at another database, home or token.
func TestExecutorEnv(t *testing.T) {
	t.Parallel()
	root := testWorkspace(t)
	cases := []struct {
		name    string
		env     map[string]string
		wantErr error
	}{
		{name: "no caller env"},
		{name: "one actor", env: map[string]string{"BD_ACTOR": "town/crew/dipper"}},
		{
			name: "the whole allowlist",
			env: map[string]string{
				"BD_ACTOR":            "town/crew/dipper",
				"BEADS_ACTOR":         "town/crew/dipper",
				"BD_MACHINE":          "daemon",
				"BD_JSON_ENVELOPE":    "1",
				"BD_READONLY":         "true",
				"BD_DOLT_AUTO_COMMIT": "1",
			},
		},
		{name: "an unknown key", env: map[string]string{"GT_ROOT": "/Users/user/gt"}, wantErr: ErrEnvNotAllowed},
		{name: "GT_TOWN_ROOT", env: map[string]string{"GT_TOWN_ROOT": "/Users/user/gt"}, wantErr: ErrEnvNotAllowed},
		{name: "TRACKER_ALLOW_HTTP_HOST", env: map[string]string{"TRACKER_ALLOW_HTTP_HOST": "trackerd"}, wantErr: ErrEnvNotAllowed},
		{name: "GOMEMLIMIT", env: map[string]string{"GOMEMLIMIT": "1"}, wantErr: ErrEnvNotAllowed},
		{name: "BEADS_DIR", env: map[string]string{"BEADS_DIR": "/etc"}, wantErr: ErrEnvNotAllowed},
		{name: "HOME", env: map[string]string{"HOME": "/root"}, wantErr: ErrEnvNotAllowed},
		{name: "PATH", env: map[string]string{"PATH": "/bin"}, wantErr: ErrEnvNotAllowed},
		{name: "BD_ALLOW_NEW_DATABASE", env: map[string]string{"BD_ALLOW_NEW_DATABASE": "1"}, wantErr: ErrEnvNotAllowed},
		{name: "a NUL value", env: map[string]string{"BD_ACTOR": "a\x00b"}, wantErr: ErrEnvNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			e := newTestExecutor(t, root, runner)
			var out bytes.Buffer
			err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown", Env: tc.env}, nil, &out)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Exec = %v, want %v", err, tc.wantErr)
				}
				if got := len(runner.records()); got != 0 {
					t.Errorf("runner started %d calls, want 0", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			env := envMap(runner.only(t).env)
			for k, want := range tc.env {
				if got := env[k]; got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			for k, want := range map[string]string{
				"HOME":                   "/home/bdgw",
				"PATH":                   "/usr/local/bin:/usr/bin:/bin",
				"BEADS_DIR":              filepath.Join(root, "gastown", ".beads"),
				"GT_TOWN_ROOT":           root,
				"BEADS_DOLT_SERVER_HOST": "gt-dolt",
				"BEADS_DOLT_SERVER_PORT": "3307",
				"TRACKER_URL":            "http://127.0.0.1:7433",
				"TRACKER_TOKEN_FILE":     "/run/secrets/tracker.token",
			} {
				if got := env[k]; got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
			if got, want := len(env), 8+len(tc.env); got != want {
				t.Errorf("environment holds %d entries, want %d", got, want)
			}
		})
	}
}

// TestExecutorTrackerHTTPHost: the gateway's TRACKER_ALLOW_HTTP_HOST reaches
// bd's environment with its value, and an unset one adds no entry, so bd's
// environment is unchanged when the gateway names no host. The test runs Exec, so
// it drives buildEnv through the call path.
func TestExecutorTrackerHTTPHost(t *testing.T) {
	t.Parallel()
	root := testWorkspace(t)
	cases := []struct {
		name  string
		allow string
	}{
		{name: "the gateway names the tracker host", allow: "trackerd"},
		{name: "the gateway names no host"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := &fakeRunner{bound: waitCtx(t)}
			e, err := New(Options{
				Binary:           "/opt/bd/bd",
				WorkspaceRoot:    root,
				Home:             "/home/bdgw",
				Path:             "/usr/local/bin:/usr/bin:/bin",
				DoltHost:         "gt-dolt",
				DoltPort:         "3307",
				TrackerURL:       "http://trackerd:7433",
				TrackerTokenFile: "/run/secrets/tracker.token",
				TrackerHTTPHost:  tc.allow,
				runner:           runner,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := e.Exec(context.Background(), Request{Argv: []string{"show", "gt-abc"}, Rig: "gastown"}, nil, io.Discard); err != nil {
				t.Fatalf("Exec: %v", err)
			}
			got, ok := envMap(runner.only(t).env)["TRACKER_ALLOW_HTTP_HOST"]
			if tc.allow == "" {
				if ok {
					t.Errorf("TRACKER_ALLOW_HTTP_HOST = %q with no host named, want the entry absent", got)
				}
				return
			}
			if !ok || got != tc.allow {
				t.Errorf("TRACKER_ALLOW_HTTP_HOST = %q (present %t), want %q", got, ok, tc.allow)
			}
		})
	}
}

// TestBuildEnvChildMemoryLimit: a set limit reaches bd's environment as GOMEMLIMIT; zero adds none.
func TestBuildEnvChildMemoryLimit(t *testing.T) {
	t.Parallel()
	root := testWorkspace(t)
	cases := []struct {
		name  string
		limit int64
		want  string // empty means no GOMEMLIMIT entry
	}{
		{name: "512MiB", limit: 512 << 20, want: "536870912"},
		{name: "zero", limit: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, err := New(Options{Binary: "/opt/bd/bd", WorkspaceRoot: root, Home: "/home/bdgw",
				Path: "/usr/local/bin:/usr/bin:/bin", DoltHost: "gt-dolt", DoltPort: "3307", ChildMemoryLimit: tc.limit})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			env, err := e.buildEnv(filepath.Join(root, "gastown", ".beads"), nil, false)
			if err != nil {
				t.Fatalf("buildEnv: %v", err)
			}
			got, ok := envMap(env)["GOMEMLIMIT"]
			if ok != (tc.want != "") || got != tc.want {
				t.Errorf("GOMEMLIMIT = %q (present %t), want %q (present %t)", got, ok, tc.want, tc.want != "")
			}
		})
	}
}

// TestExecutorEnvWithoutWorkspaceRoot: an executor with no workspace root omits
// GT_TOWN_ROOT instead of setting it to the empty string. New refuses such an
// executor, so the test builds one directly to exercise buildEnv's guard.
func TestExecutorEnvWithoutWorkspaceRoot(t *testing.T) {
	t.Parallel()
	e := &Executor{
		home:         "/home/bdgw",
		searchPath:   "/usr/local/bin:/usr/bin:/bin",
		doltHost:     "gt-dolt",
		doltPort:     "3307",
		trackerURL:   "http://127.0.0.1:7433",
		trackerToken: "/run/secrets/tracker.token",
	}
	env, err := e.buildEnv(filepath.Join("gastown", ".beads"), nil, false)
	if err != nil {
		t.Fatalf("buildEnv: %v", err)
	}
	if got, ok := envMap(env)["GT_TOWN_ROOT"]; ok {
		t.Errorf("GT_TOWN_ROOT = %q with no workspace root, want the key absent", got)
	}
}

// TestExecutorCookFindsTheTownFormulas: a sling's cook carries the route
// target's own .beads as BEADS_DIR — for a gt- bead, gastown/mayor/rig/.beads —
// which holds no formulas, so bd finds the town's only through the workspace
// root the environment names (gt-x49njj).
func TestExecutorCookFindsTheTownFormulas(t *testing.T) {
	t.Parallel()
	town := clientTown(t)
	name := "mol-polecat-work" + formulaSuffix
	formulaPath := filepath.Join(town, ".beads", formulaDirName, name)
	if err := os.MkdirAll(filepath.Dir(formulaPath), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(formulaPath), err)
	}
	if err := os.WriteFile(formulaPath, []byte("description = \"a polecat's work\"\n"), 0o600); err != nil {
		t.Fatalf("writing %s: %v", formulaPath, err)
	}
	doc, err := BuildWorkspaceDocument(town)
	if err != nil {
		t.Fatalf("BuildWorkspaceDocument: %v", err)
	}
	root := t.TempDir()
	store, err := OpenWorkspaceStore(root)
	if err != nil {
		t.Fatalf("OpenWorkspaceStore: %v", err)
	}
	if _, err := store.Put(doc); err != nil {
		t.Fatalf("Put: %v", err)
	}

	runner := &fakeRunner{}
	e := newTestExecutor(t, root, runner)
	var out bytes.Buffer
	if err := e.Exec(context.Background(), Request{
		Argv: []string{"cook", "mol-polecat-work"},
		Rig:  "gastown/mayor/rig",
		Cwd:  "gastown/mayor/rig",
	}, nil, &out); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	rec := runner.only(t)
	env := envMap(rec.env)
	// The shape the sling's call names: the route target's own .beads, which the
	// pushed workspace holds no formulas under, so bd's first search path misses.
	wantBeads := filepath.Join(root, "gastown", "mayor", "rig", ".beads")
	if got := env["BEADS_DIR"]; got != wantBeads {
		t.Fatalf("BEADS_DIR = %q, want %q", got, wantBeads)
	}
	if _, err := os.Stat(filepath.Join(wantBeads, formulaDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the call's BEADS_DIR holds a formulas directory (%v), so the test no longer reproduces the failing shape", err)
	}
	// The town root the call's environment names must be the workspace and must
	// hold the pushed formula, or the cook finds nothing.
	townRoot, ok := env["GT_TOWN_ROOT"]
	if !ok {
		t.Fatalf("the cook's environment names no GT_TOWN_ROOT")
	}
	if townRoot != root {
		t.Fatalf("GT_TOWN_ROOT = %q, want the workspace root %q", townRoot, root)
	}
	formula := filepath.Join(townRoot, ".beads", formulaDirName, name)
	fi, err := os.Stat(formula)
	if err != nil {
		t.Fatalf("the town root the cook is given holds no %s: %v", name, err)
	}
	if !fi.Mode().IsRegular() {
		t.Errorf("%s is not a regular file: %v", formula, fi.Mode())
	}
}

// TestExecutorTimeoutValue: the head's timeout_ms is the call's bound when it
// names one, zero takes the executor's default, and a negative value or one
// that does not fit a Duration is refused before a process starts.
func TestExecutorTimeoutValue(t *testing.T) {
	t.Parallel()
	root := testWorkspace(t)
	// The largest timeout_ms whose milliseconds fit a Duration, plus one. A
	// Duration this long would be a negative (unbounded) deadline.
	largestMS := int64(math.MaxInt64) / int64(time.Millisecond)
	cases := []struct {
		name           string
		headMS         int
		defaultTimeout time.Duration
		wantRefused    error
	}{
		// An hour's default makes the head's 20 ms the only bound that can end
		// this call quickly: an executor that ignored the head would fail here
		// at the package timeout instead of passing.
		{name: "the head's value over the default", headMS: 20, defaultTimeout: time.Hour},
		{name: "zero takes the default", headMS: 0, defaultTimeout: 20 * time.Millisecond},
		{name: "a negative value", headMS: -1, defaultTimeout: time.Hour, wantRefused: ErrBadTimeout},
		{name: "over a Duration", headMS: int(largestMS) + 1, defaultTimeout: time.Hour, wantRefused: ErrBadTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{queue: []Process{newBlockingFake("")}, bound: waitCtx(t)}
			e, err := New(Options{
				Binary:         "/opt/bd/bd",
				WorkspaceRoot:  root,
				Home:           "/home/bdgw",
				Path:           "/usr/local/bin:/usr/bin:/bin",
				DoltHost:       "gt-dolt",
				DoltPort:       "3307",
				DefaultTimeout: tc.defaultTimeout,
				runner:         runner,
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			err = e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: tc.headMS}, nil, io.Discard)
			if tc.wantRefused != nil {
				if !errors.Is(err, tc.wantRefused) {
					t.Fatalf("Exec = %v, want %v", err, tc.wantRefused)
				}
				if got := len(runner.records()); got != 0 {
					t.Errorf("runner started %d calls, want 0", got)
				}
				return
			}
			if !errors.Is(err, ErrTimeout) {
				t.Errorf("Exec = %v, want ErrTimeout", err)
			}
		})
	}
}

// TestExecutorUnwired: an executor built without New refuses rather than
// running with a nil semaphore that would block or default.
func TestExecutorUnwired(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]*Executor{"nil": nil, "zero value": {}} {
		t.Run(name, func(t *testing.T) {
			if err := e.Exec(context.Background(), Request{Argv: []string{"list"}}, nil, io.Discard); !errors.Is(err, ErrUnconfigured) {
				t.Errorf("Exec = %v, want ErrUnconfigured", err)
			}
		})
	}
	t.Run("no frame writer", func(t *testing.T) {
		e := newTestExecutor(t, testWorkspace(t), &fakeRunner{})
		if err := e.Exec(context.Background(), Request{Argv: []string{"list"}}, nil, nil); !errors.Is(err, ErrUnconfigured) {
			t.Errorf("Exec = %v, want ErrUnconfigured", err)
		}
	})
}

// TestExecutorNew: every field bd cannot run without is refused by name, the
// two limits reject negatives, and zero takes the design's defaults.
func TestExecutorNew(t *testing.T) {
	t.Parallel()
	base := Options{
		Binary:        "/opt/bd/bd",
		WorkspaceRoot: "/ws",
		Home:          "/home/bdgw",
		Path:          "/usr/bin:/bin",
		DoltHost:      "gt-dolt",
		DoltPort:      "3307",
	}
	mutations := map[string]func(*Options){
		"no binary":            func(o *Options) { o.Binary = "" },
		"no workspace root":    func(o *Options) { o.WorkspaceRoot = "" },
		"relative workspace":   func(o *Options) { o.WorkspaceRoot = "ws" },
		"no HOME":              func(o *Options) { o.Home = "" },
		"no PATH":              func(o *Options) { o.Path = "" },
		"no Dolt host":         func(o *Options) { o.DoltHost = "" },
		"no Dolt port":         func(o *Options) { o.DoltPort = "" },
		"negative concurrency": func(o *Options) { o.MaxConcurrent = -1 },
		"negative child limit": func(o *Options) { o.ChildMemoryLimit = -1 },
		"negative timeout":     func(o *Options) { o.DefaultTimeout = -time.Second },
		"negative kill grace":  func(o *Options) { o.KillGrace = -time.Second },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			opts := base
			mutate(&opts)
			if _, err := New(opts); !errors.Is(err, ErrUnconfigured) {
				t.Errorf("New = %v, want ErrUnconfigured", err)
			}
		})
	}

	e, err := New(base)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := cap(e.slots); got != DefaultMaxConcurrent {
		t.Errorf("default concurrency cap = %d, want %d", got, DefaultMaxConcurrent)
	}
	if e.defaultTimeout != DefaultTimeout {
		t.Errorf("default timeout = %s, want %s", e.defaultTimeout, DefaultTimeout)
	}

	opts := base
	opts.MaxConcurrent = 4
	opts.DefaultTimeout = 5 * time.Second
	e, err = New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := cap(e.slots); got != 4 {
		t.Errorf("concurrency cap = %d, want 4", got)
	}
	if e.defaultTimeout != 5*time.Second {
		t.Errorf("timeout = %s, want 5s", e.defaultTimeout)
	}
}

// fakeProcess is a Process a test drives; nothing is started. bound is the
// test's wait bound, set by fakeRunner when it hands the process out: Wait
// reports a failure at the bound instead of blocking the unit tier.
type fakeProcess struct {
	stdout    io.Reader
	stderr    io.Reader
	stdin     *recordingStdin
	heldStdin *heldStdin
	exited    chan struct{}
	killed    chan struct{}
	once      sync.Once
	status    int
	waitErr   error
	killErr   error
	// killStatus is the status a kill ends the process with; nil is -1.
	killStatus *int
	// stubborn keeps a kill from ending the process, standing in for a bd the
	// kill did not reach.
	stubborn bool
	bound    context.Context
	// beforeWait, when set, runs first in Wait, so a test can release a read that
	// only the call's end may release.
	beforeWait func()
	// cpuUser and cpuSys stand in for the user and system times a process
	// state reports after Wait; cpuKnown is false when the fake has none.
	cpuUser, cpuSys time.Duration
	cpuKnown        bool
	// maxRSS and maxRSSKnown stand in for peak memory; a fake has no reading by default.
	maxRSS      int64
	maxRSSKnown bool
}

func newExitedFake(status int, stdout, stderr string) *fakeProcess {
	return newFakeProcess(status, stdout, stderr, nil)
}

func newFakeProcess(status int, stdout, stderr string, waitErr error) *fakeProcess {
	p := &fakeProcess{
		stdout:  strings.NewReader(stdout),
		stderr:  strings.NewReader(stderr),
		stdin:   &recordingStdin{},
		exited:  make(chan struct{}),
		killed:  make(chan struct{}),
		waitErr: waitErr,
	}
	p.finish(status)
	return p
}

// newBlockingFake is a process that exits only when a test finishes it or the
// executor kills it, with stdout repeating output so a broken frame stream has
// something to fail on.
func newBlockingFake(stdout string) *fakeProcess {
	return &fakeProcess{
		stdout: strings.NewReader(stdout),
		stderr: strings.NewReader(""),
		stdin:  &recordingStdin{},
		exited: make(chan struct{}),
		killed: make(chan struct{}),
	}
}

// newUnreadableFake is a process whose stdout fails to read; the executor must
// kill it and report the failed read rather than the kill.
func newUnreadableFake(err error) *fakeProcess {
	return &fakeProcess{
		stdout: errorReader{err: err},
		stderr: strings.NewReader(""),
		stdin:  &recordingStdin{},
		exited: make(chan struct{}),
		killed: make(chan struct{}),
	}
}

func (p *fakeProcess) Stdin() io.WriteCloser {
	if p.heldStdin != nil {
		return p.heldStdin
	}
	return p.stdin
}
func (p *fakeProcess) Stdout() io.Reader { return p.stdout }
func (p *fakeProcess) Stderr() io.Reader { return p.stderr }

// heldStdin blocks a write until it is closed, standing in for bd not reading
// the body while a process outside its group still holds the read end.
type heldStdin struct {
	closed chan struct{}
	bound  context.Context
	once   sync.Once
}

func newHeldStdin(bound context.Context) *heldStdin {
	return &heldStdin{closed: make(chan struct{}), bound: bound}
}

func (s *heldStdin) Write([]byte) (int, error) {
	select {
	case <-s.closed:
		return 0, os.ErrClosed
	case <-s.bound.Done():
		return 0, fmt.Errorf("heldStdin.Write: no close within the test's bound: %w", s.bound.Err())
	}
}

func (s *heldStdin) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// CloseOutputs closes the streams the fake can close; a strings.Reader cannot,
// and one that can (a held pipe) is what a test uses to block a pump.
func (p *fakeProcess) CloseOutputs() {
	for _, r := range []io.Reader{p.stdout, p.stderr} {
		if c, ok := r.(io.Closer); ok {
			_ = c.Close()
		}
	}
}

func (p *fakeProcess) Wait() (int, error) {
	if p.beforeWait != nil {
		p.beforeWait()
	}
	if p.bound == nil {
		return -1, errors.New("fakeProcess.Wait: no test bound was attached")
	}
	select {
	case <-p.exited:
		return p.status, p.waitErr
	case <-p.bound.Done():
		return -1, fmt.Errorf("fakeProcess.Wait: no end within the test's bound: %w", p.bound.Err())
	}
}

// CPUTime reports the injected user and system times, as a real process state
// would after Wait; a fake with none injected has no reading.
func (p *fakeProcess) CPUTime() (time.Duration, bool) {
	if !p.cpuKnown {
		return 0, false
	}
	return p.cpuUser + p.cpuSys, true
}

// MaxRSSKB reports the injected peak memory, as a real process state would after Wait.
func (p *fakeProcess) MaxRSSKB() (int64, bool) { return p.maxRSS, p.maxRSSKnown }

func (p *fakeProcess) Kill() error {
	select {
	case <-p.killed:
	default:
		close(p.killed)
	}
	if !p.stubborn {
		status := -1
		if p.killStatus != nil {
			status = *p.killStatus
		}
		p.finish(status)
	}
	return p.killErr
}

func (p *fakeProcess) Pid() int { return 4242 }

func (p *fakeProcess) finish(status int) {
	p.once.Do(func() {
		p.status = status
		close(p.exited)
	})
}

func (p *fakeProcess) wasKilled() bool {
	select {
	case <-p.killed:
		return true
	default:
		return false
	}
}

// recordingStdin keeps what the executor fed bd and whether it closed it.
type recordingStdin struct {
	mu     sync.Mutex
	body   bytes.Buffer
	closed bool
}

func (s *recordingStdin) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.Write(b)
}

func (s *recordingStdin) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *recordingStdin) contents() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.body.String(), s.closed
}

// failingWriter is a client stream that broke.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("the client's stream is gone") }

// errorReader is a request body that broke while it was read.
type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

// heldReader blocks in Read until it is closed, standing in for a pipe that a
// process which outlived bd's group still holds open.
type heldReader struct {
	closed chan struct{}
	bound  context.Context
	once   sync.Once
}

func newHeldReader(bound context.Context) *heldReader {
	return &heldReader{closed: make(chan struct{}), bound: bound}
}

func (r *heldReader) Read([]byte) (int, error) {
	select {
	case <-r.closed:
		return 0, os.ErrClosed
	case <-r.bound.Done():
		return 0, fmt.Errorf("heldReader.Read: no close within the test's bound: %w", r.bound.Err())
	}
}

func (r *heldReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

// startRecord is one call the fake runner was handed.
type startRecord struct {
	binary string
	argv   []string
	env    []string
	dir    string
}

// fakeRunner stands in for the process runner. Its queue is consumed one
// process per Start, then an immediately successful process is returned.
type fakeRunner struct {
	mu      sync.Mutex
	queue   []Process
	calls   []startRecord
	started chan struct{}
	once    sync.Once
	// err makes Start fail, as a missing or unexecutable binary would.
	err error
	// bound is the test's wait bound, attached to every fake Process this
	// runner starts so no fake wait is unbounded.
	bound context.Context
}

func (r *fakeRunner) Start(binary string, argv, env []string, dir string) (Process, error) {
	r.mu.Lock()
	r.calls = append(r.calls, startRecord{binary: binary, argv: slices.Clone(argv), env: slices.Clone(env), dir: dir})
	var proc Process = newExitedFake(0, "", "")
	if len(r.queue) > 0 {
		proc, r.queue = r.queue[0], r.queue[1:]
	}
	if p, ok := proc.(*fakeProcess); ok {
		p.bound = r.bound
	}
	err := r.err
	r.mu.Unlock()
	if r.started != nil {
		r.once.Do(func() { close(r.started) })
	}
	if err != nil {
		return nil, err
	}
	return proc, nil
}

func (r *fakeRunner) records() []startRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *fakeRunner) only(t *testing.T) startRecord {
	t.Helper()
	records := r.records()
	if len(records) != 1 {
		t.Fatalf("runner started %d calls, want 1", len(records))
	}
	return records[0]
}

// testWorkspace builds the workspace tree the design pushes: the town's .beads
// and one rig's.
func testWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{".beads", filepath.Join("gastown", ".beads")} {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func newTestExecutor(t *testing.T, root string, runner processRunner) *Executor {
	t.Helper()
	return newTestExecutorGrace(t, root, runner, 0)
}

// newTestExecutorGrace is newTestExecutor with the kill grace named, so a test of
// a wait bounded by it need not wait the default two seconds.
func newTestExecutorGrace(t *testing.T, root string, runner processRunner, grace time.Duration) *Executor {
	t.Helper()
	if r, ok := runner.(*fakeRunner); ok && r.bound == nil {
		r.bound = waitCtx(t)
	}
	e, err := New(Options{
		Binary:           "/opt/bd/bd",
		WorkspaceRoot:    root,
		Home:             "/home/bdgw",
		Path:             "/usr/local/bin:/usr/bin:/bin",
		DoltHost:         "gt-dolt",
		DoltPort:         "3307",
		TrackerURL:       "http://127.0.0.1:7433",
		TrackerTokenFile: "/run/secrets/tracker.token",
		KillGrace:        grace,
		runner:           runner,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

func readFrames(t *testing.T, data []byte) []Frame {
	t.Helper()
	frames := make([]Frame, 0, 3)
	for r := bytes.NewReader(data); ; {
		f, err := ReadFrame(r)
		if errors.Is(err, io.EOF) {
			return frames
		}
		if err != nil {
			t.Fatalf("ReadFrame after %d frames: %v", len(frames), err)
		}
		frames = append(frames, f)
	}
}

func streamOf(frames []Frame, kind FrameKind) string {
	var b strings.Builder
	for _, f := range frames {
		if f.Kind == kind {
			b.Write(f.Payload)
		}
	}
	return b.String()
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

// stalledWriter is a client stream that stopped reading: every Write blocks until
// release is closed. The first Write signals entered, so the caller knows the pump
// is inside a write before it ends the call.
type stalledWriter struct {
	entered chan<- struct{}
	release <-chan struct{}
}

func (w stalledWriter) Write(p []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
	return len(p), nil
}

// TestExecutorStalledClientStream: a pump blocked writing to a client that
// stopped reading must not hold Exec past the deadline plus the kill grace. The
// call is ended by the caller's cancel once the pump is blocked in a write, so the
// drain always finds the pump inside its write and the call ends with
// ErrClientGone. The wait is bounded by the test's own deadline, not by the code
// under test.
func TestExecutorStalledClientStream(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	entered := make(chan struct{}, 1)
	proc := newBlockingFake("output the client never reads")
	e := newTestExecutorGrace(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}}, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- e.Exec(ctx, Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 60000}, nil, stalledWriter{entered, release})
	}()
	select {
	case <-entered:
	case <-waitCtx(t).Done():
		t.Fatal("the stalled client stream was never written to")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrClientGone) {
			t.Fatalf("Exec = %v, want ErrClientGone once the caller ended the call", err)
		}
	case <-waitCtx(t).Done():
		t.Fatal("Exec was held past the deadline plus the kill grace by a stalled client stream")
	}
	if !proc.wasKilled() {
		t.Error("the process group was not killed")
	}
}

// TestExecutorCallerDeadlineIsNotTheTimeout: the caller's own context deadline is
// the caller giving up, not the call's limit running out, so it is reported as
// the client gone and never as ErrTimeout.
func TestExecutorCallerDeadlineIsNotTheTimeout(t *testing.T) {
	t.Parallel()
	proc := newBlockingFake("")
	e := newTestExecutor(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := e.Exec(ctx, Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 60000}, nil, io.Discard)
	if err == nil {
		t.Fatal("Exec returned nil after the caller's deadline")
	}
	if errors.Is(err, ErrTimeout) {
		t.Errorf("the caller's own deadline was reported as the call's timeout: %v", err)
	}
	if !errors.Is(err, ErrClientGone) || !strings.Contains(err.Error(), "deadline") {
		t.Errorf("Exec = %v, want ErrClientGone naming the caller's deadline", err)
	}
}

// blockingWriter signals when a Write begins and blocks it until released.
type blockingWriter struct {
	entered chan struct{}
	release <-chan struct{}
}

func (w blockingWriter) Write(p []byte) (int, error) {
	w.entered <- struct{}{}
	<-w.release
	return len(p), nil
}

// TestPumpsStalledOnlyInAWrite: the drain after a call's end calls a client
// stalled only while a write to it is in progress. A pump that is merely slow to
// be scheduled is not in a write, so it is never taken for a stalled client.
func TestPumpsStalledOnlyInAWrite(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	fw := &frameWriter{w: blockingWriter{entered: entered, release: release}}
	if n := fw.writesInProgress(); n != 0 {
		t.Fatalf("an idle writer reports %d writes in progress", n)
	}
	done := make(chan error, 1)
	go func() { done <- fw.write(FrameStdout, []byte("x")) }()
	ctx := waitCtx(t)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the write never reached the client")
	}
	if n := fw.writesInProgress(); n != 1 {
		t.Errorf("a write blocked on the client reports %d in progress, want 1", n)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the released write failed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the released write did not finish")
	}
	if n := fw.writesInProgress(); n != 0 {
		t.Errorf("a finished write still counts: %d in progress", n)
	}
}

// firstWriteBlocks is a client stream whose first Write blocks until released,
// like a client that stopped reading, and which records every byte written.
type firstWriteBlocks struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *firstWriteBlocks) Write(p []byte) (int, error) {
	first := false
	w.once.Do(func() { first = true })
	if first {
		w.entered <- struct{}{}
		<-w.release
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *firstWriteBlocks) written() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf.Bytes()...)
}

// TestEndingFramesWaitForALivePump: the ending frames go through the same writer
// as the pumps, so a pump still writing when the call ends can never interleave
// its frame with the ending's: the stream reads stdout, error, exit, in order.
func TestEndingFramesWaitForALivePump(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	w := &firstWriteBlocks{entered: make(chan struct{}, 1), release: release}
	sig := make(chan struct{}, 1)
	fw := &frameWriter{w: w}
	fw.onWrite = func() {
		select {
		case sig <- struct{}{}:
		default:
		}
	}
	ctx := waitCtx(t)
	pumpDone := make(chan error, 1)
	go func() { pumpDone <- fw.write(FrameStdout, []byte("live")) }()
	select {
	case <-w.entered:
	case <-ctx.Done():
		t.Fatal("the pump's write never reached the client")
	}
	endDone := make(chan struct{})
	go func() {
		defer close(endDone)
		writeEnding(fw, CodeTimeout, 124, "the call ended")
	}()
	// The ending is waiting on the pump's lock when both writes are counted;
	// an ending that bypassed the lock would never raise the count to two.
	for fw.writesInProgress() < 2 {
		select {
		case <-sig:
		case <-ctx.Done():
			t.Fatal("the ending did not queue behind the pump's write: it does not share the writer")
		}
	}
	close(release)
	select {
	case <-endDone:
	case <-ctx.Done():
		t.Fatal("the ending never finished after the pump was released")
	}
	if err := <-pumpDone; err != nil {
		t.Fatalf("the pump's write: %v", err)
	}
	frames := readFrames(t, w.written())
	if len(frames) != 3 || frames[0].Kind != FrameStdout || frames[1].Kind != FrameError || frames[2].Kind != FrameExit {
		t.Fatalf("the stream is %+v, want stdout, error, exit in order", frames)
	}
}

// TestFrameWriterOnWriteFiresWhenAWriteIsCounted: onWrite fires once per counted write.
func TestFrameWriterOnWriteFiresWhenAWriteIsCounted(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	calls := 0
	fw := &frameWriter{w: &out, onWrite: func() { calls++ }}
	err := fw.send(Frame{Kind: FrameStdout, Payload: []byte("counted")})
	if err != nil || calls != 1 {
		t.Fatalf("a counted send = %v with %d onWrite calls, want nil and 1", err, calls)
	}
	fw.discard.Store(true)
	err = fw.send(Frame{Kind: FrameStdout, Payload: []byte("discarded")})
	if err != nil || calls != 1 {
		t.Fatalf("a discarded send = %v with %d onWrite calls, want nil and still 1", err, calls)
	}
	err = (&frameWriter{w: &out}).send(Frame{Kind: FrameStdout, Payload: []byte("plain")})
	if err != nil {
		t.Fatalf("a send with a nil seam = %v, want nil", err)
	}
}

// TestDiscardedWriterDoesNotTakeTheLock: once the client is declared stalled the
// writer drops every write without touching the lock a blocked pump holds, so the
// ending frames cannot hang behind it.
func TestDiscardedWriterDoesNotTakeTheLock(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	w := &firstWriteBlocks{entered: make(chan struct{}, 1), release: release}
	fw := &frameWriter{w: w}
	ctx := waitCtx(t)
	pumpDone := make(chan error, 1)
	go func() { pumpDone <- fw.write(FrameStdout, []byte("live")) }()
	select {
	case <-w.entered:
	case <-ctx.Done():
		t.Fatal("the pump's write never reached the client")
	}
	fw.discard.Store(true)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		writeEnding(fw, CodeTimeout, 124, "the call ended")
	}()
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("the ending hung behind a pump blocked in a write although the writer was discarded")
	}
	close(release)
	select {
	case <-pumpDone:
	case <-ctx.Done():
		t.Fatal("the released pump never returned")
	}
}

// stubbornReader ignores the executor closing the pipe: it returns one late
// chunk and then EOF only once the test releases it, like a read the close does
// not reach. ended is closed when the pump has seen the EOF, i.e. after its late
// write was attempted.
type stubbornReader struct {
	release <-chan struct{}
	ended   chan struct{}
	n       *atomic.Int32
}

func (r stubbornReader) Read(p []byte) (int, error) {
	<-r.release
	if r.n.Add(1) == 1 {
		return copy(p, "late"), nil
	}
	close(r.ended)
	return 0, io.EOF
}

// TestExecutorGivesUpOnAPumpThatIgnoresTheClose: a pump that is not writing to the
// client but never ends is waited for a bounded number of grace periods, then
// given up on with the error recorded, and the ending frames are still written to
// a client that is not stalled.
func TestExecutorGivesUpOnAPumpThatIgnoresTheClose(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var releaseOnce sync.Once
	releasePump := func() { releaseOnce.Do(func() { close(release) }) }
	// A t.Fatal before the explicit release below must not leave the reader blocked.
	t.Cleanup(releasePump)
	ended := make(chan struct{})
	proc := newBlockingFake("")
	proc.stdout = stubbornReader{release: release, ended: ended, n: new(atomic.Int32)}
	e := newTestExecutorGrace(t, testWorkspace(t), &fakeRunner{queue: []Process{proc}}, 10*time.Millisecond)
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 20}, nil, &out)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Exec returned nil after giving up on a pump")
		}
	case <-waitCtx(t).Done():
		t.Fatal("Exec waited past the bounded grace periods for a pump that ignores the close")
	}
	frames := readFrames(t, out.Bytes())
	if len(frames) != 2 || frames[0].Kind != FrameError || frames[1].Kind != FrameExit {
		t.Fatalf("frames = %+v, want the error frame and the exit frame written to the client that did not stall", frames)
	}
	// Release the pump Exec gave up on: its late chunk and its end must reach
	// nothing, so the stream still ends with the exit frame.
	releasePump()
	select {
	case <-ended:
	case <-waitCtx(t).Done():
		t.Fatal("the released pump never finished its late write")
	}
	if late := readFrames(t, out.Bytes()); len(late) != 2 {
		t.Errorf("a pump written after the call ended changed the stream: %+v", late)
	}
}

// TestFrameWriterClosedPumpsDropsPumpWrite: after closePumps a pump's write returns
// nil, reaches no client and is not counted as in progress.
func TestFrameWriterClosedPumpsDropsPumpWrite(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	fw := &frameWriter{w: &out}
	fw.closePumps()
	if err := fw.write(FrameStdout, []byte("late")); err != nil || out.Len() != 0 || fw.writesInProgress() != 0 {
		t.Errorf("a closed pump's write = %v with %d client bytes and %d in progress, want nil, none, none", err, out.Len(), fw.writesInProgress())
	}
}

// TestFrameWriterClosedPumpsEndingsStillWritten: the ending and an exit after it
// still reach the client, in order, once the pumps are closed.
func TestFrameWriterClosedPumpsEndingsStillWritten(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	fw := &frameWriter{w: &out}
	fw.closePumps()
	writeEnding(fw, CodeTimeout, 124, "the call ended")
	if err := fw.exit(0); err != nil {
		t.Fatal(err)
	}
	if frames := readFrames(t, out.Bytes()); len(frames) != 3 || frames[0].Kind != FrameError || frames[1].Kind != FrameExit || frames[2].Kind != FrameExit {
		t.Errorf("the stream is %+v, want the error frame, the ending's exit, then exit 0", frames)
	}
}

// TestFrameWriterClosedPumpsKeepsEarlierWrite: only the writes made after closePumps
// are dropped; a write made before it still reaches the client.
func TestFrameWriterClosedPumpsKeepsEarlierWrite(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	fw := &frameWriter{w: &out}
	if err := fw.write(FrameStdout, []byte("before")); err != nil {
		t.Fatal(err)
	}
	fw.closePumps()
	if err := fw.write(FrameStdout, []byte("late")); err != nil {
		t.Fatal(err)
	}
	if got := streamOf(readFrames(t, out.Bytes()), FrameStdout); got != "before" {
		t.Errorf("the client read %q on stdout, want %q", got, "before")
	}
}

// stdoutBlocks is a client that stopped reading stdout: its first stdout frame
// signals entered and blocks until the test ends. Other frames are kept as written.
type stdoutBlocks struct {
	ctx     context.Context
	entered chan<- struct{}
	unread  chan struct{} // never sent to; the blocked write ends with ctx
	buf     bytes.Buffer
}

func (w *stdoutBlocks) Write(p []byte) (int, error) {
	if FrameKind(p[0]) == FrameStdout {
		select {
		case w.entered <- struct{}{}:
		default:
		}
		select {
		case <-w.unread:
		case <-w.ctx.Done():
		}
	}
	return w.buf.Write(p)
}

// runTimedOut runs a call that its 20 ms limit ends, with a 5 ms kill grace, and
// fails the test unless Exec returns ErrTimeout within the test's bound.
func runTimedOut(t *testing.T, bd *fakeProcess, client io.Writer) {
	t.Helper()
	ctx := waitCtx(t)
	e := newTestExecutorGrace(t, testWorkspace(t), &fakeRunner{queue: []Process{bd}}, 5*time.Millisecond)
	done := make(chan error, 1)
	go func() {
		done <- e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown", TimeoutMS: 20}, nil, client)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("Exec = %v, want ErrTimeout", err)
		}
	case <-ctx.Done():
		t.Fatal("Exec was held past the call's limit")
	}
}

// TestFrameWriterClosedPumpsIdleBranch: the drain gives up on a pump that is neither
// writing nor ending, and that pump's read is released only when the call's Wait
// runs. Its late stdout write must not take the lock the ending frames need, so the
// client that stopped reading stdout gets the error and exit frames and nothing else.
func TestFrameWriterClosedPumpsIdleBranch(t *testing.T) {
	t.Parallel()
	ctx := waitCtx(t)
	release, ended := make(chan struct{}), make(chan struct{})
	entered := make(chan struct{}, 1)
	bd := newBlockingFake("")
	bd.stdout = stubbornReader{release: release, ended: ended, n: new(atomic.Int32)}
	bd.beforeWait = func() {
		close(release)
		select {
		case <-entered:
		case <-ended:
		case <-ctx.Done():
		}
	}
	client := &stdoutBlocks{ctx: t.Context(), entered: entered, unread: make(chan struct{})}
	runTimedOut(t, bd, client)
	if frames := readFrames(t, client.buf.Bytes()); len(frames) != 2 || frames[0].Kind != FrameError || frames[1].Kind != FrameExit {
		t.Errorf("the client got %+v, want the error frame and the exit frame only", frames)
	}
}

// TestFrameWriterClosedPumpsLateReadAfterReturn: a pump the drain gave up on, and
// released only after Exec returned, writes nothing: the stream still ends with the
// ending frames.
func TestFrameWriterClosedPumpsLateReadAfterReturn(t *testing.T) {
	t.Parallel()
	release, ended := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releasePump := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releasePump)
	bd := newBlockingFake("")
	bd.stdout = stubbornReader{release: release, ended: ended, n: new(atomic.Int32)}
	var out bytes.Buffer
	runTimedOut(t, bd, &out)
	releasePump()
	select {
	case <-ended:
	case <-waitCtx(t).Done():
		t.Fatal("the released pump never finished its late read")
	}
	if frames := readFrames(t, out.Bytes()); len(frames) != 2 || frames[0].Kind != FrameError || frames[1].Kind != FrameExit {
		t.Errorf("a pump released after the call ended changed the stream: %+v", frames)
	}
}

// TestEndingIsOneLockHold: the error frame and the exit frame of an ending are
// written under one hold of the writer's lock, so a pump that is alive but not
// stalled cannot put its frame between them. A mutex gives no way to force the
// gap in a test, so the guard counts the holds: one for the ending, two frames.
func TestEndingIsOneLockHold(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	fw := &frameWriter{w: &out}
	writeEnding(fw, CodeTimeout, 124, "the call ended")
	if n := fw.holds.Load(); n != 1 {
		t.Errorf("the ending took the writer's lock %d times, want one hold for both frames", n)
	}
	frames := readFrames(t, out.Bytes())
	if len(frames) != 2 || frames[0].Kind != FrameError || frames[1].Kind != FrameExit {
		t.Errorf("the ending wrote %+v, want the error frame then the exit frame", frames)
	}
}

// TestStderrHeadIsValidUTF8: a 3-byte rune across the head's 256-byte cut is
// left whole, so the call's logged error is valid UTF-8 and no longer than the
// head, while the caller still reads every stderr byte (gt-0s1wne).
func TestStderrHeadIsValidUTF8(t *testing.T) {
	t.Parallel()
	// 254 single-byte runes put the euro sign at bytes 254, 255 and 256, so a
	// head of 256 bytes would end after the rune's second byte.
	const prefix = "a"
	stderr := strings.Repeat(prefix, stderrHeadBytes-2) + "€" + "tail\n"
	g, entries := newStderrTestGateway(t, newExitedFake(1, "", stderr))
	rec, frames := serveExecOnce(t, g, Request{Argv: []string{"show", "gt-x"}})
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := streamOf(frames, FrameStderr); got != stderr {
		t.Errorf("stderr frames = %q, want the full bd stderr %q", got, stderr)
	}
	got := entries()
	if len(got) != 1 {
		t.Fatalf("got %d log lines, want 1", len(got))
	}
	errText := got[0].Error
	if !utf8.ValidString(errText) {
		t.Errorf("line error = %q, not valid UTF-8", errText)
	}
	if len(errText) > stderrHeadBytes {
		t.Errorf("line error is %d bytes, over the head's %d-byte bound", len(errText), stderrHeadBytes)
	}
	if want := strings.Repeat(prefix, stderrHeadBytes-2); errText != want {
		t.Errorf("line error = %q, want the %d-byte prefix that ends on the rune boundary",
			errText, len(want))
	}
}

// resultFrames is the test's frames writer that keeps the executor's result.
type resultFrames struct {
	bytes.Buffer
	result ExecResult
	set    bool
}

func (f *resultFrames) SetExecResult(res ExecResult) {
	f.result, f.set = res, true
}

// TestTickEffExecutorCPU: the executor reports the CPU time of the bd child it
// ran, user plus system in milliseconds, and reports none for a call that
// started no child.
func TestTickEffExecutorCPU(t *testing.T) {
	t.Parallel()

	t.Run("a child that ran reports its CPU time", func(t *testing.T) {
		t.Parallel()
		proc := newExitedFake(0, "", "")
		proc.cpuUser, proc.cpuSys, proc.cpuKnown = 30*time.Millisecond, 20*time.Millisecond, true
		runner := &fakeRunner{queue: []Process{proc}}
		e := newTestExecutor(t, testWorkspace(t), runner)
		var frames resultFrames
		if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &frames); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if !frames.set {
			t.Fatal("the executor reported no result for a call that ran a child")
		}
		if frames.result.CPUMS == nil {
			t.Fatal("the result carries no CPU time for a child that ran")
		}
		if got := *frames.result.CPUMS; got != 50 {
			t.Errorf("result CPU time = %d ms, want 50 (30 user + 20 system)", got)
		}
	})

	t.Run("a call that started no child reports none", func(t *testing.T) {
		t.Parallel()
		runner := &fakeRunner{err: errors.New("no such binary")}
		e := newTestExecutor(t, testWorkspace(t), runner)
		var frames resultFrames
		if err := e.Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &frames); err == nil {
			t.Fatal("Exec started no child but returned no error")
		}
		if !frames.set {
			t.Fatal("the executor reported no result for a call it refused")
		}
		if frames.result.CPUMS != nil {
			t.Errorf("result CPU time = %d ms for a call that started no child, want none", *frames.result.CPUMS)
		}
	})
}

// TestExecutorMaxRSSKB: ExecResult carries a child's peak memory and leaves it nil with no reading or child.
func TestExecutorMaxRSSKB(t *testing.T) {
	t.Parallel()
	peak := newExitedFake(0, "", "")
	peak.maxRSS, peak.maxRSSKnown = 20480, true
	for _, tc := range []struct {
		name         string
		runner       *fakeRunner
		set, wantErr bool
	}{
		{"reported peak", &fakeRunner{queue: []Process{peak}}, true, false},
		{"no reading", &fakeRunner{}, false, false},
		{"no child", &fakeRunner{err: errors.New("no bd")}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var frames resultFrames
			err := newTestExecutor(t, testWorkspace(t), tc.runner).Exec(context.Background(), Request{Argv: []string{"list"}, Rig: "gastown"}, nil, &frames)
			got := frames.result.MaxRSSKB
			if (err != nil) != tc.wantErr || (got != nil) != tc.set {
				t.Fatalf("Exec error = %v, MaxRSSKB present = %v, want error = %v, present = %v", err, got != nil, tc.wantErr, tc.set)
			}
			if got != nil && *got != 20480 {
				t.Errorf("result MaxRSSKB = %d, want 20480", *got)
			}
		})
	}
}

// TestMaxRSSKB: Linux kilobytes pass through, darwin bytes divide by 1024, and no rusage is ok false.
func TestMaxRSSKB(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, goos string
		sysUsage   any
		want       int64
		ok         bool
	}{
		{"linux kilobytes", "linux", &syscall.Rusage{Maxrss: 20480}, 20480, true},
		{"darwin bytes", "darwin", &syscall.Rusage{Maxrss: 20480 * 1024}, 20480, true},
		{"no rusage", "linux", (*syscall.Rusage)(nil), 0, false},
		{"not a rusage", "linux", "x", 0, false},
		{"unknown goos", "plan9", &syscall.Rusage{Maxrss: 1}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := maxRSSKB(tc.goos, tc.sysUsage); got != tc.want || ok != tc.ok {
				t.Errorf("maxRSSKB(%s) = %d, %v, want %d, %v", tc.goos, got, ok, tc.want, tc.ok)
			}
		})
	}
	if _, ok := (&realProcess{cmd: &exec.Cmd{}}).MaxRSSKB(); ok {
		t.Error("realProcess with no process state reported a reading")
	}
}
