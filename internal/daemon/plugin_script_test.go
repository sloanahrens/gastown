package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/hmsync"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/plugin"
	"github.com/steveyegge/gastown/internal/tmux"
)

func scriptPlugin(t *testing.T, name, script string) *plugin.Plugin {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	return &plugin.Plugin{
		Name:         name,
		Path:         dir,
		HasRunScript: true,
		Execution:    &plugin.Execution{Type: plugin.ExecTypeScript, Timeout: "5s"},
	}
}

// binaryPlugin is a script-type plugin with no run.sh whose [execution] block
// names a binary inside the plugin directory.
func binaryPlugin(t *testing.T, name, binary string) *plugin.Plugin {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &plugin.Plugin{
		Name:      name,
		Path:      dir,
		Execution: &plugin.Execution{Type: plugin.ExecTypeScript, Binary: binary, Timeout: "5s"},
	}
}

func TestRunsAsScript(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "s", "exit 0\n")
	if !runsAsScript(p) {
		t.Error("script plugin with run.sh must run as script")
	}
	p.HasRunScript = false
	if runsAsScript(p) {
		t.Error("script type without run.sh, binary or command must not run")
	}
	p.Execution.Binary = "bin/work"
	if !runsAsScript(p) {
		t.Error("script plugin naming a binary must run without run.sh")
	}
	p.Execution.Binary = ""
	p.Execution.Command = []string{"gt", "stale"}
	if !runsAsScript(p) {
		t.Error("script plugin naming a command must run without run.sh")
	}
	p.HasRunScript = true
	p.Execution.Type = plugin.ExecTypeAgent
	if runsAsScript(p) {
		t.Error("agent type must not run as a script")
	}
	p.Execution = nil
	if runsAsScript(p) {
		t.Error("no [execution] block must not run as a script")
	}
	if runsAsScript(nil) {
		t.Error("nil plugin")
	}
}

// A plugin.md that names [execution] command and ships no run.sh runs as a
// script: pluginProcess builds the argv directly with no shell and the plugin
// directory as its working directory, and prefers the command to a run.sh the
// plugin also ships. The test asserts the built exec.Cmd and starts no process.
func TestPluginCommandProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		shipRunScript bool
	}{
		{"command and no run.sh", false},
		{"command preferred to run.sh", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			dir := filepath.Join(town, "plugins", "cmd-plugin")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			md := "+++\nname = \"cmd-plugin\"\n[execution]\ntype = \"script\"\ncommand = [\"gt\", \"stale\", \"state/stale.json\"]\n+++\n"
			if err := os.WriteFile(filepath.Join(dir, "plugin.md"), []byte(md), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.shipRunScript {
				if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("exit 0\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			plugins, err := plugin.NewScanner(town, nil).DiscoverAll()
			if err != nil {
				t.Fatalf("DiscoverAll: %v", err)
			}
			if len(plugins) != 1 {
				t.Fatalf("discovered %d plugins, want 1", len(plugins))
			}
			p := plugins[0]
			if p.HasRunScript != tc.shipRunScript {
				t.Fatalf("HasRunScript = %v, want %v", p.HasRunScript, tc.shipRunScript)
			}
			if !runsAsScript(p) {
				t.Fatal("a plugin.md naming a command must run as a script")
			}
			cmd, err := pluginProcess(context.Background(), p)
			if err != nil {
				t.Fatalf("pluginProcess: %v", err)
			}
			wantArgs := []string{"gt", "stale", "state/stale.json"}
			if !slices.Equal(cmd.Args, wantArgs) {
				t.Errorf("argv = %q, want %q", cmd.Args, wantArgs)
			}
			if cmd.Dir != dir {
				t.Errorf("Dir = %q, want the plugin directory %q", cmd.Dir, dir)
			}
			if got := pluginTarget(p); got != "gt stale state/stale.json" {
				t.Errorf("pluginTarget() = %q, want the joined command", got)
			}
		})
	}
}

func TestScriptTimeout(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "s", "exit 0\n")
	if got := scriptTimeout(p); got != 5*time.Second {
		t.Errorf("timeout = %s, want 5s", got)
	}
	p.Execution.Timeout = "not-a-duration"
	if got := scriptTimeout(p); got != defaultScriptTimeout {
		t.Errorf("unparsable timeout -> %s, want default %s", got, defaultScriptTimeout)
	}
	p.Execution.Timeout = ""
	if got := scriptTimeout(p); got != defaultScriptTimeout {
		t.Errorf("empty timeout -> %s, want default", got)
	}
}

// scriptBash is a fakeCLI for `bash run.sh` that answers every run with reply.
func scriptBash(reply cliReply) *fakeCLI {
	return newFakeCLI(func([]string) cliReply { return reply })
}

