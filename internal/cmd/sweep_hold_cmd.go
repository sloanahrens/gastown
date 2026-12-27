package cmd

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/workspace"
)

// sweepHoldSeams are the inputs newSweepHoldCmd reads so a test can fix the
// town, owner and clock.
type sweepHoldSeams struct {
	FindTownRoot func() (string, error)
	Environ      func(string) string
	Now          func() time.Time
}

func init() {
	seams := sweepHoldSeams{FindTownRoot: workspace.FindFromCwdOrError, Environ: os.Getenv, Now: time.Now}
	sweepCmd.AddCommand(newSweepHoldCmd(seams, false), newSweepHoldCmd(seams, true))
}

// newSweepHoldCmd builds `gt sweep hold`, or `gt sweep release` when release is true.
func newSweepHoldCmd(seams sweepHoldSeams, release bool) *cobra.Command {
	var reason, forDur string
	verb, short, long := "hold", "Record a sweep hold on the town this command runs in", "Record a sweep hold on the town this command runs in. Run it where the daemon runs, as gt update hold is. The owner is BEADS_ACTOR; --for is required and at most 4h. The daemon does not read the hold yet, so the hold stops no sweep from starting, and it never stops a sweep already running."
	if release {
		verb, short, long = "release", "Lift the sweep hold on the town this command runs in", "Lift the sweep hold on the town this command runs in. Run it where the daemon runs, as gt update release is. Prints whether there was a hold."
	}
	c := &cobra.Command{Use: verb, Short: short, Long: long, Args: cobra.NoArgs, SilenceUsage: true, RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := seams.FindTownRoot()
		if err != nil {
			return fmt.Errorf("gt sweep %s: finding the town root: %w", verb, err)
		}
		if release {
			had, err := update.RemoveSweepHold(root)
			if err != nil {
				return fmt.Errorf("gt sweep release: %w", err)
			}
			msg := "no sweep hold was set"
			if had {
				msg = "sweep hold released"
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		}
		d, err := time.ParseDuration(forDur)
		if err != nil {
			return fmt.Errorf("gt sweep hold: --for: %w", err)
		}
		now := seams.Now()
		h := update.SweepHold{Reason: reason, Owner: strings.TrimSpace(seams.Environ("BEADS_ACTOR")), Since: now, Until: now.Add(d)}
		if err := update.WriteSweepHold(root, h); err != nil {
			return fmt.Errorf("gt sweep hold: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "sweep hold set by %s until %s: %s\n", h.Owner, h.Until.Format(time.RFC3339), h.Reason)
		return nil
	}}
	if !release {
		c.Flags().StringVar(&reason, "reason", "", "Why tier sweeps are held (required)")
		c.Flags().StringVar(&forDur, "for", "", "How long the hold lasts, at most 4h (required)")
		_ = c.MarkFlagRequired("for")
	}
	return c
}
