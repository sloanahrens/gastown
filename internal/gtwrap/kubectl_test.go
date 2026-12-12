package gtwrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"

	"github.com/steveyegge/gastown/internal/manifestdata"
)

const (
	// kubeTown is the town root the fixture's Mac runs from. A neutral path
	// stands in for the deployed town, whose own path is not kept in this
	// repository. testKubectl gives the target the same path as its pod root, as
	// the Deployment mounts the town-state claim, so the target rewrites nothing;
	// TestPodLaunchMapsOntoAConfiguredPodRoot covers the two differing.
	kubeTown = "/Users/user/gt"
	// kubePodRoot is the root the fixture target maps onto: the town's own path,
	// as the Deployment mounts the town-state claim.
	kubePodRoot   = kubeTown
	kubeContext   = "colima-gt-control"
	kubeNamespace = "gt"
	kubeDeploy    = "daemon"
	kubeContainer = "daemon"
	kubePod       = "gt-daemon-7f9c8d6b5-x2k4p"
	kubeSelector  = "app.kubernetes.io/name=daemon"
	kubeSelectorJ = `{"app.kubernetes.io/name":"daemon"}`
)

// fakeKube answers each kubectl probe from its fields, and records every command
// line it was asked for. The defaults are a healthy cluster: the context answers,
// the Deployment selects one Running pod, and the tool is on the container's PATH.
type fakeKube struct {
	readyExit    int
	readyErr     error
	selectorOut  string
	selectorExit int
	selectorErr  error
	podsOut      string
	podsExit     int
	podsErr      error
	toolOut      string
	toolExit     int
	toolErr      error
	// podReadOut, podReadExit and podReadErr answer the read made after exit 137.
	podReadOut  string
	podReadExit int
	podReadErr  error
	attachExit  int
	attachErr   error

	captured [][]string
	attached [][]string
	// stdins is the reader each stdin-carrying attach was given.
	stdins []io.Reader
}

func healthyKube() *fakeKube {
	return &fakeKube{
		selectorOut: kubeSelectorJ,
		podsOut:     kubePod,
		toolOut:     "/usr/local/bin/gt\n",
	}
}

func (f *fakeKube) Attach(argv []string, env []string) (int, error) {
	f.attached = append(f.attached, argv)
	return f.attachExit, f.attachErr
}

// AttachStdin records the reader the call carried, then attaches as Attach does.
func (f *fakeKube) AttachStdin(argv []string, env []string, stdin io.Reader) (int, error) {
	f.stdins = append(f.stdins, stdin)
	return f.Attach(argv, env)
}

// AttachStreams records the reader the call carried, then attaches as Attach does.
// It writes nothing: the tests that read a rewritten stream drive the rewriter
// itself, and the cmd-level test drives the wiring.
func (f *fakeKube) AttachStreams(argv []string, env []string, stdin io.Reader, _, _ io.Writer) (int, error) {
	f.stdins = append(f.stdins, stdin)
	return f.Attach(argv, env)
}

// promptShell is a Shell whose AttachStreams writes the tool's unterminated prompt
// through the stdout writer it was given, then calls after, so a test can see what
// the wrapper's own output held at the moment the tool waited for input.
type promptShell struct {
	*fakeKube
	prompt string
	after  func()
}

func (s promptShell) AttachStreams(argv []string, env []string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	if _, err := stdout.Write([]byte(s.prompt)); err != nil {
		return 1, err
	}
	s.after()
	return s.fakeKube.Attach(argv, env)
}

// Capture answers by the probe's kind. Each kind is a different kubectl verb line, so
// matching on the joined argv is exact enough to tell them apart.
func (f *fakeKube) Capture(_ context.Context, argv []string) (string, int, error) {
	f.captured = append(f.captured, argv)
	line := strings.Join(argv, " ")
	switch {
	case strings.Contains(line, " --raw /readyz"):
		return "ok", f.readyExit, f.readyErr
	case strings.Contains(line, " deployment "):
		return f.selectorOut, f.selectorExit, f.selectorErr
	case strings.Contains(line, " pods "):
		return f.podsOut, f.podsExit, f.podsErr
	case strings.Contains(line, " get pod "):
		return f.podReadOut, f.podReadExit, f.podReadErr
	case strings.Contains(line, " exec "):
		return f.toolOut, f.toolExit, f.toolErr
	}
	panic("unexpected probe: " + line)
}

// testKubectl is the target the cluster fake drives, with kubectl on PATH and a
// note writer the test reads.
func testKubectl(shell Shell, note *bytes.Buffer) Kubectl {
	return Kubectl{
		Town: kubeTown,
		// The pod root is the town's own path, as the Deployment mounts it. A test
		// that pins the compiled-in default clears this field.
		PodRoot:    kubeTown,
		Context:    kubeContext,
		Namespace:  kubeNamespace,
		Deployment: kubeDeploy,
		Container:  kubeContainer,
		Tool:       "gt",
		Shell:      shell,
		LookPath:   func(string) (string, error) { return "/usr/local/bin/kubectl", nil },
		Note:       note,
	}
}

// kubeCall is the call the wrapper makes for `gt status --line`, through Plan, so the
// environment the target sees is the filtered one.
func kubeCall(t *testing.T, dir string, tty bool) Call {
	t.Helper()
	return kubeCallArgs(t, dir, tty, "status", "--line")
}

// kubeCallArgs is the call the wrapper makes for `gt` with args, through Plan, with
// the same environment kubeCall gives it.
func kubeCallArgs(t *testing.T, dir string, tty bool, args ...string) Call {
	t.Helper()
	env := []string{
		"GT_ROLE=polecat",
		"TERM=xterm-256color",
		// The caller's Dolt host is replaced, so this value must not reach the pod.
		"BEADS_DOLT_SERVER_HOST=127.0.0.1",
		"HOME=/Users/user",
		"CLAUDE_CODE_OAUTH_TOKEN=placeholder",
	}
	call, err := Plan("gt", args, env, dir, tty)
	if err != nil {
		t.Fatalf("Plan returned an error: %v", err)
	}
	return call
}

// walkUpPrefix is the kubectl argv up to the walk-up script's parameters for a call
// from dir under the town, with the environment kubeCallArgs plans. The fourth
// parameter is the wrapper's revision. The tool's own words follow it.
func walkUpPrefix(tty bool, dir, revision string) []string {
	return append(execPrefix(tty),
		"env", "GT_ROLE=polecat", "TERM=xterm-256color", testDolt,
		"sh", "-c", podWalkUpScript, "sh",
		dir, kubePodRoot, dir, revision)
}

// TestExecArgvFollowCallUsesTheWatchdog: a gt attention call that follows a stream
// runs under the stdin watchdog, with the tool and its arguments after the
// watchdog's words, which come after the walk-up script's parameters.
func TestExecArgvFollowCallUsesTheWatchdog(t *testing.T) {
	t.Parallel()
	for _, tty := range []bool{true, false} {
		t.Run(ttyName(tty), func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			dir := kubeTown + "/rig/polecats"
			exit, err := testKubectl(f, &note).Launch(kubeCallArgs(t, dir, tty, "attention", "-f"))
			if err != nil || exit != 0 {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if len(f.attached) != 1 {
				t.Fatalf("attached %d commands, want 1", len(f.attached))
			}
			watchdog, err := watchdogArgv([]string{"gt", "attention", "-f"})
			if err != nil {
				t.Fatalf("watchdogArgv error %v; want nil", err)
			}
			want := append(walkUpPrefix(tty, dir, ""), watchdog...)
			if !slices.Equal(f.attached[0], want) {
				t.Fatalf("attached argv\n got %q\nwant %q", f.attached[0], want)
			}
		})
	}
}

// TestExecArgvOtherCallsUnchanged: a call that does not follow a stream keeps the
// argv it had before the watchdog, byte for byte, including a -f that is another
// flag's value and a follow that is turned off.
func TestExecArgvOtherCallsUnchanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
	}{
		{"a call with no follow flag", []string{"status", "--line"}},
		{"attention with no follow flag", []string{"attention"}},
		{"a -f that is the value of --since", []string{"attention", "--since", "-f"}},
		{"a -f that is the value of --interval", []string{"attention", "--interval", "-f"}},
		{"a follow turned off", []string{"attention", "-f", "--follow=false"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			dir := kubeTown + "/rig/polecats"
			exit, err := testKubectl(f, &note).Launch(kubeCallArgs(t, dir, false, tc.args...))
			if err != nil || exit != 0 {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if len(f.attached) != 1 {
				t.Fatalf("attached %d commands, want 1", len(f.attached))
			}
			want := append(walkUpPrefix(false, dir, ""), append([]string{"gt"}, tc.args...)...)
			if !slices.Equal(f.attached[0], want) {
				t.Fatalf("attached argv\n got %q\nwant %q", f.attached[0], want)
			}
		})
	}
}

// execPrefix is the kubectl argv up to and including the pod, container and `--`
// that precede the env command.
func execPrefix(tty bool) []string {
	argv := []string{"kubectl", "--context", kubeContext, "-n", kubeNamespace, "exec", "-i"}
	if tty {
		argv = append(argv, "-t")
	}
	return append(argv, kubePod, "-c", kubeContainer, "--")
}

