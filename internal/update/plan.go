package update

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Probes reports the town's state to the plan; a method that cannot answer
// returns an error rather than a default.
type Probes interface {
	InstalledSHA(ctx context.Context) (string, error)
	MainSHA(ctx context.Context) (string, error)
	ImagePublished(ctx context.Context, sha string) (bool, error)
}

// PlanOptions narrows the plan. Only, when it has at least one true-valued
// entry, keeps just the named steps. Skip drops each named step along with the
// steps that depend on it: skipping install also drops drain, restart, verify
// and lift, and skipping drain also drops lift. Force plans an install even
// when the installed build equals main and that image is published. PodTarget
// reports that the daemon runs as a pod: its daemon drains itself when it is
// stopped, so the plan runs neither the drain nor the lift and the run takes no
// dispatch hold, and its maintenance step carries the pod reason.
type PlanOptions struct {
	Skip      map[StepName]bool
	Only      map[StepName]bool
	Force     bool
	PodTarget bool
	// ImagesCommit is the commit the run's --images values file records. A pod
	// target installs that commit, not main's tip: main moves while the pair for
	// one green commit is rolled, and the digest install refuses a file whose
	// commit is not the run's target. Main's tip is still read, and the plan
	// carries it as Target.MainSHA for the report. Empty means the target is
	// main's tip, as it is for every run without a pod target.
	ImagesCommit string
	// PreviousOutcome is the last record's outcome, "" when none; non-ok plans verify.
	PreviousOutcome Outcome
}

// podMaintenanceReason is the maintenance step's reason for a pod target: the
// daemon runs the due maintenance cycle itself, over SQL, before it launches a
// roll, so the roll has none left to do.
const podMaintenanceReason = "the daemon ran its due maintenance before launching this roll"

// hostMaintenanceReason is the maintenance step's reason for every other
// target: the daemon's reconciler runs the maintenance, so gt update
// starts no cycle of its own.
const hostMaintenanceReason = "the daemon's reconciler runs maintenance; gt update starts none"

// podDrainReason is the drain and lift steps' reason for a pod target: a pod's
// daemon finishes its landing step and starts nothing new when it is stopped,
// so the run takes no dispatch hold and has nothing to drain or
// lift.
const podDrainReason = "the daemon runs as a pod: it drains itself on stop"

// BuildPlan decides which update steps have work and returns them in run order
// with a reason for each, alongside the build the run targets. It does no I/O:
// every fact comes from p. Both shas are trimmed of surrounding whitespace
// before they are compared, queried and recorded. A probe that fails, or that
// reports a blank sha, fails the plan with that probe named. The maintenance
// step is planned not to run for every target, since gt update starts no
// maintenance cycle. A pod target also plans its drain and lift not to run,
// since its daemon drains itself on stop and the run takes no dispatch hold.
// Without an install, an outcome other than ok plans verify alone.
func BuildPlan(ctx context.Context, p Probes, o PlanOptions) ([]StepRecord, Target, error) {
	var target Target

	installed, err := p.InstalledSHA(ctx)
	if err != nil {
		return nil, target, fmt.Errorf("InstalledSHA: %w", err)
	}
	installed = strings.TrimSpace(installed)
	if installed == "" {
		return nil, target, errors.New("InstalledSHA: the probe returned an empty sha")
	}
	mainSHA, err := p.MainSHA(ctx)
	if err != nil {
		return nil, target, fmt.Errorf("MainSHA: %w", err)
	}
	mainSHA = strings.TrimSpace(mainSHA)
	if mainSHA == "" {
		return nil, target, errors.New("MainSHA: the probe returned an empty sha")
	}
	targetSHA, targetName := mainSHA, "main"
	if c := strings.TrimSpace(o.ImagesCommit); o.PodTarget && c != "" {
		targetSHA, targetName = c, "the images file's commit"
	}
	target = Target{SHA: targetSHA, InstalledSHA: installed, MainSHA: mainSHA}

	published, err := p.ImagePublished(ctx, targetSHA)
	if err != nil {
		return nil, target, fmt.Errorf("ImagePublished: %w", err)
	}

	maintenanceReason := hostMaintenanceReason
	if o.PodTarget {
		maintenanceReason = podMaintenanceReason
	}

	install, installReason := planInstall(installed, targetSHA, targetName, published, o.Force)

	followReason := "no install is planned"
	if install {
		followReason = "an install is planned"
	}

	drain, drainReason := install, followReason
	lift, liftReason := install, followReason
	if o.PodTarget {
		drain, drainReason = false, podDrainReason
		lift, liftReason = false, podDrainReason
	}

	verify, verifyReason := install, followReason
	if !install && o.PreviousOutcome != "" && o.PreviousOutcome != OutcomeOK {
		verify, verifyReason = true, "the last run did not end ok"
	}

	steps := []StepRecord{
		{Name: StepDrain, WillRun: drain, Reason: drainReason},
		{Name: StepMaintenance, WillRun: false, Reason: maintenanceReason},
		{Name: StepInstall, WillRun: install, Reason: installReason},
		{Name: StepRestart, WillRun: install, Reason: followReason},
		{Name: StepVerify, WillRun: verify, Reason: verifyReason},
		{Name: StepLift, WillRun: lift, Reason: liftReason},
	}
	applySelection(steps, o)
	return steps, target, nil
}

// planInstall decides whether the installed build needs replacing. The
// installed build is current when its sha names the same commit as main, so a
// short installed sha matches main's full one; sameCommit holds that rule, and
// values under seven characters never match, so an unknown build is replaced.
func planInstall(installed, targetSHA, targetName string, published, force bool) (bool, string) {
	switch {
	case !sameCommit(installed, targetSHA):
		return true, fmt.Sprintf("installed build %s differs from %s %s", shortSHA(installed), targetName, shortSHA(targetSHA))
	case !published:
		return true, fmt.Sprintf("the image for %s %s is not published", targetName, shortSHA(targetSHA))
	case force:
		return true, "install forced"
	default:
		return false, "installed build equals " + targetName
	}
}

// applySelection applies Only and Skip after the probe decisions. Both maps
// count only true-valued entries. Skip drops each step that depends on a
// skipped one: install brings drain, restart, verify and lift with it, and
// drain brings lift, so skipping install drops all five and skipping drain
// drops lift while install stays planned. A step turned off by a selection
// reason names the flag that turned it off.
func applySelection(steps []StepRecord, o PlanOptions) {
	skip := trueValued(o.Skip)
	only := trueValued(o.Only)

	if skip[StepInstall] {
		skip[StepDrain] = true
		skip[StepRestart] = true
		skip[StepVerify] = true
	}
	if skip[StepDrain] {
		skip[StepLift] = true
	}

	for i := range steps {
		switch {
		case len(only) > 0 && !only[steps[i].Name]:
			steps[i].WillRun = false
			steps[i].Reason = "not selected by --only"
		case skip[steps[i].Name]:
			steps[i].WillRun = false
			steps[i].Reason = "skipped by --skip"
		}
	}
}

// trueValued returns the entries of m that are set to true.
func trueValued(m map[StepName]bool) map[StepName]bool {
	set := make(map[StepName]bool, len(m))
	for name, on := range m {
		if on {
			set[name] = true
		}
	}
	return set
}

// shortSHA is the first eight characters of a sha, or the whole sha when it is
// shorter.
func shortSHA(sha string) string {
	const n = 8
	if len(sha) <= n {
		return sha
	}
	return sha[:n]
}
