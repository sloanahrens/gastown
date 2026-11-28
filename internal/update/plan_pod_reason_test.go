package update

import (
	"context"
	"errors"
	"testing"
)

// TestPlanPodReasonIsTrue pins a pod target's maintenance step: the daemon ran
// the due cycle itself before it launched the roll, so the step carries that
// reason, not the false claim that a pod's Dolt maintenance belongs to the host
// (gt-lpjac3).
func TestPlanPodReasonIsTrue(t *testing.T) {
	t.Parallel()
	const installed = "1111111111111111111111111111111111111111"
	const mainSHA = "2222222222222222222222222222222222222222"
	// Each maintenance probe fails if it is called at all, so a plan that still
	// asked them could not return: that is what the Job pod did, where the Dolt
	// data directory does not exist.
	cause := errors.New("the Dolt data directory does not exist")
	newProbes := func() *countedProbes {
		return &countedProbes{fakeProbes: &fakeProbes{
			installed: installed, main: mainSHA, published: true,
			errArchive: cause, errBackup: cause, errGC: cause,
		}}
	}

	t.Run("the step does not run and its reason names the maintenance the daemon did", func(t *testing.T) {
		t.Parallel()
		steps, _, err := BuildPlan(context.Background(), newProbes(), PlanOptions{PodTarget: true})
		if err != nil {
			t.Fatalf("BuildPlan: %v", err)
		}
		maintenance := stepNamed(t, steps, StepMaintenance)
		if maintenance.WillRun {
			t.Errorf("maintenance WillRun = true, want false (reason %q)", maintenance.Reason)
		}
		const want = "the daemon ran its due maintenance before launching this roll"
		if maintenance.Reason != want {
			t.Errorf("maintenance reason = %q, want %q", maintenance.Reason, want)
		}
	})

	t.Run("none of the maintenance probes is called", func(t *testing.T) {
		t.Parallel()
		p := newProbes()
		if _, _, err := BuildPlan(context.Background(), p, PlanOptions{PodTarget: true}); err != nil {
			t.Fatalf("BuildPlan: %v", err)
		}
		if p.archive != 0 || p.backup != 0 || p.gc != 0 {
			t.Errorf("maintenance probes called %d/%d/%d times, want none for a pod target", p.archive, p.backup, p.gc)
		}
	})
}