func TestKubectlExecArgvUnderTheTown(t *testing.T) {
	t.Parallel()
	for _, tty := range []bool{true, false} {
		t.Run(ttyName(tty), func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			exit, err := testKubectl(f, &note).Launch(kubeCall(t, kubeTown+"/rig/polecats", tty))
			if err != nil || exit != 0 {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if len(f.attached) != 1 {
				t.Fatalf("attached %d commands, want 1", len(f.attached))
			}
			want := append(execPrefix(tty),
				"env", "GT_ROLE=polecat", "TERM=xterm-256color", testDolt,
				"sh", "-c", podWalkUpScript, "sh",
				kubeTown+"/rig/polecats", kubePodRoot, kubeTown+"/rig/polecats", "",
				"gt", "status", "--line")
			if !slices.Equal(f.attached[0], want) {
				t.Fatalf("attached argv\n got %q\nwant %q", f.attached[0], want)
			}
			if note.Len() != 0 {
				t.Fatalf("a directory under the town wrote a note: %q", note.String())
			}
		})
	}
}

func TestKubectlExecArgvOutsideTheTown(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	outside := "/Users/user/Documents/scratch"
	exit, err := testKubectl(f, &note).Launch(kubeCall(t, outside, false))
	if err != nil || exit != 0 {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	// The walk-up's four parameters precede the tool and its arguments, and a
	// directory outside the town maps onto the pod root.
	argv := f.attached[0]
	if got := argv[len(argv)-7]; got != kubePodRoot {
		t.Fatalf("the mapped directory argument is %q, want the pod root %q", got, kubePodRoot)
	}
	if got := argv[len(argv)-5]; got != outside {
		t.Fatalf("the caller's directory argument is %q, want %q", got, outside)
	}
	if !strings.Contains(note.String(), outside) || !strings.Contains(note.String(), kubePodRoot) {
		t.Fatalf("note %q does not name the caller's directory and the pod root", note.String())
	}
}

// TestKubectlExecArgvCarriesTheRevision: the wrapper's revision reaches the walk-up
// script as its fourth parameter, after the caller's directory and before the tool,
// so a call that runs the tool can record which build made it. The fake shell only
// records the argv, so the test is about the command line, not the record.
func TestKubectlExecArgvCarriesTheRevision(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	k := testKubectl(f, &note)
	k.Revision = "dd9f2b7"
	dir := kubeTown + "/rig/polecats"
	if exit, err := k.Launch(kubeCall(t, dir, false)); exit != 0 || err != nil {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	want := append(walkUpPrefix(false, dir, "dd9f2b7"), "gt", "status", "--line")
	if len(f.attached) != 1 || !slices.Equal(f.attached[0], want) {
		t.Fatalf("attached %v, want %q", f.attached, want)
	}
}

// TestKubectlKeepsCredentialsOutOfTheExecArgv: kubectl exec puts each forwarded
// value in argv, so a credential is dropped before argv is built, under any prefix,
// and a plain GT_ name crosses. The call is built directly, not through Plan, so
// the screen in Launch is what is under test.
func TestKubectlKeepsCredentialsOutOfTheExecArgv(t *testing.T) {
	t.Parallel()
	secrets := []struct{ name, value string }{
		{"GT_DOLT_PASSWORD", "placeholder-dolt-value"},
		{"BEADS_DOLT_PASSWORD", "placeholder-beads-value"},
		{"GT_API_KEY", "placeholder-key-value"},
		{"CLAUDE_CODE_OAUTH_TOKEN", "placeholder-oauth-value"},
	}
	env := []string{"GT_ROLE=polecat"}
	for _, s := range secrets {
		env = append(env, s.name+"="+s.value)
	}
	f := healthyKube()
	var note bytes.Buffer
	exit, err := testKubectl(f, &note).Launch(Call{Argv: []string{"gt", "status", "--line"}, Env: env, Dir: kubeTown})
	if err != nil || exit != 0 {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	argv := strings.Join(f.attached[0], "\n")
	for _, s := range secrets {
		if strings.Contains(argv, s.name) || strings.Contains(argv, s.value) {
			t.Fatalf("the exec argv carries %s:\n%s", s.name, argv)
		}
		if !strings.Contains(note.String(), s.name) || strings.Contains(note.String(), s.value) {
			t.Fatalf("note %q must name %s and not its value", note.String(), s.name)
		}
	}
	if !slices.Contains(f.attached[0], "GT_ROLE=polecat") {
		t.Fatalf("the plain GT_ name did not cross into the argv: %q", f.attached[0])
	}
}

// TestKubectlRefusesAnEnvEntryWithNoValue: env would run a name with no "=" as a
// command, so the call is refused before the pod is reached.
func TestKubectlRefusesAnEnvEntryWithNoValue(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	exit, err := testKubectl(f, &note).Launch(Call{Argv: []string{"gt", "status"}, Env: []string{"GT_ROLE"}, Dir: kubeTown})
	if exit != 1 || err == nil {
		t.Fatalf("Launch = %d, %v; want 1 and an error", exit, err)
	}
	if len(f.attached) != 0 {
		t.Fatalf("a refused call attached %q", f.attached)
	}
}

// TestKubectlRefusesARewriteWithoutWriters: when the pod town root and the Mac town
// differ the tool's output must be rewritten, so a target with no output writer is
// refused before any probe, rather than running the tool with its output lost.
func TestKubectlRefusesARewriteWithoutWriters(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	k := testKubectl(f, &note)
	k.PodRoot = "/town"
	exit, err := k.Launch(kubeCall(t, kubeTown, false))
	if exit != 1 || err == nil {
		t.Fatalf("Launch = %d, %v; want 1 and an error", exit, err)
	}
	if !strings.Contains(err.Error(), "output writer") {
		t.Fatalf("error %q does not name the missing output writer", err)
	}
	if len(f.captured) != 0 || len(f.attached) != 0 {
		t.Fatalf("a refused call probed %q and attached %q", f.captured, f.attached)
	}
}

// TestPodShowsAPromptBeforeTheToolWaits: with a terminal attached and the roots
// differing, a prompt the tool prints without a newline reaches the wrapper's output
// before the tool waits for input. Without a terminal the line waits for its
// newline, since the stream may be binary.
func TestPodShowsAPromptBeforeTheToolWaits(t *testing.T) {
	t.Parallel()
	const prompt = "continue? "
	cases := []struct {
		name string
		tty  bool
		// wantWhileWaiting is what the wrapper's output holds when the tool writes
		// the prompt and waits.
		wantWhileWaiting string
	}{
		{name: "a terminal", tty: true, wantWhileWaiting: prompt},
		{name: "no terminal", tty: false, wantWhileWaiting: ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			var seenWhileWaiting string
			shell := promptShell{
				fakeKube: healthyKube(),
				prompt:   prompt,
				after:    func() { seenWhileWaiting = out.String() },
			}
			var note bytes.Buffer
			k := testKubectl(shell, &note)
			// The roots differ, so the tool's output is rewritten through the
			// wrapper's streams.
			k.PodRoot = "/town"
			k.Stdout, k.Stderr = &out, io.Discard
			if exit, err := k.Launch(kubeCall(t, kubeTown, tt.tty)); exit != 0 || err != nil {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if seenWhileWaiting != tt.wantWhileWaiting {
				t.Fatalf("the wrapper's output while the tool waited = %q, want %q", seenWhileWaiting, tt.wantWhileWaiting)
			}
			// The line is written when the call ends either way.
			if got, want := out.String(), prompt; got != want {
				t.Fatalf("the output after the call = %q, want %q", got, want)
			}
		})
	}
}

// podRun is one tool exec the walk-up script started.
type podRun struct {
	dir string
	env map[string]string
}

// podShell is the fake shell of the daemon pod. Capture answers the ladder's
// read-only probes as the healthy cluster does. Attach runs the sh -c script the
// target emits through an in-process POSIX interpreter whose stat handler reports
// only the directories the fake pod has, so a test reads the directory and the
// environment the tool would get in the pod.
type podShell struct {
	*fakeKube
	// dirs are the pod directories that exist.
	dirs map[string]bool
	// runs records the tool execs the script started.
	runs []podRun
	// stderr holds what the script wrote to the pod's standard error.
	stderr bytes.Buffer
}

// AttachStdin runs the script as Attach does; the pod scripts read no stdin.
func (p *podShell) AttachStdin(argv []string, env []string, _ io.Reader) (int, error) {
	return p.Attach(argv, env)
}

func (p *podShell) Attach(argv []string, _ []string) (int, error) {
	return p.run(argv, io.Discard)
}

// AttachStreams runs the script as Attach does, with the script's standard output
// going to the given writer. The script's standard error is kept in p.stderr, so a
// test reads the walk-up's own refusal wherever the target sends its stderr.
func (p *podShell) AttachStreams(argv []string, _ []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
	return p.run(argv, stdout)
}

// run executes the walk-up script and reports the status it exited with.
func (p *podShell) run(argv []string, stdout io.Writer) (int, error) {
	p.attached = append(p.attached, argv)
	script, params, env, err := shellInvocation(argv)
	if err != nil {
		return 0, err
	}
	runner, err := interp.New(
		interp.Env(expand.ListEnviron(env...)),
		interp.Dir("/"),
		interp.Params(params...),
		interp.StatHandler(p.stat),
		interp.AccessHandler(func(context.Context, string, interp.AccessMode) error { return nil }),
		interp.ExecHandler(p.exec),
		interp.StdIO(nil, stdout, &p.stderr),
	)
	if err != nil {
		return 0, err
	}
	node, err := syntax.NewParser().Parse(strings.NewReader(script), "")
	if err != nil {
		return 0, err
	}
	if err := runner.Run(context.Background(), node); err != nil {
		var status interp.ExitStatus
		if errors.As(err, &status) {
			return int(status), nil
		}
		return 0, err
	}
	return 0, nil
}

// shellInvocation takes the script, the positional parameters after $0 and the
// forwarded environment out of an exec command line.
func shellInvocation(argv []string) (script string, params, env []string, err error) {
	i := slices.Index(argv, "--")
	if i < 0 || i+2 >= len(argv) || argv[i+1] != "env" {
		return "", nil, nil, fmt.Errorf("the exec command line does not run env after --: %q", argv)
	}
	rest := argv[i+2:]
	for len(rest) > 0 && strings.Contains(rest[0], "=") {
		env = append(env, rest[0])
		rest = rest[1:]
	}
	if len(rest) < 7 || rest[0] != "sh" || rest[1] != "-c" || rest[3] != "sh" {
		return "", nil, nil, fmt.Errorf("the exec command line does not run a shell script: %q", rest)
	}
	return rest[2], rest[4:], env, nil
}

// stat reports a directory the fake pod has, and absence for everything else.
func (p *podShell) stat(_ context.Context, name string, _ bool) (fs.FileInfo, error) {
	if p.dirs[path.Clean(name)] {
		return podDirInfo{}, nil
	}
	return nil, fs.ErrNotExist
}

// podDirInfo is a directory in the fake pod.
type podDirInfo struct{}

func (podDirInfo) Name() string      { return "" }
func (podDirInfo) Size() int64       { return 0 }
func (podDirInfo) Mode() fs.FileMode { return fs.ModeDir | 0o755 }
func (podDirInfo) ModTime() time.Time {
	return time.Time{}
}
func (podDirInfo) IsDir() bool { return true }
func (podDirInfo) Sys() any    { return nil }

// exec answers dirname, as the pod's shell needs to walk up, and records every
// other command as the tool exec.
func (p *podShell) exec(ctx context.Context, args []string) error {
	hc := interp.HandlerCtx(ctx)
	if args[0] == "dirname" {
		fmt.Fprintln(hc.Stdout, path.Dir(args[1]))
		return nil
	}
	p.runs = append(p.runs, podRun{dir: hc.Dir, env: envMap(hc.Env)})
	return nil
}

// envMap renders an interpreter environment as a map, so a test reads one
// variable without depending on order.
func envMap(env expand.Environ) map[string]string {
	m := make(map[string]string)
	env.Each(func(name string, vr expand.Variable) bool {
		if vr.Kind == expand.String {
			m[name] = vr.Str
		}
		return true
	})
	return m
}

// TestPodLaunchWalksToNearestExistingAncestor: a mapped directory the pod lacks
// runs in the nearest existing ancestor under the pod town root, through the one
// exec that runs the tool, with no separate directory probe.
func TestPodLaunchWalksToNearestExistingAncestor(t *testing.T) {
	t.Parallel()
	pod := &podShell{fakeKube: healthyKube(), dirs: map[string]bool{
		kubePodRoot:              true,
		kubePodRoot + "/gastown": true,
	}}
	var note bytes.Buffer
	exit, err := testKubectl(pod, &note).Launch(kubeCall(t, kubeTown+"/gastown/crew/x", false))
	if err != nil || exit != 0 {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	if len(pod.runs) != 1 {
		t.Fatalf("the tool ran %d times, want once; stderr: %q", len(pod.runs), pod.stderr.String())
	}
	if got, want := pod.runs[0].dir, kubePodRoot+"/gastown"; got != want {
		t.Fatalf("the tool ran in %q, want the nearest existing ancestor %q", got, want)
	}
	for _, argv := range pod.captured {
		if line := strings.Join(argv, " "); strings.Contains(line, "test -d") {
			t.Fatalf("the target ran a separate directory probe: %q", line)
		}
	}
}

// TestPodLaunchSetsCallerCwdOnlyWhenWalked: the tool is told the Mac directory
// only when the pod directory differs from the mapped path. A directory that maps
// to itself, and one outside the town, keep the forwarded environment unchanged.
func TestPodLaunchSetsCallerCwdOnlyWhenWalked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		dir     string
		dirs    map[string]bool
		wantSet bool
	}{
		{
			name:    "walked to an ancestor",
			dir:     kubeTown + "/gastown/crew/x",
			dirs:    map[string]bool{kubePodRoot: true, kubePodRoot + "/gastown": true},
			wantSet: true,
		},
		{
			name:    "the directory maps to itself",
			dir:     kubeTown + "/gastown/crew/x",
			dirs:    map[string]bool{kubePodRoot: true, kubePodRoot + "/gastown/crew/x": true},
			wantSet: false,
		},
		{
			name:    "outside the town",
			dir:     "/Users/user/Documents/scratch",
			dirs:    map[string]bool{kubePodRoot: true},
			wantSet: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pod := &podShell{fakeKube: healthyKube(), dirs: tt.dirs}
			var note bytes.Buffer
			exit, err := testKubectl(pod, &note).Launch(kubeCall(t, tt.dir, false))
			if err != nil || exit != 0 {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if len(pod.runs) != 1 {
				t.Fatalf("the tool ran %d times, want once; stderr: %q", len(pod.runs), pod.stderr.String())
			}
			got, set := pod.runs[0].env["GT_CALLER_CWD"]
			if set != tt.wantSet {
				t.Fatalf("GT_CALLER_CWD = %q, set = %v; want set = %v", got, set, tt.wantSet)
			}
			if tt.wantSet && got != tt.dir {
				t.Fatalf("GT_CALLER_CWD = %q, want the caller's directory %q", got, tt.dir)
			}
		})
	}
}

// TestPodLaunchRefusesWhenTownRootAbsent: when even the pod root is absent, the
// wrapper refuses in one line naming it, exits 125, and the tool does not start.
func TestPodLaunchRefusesWhenTownRootAbsent(t *testing.T) {
	t.Parallel()
	pod := &podShell{fakeKube: healthyKube(), dirs: map[string]bool{}}
	var note bytes.Buffer
	exit, err := testKubectl(pod, &note).Launch(kubeCall(t, kubeTown+"/gastown/crew/x", false))
	if err != nil {
		t.Fatalf("Launch returned an error: %v", err)
	}
	if exit != 125 {
		t.Fatalf("Launch = %d, want 125", exit)
	}
	if len(pod.runs) != 0 {
		t.Fatalf("the tool ran in %q, want it not to start", pod.runs[0].dir)
	}
	line := strings.TrimSuffix(pod.stderr.String(), "\n")
	if strings.Contains(line, "\n") {
		t.Fatalf("the refusal is more than one line: %q", line)
	}
	if !strings.Contains(line, kubePodRoot) {
		t.Fatalf("the refusal %q does not name the pod root %q", line, kubePodRoot)
	}
}

func TestPodDirMapsTheTownOntoThePodTownRoot(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		dir    string
		want   string
		mapped bool
	}{
		{name: "the town itself", dir: kubeTown, want: podTownRoot, mapped: true},
		{name: "a directory under the town", dir: kubeTown + "/rig/polecats/cheedo", want: podTownRoot + "/rig/polecats/cheedo", mapped: true},
		{name: "a sibling sharing the town's prefix", dir: kubeTown + "-old/rig", want: podTownRoot, mapped: false},
		{name: "the parent of the town", dir: path.Dir(kubeTown), want: podTownRoot, mapped: false},
		{name: "a directory elsewhere", dir: "/tmp/work", want: podTownRoot, mapped: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, mapped := podDir(kubeTown, podTownRoot, tt.dir)
			if got != tt.want || mapped != tt.mapped {
				t.Fatalf("podDir(%q, %q) = %q, %v; want %q, %v", kubeTown, tt.dir, got, mapped, tt.want, tt.mapped)
			}
		})
	}
}

