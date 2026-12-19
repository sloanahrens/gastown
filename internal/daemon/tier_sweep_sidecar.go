package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// tierSweepRunnerSidecarBudget bounds one cgroup read so a hung exec cannot
// hold the wait that runs it.
const tierSweepRunnerSidecarBudget = 30 * time.Second

// tierSweepRunnerSidecar runs the plan's Sidecar step, parses the dind sidecar's
// cgroup counters it prints, and stores them in the run's output directory. A
// plan with no Sidecar step stores nothing. A failed step that is early or done
// (tierSweepSidecarEarly) returns nil and stores nothing, so the next poll reads
// it (gt-vg7y6r). That includes an exec the runtime tore down with its pod's
// end (gt-ynojt0). Any other failed step quotes the last stderr lines, and an
// output parseDindCgroup refuses is returned; either way nothing is stored
// (gt-ios201).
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
		// A read that is early or done is not a failure: nothing is stored and
		// the next poll reads it (gt-vg7y6r).
		if tierSweepSidecarEarly(stderr) {
			return nil
		}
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

// tierSweepSidecarEarly reports whether a failed dind cgroup read's stderr says
// the read is early or done rather than failed: the pod has no host yet, the
// dind container is not started yet, the pod already succeeded, or its runner
// container has stopped. The first, third and fourth are the progress read's
// predicates (gt-oqdxd5, gt-95haa0, gt-tujo6s), reused unchanged. The dind
// container's missing-container line is checked here, one line holding both it
// and the upgrade phrase, compared without regard to case. The runner
// container's own missing-container message, a refused connection and the
// upgrade phrase alone are failures. An exec the runtime tore down with its
// container is early too, when the stderr is only its report (gt-ynojt0).
func tierSweepSidecarEarly(stderr []byte) bool {
	if tierSweepProgressUnscheduled(stderr) || tierSweepProgressPodSucceeded(stderr) || tierSweepProgressContainerStopped(stderr) {
		return true
	}
	if tierSweepTornDownExec(stderr) {
		return true
	}
	const (
		upgrade = "unable to upgrade connection"
		noDind  = `container not found ("dind")`
	)
	for _, line := range strings.Split(strings.ToLower(string(stderr)), "\n") {
		if strings.Contains(line, upgrade) && strings.Contains(line, noDind) {
			return true
		}
	}
	return false
}

// tierSweepTornDownExec reports whether stderr is only the runtime's report that
// an exec ended with its container: exit code 128 is not a status the shell or
// cat returned, and the dind read ends in true, so a read that ran to the end
// never reports it (gt-ynojt0). Each non-blank line must be that report, compared
// without regard to case; a blank stderr is not one.
func tierSweepTornDownExec(stderr []byte) bool {
	const report = "command terminated with exit code 128"
	found := false
	for _, line := range strings.Split(string(stderr), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.EqualFold(line, report) {
			return false
		}
		found = true
	}
	return found
}