func TestRunPluginScript_SuccessCapturesOutputAndEnv(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "ok", "exit 0\n")
	bash := scriptBash(cliReply{stdout: "hello\n"})
	res := runPluginScript(context.Background(), bash.run, scriptEnv{environ: []string{"PATH=/usr/bin"}}, p, "/town", 5*time.Second)
	if !res.ok() {
		t.Fatalf("expected success, got %+v", res)
	}
	if !strings.Contains(res.output, "hello") {
		t.Errorf("output lacks the script's stdout:\n%s", res.output)
	}
	if !strings.HasPrefix(res.status(), "exit 0") {
		t.Errorf("status = %q", res.status())
	}
	calls := bash.recorded()
	if len(calls) != 1 || calls[0].name != "bash" || !slices.Equal(calls[0].args, []string{"run.sh"}) || calls[0].dir != p.Path {
		t.Fatalf("ran %+v, want `bash run.sh` in the plugin directory", calls)
	}
	for key, want := range map[string]string{
		"PATH": "/usr/bin", "GT_ROOT": "/town", "GT_TOWN_ROOT": "/town", "GT_PLUGIN_NAME": "ok",
		"GT_PLUGIN_RUNNER": "daemon", "GT_ROLE": "daemon/plugin", "BD_ACTOR": "daemon",
	} {
		if got := calls[0].getenv(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

// A plugin that names a binary is exec'd directly: that path under the plugin
// directory, an empty argv, and no bash in between. fakeCLI (cli_fake_test.go)
// records the process the runner builds instead of running it, which is why a
// binary path that only exists in the frontmatter can report success here.
func TestRunPluginScript_ExecutesNamedBinaryWithoutAShell(t *testing.T) {
	t.Parallel()
	p := binaryPlugin(t, "go-bin", "bin/work")
	fake := newFakeCLI(nil)
	res := runPluginScript(context.Background(), fake.run, scriptEnv{environ: []string{"PATH=/usr/bin"}}, p, "/town", 5*time.Second)
	if !res.ok() {
		t.Fatalf("expected success, got %+v", res)
	}
	calls := fake.recorded()
	if len(calls) != 1 {
		t.Fatalf("ran %d processes, want 1", len(calls))
	}
	if calls[0].name != "work" || len(calls[0].args) != 0 || calls[0].dir != p.Path {
		t.Fatalf("ran %+v, want the plugin's binary with no arguments in the plugin directory", calls[0])
	}
	for key, want := range map[string]string{
		"PATH": "/usr/bin", "GT_ROOT": "/town", "GT_TOWN_ROOT": "/town", "GT_PLUGIN_NAME": "go-bin",
		"GT_PLUGIN_RUNNER": "daemon", "GT_ROLE": "daemon/plugin", "BD_ACTOR": "daemon",
	} {
		if got := calls[0].getenv(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

// The daemon runs the path BinaryPath resolves: when a build for this
// platform sits beside the plain binary, that build is the one exec'd.
func TestPluginScriptUsesBinaryPath(t *testing.T) {
	t.Parallel()
	p := binaryPlugin(t, "go-bin", "bin/work")
	want := filepath.Join(p.Path, "bin", runtime.GOOS+"-"+runtime.GOARCH, "work")
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("platform build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := newFakeCLI(nil)
	res := runPluginScript(context.Background(), fake.run, scriptEnv{}, p, "/town", 5*time.Second)
	if !res.ok() {
		t.Fatalf("expected success, got %+v", res)
	}
	calls := fake.recorded()
	if len(calls) != 1 || calls[0].path != want {
		t.Fatalf("ran %+v, want %q", calls, want)
	}
}

// pluginTarget names the binary the runner chose, so a failure escalation
// points at the per-OS build and not at the plain path the plugin.md names.
// A name BinaryPath refuses is shown as the plugin wrote it, since no path was
// run.
func TestPluginScriptTargetUsesBinaryPath(t *testing.T) {
	t.Parallel()
	p := binaryPlugin(t, "go-bin", "bin/work")
	want := filepath.Join(p.Path, "bin", runtime.GOOS+"-"+runtime.GOARCH, "work")
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("platform build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := pluginTarget(p); got != want {
		t.Errorf("pluginTarget() = %q, want the per-OS build %q", got, want)
	}

	escape := binaryPlugin(t, "escape", "../evil")
	if got, want := pluginTarget(escape), filepath.Join(escape.Path, "..", "evil"); got != want {
		t.Errorf("pluginTarget() on a refused name = %q, want the requested path %q", got, want)
	}
}

// The binary's exit code and skip marker read exactly as a script's do: the
// receipt handling belongs to the runner, not the entry point.
func TestRunPluginScript_BinaryKeepsTheScriptResultReading(t *testing.T) {
	t.Parallel()
	p := binaryPlugin(t, "go-bin", "bin/work")
	res := runPluginScript(context.Background(), scriptBash(cliReply{stderr: "boom\n", code: 7}).run, scriptEnv{}, p, "/town", 5*time.Second)
	if res.ok() || res.exitCode != 7 || !strings.Contains(res.output, "boom") {
		t.Fatalf("expected exit 7 with its output, got %+v", res)
	}

	p = binaryPlugin(t, "go-skip", "bin/work")
	res = runPluginScript(context.Background(), scriptBash(cliReply{stdout: "[plugin-result skipped]\n"}).run, scriptEnv{}, p, "/town", 5*time.Second)
	if !res.ok() || !res.skipped() {
		t.Fatalf("expected a skipped run, got %+v", res)
	}
}

// A binary path that escapes the plugin directory is refused at run time too,
// so a plugin value that never passed the scanner's parse check still cannot
// execute a program the plugin did not ship.
func TestRunPluginScript_RefusesABinaryOutsideThePluginDirectory(t *testing.T) {
	t.Parallel()
	for _, binary := range []string{"../evil", "/bin/sh", "link"} {
		p := binaryPlugin(t, "escape", binary)
		if binary == "link" {
			// A symlink inside the plugin directory is a way out the lexical
			// check cannot see; the run must resolve it and refuse.
			outside := filepath.Join(t.TempDir(), "evil")
			if err := os.WriteFile(outside, []byte("work\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(p.Path, "link")); err != nil {
				t.Fatal(err)
			}
		}
		fake := newFakeCLI(nil)
		res := runPluginScript(context.Background(), fake.run, scriptEnv{}, p, "/town", 5*time.Second)
		if res.ok() || res.err == nil {
			t.Errorf("binary %q must not run: %+v", binary, res)
		}
		if !strings.HasPrefix(res.status(), "could not run:") {
			t.Errorf("status = %q, want a run that never started", res.status())
		}
		if n := len(fake.recorded()); n != 0 {
			t.Errorf("binary %q: %d processes ran, want none", binary, n)
		}
	}
}

// A script runs outside any tmux session, so a bare `tmux` in it asks the
// default server. The daemon hands over the town socket it resolved at start;
// without it a plugin that asks tmux about an agent reads the wrong server
// (claude-l5w).
func TestRunPluginScript_ExportsTownTmuxSocket(t *testing.T) {
	t.Parallel()
	ambient := []string{"GT_TMUX_SOCKET=stale-ambient"}
	p := scriptPlugin(t, "sock", "exit 0\n")

	bash := scriptBash(cliReply{})
	runPluginScript(context.Background(), bash.run, scriptEnv{environ: ambient, tmuxSocket: "gt-town"}, p, "/town", 5*time.Second)
	if got := bash.recorded()[0].getenv("GT_TMUX_SOCKET"); got != "gt-town" {
		t.Errorf("GT_TMUX_SOCKET = %q, want the town socket", got)
	}

	bash = scriptBash(cliReply{})
	runPluginScript(context.Background(), bash.run, scriptEnv{environ: ambient}, p, "/town", 5*time.Second)
	if got := bash.recorded()[0].getenv("GT_TMUX_SOCKET"); got != "stale-ambient" {
		t.Errorf("no resolved socket should leave the ambient value alone, got %q", got)
	}
}

// daemonScriptEnv is the wiring for the pair above: the socket handed to a
// script is the one the tmux package resolved for this process, and the
// container mode is the daemon's own, not an environment read of the run's
// (gt-8txy8).
func TestDaemonScriptEnvCarriesTheResolvedSocket(t *testing.T) {
	t.Parallel()
	env := daemonScriptEnv(true)
	if got, want := env.tmuxSocket, tmux.GetDefaultSocket(); got != want {
		t.Errorf("daemonScriptEnv(true).tmuxSocket = %q, want tmux.GetDefaultSocket() %q", got, want)
	}
	if !env.inContainer {
		t.Error("daemonScriptEnv(true).inContainer = false, want the daemon's mode")
	}
	if daemonScriptEnv(false).inContainer {
		t.Error("daemonScriptEnv(false).inContainer = true, want the daemon's mode")
	}
}

// A script that ran out its timeout reports as timed out, not by its exit.
func TestRunPluginScript_TimeoutIsReportedAsTimeout(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "slow", "exit 0\n")
	// A timeout already spent: the run's context is past its deadline when
	// the script returns, as it is when a kill ends a script at its timeout.
	killed := func(*exec.Cmd) ([]byte, []byte, error) { return nil, nil, errors.New("signal: killed") }
	res := runPluginScript(context.Background(), killed, scriptEnv{}, p, "/town", -time.Second)
	if !res.timedOut || res.ok() || res.exitCode != -1 {
		t.Fatalf("expected a timeout, got %+v", res)
	}
	if !strings.HasPrefix(res.status(), "timed out") {
		t.Errorf("status = %q", res.status())
	}
}

// A run the daemon's own shutdown canceled is aborted, not failed: the
// process-group kill at shutdown ends it with no exit code of its own, and
// reading that as the script's verdict recorded a failure and escalated it
// every time the daemon stopped mid-run (gt-7uyfc).
func TestRunPluginScript_DaemonShutdownAbortsTheRun(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "x", "exit 0\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the daemon stopped
	killed := func(*exec.Cmd) ([]byte, []byte, error) { return nil, nil, errors.New("signal: killed") }
	res := runPluginScript(ctx, killed, scriptEnv{}, p, "/town", 5*time.Second)
	if !res.aborted || res.ok() {
		t.Fatalf("expected an aborted run, got %+v", res)
	}
	if !strings.HasPrefix(res.status(), "aborted") {
		t.Errorf("status = %q, want an aborted run", res.status())
	}
}

// The abort verdict is the daemon's cancel alone. The runPluginScript timeout
// above still reports a timeout, and a script that finished on its own exit
// code keeps it however the run ended — the cancel landing in the same
// instant does not rewrite a real result (gt-7uyfc).
func TestRunPluginScript_AbortOnlyForTheDaemonsOwnCancel(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "x", "exit 0\n")

	// Past its own deadline: a timeout, as before.
	killed := func(*exec.Cmd) ([]byte, []byte, error) { return nil, nil, errors.New("signal: killed") }
	if res := runPluginScript(context.Background(), killed, scriptEnv{}, p, "/town", -time.Second); res.aborted || !res.timedOut {
		t.Fatalf("a spent deadline must stay a timeout, got %+v", res)
	}

	// Canceled while the script was finishing on its own: the result stands.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bash := scriptBash(cliReply{stdout: "did the work\n"})
	if res := runPluginScript(ctx, bash.run, scriptEnv{}, p, "/town", 5*time.Second); res.aborted || !res.ok() {
		t.Fatalf("a clean exit keeps its result, got %+v", res)
	}
}

func TestRunPluginScript_FailureExitCode(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "bad", "exit 3\n")
	bash := scriptBash(cliReply{stderr: "boom\n", code: 3})
	res := runPluginScript(context.Background(), bash.run, scriptEnv{}, p, "/town", 5*time.Second)
	if res.ok() || res.exitCode != 3 || res.timedOut {
		t.Fatalf("expected exit 3, got %+v", res)
	}
	if !strings.Contains(res.output, "boom") || !strings.HasPrefix(res.status(), "exit 3") {
		t.Errorf("output/status: %q / %q", res.output, res.status())
	}
}

// gatedDeadline is a context whose deadline passes when the test says so:
// Done closes and Err reports context.DeadlineExceeded, which is what a
// context derived from it (runPluginScript's own timeout) reports too.
type gatedDeadline struct {
	context.Context
	once     sync.Once
	done     chan struct{}
	deadline time.Time // what Deadline reports; zero reports none
}

func (g *gatedDeadline) Deadline() (time.Time, bool) { return g.deadline, !g.deadline.IsZero() }

func newGatedDeadline() *gatedDeadline {
	return &gatedDeadline{Context: context.Background(), done: make(chan struct{})}
}

func (g *gatedDeadline) expire()               { g.once.Do(func() { close(g.done) }) }
func (g *gatedDeadline) Done() <-chan struct{} { return g.done }
func (g *gatedDeadline) Err() error {
	select {
	case <-g.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestTail(t *testing.T) {
	t.Parallel()
	s := strings.Repeat("line\n", 100)
	got := tail(s, 30)
	if !strings.HasPrefix(got, "[... ") || !strings.HasSuffix(got, "line\n") || len(got) > 80 {
		t.Errorf("tail = %q", got)
	}
	if tail("short", 30) != "short" {
		t.Error("short input must be returned whole")
	}
}

// completeScriptRun: success records success and reports the good run;
// failure records failure AND escalates; a record error never suppresses
// the escalation.
func TestCompleteScriptRun(t *testing.T) {
	t.Parallel()
	p := &plugin.Plugin{Name: "x", RigName: "gastown", Path: "/p"}
	var recs []plugin.PluginRunRecord
	escalated, good := 0, 0
	hooks := scriptRunHooks{
		record:    func(r plugin.PluginRunRecord) error { recs = append(recs, r); return nil },
		onFailure: func(*plugin.Plugin, scriptResult) { escalated++ },
		onSuccess: func(*plugin.Plugin) { good++ },
		logf:      func(string, ...any) {},
	}
	completeScriptRun(p, scriptResult{exitCode: 0, output: "fine"}, hooks)
	if len(recs) != 1 || recs[0].Result != plugin.ResultSuccess || escalated != 0 || good != 1 {
		t.Fatalf("success: recs=%+v escalated=%d good=%d", recs, escalated, good)
	}
	if recs[0].RigName != "gastown" || !strings.Contains(recs[0].Title, "(script)") || !strings.Contains(recs[0].Body, "fine") {
		t.Errorf("record fields: %+v", recs[0])
	}
	completeScriptRun(p, scriptResult{exitCode: 2, output: "boom"}, hooks)
	if len(recs) != 2 || recs[1].Result != plugin.ResultFailure || escalated != 1 {
		t.Fatalf("failure: recs=%d last=%+v escalated=%d", len(recs), recs[len(recs)-1], escalated)
	}
	hooks.record = func(plugin.PluginRunRecord) error { return errors.New("bd down") }
	completeScriptRun(p, scriptResult{timedOut: true, exitCode: -1}, hooks)
	if escalated != 2 {
		t.Error("a failed record must not suppress the failure escalation")
	}
	if good != 1 {
		t.Errorf("failures must not report a good run: good=%d", good)
	}
}

// A run that exits 0 but prints the skip marker records a skipped receipt:
// the plugin ran, found nothing to do, and the history should say so instead
// of a green check (gt-chqi is the bug class where these no-ops serialized
// as success). Skipped is not a failure: nothing is escalated, but a record
// IS written — that is what satisfies the cooldown gate.
func TestCompleteScriptRun_SkippedRecordsSkippedNoEscalation(t *testing.T) {
	t.Parallel()
	p := &plugin.Plugin{Name: "x", RigName: "gastown", Path: "/p"}
	var recs []plugin.PluginRunRecord
	escalated := 0
	hooks := scriptRunHooks{
		record:    func(r plugin.PluginRunRecord) error { recs = append(recs, r); return nil },
		onFailure: func(*plugin.Plugin, scriptResult) { escalated++ },
		logf:      func(string, ...any) {},
	}
	completeScriptRun(p, scriptResult{exitCode: 0, output: "nothing to do\n[plugin-result skipped]\n"}, hooks)
	if len(recs) != 1 || recs[0].Result != plugin.ResultSkipped || escalated != 0 {
		t.Fatalf("skipped: recs=%+v escalated=%d", recs, escalated)
	}
	// A plain exit 0 with no marker is a success: the marker is the only
	// thing that makes the receipt say "did nothing".
	completeScriptRun(p, scriptResult{exitCode: 0, output: "did the work"}, hooks)
	if len(recs) != 2 || recs[1].Result != plugin.ResultSuccess || escalated != 0 {
		t.Fatalf("unmarked exit 0 must be success: recs=%+v escalated=%d", recs, escalated)
	}
	// A marker on a FAILED run says nothing — exit code 2 is a failure
	// either way, and the marker must not demote it.
	completeScriptRun(p, scriptResult{exitCode: 2, output: "boom [plugin-result skipped]"}, hooks)
	if len(recs) != 3 || recs[2].Result != plugin.ResultFailure || escalated != 1 {
		t.Fatalf("marker on a failed run must still be a failure: recs=%+v escalated=%d", recs, escalated)
	}
}

// A deferral (exit 3) writes no record and escalates nothing. The record is
// what satisfies a cooldown gate, so writing one for a run that accomplished
// nothing is what starves a plugin whose window opens and closes on its own
// (gt-oqbw) — and a deferral is not a failure, so there is nothing to
// escalate either.
func TestCompleteScriptRun_DeferralWritesNothing(t *testing.T) {
	t.Parallel()
	p := &plugin.Plugin{Name: "x", RigName: "gastown", Path: "/p", Execution: &plugin.Execution{AllowDeferredExit: true}}
	recs := 0
	escalated := 0
	var logs []string
	hooks := scriptRunHooks{
		record:    func(plugin.PluginRunRecord) error { recs++; return nil },
		onFailure: func(*plugin.Plugin, scriptResult) { escalated++ },
		logf:      func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	}
	completeScriptRun(p, scriptResult{exitCode: scriptExitDeferred, output: "gate busy"}, hooks)
	if recs != 0 {
		t.Errorf("a deferral must write no run record (wrote %d)", recs)
	}
	if escalated != 0 {
		t.Error("a deferral must not escalate")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "deferred") || !strings.Contains(logs[0], "next heartbeat") {
		t.Errorf("deferral must be logged as a retry: %v", logs)
	}

	// The exit code only means deferral on its own: the same code with a
	// timeout, or with the process never starting, is an ordinary failure.
	for _, res := range []scriptResult{
		{exitCode: scriptExitDeferred, timedOut: true},
		{exitCode: scriptExitDeferred, err: errors.New("no such file")},
	} {
		completeScriptRun(p, res, hooks)
	}
	if recs != 2 || escalated != 2 {
		t.Errorf("timed-out/never-started runs must be recorded as failures: recs=%d escalated=%d", recs, escalated)
	}
}

// A run aborted by the daemon's shutdown writes no record and escalates
// nothing: its kill was the daemon's own, so a failure receipt would spend
// the plugin's cooldown and a failure escalation would report the shutdown as
// the plugin's fault (gt-7uyfc). It is not a deferral either — nothing was
// accomplished and nothing is retried.
func TestCompleteScriptRun_AbortedWritesNothing(t *testing.T) {
	t.Parallel()
	p := &plugin.Plugin{Name: "x", RigName: "gastown", Path: "/p", Execution: &plugin.Execution{AllowDeferredExit: true}}
	recs := 0
	escalated, good := 0, 0
	var logs []string
	hooks := scriptRunHooks{
		record:    func(plugin.PluginRunRecord) error { recs++; return nil },
		onFailure: func(*plugin.Plugin, scriptResult) { escalated++ },
		onSuccess: func(*plugin.Plugin) { good++ },
		logf:      func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	}
	for _, res := range []scriptResult{
		{aborted: true, exitCode: -1, err: errors.New("signal: killed")},
		// An abort whose kill was read as the deferred exit code: still no
		// retry, because the daemon ended the run rather than the script.
		{aborted: true, exitCode: scriptExitDeferred},
	} {
		completeScriptRun(p, res, hooks)
	}
	if recs != 0 {
		t.Errorf("an aborted run must write no run record (wrote %d)", recs)
	}
	if escalated != 0 || good != 0 {
		t.Errorf("an aborted run must neither escalate nor report a good run: escalated=%d good=%d", escalated, good)
	}
	if len(logs) != 2 || !strings.Contains(logs[0], "aborted") || !strings.Contains(logs[0], "shutting down") {
		t.Errorf("aborts must be logged as the daemon's own: %v", logs)
	}
}

// Exit 3 only means deferral for a plugin whose plugin.md opts in with
// [execution] allow_deferred_exit = true. Without the opt-in — the default,
// and every script plugin except rebuild-gt at the time of writing — exit 3
// is an ordinary failure: recorded and escalated like any other
// nonzero exit. This is what keeps one plugin's private exit-code contract
// from silently swallowing a real failure in an unrelated plugin that
// happens to exit 3 (gt-oqbw).
func TestCompleteScriptRun_DeferralRequiresOptIn(t *testing.T) {
	t.Parallel()
	p := &plugin.Plugin{Name: "x", RigName: "gastown", Path: "/p"}
	var recs []plugin.PluginRunRecord
	escalated := 0
	hooks := scriptRunHooks{
		record:    func(r plugin.PluginRunRecord) error { recs = append(recs, r); return nil },
		onFailure: func(*plugin.Plugin, scriptResult) { escalated++ },
		logf:      func(string, ...any) {},
	}
	completeScriptRun(p, scriptResult{exitCode: scriptExitDeferred, output: "boom"}, hooks)
	if len(recs) != 1 || recs[0].Result != plugin.ResultFailure || escalated != 1 {
		t.Fatalf("exit 3 without opt-in must be an ordinary failure: recs=%+v escalated=%d", recs, escalated)
	}

	p.Execution = &plugin.Execution{AllowDeferredExit: false}
	completeScriptRun(p, scriptResult{exitCode: scriptExitDeferred, output: "boom"}, hooks)
	if len(recs) != 2 || recs[1].Result != plugin.ResultFailure || escalated != 2 {
		t.Fatalf("exit 3 with allow_deferred_exit=false must still be an ordinary failure: recs=%+v escalated=%d", recs, escalated)
	}
}

// Every finished run — success, failure, skipped, deferred or aborted — calls
// the census hook once, with the plugin's name, after the run's other hooks.
// The deferred run and the aborted run are the branches that matter: both
// return before the recording code, so only a call deferred at entry reaches
// them. A nil hook is allowed, since nothing sets the field until the daemon
// wires its logger to it.
func TestScriptCensusHook(t *testing.T) {
	t.Parallel()
	p := &plugin.Plugin{Name: "x", RigName: "gastown", Path: "/p", Execution: &plugin.Execution{AllowDeferredExit: true}}
	var cited []string
	last, ranAfter := "", ""
	hooks := scriptRunHooks{
		record:    func(plugin.PluginRunRecord) error { last = "record"; return nil },
		onFailure: func(*plugin.Plugin, scriptResult) { last = "failure" },
		onSuccess: func(*plugin.Plugin) { last = "success" },
		logf:      func(string, ...any) { last = "log" },
		census: func(name string) {
			cited = append(cited, name)
			ranAfter = last
		},
	}
	for _, c := range []struct {
		outcome string
		res     scriptResult
		before  string // the last hook that ran before census
	}{
		{"success", scriptResult{exitCode: 0, output: "fine"}, "success"},
		{"failure", scriptResult{exitCode: 2, output: "boom"}, "failure"},
		{"skipped", scriptResult{exitCode: 0, output: "[plugin-result skipped]"}, "success"},
		{"deferred", scriptResult{exitCode: scriptExitDeferred}, "log"},
		{"aborted", scriptResult{aborted: true, exitCode: -1, err: errors.New("signal: killed")}, "log"},
	} {
		cited, last, ranAfter = nil, "", ""
		completeScriptRun(p, c.res, hooks)
		if !slices.Equal(cited, []string{"x"}) {
			t.Errorf("%s: census calls = %v, want exactly [x]", c.outcome, cited)
		}
		if ranAfter != c.before {
			t.Errorf("%s: census ran after %q, want after the other hooks (%q)", c.outcome, ranAfter, c.before)
		}
	}

	hooks.census = nil
	cited, last = nil, ""
	completeScriptRun(p, scriptResult{exitCode: 0, output: "fine"}, hooks)
	if len(cited) != 0 {
		t.Errorf("nil census hook was called: %v", cited)
	}
	if last != "success" {
		t.Errorf("a nil census hook must not disturb the run's other hooks: last=%q", last)
	}
}

// fakeRecorder is a runRecorder. It guards its records with a mutex: the
// daemon calls it from the script's goroutine while the test reads it.
type fakeRecorder struct {
	mu   sync.Mutex
	recs []plugin.PluginRunRecord
}

func (r *fakeRecorder) RecordRun(rec plugin.PluginRunRecord) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return "hq-run", nil
}

func (r *fakeRecorder) records() []plugin.PluginRunRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]plugin.PluginRunRecord(nil), r.recs...)
}

// End to end through the daemon: a failing script plugin is recorded as a
// failure and escalated under its own fingerprint with the exit status and
// output; its next good run closes that escalation; a plugin that never
// failed escalates and clears nothing (gt-ckunw).
func TestStartScriptPlugin_FailureEscalatesAndRecoveryClears(t *testing.T) {
	t.Parallel()
	rec := &fakeRecorder{}
	logs := &lockedBuffer{}
	release := make(chan struct{})
	failing := true
	var mu sync.Mutex
	bash := newFakeCLIFor(func(c cliCall) cliReply {
		switch filepath.Base(c.dir) {
		case "flaky":
			mu.Lock()
			defer mu.Unlock()
			if failing {
				return cliReply{stderr: "the disk is full\n", code: 7}
			}
		case "slow":
			<-release
		}
		return cliReply{}
	})
	notes := notifyfake.New()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(logs, "", 0), ctx: context.Background(), execCmd: bash.run, notifier: notes}

	flaky := scriptPlugin(t, "flaky", "exit 7\n")
	d.startScriptPlugin(flaky, rec)
	d.scripts.wait()
	if recs := rec.records(); recs[0].Result != plugin.ResultFailure {
		t.Errorf("record = %+v", recs[0])
	}
	esc := notes.Escalations()
	if len(esc) != 1 {
		t.Fatalf("escalations = %+v, want one", esc)
	}
	if e := esc[0].Escalation; e.Fingerprint != pluginFailureAlertKey("flaky") ||
		!strings.Contains(e.Reason, "exit 7") || !strings.Contains(e.Reason, "the disk is full") {
		t.Errorf("failure escalation: %+v", e)
	}
	if !strings.Contains(logs.String(), "script plugin flaky FAILED (exit 7") {
		t.Errorf("failure not logged:\n%s", logs.String())
	}
	if _, err := os.Stat(scriptLogPath(d.config.TownRoot, "flaky")); err != nil {
		t.Errorf("run log not written: %v", err)
	}

	mu.Lock()
	failing = false
	mu.Unlock()
	d.startScriptPlugin(flaky, rec)
	d.scripts.wait()
	clears := notes.Clears()
	if len(clears) != 1 || !slices.Equal(clears[0].Fingerprints, []string{pluginFailureAlertKey("flaky")}) {
		t.Errorf("recovery must clear the plugin's escalation: %+v", clears)
	}
	if open := notes.OpenEscalations(pluginFailureAlertKey("flaky")); len(open) != 0 {
		t.Errorf("escalation still open after recovery: %+v", open)
	}

	good := scriptPlugin(t, "passing", "exit 0\n")
	d.startScriptPlugin(good, rec)
	d.scripts.wait()
	if recs := rec.records(); recs[2].Result != plugin.ResultSuccess || len(notes.Escalations()) != 1 || len(notes.Clears()) != 1 {
		t.Errorf("a plugin that never failed must not escalate or clear: recs=%+v calls=%+v", recs, notes.Calls())
	}

	// A second start while the first still runs is a no-op. The script holds
	// until the test releases it, so the second start certainly overlaps.
	slow := scriptPlugin(t, "slow", "exit 0\n")
	d.startScriptPlugin(slow, rec)
	d.startScriptPlugin(slow, rec)
	if !strings.Contains(logs.String(), "script plugin slow still running, skipping") {
		t.Errorf("the overlapping start was not refused:\n%s", logs.String())
	}
	close(release)
	d.scripts.wait()
	if names := d.scripts.inFlight(); len(names) != 0 {
		t.Errorf("script plugins still marked running after they finished: %v", names)
	}
	if n := len(rec.records()); n != 4 {
		t.Errorf("in-flight guard failed: %d records for two overlapping starts, want 4", n)
	}
}

// The hm-sync plugin's run is the only sync, so the daemon reads hm status
// after each of its runs, failed or not. Any other plugin's run reads no
// status (gt-teo3n1).
func TestStartScriptPlugin_HMSyncRunChecksHealth(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		plugin string
		code   int
		reads  int
		raised []string
	}{
		{name: "hm-sync success", plugin: hmSyncPlugin, code: 0, reads: 1, raised: []string{hmsync.AlertKey}},
		{name: "hm-sync failure", plugin: hmSyncPlugin, code: 7, reads: 1, raised: []string{hmsync.AlertKey}},
		{name: "other plugin success", plugin: "passing", code: 0},
		{name: "other plugin failure", plugin: "flaky", code: 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bash := newFakeCLIFor(func(cliCall) cliReply { return cliReply{code: tt.code} })
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&lockedBuffer{}, "", 0), ctx: context.Background(), execCmd: bash.run, notifier: notifyfake.New()}
			var reads int
			var raised []string
			d.hmSync.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
				if len(args) != 2 || args[0] != hmSyncStatusArg || args[1] != hmSyncStatusJSON {
					t.Errorf("ran %s %v: the health check may only read the status", name, args)
				}
				reads++
				return []byte(hmSyncHealthStale), errors.New("exit status 1")
			}
			d.hmSyncAlerts.raise = func(key, _, _ string) error {
				raised = append(raised, key)
				return nil
			}
			d.hmSyncAlerts.clearFn = func(string, ...string) error { return nil }

			d.startScriptPlugin(scriptPlugin(t, tt.plugin, fmt.Sprintf("exit %d\n", tt.code)), &fakeRecorder{})
			d.scripts.wait()
			if reads != tt.reads {
				t.Errorf("read hm status %d times, want %d", reads, tt.reads)
			}
			if !slices.Equal(raised, tt.raised) {
				t.Errorf("raised %v, want %v", raised, tt.raised)
			}
		})
	}
}