// TestPodDirMapsOntoAConfiguredRoot: a pod root other than the compiled-in one is
// the root a mapped directory lands under, and the Mac town is still the one the
// directory is measured against, so the same directories map as before.
func TestPodDirMapsOntoAConfiguredRoot(t *testing.T) {
	t.Parallel()
	const root = "/town"
	tests := []struct {
		name   string
		dir    string
		want   string
		mapped bool
	}{
		{name: "the town itself", dir: kubeTown, want: root, mapped: true},
		{name: "a directory under the town", dir: kubeTown + "/rig/polecats/cheedo", want: root + "/rig/polecats/cheedo", mapped: true},
		{name: "a sibling sharing the town's prefix", dir: kubeTown + "-old/rig", want: root, mapped: false},
		{name: "a directory elsewhere", dir: "/tmp/work", want: root, mapped: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, mapped := podDir(kubeTown, root, tt.dir)
			if got != tt.want || mapped != tt.mapped {
				t.Fatalf("podDir(%q, %q, %q) = %q, %v; want %q, %v", kubeTown, root, tt.dir, got, mapped, tt.want, tt.mapped)
			}
		})
	}
}

// TestPodLaunchMapsOntoAConfiguredPodRoot: with PodRoot set, the directory under the
// Mac town maps onto that root, the walk-up script is given that root, and a walk to
// an ancestor tells the tool the caller's Mac directory.
func TestPodLaunchMapsOntoAConfiguredPodRoot(t *testing.T) {
	t.Parallel()
	const root = "/town"
	caller := kubeTown + "/rig/polecats/x"
	pod := &podShell{fakeKube: healthyKube(), dirs: map[string]bool{root: true, root + "/rig": true}}
	var note bytes.Buffer
	k := testKubectl(pod, &note)
	k.PodRoot = root
	// The root differs from the Mac town, so the call rewrites the tool's output
	// and needs the wrapper's streams wired.
	k.Stdout, k.Stderr = io.Discard, io.Discard
	exit, err := k.Launch(kubeCall(t, caller, false))
	if err != nil || exit != 0 {
		t.Fatalf("Launch = %d, %v; want 0, nil; stderr: %q", exit, err, pod.stderr.String())
	}
	if len(pod.runs) != 1 {
		t.Fatalf("the tool ran %d times, want once; stderr: %q", len(pod.runs), pod.stderr.String())
	}
	if got, want := pod.runs[0].dir, root+"/rig"; got != want {
		t.Fatalf("the tool ran in %q, want the nearest ancestor %q under the configured root", got, want)
	}
	if got := pod.runs[0].env["GT_CALLER_CWD"]; got != caller {
		t.Fatalf("GT_CALLER_CWD = %q, want the caller's Mac directory %q", got, caller)
	}
	argv := pod.attached[0]
	// The walk-up's parameters are the mapped directory, the root, the caller's
	// directory and the wrapper's revision, followed by the tool and its arguments.
	if got := argv[len(argv)-7]; got != root+"/rig/polecats/x" {
		t.Fatalf("the mapped directory argument is %q, want %q", got, root+"/rig/polecats/x")
	}
	if got := argv[len(argv)-6]; got != root {
		t.Fatalf("the root argument is %q, want the configured root %q", got, root)
	}
	if got := argv[len(argv)-5]; got != caller {
		t.Fatalf("the caller's directory argument is %q, want %q", got, caller)
	}
}

