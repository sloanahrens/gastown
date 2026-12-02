package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// tierSweepRunnerSidecarBudget bounds one cgroup read so a hung exec cannot
// hold the wait that runs it.
const tierSweepRunnerSidecarBudget = 30 * time.Second

// tierSweepRunnerSidecar runs the plan's Sidecar step, parses the dind sidecar's
// cgroup counters it prints, and stores them in the run's output directory. A
// plan with no Sidecar step stores nothing. A failed step quotes the last
// stderr lines, and an output parseDindCgroup refuses is returned; either way
// nothing is stored (gt-ios201).
func (d *Daemon) tierSweepRunnerSidecar(ctx context.Context, spec sweeprunner.Spec) error {
	cfg := tierSweepRunnerConfig(d.patrol())
	if cfg == nil {
		return errors.New("no runner is configured")
	}
	backend, err := tierSweepRunnerBackend(cfg.Backend)
	if err != nil {
		return err
	}
	plan, err := backend.Render(spec)
	if err != nil {
		return err
	}
	if plan.Poll == nil || plan.Poll.Sidecar == nil {
		return nil
	}
	step := plan.Poll.Sidecar
	stepCtx, cancel := tierSweepRunnerStepContext(ctx, tierSweepRunnerSidecarBudget)
	defer cancel()
	stdout, stderr, err := d.runCmd(exec.CommandContext(stepCtx, step.Argv[0], step.Argv[1:]...)) //nolint:gosec // G204: the argv a Backend rendered from a validated Spec, run directly and never through a shell
	if err != nil {
		if tail := lastLines(string(stderr)); tail != "" {
			err = fmt.Errorf("%w (stderr: %s)", err, tail)
		}
		return fmt.Errorf("reading run %s's dind cgroup: %w", spec.RunID, err)
	}
	reading, err := parseDindCgroup(stdout)
	if err != nil {
		return fmt.Errorf("reading run %s's dind cgroup: %w", spec.RunID, err)
	}
	if err := appendDindCgroup(spec.OutDir, d.clk().Now(), reading); err != nil {
		return fmt.Errorf("storing run %s's dind cgroup: %w", spec.RunID, err)
	}
	return nil
}
