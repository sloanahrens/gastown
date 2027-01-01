package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/townreboot"
)

// rebootFailingWriter is an output that cannot be written.
type rebootFailingWriter struct{}

func (rebootFailingWriter) Write([]byte) (int, error) { return 0, errors.New("pipe closed") }

func rebootCheckNames(checks []townreboot.Check) []string {
	var names []string
	for _, c := range checks {
		names = append(names, c.Name)
	}
	return names
}

// fakeRebootEnv is the reboot-check's environment with a town directory, an empty settings
// lookup and a runner that is never called (the checks are replaced).
func fakeRebootEnv(t *testing.T, out *bytes.Buffer, checks []townreboot.Check) townRebootCheckEnv {
	t.Helper()
	town := t.TempDir()
	return townRebootCheckEnv{
		town:   func() (string, error) { return town, nil },
		getenv: func(string) string { return "" },
		checks: func(townreboot.Runner, string) []townreboot.Check { return checks },
		out:    out,
		kube:   townRebootCheckDefaultContext,
		run:    rebootExecRunner,
	}
}

// TestTownRebootCheckOK: an all-OK list prints one line per check and the boot-noise note, and
// the command returns nil.
func TestTownRebootCheckOK(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	ok := func(name string) townreboot.Check {
		return townreboot.Check{Name: name, Run: func(context.Context) townreboot.Result { return townreboot.Result{OK: true, Detail: "fine"} }}
	}
	env := fakeRebootEnv(t, &out, []townreboot.Check{ok("1 docker"), ok("2 cluster")})

	err := runTownRebootCheck(context.Background(), env)

	if err != nil {
		t.Fatalf("runTownRebootCheck = %v, want nil", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ok   1 docker") || !strings.HasPrefix(lines[1], "ok   2 cluster") || !strings.HasPrefix(lines[2], "note:") {
		t.Errorf("output = %q, want one line per check and the note", out.String())
	}
}

// TestTownRebootCheckFails: a failing row is printed with its repair, and the command returns the
// exit-1 error naming the one failed check.
func TestTownRebootCheckFails(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	env := fakeRebootEnv(t, &out, []townreboot.Check{rebootFailingCheck("3 vms")})

	err := runTownRebootCheck(context.Background(), env)

	var exit *ExitCodeError
	if !errors.As(err, &exit) || exit.Code != 1 || !strings.Contains(err.Error(), "1 of 1 checks failed") {
		t.Errorf("runTownRebootCheck = %v, want an exit-1 error naming 1 of 1 checks failed", err)
	}
	if !strings.Contains(out.String(), "FAIL 3 vms: colima is stopped (fix: gt town vms start)") {
		t.Errorf("output = %q, want the failing row with its repair", out.String())
	}
}

// TestTownRebootCheckErrors: a town that cannot be found, a settings error and an output that
// cannot be written are each an error naming their cause, and no check runs before the first two.
func TestTownRebootCheckErrors(t *testing.T) {
	t.Parallel()
	ran := false
	spy := townreboot.Check{Name: "x", Run: func(context.Context) townreboot.Result { ran = true; return townreboot.Result{OK: true} }}
	for _, tc := range []struct {
		name    string
		edit    func(env *townRebootCheckEnv)
		wantErr string
	}{
		{"no town", func(env *townRebootCheckEnv) {
			env.town = func() (string, error) { return "", errors.New("not in a town") }
		}, "not in a town"},
		{"a settings error", func(env *townRebootCheckEnv) {
			env.getenv = func(k string) string {
				if k == "POLECAT_IMAGE_STALE_MINUTES" {
					return "soon"
				}
				return ""
			}
		}, "POLECAT_IMAGE_STALE_MINUTES"},
		{"an output that cannot be written", func(env *townRebootCheckEnv) { env.out = rebootFailingWriter{} }, "pipe closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran = false
			env := fakeRebootEnv(t, &bytes.Buffer{}, []townreboot.Check{spy})
			tc.edit(&env)

			err := runTownRebootCheck(context.Background(), env)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("runTownRebootCheck = %v, want an error containing %q", err, tc.wantErr)
			}
			if ran && tc.name != "an output that cannot be written" {
				t.Errorf("a check ran before the failure")
			}
		})
	}
}