// TestKubectlLookupsAreExactPerCall pins the probe argv of the ladder: the context,
// the Deployment's own selector read, and the pod list filtered to Running pods.
func TestKubectlLookupsAreExactPerCall(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	if _, err := testKubectl(f, &note).Launch(kubeCall(t, kubeTown, false)); err != nil {
		t.Fatalf("Launch returned an error: %v", err)
	}
	want := [][]string{
		{"kubectl", "--context", kubeContext, "get", "--raw", "/readyz"},
		{"kubectl", "--context", kubeContext, "-n", kubeNamespace, "get", "deployment", kubeDeploy, "-o", "jsonpath={.spec.selector.matchLabels}"},
		{"kubectl", "--context", kubeContext, "-n", kubeNamespace, "get", "pods", "-l", kubeSelector, "--field-selector=status.phase=Running", "-o", "jsonpath={.items[*].metadata.name}"},
	}
	if len(f.captured) < len(want) {
		t.Fatalf("ran %d probes, want at least %d", len(f.captured), len(want))
	}
	for i, argv := range want {
		if !slices.Equal(f.captured[i], argv) {
			t.Fatalf("probe %d\n got %q\nwant %q", i, f.captured[i], argv)
		}
	}
}

// TestKubectlNamedKubeconfigOnEveryCall: a set kubeconfig is on every command the
// target runs, before the context; with none, each command is unchanged.
func TestKubectlNamedKubeconfigOnEveryCall(t *testing.T) {
	t.Parallel()
	const path = "/Users/user/.config/gt/deployer.kubeconfig"
	tests := []struct {
		kubeconfig string
		want       []string
	}{
		{path, []string{"kubectl", "--kubeconfig", path, "--context", kubeContext}},
		{"", []string{"kubectl", "--context", kubeContext}},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.want, " "), func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			k := testKubectl(f, &note)
			k.Kubeconfig = tt.kubeconfig
			if exit, err := k.Launch(kubeCall(t, kubeTown, false)); exit != 0 || err != nil {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if _, err := k.Doctor(); err != nil {
				t.Fatalf("Doctor returned an error: %v", err)
			}
			for _, argv := range append(f.captured, f.attached...) {
				if len(argv) < len(tt.want) || !slices.Equal(argv[:len(tt.want)], tt.want) {
					t.Fatalf("argv %q does not start with %q", argv, tt.want)
				}
			}
		})
	}
}

// TestKubectlDoctorNamesTheKubeconfig: the diagnosis names the kubeconfig the target's calls use, or the default one, so a wrapper still on it is visible.
func TestKubectlDoctorNamesTheKubeconfig(t *testing.T) {
	t.Parallel()
	tests := []struct{ kubeconfig, want string }{
		{"/Users/user/.config/gt/deployer.kubeconfig", "using the kubeconfig /Users/user/.config/gt/deployer.kubeconfig"},
		{"", "using the default kubeconfig"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			k := testKubectl(f, &note)
			k.Kubeconfig = tt.kubeconfig
			diag, err := k.Doctor()
			if err != nil {
				t.Fatalf("Doctor returned an error: %v", err)
			}
			if !strings.Contains(diag.Reason, tt.want) {
				t.Fatalf("reason %q lacks %q", diag.Reason, tt.want)
			}
		})
	}
}

// TestKubectlDoctorRungFailures drives each rung to its failure and asserts the
// diagnosis names it. Launch refuses the same call with exit 1 and no exec.
func TestKubectlDoctorRungFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		lookPath   error
		setup      func(*fakeKube)
		wantReason string
	}{
		{
			name:       "kubectl absent from PATH",
			lookPath:   errors.New("not found"),
			wantReason: "kubectl is not on PATH",
		},
		{
			name:       "an unreachable context",
			setup:      func(f *fakeKube) { f.readyExit = 1 },
			wantReason: "is not reachable",
		},
		{
			name:       "a context whose probe does not run",
			setup:      func(f *fakeKube) { f.readyErr = errors.New("exec: refused") },
			wantReason: "is not reachable",
		},
		{
			name:       "a Deployment selector read that does not run",
			setup:      func(f *fakeKube) { f.selectorErr = errors.New("exec: refused") },
			wantReason: "cannot be read",
		},
		{
			name:       "a Deployment selector read that exits non-zero",
			setup:      func(f *fakeKube) { f.selectorExit = 1 },
			wantReason: "cannot be read",
		},
		{
			name:       "a tool check that does not run",
			setup:      func(f *fakeKube) { f.toolErr = errors.New("exec: refused") },
			wantReason: "check that gt answers in container daemon",
		},
		{
			name:       "a Deployment selector that is not a label map",
			setup:      func(f *fakeKube) { f.selectorOut = "not json" },
			wantReason: "cannot be read",
		},
		{
			name:       "a Deployment selector that names no label",
			setup:      func(f *fakeKube) { f.selectorOut = "{}" },
			wantReason: "cannot be read",
		},
		{
			name:       "no Running pod",
			setup:      func(f *fakeKube) { f.podsOut = "" },
			wantReason: "has 0 Running pods, and the call needs exactly one",
		},
		{
			name:       "two Running pods",
			setup:      func(f *fakeKube) { f.podsOut = kubePod + " gt-daemon-7f9c8d6b5-zz9qr" },
			wantReason: "has 2 Running pods, and the call needs exactly one",
		},
		{
			name:       "a pod name the wrapper refuses",
			setup:      func(f *fakeKube) { f.podsOut = "Bad_Name" },
			wantReason: "refuses to pass to kubectl",
		},
		{
			name:       "the tool missing in the container",
			setup:      func(f *fakeKube) { f.toolOut = "" },
			wantReason: "does not answer in container daemon",
		},
		{
			name:       "the tool check exits non-zero",
			setup:      func(f *fakeKube) { f.toolExit = 1; f.toolOut = "/usr/local/bin/gt" },
			wantReason: "does not answer in container daemon",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			if tt.setup != nil {
				tt.setup(f)
			}
			var note bytes.Buffer
			k := testKubectl(f, &note)
			if tt.lookPath != nil {
				k.LookPath = func(string) (string, error) { return "", tt.lookPath }
			}
			diag, err := k.Doctor()
			if err != nil {
				t.Fatalf("Doctor returned an error: %v", err)
			}
			if diag.Rung != RungDown {
				t.Fatalf("rung = %s, want down; reason %q", diag.Rung, diag.Reason)
			}
			if !strings.Contains(diag.Reason, tt.wantReason) {
				t.Fatalf("reason %q does not contain %q", diag.Reason, tt.wantReason)
			}
		})
	}
}

