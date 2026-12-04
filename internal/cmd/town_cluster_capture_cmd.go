package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/callercwd"
	"github.com/steveyegge/gastown/internal/update"
)

// clusterCaptureCommandDeps is the capture command's deps: the kubectl runner
// the object is read through, time.Now, the control cluster, and the directory
// getwd names as the one --out resolves under. base is wrapped with --context
// contextName on every kubectl call: production passes realRunFunc, a test a
// fake. A getwd that fails is the error, never deps for the wrong directory.
func clusterCaptureCommandDeps(getwd func() (string, error), contextName string, base update.RunFunc) (clusterCaptureDeps, error) {
	dir, err := getwd()
	if err != nil {
		return clusterCaptureDeps{}, fmt.Errorf("capture: the working directory: %w", err)
	}
	return clusterCaptureDeps{
		kubectl: captureKubectlContextRun(base, contextName),
		now:     time.Now,
		cluster: clusterControl,
		workDir: dir,
	}, nil
}

// captureKubectlContextRun returns base with --context name first on every
// kubectl call, so the shell's default context is never the cluster read.
func captureKubectlContextRun(base update.RunFunc, name string) update.RunFunc {
	return func(ctx context.Context, dir string, env []string, cmd string, args ...string) (string, int, error) {
		if cmd == runnerKubeClient {
			args = append([]string{"--context", name}, args...)
		}
		return base(ctx, dir, env, cmd, args...)
	}
}

// newTownClusterCaptureCmd builds `gt town cluster capture` with the caller's
// working directory as the one --out resolves under. Require refuses a caller
// path that is not present here, where the capture could not be written.
func newTownClusterCaptureCmd() *cobra.Command {
	return newTownClusterCaptureCmdWithGetwd(callercwd.Require, realRunFunc())
}

// newTownClusterCaptureCmdWithGetwd builds `gt town cluster capture`: one
// <kind>/<name> argument, the object's namespace, the required kubectl context
// and the required file to write. run is the kubectl seam: a test passes a fake
// so no real kubectl runs. runClusterCapture does the read and the write.
func newTownClusterCaptureCmdWithGetwd(getwd func() (string, error), run update.RunFunc) *cobra.Command {
	var namespace, out, contextName string
	cmd := &cobra.Command{
		Use:   "capture <kind>/<name>",
		Short: "Capture one live object to a file",
		Long: `Capture one live cluster object to a file: the object named by <kind>/<name>
is read through kubectl in the required --context and the namespace --namespace
names (kubectl's default when empty), and written to --out as indented JSON with
mode 0600. A reference that is not <kind>/<name>, an --out path outside the working
directory, or a missing or malformed --context is refused before anything is read.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validSeedContext(contextName); err != nil {
				return err
			}
			d, err := clusterCaptureCommandDeps(getwd, contextName, run)
			if err != nil {
				return err
			}
			return runClusterCapture(cmd.Context(), d, args[0], namespace, out)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "the object's namespace; empty means kubectl's default")
	cmd.Flags().StringVar(&out, "out", "", "the file to write the capture to, under the working directory (required)")
	cmd.Flags().StringVar(&contextName, "context", "", "the kubectl context every read runs in (required)")
	// The flags are defined on the lines above, so marking them cannot fail.
	_ = cmd.MarkFlagRequired("out")
	_ = cmd.MarkFlagRequired("context")
	return cmd
}

func init() {
	townClusterCmd.AddCommand(newTownClusterCaptureCmd())
}
