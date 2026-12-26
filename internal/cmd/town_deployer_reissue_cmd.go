package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

var townDeployerReissueCmd = &cobra.Command{
	Use:   "reissue",
	Short: "Reissue the deployer identities' certificates through the break-glass window",
	Long: `Reissue --identity's deployer certificates at their maximum lifetime through the
break-glass admin kubeconfig, into directories named by the MMDD --stamp. Prints each
identity's notAfter, or not reissued for one the run did not reach. Refuses inside a pod.
The policy certificate is issued for one day and is named on its own, not by all.

Example:
  gt town deployer reissue --identity all --stamp 1218`,
	Args: cobra.NoArgs,
	RunE: runTownDeployerReissue,
}

func init() {
	townDeployerCmd.AddCommand(townDeployerReissueCmd)
	townDeployerReissueCmd.Flags().String("identity", "", "apply, ops, bird-read, policy or all (required)")
	townDeployerReissueCmd.Flags().String("stamp", "", "the MMDD the new credential directories carry (required)")
	_ = townDeployerReissueCmd.MarkFlagRequired("identity")
	_ = townDeployerReissueCmd.MarkFlagRequired("stamp")
}

// townDeployerReissueEnv is what `gt town deployer reissue` reads from its session
// and the seams it calls, so a test fills them without the host's break-glass window.
type townDeployerReissueEnv struct {
	identity, stamp string
	getenv          func(string) string
	out             io.Writer
	build           func(dir string) (reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), error)
	makeDir         func() (string, error)
	geteuid         func() int
	password        func() (release func(), err error)
	run             func(context.Context, reissueEnv, deployerreissue.Fetcher, func(string) ([]byte, error), string, []deployercred.Identity, string) ([]identityResult, error)
}

func runTownDeployerReissue(cmd *cobra.Command, _ []string) error {
	identity, err := cmd.Flags().GetString("identity")
	if err != nil {
		return fmt.Errorf("reading --identity: %w", err)
	}
	stamp, err := cmd.Flags().GetString("stamp")
	if err != nil {
		return fmt.Errorf("reading --stamp: %w", err)
	}
	return runTownDeployerReissueIn(cmd.Context(), townDeployerReissueEnv{
		identity: identity,
		stamp:    stamp,
		getenv:   os.Getenv,
		out:      cmd.OutOrStdout(),
		build:    productionReissueEnv,
		makeDir:  func() (string, error) { return os.MkdirTemp("", "gt-reissue-") },
		geteuid:  os.Geteuid,
		password: realFreshPassword,
		run:      runReissue,
	})
}

// runTownDeployerReissueIn refuses a pod before it reads the identity or the stamp, and
// refuses a root process or a missing password step before it makes the directory, builds
// or runs: the sudo password entered at the start is the only approval. It prints the
// results even when the run fails, so the operator sees which identities were reissued
// before the failing one.
func runTownDeployerReissueIn(ctx context.Context, env townDeployerReissueEnv) (err error) {
	if env.getenv(podEnv) != "" {
		return fmt.Errorf("gt town deployer reissue refuses inside a pod, where %s is set: the break-glass window runs on the host only", podEnv)
	}
	ids, err := reissueIdentities(env.identity)
	if err != nil {
		return err
	}
	if _, err := time.Parse("0102", env.stamp); err != nil {
		return fmt.Errorf("--stamp %q is not MMDD: %w", env.stamp, err)
	}
	if env.geteuid == nil {
		return errors.New("gt town deployer reissue has no effective uid lookup to refuse a root process")
	}
	if env.geteuid() == 0 {
		return errors.New("gt town deployer reissue refuses to run as root: sudo -v asks nothing of a root process")
	}
	if env.password == nil {
		return errors.New("gt town deployer reissue has no password step: the sudo password entered at the start is the approval")
	}
	release, err := env.password()
	if err != nil {
		return err
	}
	defer release()
	dir, err := env.makeDir()
	if err != nil {
		return fmt.Errorf("making the break-glass directory: %w", err)
	}
	defer func() { err = errors.Join(err, os.Remove(dir)) }()
	reissue, fetch, clusterCA, err := env.build(dir)
	if err != nil {
		return fmt.Errorf("gt town deployer reissue: %w", err)
	}
	reissue.Confirm = acceptedByPassword(env.out)
	results, err := env.run(ctx, reissue, fetch, clusterCA, dir, ids, env.stamp)
	return errors.Join(err, printReissueResults(env.out, results))
}

// reissueIdentities maps --identity to the identities it reissues, in the order they run.
func reissueIdentities(name string) ([]deployercred.Identity, error) {
	ops, bird, apply, policy := deployercred.IdentityOps, deployercred.IdentityBirdRead, deployercred.IdentityApply, deployercred.IdentityPolicy
	switch name {
	case "apply":
		return []deployercred.Identity{apply}, nil
	case "ops":
		return []deployercred.Identity{ops}, nil
	case "bird-read":
		return []deployercred.Identity{bird}, nil
	case "policy":
		return []deployercred.Identity{policy}, nil
	case "all":
		return []deployercred.Identity{ops, bird, apply}, nil
	}
	return nil, fmt.Errorf("--identity %q is not apply, ops, bird-read, policy or all", name)
}

// printReissueResults prints one line per identity: its notAfter, or not reissued for one the run did not reach.
func printReissueResults(out io.Writer, results []identityResult) error {
	for _, r := range results {
		line := fmt.Sprintf("%s not reissued", r.id)
		if !r.notAfter.IsZero() {
			line = fmt.Sprintf("%s notAfter %s", r.id, r.notAfter.UTC().Format(time.RFC3339))
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return fmt.Errorf("printing the reissue results: %w", err)
		}
	}
	return nil
}