// TestKubectlLaunchRefusesWhenNoRungHolds: a rung that fails before the pod is
// known refuses the call with exit 1 and runs nothing in the container.
func TestKubectlLaunchRefusesWhenNoRungHolds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(*fakeKube)
	}{
		{name: "an unreachable context", setup: func(f *fakeKube) { f.readyExit = 1 }},
		{name: "no Running pod", setup: func(f *fakeKube) { f.podsOut = "" }},
		{name: "two Running pods", setup: func(f *fakeKube) { f.podsOut = kubePod + " gt-daemon-7f9c8d6b5-zz9qr" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			tt.setup(f)
			var note bytes.Buffer
			exit, err := testKubectl(f, &note).Launch(kubeCall(t, kubeTown, false))
			if exit != 1 || err == nil {
				t.Fatalf("Launch = %d, %v; want 1 and an error", exit, err)
			}
			if len(f.attached) != 0 {
				t.Fatalf("a refused call attached %q", f.attached)
			}
		})
	}
}

// TestKubectlRefusesACallOrToolItCannotRun: a call with no tool, and a doctor for a
// name the wrapper was not installed as, are refused before any probe runs.
func TestKubectlRefusesACallOrToolItCannotRun(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	k := testKubectl(f, &note)
	if exit, err := k.Launch(Call{Dir: kubeTown}); exit != 1 || err == nil {
		t.Fatalf("Launch of a call with no tool = %d, %v; want 1 and an error", exit, err)
	}
	k.Tool = "gt-wrap"
	if _, err := k.Doctor(); err == nil {
		t.Fatal("Doctor answered for a tool name the wrapper is not installed as")
	}
	if len(f.captured) != 0 || len(f.attached) != 0 {
		t.Fatalf("a refused call reached the cluster: probes %q, attached %q", f.captured, f.attached)
	}
}

func TestKubectlDoctorReportsExecWhenEveryRungHolds(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	diag, err := testKubectl(f, &note).Doctor()
	if err != nil {
		t.Fatalf("Doctor returned an error: %v", err)
	}
	if diag.Rung != RungExec {
		t.Fatalf("rung = %s, want exec; reason %q", diag.Rung, diag.Reason)
	}
	if diag.Container != kubePod+"/"+kubeContainer {
		t.Fatalf("container = %q, want %q", diag.Container, kubePod+"/"+kubeContainer)
	}
	if !strings.Contains(diag.Reason, kubePod) || !strings.Contains(diag.Reason, "gt answers") {
		t.Fatalf("reason %q does not name the pod and the tool", diag.Reason)
	}
	if len(f.attached) != 0 {
		t.Fatal("Doctor ran a command in the container")
	}
}

// TestKubectlRefusesAnUnwiredOrIncompleteTarget: a missing dependency or config
// field refuses the call, and nothing reaches the cluster.
func TestKubectlRefusesAnUnwiredOrIncompleteTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*Kubectl)
		want   string
	}{
		{name: "an empty context", change: func(k *Kubectl) { k.Context = "" }, want: "context"},
		{name: "an empty namespace", change: func(k *Kubectl) { k.Namespace = "" }, want: "namespace"},
		{name: "an empty deployment", change: func(k *Kubectl) { k.Deployment = "" }, want: "deployment"},
		{name: "an empty container", change: func(k *Kubectl) { k.Container = "" }, want: "container"},
		{name: "a context read as a flag", change: func(k *Kubectl) { k.Context = "--kubeconfig=/tmp/x" }, want: "context"},
		{name: "a relative kubeconfig", change: func(k *Kubectl) { k.Kubeconfig = ".kube/config" }, want: "kubeconfig"},
		{name: "a kubeconfig read as a flag", change: func(k *Kubectl) { k.Kubeconfig = "-x" }, want: "kubeconfig"},
		{name: "no town", change: func(k *Kubectl) { k.Town = "" }, want: "town"},
		{name: "no kubectl check", change: func(k *Kubectl) { k.LookPath = nil }, want: "kubectl check"},
		{name: "no note writer", change: func(k *Kubectl) { k.Note = nil }, want: "note writer"},
		{name: "no shell", change: func(k *Kubectl) { k.Shell = nil }, want: "shell"},
		{name: "a pod root that is relative", change: func(k *Kubectl) { k.PodRoot = "town" }, want: "pod root"},
		{name: "a pod root with a trailing slash", change: func(k *Kubectl) { k.PodRoot = "/town/" }, want: "pod root"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			k := testKubectl(f, &note)
			tt.change(&k)
			exit, err := k.Launch(kubeCall(t, kubeTown, false))
			if exit != 1 || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Launch = %d, %v; want 1 with an error naming %q", exit, err, tt.want)
			}
			if _, err := k.Doctor(); err == nil {
				t.Fatal("Doctor answered for a target it refuses to run")
			}
			if len(f.captured) != 0 || len(f.attached) != 0 {
				t.Fatalf("a refused target reached the cluster: probes %q, attached %q", f.captured, f.attached)
			}
		})
	}
}

// TestValidateRefusesARootPodRoot: a pod root of "/" is refused before any probe,
// with an error that names the value, since the pod walk-up would search the whole
// pod; a normal absolute pod root still runs the call.
func TestValidateRefusesARootPodRoot(t *testing.T) {
	t.Parallel()
	f := healthyKube()
	var note bytes.Buffer
	k := testKubectl(f, &note)
	k.PodRoot = "/"
	exit, err := k.Launch(kubeCall(t, kubeTown, false))
	if exit != 1 || err == nil || !strings.Contains(err.Error(), `pod root is "/"`) {
		t.Fatalf("Launch with pod root \"/\" = %d, %v; want 1 with an error naming the value", exit, err)
	}
	if len(f.captured) != 0 || len(f.attached) != 0 {
		t.Fatalf("a refused target reached the cluster: probes %q, attached %q", f.captured, f.attached)
	}

	normal := healthyKube()
	var normalNote bytes.Buffer
	ok := testKubectl(normal, &normalNote)
	ok.PodRoot = "/town"
	// The root differs from the Mac town, so the call rewrites the tool's output
	// and needs the wrapper's streams wired.
	ok.Stdout, ok.Stderr = io.Discard, io.Discard
	if exit, err := ok.Launch(kubeCall(t, kubeTown, false)); exit != 0 || err != nil {
		t.Fatalf("Launch with pod root %q = %d, %v; want 0, nil", "/town", exit, err)
	}
}