// TestPluginLastRun pins gt-s5sly2: a script plugin run that finishes with a
// result records its completion time under the plugin's name in
// patrol_last_run.json; an aborted or deferred run leaves no entry.
func TestPluginLastRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		reply         cliReply
		aborted       bool
		allowDeferred bool
		recorded      bool
	}{
		{"PluginLastRun success", cliReply{stdout: "did the work\n"}, false, false, true},
		{"PluginLastRun skipped", cliReply{stdout: scriptSkippedMarker + "\n"}, false, false, true},
		{"PluginLastRun failure", cliReply{stderr: "boom\n", code: 7}, false, false, true},
		{"PluginLastRun aborted", cliReply{startErr: errors.New("signal: killed")}, true, false, false},
		{"PluginLastRun deferred", cliReply{code: scriptExitDeferred}, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bash := scriptBash(tc.reply)
			d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(&lockedBuffer{}, "", 0),
				ctx: context.Background(), execCmd: bash.run, notifier: notifyfake.New(),
				clock: clockwork.NewFakeClockAt(now)}
			if tc.aborted {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				d.ctx = ctx
			}
			p := scriptPlugin(t, "job-run", "exit 0\n")
			p.Execution.AllowDeferredExit = tc.allowDeferred
			d.startScriptPlugin(p, &fakeRecorder{})
			d.scripts.wait()
			runs, err := ReadPatrolLastRuns(d.config.TownRoot)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			got, ok := runs["job-run"]
			if tc.recorded && (!ok || !got.Equal(now)) {
				t.Errorf("last run = %v (present %v), want %v", got, ok, now)
			}
			if !tc.recorded && ok {
				t.Errorf("recorded a last run at %v; the run produced no result", got)
			}
		})
	}
}