// TestTownRebootCheckListOrder: the host's list is the doc's five lists in order: the host's VM
// checks, the network's, the cluster's, the image gateway's and the sandbox gateway's, then the
// dead-range reject rows, and the gt-native staleness row last, built over one runner and the registry base.
func TestTownRebootCheckListOrder(t *testing.T) {
	t.Parallel()
	var run townreboot.Runner = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
	base := config.ImageRegistryBase("")

	got := rebootCheckNames(hostRebootChecks(run, base))

	want := slices.Concat(
		rebootCheckNames(townreboot.HostChecks(run)),
		rebootCheckNames(townreboot.NetworkChecks(run)),
		rebootCheckNames(townreboot.ClusterChecks(run)),
		rebootCheckNames(townreboot.ImageGatewayChecks(run, base)),
		[]string{townreboot.SandboxGatewayCheck(run).Name, "10b reject rules gt-sbx", "10c reject rules gt-control", "11 native gt"},
	)
	if !slices.Equal(got, want) || len(got) == 0 {
		t.Errorf("checks = %v, want %v", got, want)
	}
}

// TestTownRebootCheckIsRegistered: the command is `gt town reboot-check` and takes no arguments.
func TestTownRebootCheckIsRegistered(t *testing.T) {
	t.Parallel()
	cmd := lookupCommand(townCmd, []string{"reboot-check"})
	if cmd == nil {
		t.Fatal("gt town has no reboot-check command")
	}
	if cmd != townRebootCheckCmd {
		t.Fatalf("townCmd reboot-check resolves to %q; want the reboot-check command", cmd.Name())
	}
	if err := cmd.Args(cmd, []string{"extra"}); err == nil {
		t.Error("reboot-check accepted an argument, want none")
	}
	if got, err := cmd.Flags().GetString("context"); err != nil || got != "gt-deployer-ops" {
		t.Errorf("--context default = %q, %v; want gt-deployer-ops", got, err)
	}
	if help := cmd.Flags().Lookup("context").Usage; !strings.Contains(help, "KUBECONFIG") || !strings.Contains(help, "ops kubeconfig") {
		t.Errorf("--context help = %q, want the ops kubeconfig used when KUBECONFIG is unset", help)
	}
}

// TestTownRebootCheckPassesTheRegistryBase: the registry the image-gateway checks read is the
// town's POLECAT_IMAGE_REGISTRY setting through config.ImageRegistryBase, handed to the check
// lists with the runner.
func TestTownRebootCheckPassesTheRegistryBase(t *testing.T) {
	t.Parallel()
	var got string
	var sawRunner bool
	env := fakeRebootEnv(t, &bytes.Buffer{}, nil)
	env.getenv = func(k string) string {
		if k == "POLECAT_IMAGE_REGISTRY" {
			return "registry.example:5000"
		}
		return ""
	}
	env.checks = func(run townreboot.Runner, base string) []townreboot.Check {
		got, sawRunner = base, run != nil
		return nil
	}

	if err := runTownRebootCheck(context.Background(), env); err != nil {
		t.Fatalf("runTownRebootCheck = %v", err)
	}

	if want := config.ImageRegistryBase("registry.example:5000"); got != want || want == "" {
		t.Errorf("registry base = %q, want %q", got, want)
	}
	if !sawRunner {
		t.Error("the check lists were built with no runner")
	}
}