// TestPodTownRootIsTheSharedConstant: with no pod_town_root configured the
// wrapper's compiled-in root and the Deployment's TownRootPath are one spelling,
// manifestdata.PodTownRoot, so the two cannot drift apart (gt-gxl0hx). The fixture
// town stands at another path, which is the case that rewrites the tool's output.
func TestPodTownRootIsTheSharedConstant(t *testing.T) {
	t.Parallel()
	wantPodTownRoot := manifestdata.PodTownRoot
	f := healthyKube()
	var note bytes.Buffer
	k := testKubectl(f, &note)
	// The compiled-in root, not the fixture's: the roots differ, so the call
	// rewrites the tool's output and needs the wrapper's streams wired.
	k.PodRoot = ""
	k.Stdout, k.Stderr = io.Discard, io.Discard
	if exit, err := k.Launch(kubeCall(t, kubeTown+"/rig", false)); err != nil || exit != 0 {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	argv := f.attached[0]
	if root := argv[len(argv)-6]; root != wantPodTownRoot {
		t.Fatalf("the wrapper's root argument is %q, want the pod town root %q", root, wantPodTownRoot)
	}
	if k8sdaemon.TownRootPath != wantPodTownRoot {
		t.Fatalf("the rendered TownRootPath is %q, want the pod town root %q", k8sdaemon.TownRootPath, wantPodTownRoot)
	}
}

// TestPodAttachesStdinWithoutTTY: a call that carries a stdin reader, the Mac
// file the wrapper feeds, execs with -i and no -t even when the caller's stdin
// is a terminal, and hands the reader to the shell; a call with no reader keeps
// the caller's stdin and the terminal.
func TestPodAttachesStdinWithoutTTY(t *testing.T) {
	t.Parallel()
	reader := strings.NewReader("body from a Mac file")
	f := healthyKube()
	var note bytes.Buffer
	call := kubeCall(t, kubeTown, true)
	call.Stdin = reader
	if exit, err := testKubectl(f, &note).Launch(call); exit != 0 || err != nil {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	if len(f.attached) != 1 || len(f.stdins) != 1 || f.stdins[0] != io.Reader(reader) {
		t.Fatalf("attached %q with stdins %v; want one exec carrying the file's reader", f.attached, f.stdins)
	}
	if line := strings.Join(f.attached[0], " "); !strings.Contains(line, " -i ") || strings.Contains(line, " -t ") {
		t.Errorf("exec line %q; want -i and no -t for a stdin the wrapper supplies", line)
	}

	g := healthyKube()
	if exit, err := testKubectl(g, &note).Launch(kubeCall(t, kubeTown, true)); exit != 0 || err != nil {
		t.Fatalf("Launch without a reader = %d, %v", exit, err)
	}
	if len(g.stdins) != 0 || !strings.Contains(strings.Join(g.attached[0], " "), " -t ") {
		t.Errorf("a call with no reader attached stdins %v and %q; want the caller's stdin and -t", g.stdins, g.attached)
	}
}

// TestAttachSaysWhenThePodWasReplaced: a 137 prints the line naming the replaced
// pod and keeps its status; a live pod, another exit and a failed read differ.
func TestAttachSaysWhenThePodWasReplaced(t *testing.T) {
	t.Parallel()
	gone := "gt-wrap: exit 137 and the pod " + kubePod + " is gone: the pod was replaced while the call ran (a daemon roll), so 137 is the pod's end, not the tool's, and the call's result is unknown\n"
	unknown := "gt-wrap: exit 137 and the pod " + kubePod + "'s state is unknown: the read of the pod after the call did not answer, so 137 may be the tool's end or the pod's, and the call's result is unknown\n"
	read := []string{"kubectl", "--context", kubeContext, "-n", kubeNamespace, "get", "pod", kubePod, "--ignore-not-found", "-o", `jsonpath={.metadata.name}{" "}{.metadata.deletionTimestamp}`}
	cases := []struct {
		name     string
		attach   int
		readOut  string
		readExit int
		readErr  error
		wantNote string
		probes   int
	}{
		{name: "137 and the pod is gone", attach: 137, wantNote: gone, probes: 4},
		{name: "137 and the pod is terminating", attach: 137, readOut: kubePod + " 2026-11-21T12:00:00Z", wantNote: gone, probes: 4},
		{name: "137 and the pod is still there", attach: 137, readOut: kubePod + " ", probes: 4},
		{name: "137 and the read names another pod", attach: 137, readOut: "gt-other", wantNote: gone, probes: 4},
		{name: "another exit makes no read", attach: 1, probes: 3},
		{name: "137 and the read does not run", attach: 137, readErr: errors.New("exec: refused"), wantNote: unknown, probes: 4},
		{name: "137 and the read fails", attach: 137, readOut: kubePod, readExit: 1, wantNote: unknown, probes: 4},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			f.attachExit, f.podReadOut, f.podReadExit, f.podReadErr = tt.attach, tt.readOut, tt.readExit, tt.readErr
			var note bytes.Buffer
			if exit, err := testKubectl(f, &note).Launch(kubeCall(t, kubeTown, false)); err != nil || exit != tt.attach {
				t.Fatalf("Launch = %d, %v; want the call's own status %d", exit, err, tt.attach)
			}
			if got := note.String(); got != tt.wantNote {
				t.Fatalf("the note = %q, want %q", got, tt.wantNote)
			}
			if len(f.captured) != tt.probes || (tt.probes == 4 && !slices.Equal(f.captured[3], read)) {
				t.Fatalf("probes = %q, want %d ending in the read of the pod", f.captured, tt.probes)
			}
		})
	}
}

// streamKube writes the bytes it holds through the writers the wrapper passes;
// fakeKube itself writes nothing. Both streams are written whatever the other
// returns, as the child's two copies are, and the first write error is returned.
// gotStdout, when set, records the stdout writer it was given.
type streamKube struct {
	*fakeKube
	stdout, stderr string
	gotStdout      *io.Writer
}

func (s streamKube) AttachStreams(argv []string, env []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
	if s.gotStdout != nil {
		*s.gotStdout = stdout
	}
	_, outErr := io.WriteString(stdout, s.stdout)
	_, errErr := io.WriteString(stderr, s.stderr)
	exit, err := s.fakeKube.Attach(argv, env)
	return exit, errors.Join(err, outErr, errErr)
}

// failWriter is a caller's stream that refuses every write.
type failWriter struct{}

var errWriterClosed = errors.New("the caller's stream is closed")

func (failWriter) Write([]byte) (int, error) { return 0, errWriterClosed }

// kubeBdCallArgs is the call the wrapper makes for bd with args from dir.
func kubeBdCallArgs(t *testing.T, dir string, args ...string) Call {
	t.Helper()
	call, err := Plan(nativeBdTool, args, nil, dir, false)
	if err != nil {
		t.Fatalf("Plan returned an error: %v", err)
	}
	return call
}

const execStreamBreak = "error stream protocol error: unknown error\n"

// TestExecLostReplyNote: a bd write call whose stderr ends in the exec stream
// error prints the lost-reply note, streams byte for byte, at both pod roots.
func TestExecLostReplyNote(t *testing.T) {
	t.Parallel()
	const out = "created gt-abc\n"
	want := "gt-wrap: " + lostReplyNote([]string{nativeBdTool, "create"}, 1, execStreamBreak) + "\n"
	for _, tc := range []struct{ name, podRoot string }{{"equal roots", ""}, {"different roots", "/pod/town"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			mkdirTownDir(t, filepath.Join(town, ".beads"))
			f := healthyKube()
			f.attachExit = 1
			var note, stdout, stderr bytes.Buffer
			k := beadsTownKube(t, f, &note, town)
			k.Shell = streamKube{fakeKube: f, stdout: out, stderr: execStreamBreak}
			if tc.podRoot != "" {
				k.PodRoot = tc.podRoot
			}
			k.Stdout, k.Stderr = &stdout, &stderr
			if exit, err := k.Launch(kubeBdCallArgs(t, town, "create")); exit != 1 || err != nil {
				t.Fatalf("Launch = %d, %v; want the call's status 1 and no error", exit, err)
			}
			if stdout.String() != out || stderr.String() != execStreamBreak {
				t.Fatalf("streams = %q, %q; want %q, %q", stdout.String(), stderr.String(), out, execStreamBreak)
			}
			if got := note.String(); got != want {
				t.Fatalf("note = %q, want %q", got, want)
			}
		})
	}
}

// TestExecLostReplyNoteNilStreams: a Kube with no Stdout and no Stderr still
// notes a broken stream on a bd write; the detector has no off switch. The fake
// writes to the process's own streams, which the Kube defaults to.
func TestExecLostReplyNoteNilStreams(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	mkdirTownDir(t, filepath.Join(town, ".beads"))
	f := healthyKube()
	f.attachExit = 1
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	k.Shell = streamKube{fakeKube: f, stderr: execStreamBreak}
	var procOut, procErr bytes.Buffer
	k.Stdout, k.Stderr, k.processOut, k.processErr = nil, nil, &procOut, &procErr
	if exit, err := k.Launch(kubeBdCallArgs(t, town, "create")); exit != 1 || err != nil {
		t.Fatalf("Launch = %d, %v; want the call's status 1 and no error", exit, err)
	}
	want := "gt-wrap: " + lostReplyNote([]string{nativeBdTool, "create"}, 1, execStreamBreak) + "\n"
	if got := note.String(); got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
	if procErr.String() != execStreamBreak {
		t.Fatalf("the process's stderr got %q, want the tool's stderr %q", procErr.String(), execStreamBreak)
	}
}

// TestExecLostReplyNoteText pins the note as the operator reads it.
func TestExecLostReplyNoteText(t *testing.T) {
	t.Parallel()
	const want = "gt-wrap: the bd call may have run: the exec stream broke before its reply arrived, so check with bd show before repeating anything that is not idempotent (a comment, a create); a repeated dep remove is safe, since it answers No dependency found\n"
	town := t.TempDir()
	mkdirTownDir(t, filepath.Join(town, ".beads"))
	f := healthyKube()
	f.attachExit = 1
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	k.Shell = streamKube{fakeKube: f, stderr: execStreamBreak}
	k.Stdout, k.Stderr = io.Discard, io.Discard
	if _, err := k.Launch(kubeBdCallArgs(t, town, "create")); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if got := note.String(); got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
}

// pipeKube runs its child the way os/exec does for a writer that is not a file:
// the child writes into a pipe, and one goroutine copies the pipe to the writer
// and stops at the first error, leaving the pipe unread. The child writes about
// flood bytes as newline-terminated lines, so an output rewriter hands each line
// on as it arrives, and then the break text, which is the last line of a real
// stream. The call ends only when the child's writes return, as Wait does. The
// flood goes to stdout when onStdout is set, else to stderr.
type pipeKube struct {
	*fakeKube
	ctx      context.Context
	flood    int
	onStdout bool
}

func (p pipeKube) AttachStreams(argv []string, env []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
	dst := stderr
	if p.onStdout {
		dst = stdout
	}
	pr, pw := io.Pipe()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(dst, pr)
	}()
	_, _ = pw.Write(bytes.Repeat([]byte("x\n"), p.flood/2))
	_, _ = io.WriteString(pw, execStreamBreak)
	_ = pw.Close()
	select {
	case <-copied:
	case <-p.ctx.Done():
	}
	return p.fakeKube.Attach(argv, env)
}

