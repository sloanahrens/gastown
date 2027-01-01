package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/gtwrap"
	"github.com/steveyegge/gastown/internal/polecatimage"
	"github.com/steveyegge/gastown/internal/townreboot"
	"github.com/steveyegge/gastown/internal/workspace"
)

// townRebootCheckBound bounds each command a check runs, so a Docker or kubectl that hangs
// after a reboot is one failing row and not a command that never returns.
const townRebootCheckBound = 20 * time.Second

// townRebootCheckDefaultContext is the --context default: the kubectl context the ops credential
// names. Its kubeconfig is the ops kubeconfig under the town when KUBECONFIG is unset, and
// KUBECONFIG otherwise.
const townRebootCheckDefaultContext = "gt-deployer-ops"

// townRebootCheckPlaceholderContext is the literal context the kubectl calls internal/townreboot
// builds name; townRebootCheckContextRun replaces it with the caller's --context.
const townRebootCheckPlaceholderContext = "colima-gt-control"

var townRebootCheckCmd = &cobra.Command{
	Use:   "reboot-check",
	Short: "Check a rebooted Mac against the operations doc, changing nothing",
	Long: `Print the operations doc's reboot checks in order, each as ok or FAIL with what was
seen and the repair to run. Nothing is changed. Text and --json output both exit 1 when any
row is not OK; --json prints the same rows as one JSON array.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runTownRebootCheckCmd(cmd, hostTownRebootCheckEnv(cmd.OutOrStdout()))
	},
}

func init() {
	townRebootCheckCmd.Flags().Bool("json", false, "print the rows as one JSON array")
	townRebootCheckCmd.Flags().String("context", townRebootCheckDefaultContext, "the kubectl context the cluster checks read (default is the ops credential's context; when KUBECONFIG is unset its kubeconfig is the ops kubeconfig under the town)")
	townCmd.AddCommand(townRebootCheckCmd)
}

func runTownRebootCheckCmd(cmd *cobra.Command, env townRebootCheckEnv) error {
	asJSON, err := townRebootCheckJSONFlag(cmd)
	if err != nil {
		return err
	}
	kubeContext, err := cmd.Flags().GetString("context")
	if err != nil {
		return fmt.Errorf("reading --context: %w", err)
	}
	env.asJSON, env.kube = asJSON, kubeContext
	return runTownRebootCheck(cmd.Context(), env)
}

// townRebootCheckJSONFlag reads --json from the command.
func townRebootCheckJSONFlag(cmd *cobra.Command) (bool, error) {
	asJSON, err := cmd.Flags().GetBool("json")
	if err != nil {
		return false, fmt.Errorf("reading --json: %w", err)
	}
	return asJSON, nil
}

// townRebootCheckEnv is what the command runs on: the town, the settings lookup, the check
// lists, the output and the output form, so a test supplies each.
type townRebootCheckEnv struct {
	town   func() (string, error)
	getenv func(string) string
	checks func(run townreboot.Runner, registryBase string) []townreboot.Check
	out    io.Writer
	asJSON bool
	kube   string
	run    townreboot.Runner
}

// hostTownRebootCheckEnv is the environment on the Mac.
func hostTownRebootCheckEnv(out io.Writer) townRebootCheckEnv {
	return townRebootCheckEnv{
		town:   workspace.FindFromCwdOrError,
		getenv: os.Getenv,
		checks: func(run townreboot.Runner, base string) []townreboot.Check { return hostRebootChecks(run, base) },
		out:    out,
		run:    rebootExecRunner,
	}
}

// hostRebootChecks is the doc's five lists in order, then the dead-range dial rows, and the
// gt-native staleness row last: the sandbox gateway check ends the five, so a dead gt-sbx cluster
// fails the reboot check, and the gt-native row runs last, so a gt-native trailing the pod fails.
func hostRebootChecks(run townreboot.Runner, registryBase string) []townreboot.Check {
	checks := townreboot.HostChecks(run)
	checks = append(checks, townreboot.NetworkChecks(run)...)
	checks = append(checks, townreboot.ClusterChecks(run)...)
	checks = append(checks, townreboot.ImageGatewayChecks(run, registryBase)...)
	checks = append(checks, townreboot.SandboxGatewayCheck(run))
	checks = append(checks, townreboot.DeadDialChecks(run)...)
	return append(checks, townreboot.NativeVersionCheck(run, resolveCommitHash()))
}

// rebootExecRunner runs one command with the check bound and returns its standard output; the
// error is the exit status, never the output, which can hold a secret.
func rebootExecRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, townRebootCheckBound)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

func townRebootCheckContextRun(base townreboot.Runner, contextName string) townreboot.Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "kubectl" && len(args) > 1 && args[0] == "--context" && args[1] == townRebootCheckPlaceholderContext {
			args = append([]string(nil), args...)
			args[1] = contextName
		}
		return base(ctx, name, args...)
	}
}

// townRebootCheckOpsKubeconfigRun adds the ops kubeconfig right after the --context pair of
// every kubectl call for the default context, so a run with KUBECONFIG unset reads the cluster
// whose context the Mac's default kubeconfig lacks.
func townRebootCheckOpsKubeconfigRun(base townreboot.Runner, kubeconfig string) townreboot.Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "kubectl" && len(args) > 1 && args[0] == "--context" && args[1] == townRebootCheckDefaultContext {
			args = append([]string{args[0], args[1], "--kubeconfig", kubeconfig}, args[2:]...)
		}
		return base(ctx, name, args...)
	}
}

// runTownRebootCheck runs every check and prints the rows, then returns exit 1 when any row is not
// OK, in either form: the text or the JSON array is printed before the error. In a pod it refuses
// before the runner is built: the checks read the Mac's VMs and processes.
func runTownRebootCheck(ctx context.Context, env townRebootCheckEnv) error {
	if env.kube == "" || strings.HasPrefix(env.kube, "-") {
		return fmt.Errorf("--context %q is not a kubectl context name: it must not be empty or start with -", env.kube)
	}
	if env.getenv(podEnv) != "" {
		return fmt.Errorf("gt town reboot-check reads the Mac's VMs and processes, and this is a pod (%s is set); run it on the Mac instead, where the host command set runs: %s", podEnv, gtwrap.GTHostCommandList())
	}
	town, err := env.town()
	if err != nil {
		return err
	}
	cfg, err := polecatimage.ConfigFromEnv(func(key string) string {
		if key == "POLECAT_IMAGE_TOWN_ROOT" {
			return town
		}
		return env.getenv(key)
	})
	if err != nil {
		return err
	}
	run := townRebootCheckContextRun(env.run, env.kube)
	if env.getenv("KUBECONFIG") == "" && env.kube == townRebootCheckDefaultContext {
		run = townRebootCheckContextRun(townRebootCheckOpsKubeconfigRun(env.run, filepath.Join(town, ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")), env.kube)
	}
	rows := townreboot.RunAll(ctx, env.checks(run, config.ImageRegistryBase(cfg.Registry)))
	if env.asJSON {
		return printRebootRowsJSON(env.out, rows)
	}
	if _, err := fmt.Fprint(env.out, townreboot.Format(rows, false)); err != nil {
		return fmt.Errorf("printing the reboot checks: %w", err)
	}
	return rebootFailureError(rows)
}

// printRebootRowsJSON prints the rows as one JSON array, then returns exit 1 when any row is not
// OK. The array is printed first, so a script reads every row, its fix and the status together.
func printRebootRowsJSON(out io.Writer, rows []townreboot.Row) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rows); err != nil {
		return fmt.Errorf("printing the reboot checks: %w", err)
	}
	return rebootFailureError(rows)
}

// rebootFailureError is exit 1 naming how many rows are not OK, or nil when every row is OK.
func rebootFailureError(rows []townreboot.Row) error {
	failed := 0
	for _, r := range rows {
		if !r.OK {
			failed++
		}
	}
	if failed > 0 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("gt town reboot-check: %d of %d checks failed", failed, len(rows))}
	}
	return nil
}