// TestTownRebootCheckInPod: in a pod the command refuses before it builds the runner, names the
// reason and starts no check.
func TestTownRebootCheckInPod(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	ran := false
	env := fakeRebootEnv(t, &out, []townreboot.Check{{Name: "x", Run: func(context.Context) townreboot.Result {
		ran = true
		return townreboot.Result{OK: true}
	}}})
	built := false
	env.checks = func(townreboot.Runner, string) []townreboot.Check {
		built = true
		return nil
	}
	env.getenv = func(key string) string {
		if key == podEnv {
			return "10.0.0.1"
		}
		return ""
	}

	err := runTownRebootCheck(context.Background(), env)

	if err == nil || !strings.Contains(err.Error(), podEnv) {
		t.Fatalf("reboot-check in a pod = %v, want a refusal naming %s", err, podEnv)
	}
	if built {
		t.Error("the check lists were built in a pod, want no runner")
	}
	if ran {
		t.Error("a check ran in a pod, want none")
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none from a run that never started", out.String())
	}
}

// rebootOKCheck is a check whose row is OK.
func rebootOKCheck(name string) townreboot.Check {
	return townreboot.Check{Name: name, Run: func(context.Context) townreboot.Result { return townreboot.Result{OK: true, Detail: "fine"} }}
}

// rebootFailingCheck is a check whose row is not OK, with the repair the row carries.
func rebootFailingCheck(name string) townreboot.Check {
	return townreboot.Check{Name: name, Run: func(context.Context) townreboot.Result {
		return townreboot.Result{Detail: "colima is stopped", Fix: "gt town vms start"}
	}}
}

// rebootJSONRows decodes the --json output as the array of rows a script reads.
func rebootJSONRows(t *testing.T, out string) []townreboot.Row {
	t.Helper()
	var rows []townreboot.Row
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("output %q is not a JSON array of rows: %v", out, err)
	}
	return rows
}

// rebootTextOK reads the status column of the text output: true for "ok  ", false for "FAIL".
func rebootTextOK(t *testing.T, text string) []bool {
	t.Helper()
	var oks []bool
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		switch {
		case strings.HasPrefix(line, "note:"):
		case strings.HasPrefix(line, "ok   "):
			oks = append(oks, true)
		case strings.HasPrefix(line, "FAIL "):
			oks = append(oks, false)
		default:
			t.Fatalf("text line %q has no status column", line)
		}
	}
	return oks
}

// TestTownRebootCheckJSONRows: --json prints one array with a row per check, named as the text
// run names them, and the same ok values as the text run.
func TestTownRebootCheckJSONRows(t *testing.T) {
	t.Parallel()
	checks := func() []townreboot.Check {
		return []townreboot.Check{rebootOKCheck("1 docker"), rebootFailingCheck("2 cluster")}
	}
	var textOut, jsonOut bytes.Buffer
	var textExit, exit *ExitCodeError
	if err := runTownRebootCheck(context.Background(), fakeRebootEnv(t, &textOut, checks())); !errors.As(err, &textExit) {
		t.Fatalf("text run = %v, want the exit-1 error for the failing row", err)
	}
	jsonEnv := fakeRebootEnv(t, &jsonOut, checks())
	jsonEnv.asJSON = true

	err := runTownRebootCheck(context.Background(), jsonEnv)

	if !errors.As(err, &exit) {
		t.Fatalf("json run = %v, want the exit-1 error for the failing row", err)
	}
	rows := rebootJSONRows(t, jsonOut.String())
	var gotNames []string
	var gotOK []bool
	for _, r := range rows {
		gotNames = append(gotNames, r.Name)
		gotOK = append(gotOK, r.OK)
	}
	if want := []string{"1 docker", "2 cluster"}; !slices.Equal(gotNames, want) {
		t.Errorf("row names = %v, want %v", gotNames, want)
	}
	if want := rebootTextOK(t, textOut.String()); !slices.Equal(gotOK, want) {
		t.Errorf("row ok values = %v, want the text run's %v", gotOK, want)
	}
}

// TestTownRebootCheckJSONFails: one failing row makes --json exit 1, the array is still printed,
// and the row carries its fix.
func TestTownRebootCheckJSONFails(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	env := fakeRebootEnv(t, &out, []townreboot.Check{rebootFailingCheck("3 vms")})
	env.asJSON = true

	err := runTownRebootCheck(context.Background(), env)

	var exit *ExitCodeError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("runTownRebootCheck = %v, want an exit-1 error", err)
	}
	rows := rebootJSONRows(t, out.String())
	if len(rows) != 1 || rows[0].OK || rows[0].Fix != "gt town vms start" {
		t.Errorf("rows = %+v, want one not-OK row carrying its fix", rows)
	}
}