// TestExecFailingStderrDoesNotStopTheChild: a caller's stderr that fails on its
// first write must not leave the child's pipe unread. The child then writes a
// mebibyte; the call returns inside the watchdog with the child's status, the
// writer's error and the note.
func TestExecFailingStderrDoesNotStopTheChild(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	mkdirTownDir(t, filepath.Join(town, ".beads"))
	f := healthyKube()
	f.attachExit = 1
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	k.Shell = pipeKube{fakeKube: f, ctx: ctx, flood: 1 << 20}
	k.Stdout, k.Stderr = io.Discard, failWriter{}
	type result struct {
		exit int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		exit, err := k.Launch(kubeBdCallArgs(t, town, "create"))
		done <- result{exit, err}
	}()
	select {
	case r := <-done:
		if r.exit != 1 || !errors.Is(r.err, errWriterClosed) {
			t.Fatalf("Launch = %d, %v; want the child's status 1 and the stream's error", r.exit, r.err)
		}
	case <-ctx.Done():
		t.Fatal("Launch did not return: the failing stderr stopped the copy and the child blocked on the unread pipe")
	}
	if !strings.Contains(note.String(), "the bd call may have run") {
		t.Fatalf("note = %q, want the lost-reply note", note.String())
	}
}

// TestExecFailingStdoutDoesNotStopTheChild: a caller's stdout that fails on its
// first write must not leave the child's pipe unread. The child then writes a
// mebibyte; the call returns inside the watchdog with the child's status and the
// writer's error. The different-roots row runs the same flood through the output
// rewriter, which is the stdout the call hands the shell on that path.
func TestExecFailingStdoutDoesNotStopTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, podRoot string }{{"equal roots", ""}, {"different roots", "/pod/town"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			mkdirTownDir(t, filepath.Join(town, ".beads"))
			f := healthyKube()
			f.attachExit = 1
			var note bytes.Buffer
			k := beadsTownKube(t, f, &note, town)
			if tc.podRoot != "" {
				k.PodRoot = tc.podRoot
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			k.Shell = pipeKube{fakeKube: f, ctx: ctx, flood: 1 << 20, onStdout: true}
			k.Stdout, k.Stderr = failWriter{}, io.Discard
			type result struct {
				exit int
				err  error
			}
			done := make(chan result, 1)
			go func() {
				exit, err := k.Launch(kubeBdCallArgs(t, town, "create"))
				done <- result{exit, err}
			}()
			select {
			case r := <-done:
				if r.exit != 1 || !errors.Is(r.err, errWriterClosed) {
					t.Fatalf("Launch = %d, %v; want the child's status 1 and the stream's error", r.exit, r.err)
				}
			case <-ctx.Done():
				t.Fatal("Launch did not return: the failing stdout stopped the copy and the child blocked on the unread pipe")
			}
		})
	}
}

// TestExecStdoutIsPassedThroughUnlessAFile: a bd call's stdout reaches the shell
// unchanged when it is an *os.File, so the child writes the file's own descriptor.
// Any other writer is wrapped, so a failing write cannot stop the copy; the wrapped
// writer still reaches the caller's writer, and the two streams keep their order.
func TestExecStdoutIsPassedThroughUnlessAFile(t *testing.T) {
	t.Parallel()
	t.Run("an *os.File is the child's descriptor", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		mkdirTownDir(t, filepath.Join(town, ".beads"))
		f := healthyKube()
		f.attachExit = 1
		var note, stderr bytes.Buffer
		k := beadsTownKube(t, f, &note, town)
		var got io.Writer
		k.Shell = streamKube{fakeKube: f, stdout: "out\n", stderr: execStreamBreak, gotStdout: &got}
		out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
		if err != nil {
			t.Fatalf("create stdout file: %v", err)
		}
		defer out.Close()
		k.Stdout, k.Stderr = out, &stderr
		if exit, err := k.Launch(kubeBdCallArgs(t, town, "create")); exit != 1 || err != nil {
			t.Fatalf("Launch = %d, %v; want the call's status 1 and no error", exit, err)
		}
		if got != io.Writer(out) {
			t.Fatalf("stdout given to the shell is %T, want the caller's *os.File", got)
		}
		if data, err := os.ReadFile(out.Name()); err != nil || string(data) != "out\n" {
			t.Fatalf("stdout file = %q, %v; want %q", data, err, "out\n")
		}
	})
	t.Run("another writer is wrapped and shares one stream in order", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		mkdirTownDir(t, filepath.Join(town, ".beads"))
		f := healthyKube()
		f.attachExit = 1
		var note, both bytes.Buffer
		k := beadsTownKube(t, f, &note, town)
		var got io.Writer
		k.Shell = streamKube{fakeKube: f, stdout: "out\n", stderr: execStreamBreak, gotStdout: &got}
		k.Stdout, k.Stderr = &both, &both
		if exit, err := k.Launch(kubeBdCallArgs(t, town, "create")); exit != 1 || err != nil {
			t.Fatalf("Launch = %d, %v; want the call's status 1 and no error", exit, err)
		}
		if got == io.Writer(&both) {
			t.Fatalf("stdout given to the shell is the caller's %T, want a wrapper around it", got)
		}
		if want := "out\n" + execStreamBreak; both.String() != want {
			t.Fatalf("shared stream = %q, want %q", both.String(), want)
		}
	})
}

// TestExecLostReplyNoteSurvivesAFailingStream: a caller's stderr or stdout that
// fails cannot hide the note, and the call keeps its status.
func TestExecLostReplyNoteSurvivesAFailingStream(t *testing.T) {
	t.Parallel()
	want := "gt-wrap: " + lostReplyNote([]string{nativeBdTool, "create"}, 1, execStreamBreak) + "\n"
	for _, tc := range []struct {
		name           string
		stdout, stderr io.Writer
	}{
		{"stderr fails", io.Discard, failWriter{}},
		{"stdout fails", failWriter{}, io.Discard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			mkdirTownDir(t, filepath.Join(town, ".beads"))
			f := healthyKube()
			f.attachExit = 1
			var note bytes.Buffer
			k := beadsTownKube(t, f, &note, town)
			k.Shell = streamKube{fakeKube: f, stdout: "out\n", stderr: execStreamBreak}
			k.Stdout, k.Stderr = tc.stdout, tc.stderr
			exit, err := k.Launch(kubeBdCallArgs(t, town, "create"))
			if exit != 1 || !errors.Is(err, errWriterClosed) {
				t.Fatalf("Launch = %d, %v; want the call's status 1 and the stream's error", exit, err)
			}
			if got := note.String(); got != want {
				t.Fatalf("note = %q, want %q", got, want)
			}
		})
	}
}

// TestExecLostReplyNoteNone: a read call and a successful write print no note.
func TestExecLostReplyNoteNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		exit int
	}{
		{"a read call", []string{"show", "gt-abc"}, 1},
		{"a successful write", []string{"create"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			mkdirTownDir(t, filepath.Join(town, ".beads"))
			f := healthyKube()
			f.attachExit = tc.exit
			var note bytes.Buffer
			k := beadsTownKube(t, f, &note, town)
			k.Shell = streamKube{fakeKube: f, stderr: execStreamBreak}
			k.Stdout, k.Stderr = io.Discard, io.Discard
			if exit, err := k.Launch(kubeBdCallArgs(t, town, tc.args...)); exit != tc.exit || err != nil {
				t.Fatalf("Launch = %d, %v; want the call's status %d", exit, err, tc.exit)
			}
			if note.Len() != 0 {
				t.Fatalf("note = %q; want none", note.String())
			}
		})
	}
}

// beadsTownKube is the target the cluster fake drives for a bd call, with the
// town built as real directories under the test's own temp dir, so the walk sees
// the filesystem the wrapper sees.
func beadsTownKube(t *testing.T, f *fakeKube, note *bytes.Buffer, town string) Kubectl {
	t.Helper()
	k := testKubectl(f, note)
	k.Town = town
	k.PodRoot = town
	k.Tool = "bd"
	return k
}

// kubeBdCall is the call the wrapper makes for `bd list` from dir, through Plan, so
// the target sees the filtered environment.
func kubeBdCall(t *testing.T, dir string, env []string) Call {
	t.Helper()
	call, err := Plan("bd", []string{"list"}, env, dir, false)
	if err != nil {
		t.Fatalf("Plan returned an error: %v", err)
	}
	return call
}

// mkdirTownDir creates dir and its parents under the test's temp tree.
func mkdirTownDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
}

// beadsDirsIn returns the BEADS_DIR entries of an exec argv.
func beadsDirsIn(argv []string) []string {
	var out []string
	for _, entry := range argv {
		if strings.HasPrefix(entry, beadsDirVar+"=") {
			out = append(out, entry)
		}
	}
	return out
}

