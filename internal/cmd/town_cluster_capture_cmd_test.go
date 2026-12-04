package cmd

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// captureRecorder is a fake kubectl runner: it records every argv and answers
// every call with out. No test starts a real kubectl.
type captureRecorder struct {
	calls [][]string
	out   string
}

func (r *captureRecorder) run(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	return r.out, 0, nil
}

// captureRefusal runs one capture through a fresh command with a fake runner,
// asserting it failed with want and never reached the runner: a refused run
// reads no cluster.
func captureRefusal(t *testing.T, getwd func() (string, error), args []string, want string) {
	t.Helper()
	rec := &captureRecorder{}
	cmd := newTownClusterCaptureCmdWithGetwd(getwd, rec.run)
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("capture %q = %v, want an error holding %q", args, err, want)
	}
	if len(rec.calls) != 0 {
		t.Errorf("a refused capture ran %d kubectl call(s): %q, want none", len(rec.calls), rec.calls)
	}
}

// TestClusterCaptureCommandRegistered holds the command to its place under
// townClusterCmd and to the flags it takes.
func TestClusterCaptureCommandRegistered(t *testing.T) {
	t.Parallel()
	commands := townClusterCmd.Commands()
	i := slices.IndexFunc(commands, func(c *cobra.Command) bool { return c.Name() == "capture" })
	if i < 0 {
		t.Fatalf("townClusterCmd has no capture command")
	}
	namespace := commands[i].Flags().Lookup("namespace")
	if namespace == nil {
		t.Fatalf("capture has no --namespace flag")
	}
	if namespace.Shorthand != "n" || namespace.DefValue != "" {
		t.Errorf("--namespace is -%s with default %q, want -n and an empty default", namespace.Shorthand, namespace.DefValue)
	}
	if commands[i].Flags().Lookup("out") == nil {
		t.Errorf("capture has no --out flag")
	}
}

// TestClusterCaptureCommandRefuses drives each refusal on a fresh command: a
// refused run never reaches its fake runner.
func TestClusterCaptureCommandRefuses(t *testing.T) {
	t.Parallel()
	// A temp dir keeps the bad-reference case off the host's caller directory;
	// the reference is refused before --out is resolved, so nothing is written.
	workDir := t.TempDir()
	getwd := func() (string, error) { return workDir, nil }
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "a missing --out", args: []string{"deployment/daemon", "--context", "test-ctx"}, want: `required flag(s) "out" not set`},
		{name: "no argument", args: []string{"--out", "capture.json", "--context", "test-ctx"}, want: "accepts 1 arg(s), received 0"},
		{name: "two arguments", args: []string{"deployment/daemon", "deployment/dashboard", "--out", "capture.json", "--context", "test-ctx"}, want: "accepts 1 arg(s), received 2"},
		{name: "a bad reference", args: []string{"deployment", "--out", "capture.json", "--context", "test-ctx"}, want: "is not <kind>/<name>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			captureRefusal(t, getwd, tc.args, tc.want)
		})
	}
}

// TestClusterCaptureCommandRefusesUnreadableDir drives a getwd that fails: the
// command returns its error rather than running the capture, and its fake runner
// is never called.
func TestClusterCaptureCommandRefusesUnreadableDir(t *testing.T) {
	t.Parallel()
	readErr := errors.New("the working directory is gone")
	captureRefusal(t, func() (string, error) { return "", readErr },
		[]string{"deployment/daemon", "--out", "capture.json", "--context", "test-ctx"}, readErr.Error())
}

// TestClusterCaptureCommandDeps holds the deps to getwd's directory and the
// control cluster, with the wrapped runner and the clock wired.
func TestClusterCaptureCommandDeps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d, err := clusterCaptureCommandDeps(func() (string, error) { return dir, nil }, "test-ctx", (&captureRecorder{}).run)
	if err != nil {
		t.Fatalf("clusterCaptureCommandDeps = %v, want no error", err)
	}
	if d.workDir != dir {
		t.Errorf("workDir = %q, want getwd's %q", d.workDir, dir)
	}
	if d.cluster != clusterControl {
		t.Errorf("cluster = %q, want %q", d.cluster, clusterControl)
	}
	if d.kubectl == nil {
		t.Errorf("kubectl is nil, want the wrapped runner")
	}
	if d.now == nil {
		t.Errorf("now is nil, want time.Now")
	}
}

// TestClusterCaptureCommandDepsRefusesUnreadableDir drives the failing getwd: its
// error is returned and no deps are built.
func TestClusterCaptureCommandDepsRefusesUnreadableDir(t *testing.T) {
	t.Parallel()
	readErr := errors.New("the working directory is gone")
	d, err := clusterCaptureCommandDeps(func() (string, error) { return "", readErr }, "test-ctx", (&captureRecorder{}).run)
	if !errors.Is(err, readErr) {
		t.Fatalf("clusterCaptureCommandDeps = %v, want an error holding %v", err, readErr)
	}
	if d.kubectl != nil || d.now != nil || d.cluster != "" || d.workDir != "" {
		t.Errorf("deps = %+v, want none with the error", d)
	}
}

// TestTownClusterCaptureRefusesAMissingOrBadContext drives each context refusal
// with a fake runner: a missing or malformed --context is refused before the
// cluster is read, so the runner is never called.
func TestTownClusterCaptureRefusesAMissingOrBadContext(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	getwd := func() (string, error) { return workDir, nil }
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "a missing --context", args: []string{"deployment/daemon", "--out", "capture.json"}, want: `required flag(s) "context" not set`},
		{name: "a malformed --context", args: []string{"deployment/daemon", "--out", "capture.json", "--context=-bad"}, want: "is not a kubectl context name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			captureRefusal(t, getwd, tc.args, tc.want)
		})
	}
}

// TestTownClusterCapturePutsTheContextOnEveryClusterRead drives one capture with
// a fake runner: every cluster read names --context test-ctx first.
func TestTownClusterCapturePutsTheContextOnEveryClusterRead(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	rec := &captureRecorder{out: `{"kind":"Deployment","metadata":{"name":"daemon","uid":"d-1"}}`}
	cmd := newTownClusterCaptureCmdWithGetwd(func() (string, error) { return workDir, nil }, rec.run)
	cmd.SetArgs([]string{"deployment/daemon", "--namespace", "gt", "--out", "capture.json", "--context", "test-ctx"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("capture with --context test-ctx = %v, want none", err)
	}
	if len(rec.calls) == 0 {
		t.Fatalf("the capture read nothing, want at least one cluster read")
	}
	for _, argv := range rec.calls {
		if len(argv) < 2 || argv[0] != "--context" || argv[1] != "test-ctx" {
			t.Errorf("a cluster read ran %q, want it to start with --context test-ctx", argv)
		}
	}
}