// TestTownRebootCheckJSONEmptyIsArray: with no checks --json prints an empty array and exits 0,
// so a reader can range the output without a null check.
func TestTownRebootCheckJSONEmptyIsArray(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	env := fakeRebootEnv(t, &out, nil)
	env.asJSON = true

	if err := runTownRebootCheck(context.Background(), env); err != nil {
		t.Fatalf("runTownRebootCheck = %v, want nil", err)
	}
	if out.String() != "[]\n" {
		t.Errorf("output = %q, want an empty array", out.String())
	}
}

// TestTownRebootCheckJSONWriteError: a JSON output that cannot be written is an error naming its
// cause.
func TestTownRebootCheckJSONWriteError(t *testing.T) {
	t.Parallel()
	env := fakeRebootEnv(t, &bytes.Buffer{}, []townreboot.Check{rebootOKCheck("1 docker")})
	env.out = rebootFailingWriter{}
	env.asJSON = true

	err := runTownRebootCheck(context.Background(), env)

	if err == nil || !strings.Contains(err.Error(), "pipe closed") {
		t.Errorf("runTownRebootCheck = %v, want an error containing %q", err, "pipe closed")
	}
}

// TestTownRebootCheckJSONFlagReadsTheFlag: the registered --json flag reads as false by default
// and as true once set.
func TestTownRebootCheckJSONFlagReadsTheFlag(t *testing.T) {
	t.Parallel()
	set := &cobra.Command{}
	set.Flags().Bool("json", true, "")

	if got, err := townRebootCheckJSONFlag(townRebootCheckCmd); err != nil || got {
		t.Errorf("default --json = %v, %v; want false, nil", got, err)
	}
	if got, err := townRebootCheckJSONFlag(set); err != nil || !got {
		t.Errorf("set --json = %v, %v; want true, nil", got, err)
	}
}

// TestTownRebootCheckJSONFlagMissingIsError: a command without the flag is an error naming the
// flag, not a silent text run.
func TestTownRebootCheckJSONFlagMissingIsError(t *testing.T) {
	t.Parallel()
	_, err := townRebootCheckJSONFlag(&cobra.Command{})

	if err == nil || !strings.Contains(err.Error(), "--json") {
		t.Errorf("townRebootCheckJSONFlag = %v, want an error naming --json", err)
	}
}

// TestTownRebootCheckCmdNeedsTheFlag: the command run without its --json flag is an error that
// names the flag, before any host check runs.
func TestTownRebootCheckCmdNeedsTheFlag(t *testing.T) {
	t.Parallel()
	err := runTownRebootCheckCmd(&cobra.Command{}, townRebootCheckEnv{})

	if err == nil || !strings.Contains(err.Error(), "--json") {
		t.Errorf("runTownRebootCheckCmd = %v, want an error naming --json", err)
	}
}

