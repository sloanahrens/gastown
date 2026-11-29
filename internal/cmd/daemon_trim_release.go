package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/workspace"
)

// daemonTrimReleaseLabel matches one DNS-1123 label, the form each half of the
// claim takes.
var daemonTrimReleaseLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// newDaemonTrimReleaseCmd builds `gt daemon trim-release`. The town-root lookup
// is a parameter so a test runs against a temporary town.
func newDaemonTrimReleaseCmd(findTown func() (string, error)) *cobra.Command {
	return &cobra.Command{
		Use:   "trim-release <namespace>/<claim>",
		Short: "Ask the daemon to free a parked cache trim at its next trim pass",
		Long: `Ask the daemon to release a parked cache trim without restarting it.

The argument is <namespace>/<claim>: two DNS-1123 labels joined by one slash.
The command writes an empty release request under the town's .runtime
directory, which the daemon's next trim pass reads and removes, freeing the
park it honors. The command talks to no daemon and restarts nothing. A claim
that is not parked is unaffected: the next pass removes the stray request and
releases nothing.`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			namespace, claim, err := parseDaemonTrimReleaseClaim(args[0])
			if err != nil {
				return err
			}
			townRoot, err := findTown()
			if err != nil {
				return err
			}
			if err := writeDaemonTrimRelease(daemon.CacheTrimUnparkPath(townRoot, namespace, claim)); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Released the cache trim of %s/%s at the daemon's next trim pass.\n", namespace, claim)
			fmt.Fprintln(cmd.OutOrStdout(), "A claim that is not parked is unaffected.")
			return nil
		},
	}
}

var daemonTrimReleaseCmd = newDaemonTrimReleaseCmd(workspace.FindFromCwdOrError)

func init() {
	daemonCmd.AddCommand(daemonTrimReleaseCmd)
}

// parseDaemonTrimReleaseClaim splits the argument on its one slash and refuses
// anything but two DNS-1123 labels.
func parseDaemonTrimReleaseClaim(arg string) (namespace, claim string, err error) {
	parts := strings.Split(arg, "/")
	if len(parts) == 2 && daemonTrimReleaseLabelOK(parts[0]) && daemonTrimReleaseLabelOK(parts[1]) {
		return parts[0], parts[1], nil
	}
	return "", "", fmt.Errorf("trim-release %q: want <namespace>/<claim>, two DNS-1123 labels joined by one slash (lowercase letters, digits and hyphens, at most 63 characters, starting and ending with a letter or digit)", arg)
}

// daemonTrimReleaseLabelOK reports whether s is a DNS-1123 label.
func daemonTrimReleaseLabelOK(s string) bool {
	return len(s) <= 63 && daemonTrimReleaseLabel.MatchString(s)
}

// writeDaemonTrimRelease writes the empty request file, creating the request
// directory a town that never parked a claim lacks. A second write over an
// existing request succeeds.
func writeDaemonTrimRelease(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create the release request directory for %s: %w", path, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return fmt.Errorf("write the release request %s: %w", path, err)
	}
	return nil
}