// TestPluginRunLedger pins gt-btsyia: a finished script plugin run appends a
// job-ledger row named for the plugin with its outcome, start and end times
// and no next due; a deferral appends none, and a ledger error is logged while
// the run's other hooks still run.
func TestPluginRunLedger(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 16, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, outcome       string
		reply               cliReply
		deferred, badLedger bool
	}{
		{"PluginRunLedger ok", "ok", cliReply{stdout: "did the work\n"}, false, false},
		{"PluginRunLedger skipped", "ok", cliReply{stdout: scriptSkippedMarker + "\n"}, false, false},
		{"PluginRunLedger failed", "failed", cliReply{stderr: "boom\n", code: 7}, false, false},
		{"PluginRunLedger deferred", "", cliReply{code: scriptExitDeferred}, true, false},
		{"PluginRunLedger ledger error", "", cliReply{stderr: "boom\n", code: 7}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tc.badLedger {
				jobs := filepath.Join(town, ".runtime", "jobs")
				if err := os.MkdirAll(filepath.Dir(jobs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(jobs, []byte("not a directory\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			logs, rec, notes := &lockedBuffer{}, &fakeRecorder{}, notifyfake.New()
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(logs, "", 0),
				ctx: context.Background(), execCmd: scriptBash(tc.reply).run,
				notifier: notes, clock: clockwork.NewFakeClockAt(now)}
			p := scriptPlugin(t, "job-run", "exit 0\n")
			p.Execution.AllowDeferredExit = tc.deferred
			d.startScriptPlugin(p, rec)
			d.scripts.wait()
			if tc.badLedger {
				if len(rec.records()) != 1 || len(notes.Escalations()) != 1 || !strings.Contains(logs.String(), "job ledger") {
					t.Errorf("ledger error: records=%+v escalations=%+v log=%s", rec.records(), notes.Escalations(), logs.String())
				}
				return
			}
			ledger, err := jobledger.NewLedger(town)
			if err != nil {
				t.Fatal(err)
			}
			runs, err := ledger.Tail("job-run", 10)
			if err != nil {
				t.Fatal(err)
			}
			if tc.outcome == "" {
				if len(runs) != 0 {
					t.Fatalf("deferred run appended %+v", runs)
				}
				return
			}
			if len(runs) != 1 {
				t.Fatalf("ledger runs = %+v, want one", runs)
			}
			got := runs[0]
			if got.Job != "job-run" || got.Outcome != tc.outcome || got.NextDue != nil ||
				!got.StartedAt.Equal(now) || !got.EndedAt.Equal(now) {
				t.Errorf("run = %+v, want job job-run outcome %q, no next due, times %v", got, tc.outcome, now)
			}
		})
	}
}

// TestScriptRunnerWaitNilIsSafe: the daemon creates the runner lazily
// (scriptsOnce), so a scan that starts no script plugin leaves it nil.
func TestScriptRunnerWaitNilIsSafe(t *testing.T) {
	t.Parallel()
	var r *scriptRunner
	r.wait()
}

// A panic in the plugin_script pass ends that pass, not the daemon: it is
// recorded as patrol:plugin_script and the plugin's running slot is freed, so
// the next heartbeat can start it again (gt-vt44w0). The seam is execCmd,
// which panics before any process starts.
func TestPatrolGuardPluginScriptSurvivesAPanic(t *testing.T) {
	t.Parallel()
	p := scriptPlugin(t, "panicky", "exit 0\n")
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(logs, "", 0), ctx: context.Background(),
			execCmd: func(*exec.Cmd) ([]byte, []byte, error) { panic("plugin boom") }}
		d.startScriptPlugin(p, &fakeRecorder{})
		synctest.Wait()

		if names := d.scripts.inFlight(); len(names) != 0 {
			t.Errorf("%s: plugins still marked running after the panic: %v", t.Name(), names)
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:plugin_script" || recs[0].value != "plugin boom" {
			t.Errorf("%s: records = %+v, want one patrol:plugin_script record holding the panic", t.Name(), recs)
		}
	})
}