// TestTownRebootCheckContextFlag: --context reaches every kubectl call in the host check list, defaults to gt-deployer-ops (with the ops kubeconfig when KUBECONFIG is unset), refuses empty, leading-dash and missing values before any check runs, and passes other calls unchanged.
func TestTownRebootCheckContextFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, args, kubeconfigEnv, want, wantErr string }{
		{"no flag", "", "", "gt-deployer-ops", ""}, {"--context other", "--context other", "", "other", ""}, {"KUBECONFIG set", "", "test-kubeconfig", "gt-deployer-ops", ""}, {"empty", "--context=", "", "", "--context"}, {"leading dash", "--context=-bad", "", "", "--context"}, {"missing --context", "", "", "", "--context"},
	} {
		var calls [][]string
		env := fakeRebootEnv(t, &bytes.Buffer{}, nil)
		env.getenv = func(key string) string {
			if key == "KUBECONFIG" {
				return tc.kubeconfigEnv
			}
			return ""
		}
		env.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return nil, nil
		}
		env.checks = func(run townreboot.Runner, _ string) []townreboot.Check {
			other := townreboot.Check{Name: "other", Run: func(ctx context.Context) townreboot.Result {
				if _, err := run(ctx, "docker", "--context", townRebootCheckDefaultContext, "ps"); err != nil {
					return townreboot.Result{Detail: err.Error()}
				}
				return townreboot.Result{OK: true}
			}}
			placeholder := townreboot.Check{Name: "placeholder", Run: func(ctx context.Context) townreboot.Result {
				if _, err := run(ctx, "kubectl", "--context", townRebootCheckPlaceholderContext, "-n", "gt", "get", "pods"); err != nil {
					return townreboot.Result{Detail: err.Error()}
				}
				return townreboot.Result{OK: true}
			}}
			return append(hostRebootChecks(run, "http://registry.example:5000"), other, placeholder)
		}
		town := t.TempDir()
		env.town = func() (string, error) { return town, nil }
		wantPath := filepath.Join(town, ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")
		cmd := &cobra.Command{}
		cmd.Flags().Bool("json", false, "")
		if tc.name != "missing --context" {
			cmd.Flags().String("context", townRebootCheckDefaultContext, "")
		}
		if err := cmd.ParseFlags(strings.Fields(tc.args)); err != nil {
			t.Fatal(err)
		}
		err := runTownRebootCheckCmd(cmd, env)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(calls) != 0 {
				t.Errorf("%s: run = %v with %d calls, want error naming %s and no calls", tc.name, err, len(calls), tc.wantErr)
			}
			continue
		}
		kubectl := 0
		for _, c := range calls {
			if c[0] == "kubectl" {
				kubectl++
				if len(c) < 3 || c[1] != "--context" || c[2] != tc.want {
					t.Errorf("%s: kubectl call %q does not name --context %s", tc.name, c, tc.want)
				}
				wantKubeconfig := tc.kubeconfigEnv == "" && tc.want == townRebootCheckDefaultContext
				if got := slices.Contains(c, "--kubeconfig"); got != wantKubeconfig {
					t.Errorf("%s: kubectl call %q has --kubeconfig = %v, want %v", tc.name, c, got, wantKubeconfig)
				} else if wantKubeconfig && (len(c) < 5 || c[3] != "--kubeconfig" || c[4] != wantPath) {
					t.Errorf("%s: kubectl call %q, want --kubeconfig %s directly after the context pair", tc.name, c, wantPath)
				}
			}
		}
		if kubectl != 8 {
			t.Errorf("%s: kubectl calls = %d, want 8", tc.name, kubectl)
		}
		wantOther := []string{"docker", "--context", townRebootCheckDefaultContext, "ps"}
		if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Equal(c, wantOther) }) {
			t.Errorf("%s: calls %q lack the unchanged non-kubectl call %q", tc.name, calls, wantOther)
		}
		wantPlaceholder := []string{"kubectl", "--context", tc.want, "-n", "gt", "get", "pods"}
		if tc.kubeconfigEnv == "" && tc.want == townRebootCheckDefaultContext {
			wantPlaceholder = []string{"kubectl", "--context", tc.want, "--kubeconfig", wantPath, "-n", "gt", "get", "pods"}
		}
		if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Equal(c, wantPlaceholder) }) {
			t.Errorf("%s: calls %q lack the rewritten placeholder call %q", tc.name, calls, wantPlaceholder)
		}
	}
	var got []string
	for _, argv := range [][]string{
		{"docker", "--context", "desktop-linux", "ps"}, {"colima", "list", "--json"}, {"kubectl", "--context", "staging", "get", "pods"},
	} {
		if _, err := townRebootCheckContextRun(func(_ context.Context, name string, args ...string) ([]byte, error) {
			got = append([]string{name}, args...)
			return nil, nil
		}, "other")(context.Background(), argv[0], argv[1:]...); err != nil || !slices.Equal(got, argv) {
			t.Errorf("wrapped %q = %q, %v; want unchanged", argv, got, err)
		}
	}
}