// TestKubectlSettlesBeadsDir: a bd call that sets no BEADS_DIR is given the
// .beads directory nearest at or above its working directory, inside the town,
// so the pod's bd forwarder names the rig the caller meant (gt-iy4cpy). The
// nearest directory wins, a worktree's redirect is followed to the rig's beads
// directory (gt-8y5mcn), a caller's BEADS_DIR is kept, an empty one is walked as
// if unset (gt-icl6ru), and a directory outside the town gets none. A call from
// below the town root whose walk finds only the town's own .beads, or none, gets
// none, empty entry included, so the pod's forwarder walks the pod's folders and
// the town's database never receives the call's beads (gt-iht9t8); the town root
// itself keeps the town's .beads.
func TestKubectlSettlesBeadsDir(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	mkdirTownDir(t, filepath.Join(town, ".beads"))
	mkdirTownDir(t, filepath.Join(town, "gastown", ".beads"))
	mkdirTownDir(t, filepath.Join(town, "gastown", "crew", "nux"))
	mkdirTownDir(t, filepath.Join(town, "gastown", "mayor", "rig", ".beads"))
	mkdirTownDir(t, filepath.Join(town, "crew"))
	// The Mac's copy of a rig that holds no .beads: the pod holds rehearsal/.beads.
	mkdirTownDir(t, filepath.Join(town, "rehearsal"))
	worktree := filepath.Join(town, "gastown", "polecats", "nux", "gastown")
	writeRedirect(t, worktree, "../../../mayor/rig/.beads\n")
	outside := t.TempDir()
	setDir := filepath.Join(town, "crew", ".beads")

	cases := []struct {
		name string
		dir  string
		env  []string
		want string
	}{
		{"nearest rig", filepath.Join(town, "gastown"), nil, filepath.Join(town, "gastown", ".beads")},
		{"nearest above", filepath.Join(town, "gastown", "crew", "nux"), nil, filepath.Join(town, "gastown", ".beads")},
		{"worktree redirect", worktree, nil, filepath.Join(town, "gastown", "mayor", "rig", ".beads")},
		{"town itself", town, nil, filepath.Join(town, ".beads")},
		{"walk reaches the town root", filepath.Join(town, "crew"), nil, ""},
		{"rig without beads", filepath.Join(town, "rehearsal"), nil, ""},
		{"empty at rig without beads", filepath.Join(town, "rehearsal"), []string{"BEADS_DIR="}, ""},
		{"set", filepath.Join(town, "gastown"), []string{"BEADS_DIR=" + setDir}, setDir},
		{"empty", filepath.Join(town, "gastown"), []string{"BEADS_DIR="}, filepath.Join(town, "gastown", ".beads")},
		{"outside", outside, nil, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := healthyKube()
			var note bytes.Buffer
			exit, err := beadsTownKube(t, f, &note, town).Launch(kubeBdCall(t, tt.dir, tt.env))
			if exit != 0 || err != nil {
				t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
			}
			if len(f.attached) != 1 {
				t.Fatalf("attached %d commands, want 1", len(f.attached))
			}
			got := beadsDirsIn(f.attached[0])
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("argv carries BEADS_DIR entries %q; want none", got)
				}
				return
			}
			want := []string{"BEADS_DIR=" + tt.want}
			if !slices.Equal(got, want) {
				t.Fatalf("argv carries BEADS_DIR entries %q; want %q", got, want)
			}
		})
	}
}

// TestKubectlSettlesBeadsDirNoBeadsUnderRoot: a town copy holding no .beads at
// all sends a bd call below its root with none, since a walk that found nothing
// names no rig and the pod's forwarder walks the pod's folders (gt-iht9t8).
func TestKubectlSettlesBeadsDirNoBeadsUnderRoot(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	f := healthyKube()
	exit, err := beadsTownKube(t, f, new(bytes.Buffer), town).Launch(kubeBdCall(t, filepath.Join(town, "rehearsal"), []string{"BEADS_DIR="}))
	if exit != 0 || err != nil {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	if len(f.attached) != 1 {
		t.Fatalf("attached %d commands, want 1", len(f.attached))
	}
	if got := beadsDirsIn(f.attached[0]); len(got) != 0 {
		t.Fatalf("argv carries BEADS_DIR entries %q; want none", got)
	}
}

// TestKubectlSettlesBeadsDirMapsOntoThePodRoot: when the pod's town root differs
// from the Mac's, the discovered .beads directory is named inside the pod, since
// that is the path the pod's bd reads.
func TestKubectlSettlesBeadsDirMapsOntoThePodRoot(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	mkdirTownDir(t, filepath.Join(town, "gastown", ".beads"))
	f := healthyKube()
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	k.PodRoot = "/pod/town"
	// The roots differ, so the call rewrites the tool's output and needs the
	// wrapper's streams wired.
	k.Stdout, k.Stderr = io.Discard, io.Discard
	exit, err := k.Launch(kubeBdCall(t, filepath.Join(town, "gastown"), nil))
	if exit != 0 || err != nil {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	want := []string{"BEADS_DIR=/pod/town/gastown/.beads"}
	if got := beadsDirsIn(f.attached[0]); !slices.Equal(got, want) {
		t.Fatalf("argv carries BEADS_DIR entries %q; want %q", got, want)
	}
}

// TestKubectlSettlesBeadsDirReadsTheInjectedFilesystem: the wrapper reads a
// worktree's redirect through the injected read, not the host's filesystem, so a
// redirect that only the injected read holds is followed to the rig's beads
// (gt-x43caq).
func TestKubectlSettlesBeadsDirReadsTheInjectedFilesystem(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	mkdirTownDir(t, filepath.Join(town, "gastown", "mayor", "rig", ".beads"))
	worktree := filepath.Join(town, "gastown", "polecats", "nux", "gastown")
	mkdirTownDir(t, filepath.Join(worktree, ".beads"))
	f := healthyKube()
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	k.ReadFile = func(name string) ([]byte, error) {
		if name == filepath.Join(worktree, beadsDirName, beadsRedirectName) {
			return []byte("../../../mayor/rig/.beads\n"), nil
		}
		return nil, fs.ErrNotExist
	}
	exit, err := k.Launch(kubeBdCall(t, worktree, nil))
	if exit != 0 || err != nil {
		t.Fatalf("Launch = %d, %v; want 0, nil", exit, err)
	}
	want := []string{"BEADS_DIR=" + filepath.Join(town, "gastown", "mayor", "rig", ".beads")}
	if got := beadsDirsIn(f.attached[0]); !slices.Equal(got, want) {
		t.Fatalf("argv carries BEADS_DIR entries %q; want %q", got, want)
	}
}

// TestKubectlSettlesBeadsDirRefusesUncomparableDir: a working directory the town
// cannot be compared with refuses the call, rather than the failed comparison
// being read as a directory outside the town.
func TestKubectlSettlesBeadsDirRefusesUncomparableDir(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	f := healthyKube()
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	exit, err := k.Launch(kubeBdCall(t, "relative/dir", nil))
	if exit != exitDown || err == nil {
		t.Fatalf("Launch = %d, %v; want %d and an error", exit, err, exitDown)
	}
	if !strings.Contains(err.Error(), "cannot be told which rig") {
		t.Fatalf("error %v does not name the failed comparison", err)
	}
	if len(f.attached) != 0 {
		t.Fatalf("attached %q after a refused comparison; want no call run", f.attached)
	}
}

// TestKubectlSettlesBeadsDirRefusesUnreadable: a .beads entry the stat cannot
// read refuses the call before bd runs, rather than being read as absent and
// routing the call to another rig's database.
func TestKubectlSettlesBeadsDirRefusesUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	f := healthyKube()
	var note bytes.Buffer
	k := beadsTownKube(t, f, &note, town)
	k.Stat = func(name string) (fs.FileInfo, error) {
		if name == filepath.Join(town, ".beads") {
			return nil, fs.ErrPermission
		}
		return nil, fs.ErrNotExist
	}
	exit, err := k.Launch(kubeBdCall(t, town, nil))
	if exit != exitDown || err == nil {
		t.Fatalf("Launch = %d, %v; want %d and an error", exit, err, exitDown)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("error %v does not carry the stat failure", err)
	}
	if len(f.attached) != 0 {
		t.Fatalf("attached %q after a refused walk; want no call run", f.attached)
	}
}

func TestWatchdogArgv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		tool []string
	}{
		{"plain words", []string{"gt", "attention", "-f"}},
		{"a word with a space", []string{"gt", "attention", "--since", "5 minutes"}},
		{"a word with a quote", []string{"echo", "it's"}},
		{"a word with a dollar sign", []string{"printf", "$HOME"}},
		{"a word that would substitute", []string{"echo", "$(id)"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv, err := watchdogArgv(tc.tool)
			if err != nil {
				t.Fatalf("watchdogArgv(%q) error %v; want nil", tc.tool, err)
			}
			if len(argv) != 4+len(tc.tool) {
				t.Fatalf("argv has %d words, want %d: %q", len(argv), 4+len(tc.tool), argv)
			}
			if argv[0] != "sh" || argv[1] != "-c" || argv[2] != watchdogScript || argv[3] != "sh" {
				t.Fatalf("argv head %q, want sh -c <watchdog script> sh", argv[:4])
			}
			if !slices.Equal(argv[4:], tc.tool) {
				t.Fatalf("tool words %q, want %q, one word each", argv[4:], tc.tool)
			}
		})
	}
}

func TestWatchdogArgvRefusesNoTool(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		tool []string
	}{
		{"no words", nil},
		{"an empty slice", []string{}},
		{"a blank command name", []string{""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv, err := watchdogArgv(tc.tool)
			if err == nil || argv != nil {
				t.Fatalf("watchdogArgv(%q) = %q, %v; want no argv and an error", tc.tool, argv, err)
			}
		})
	}
}
