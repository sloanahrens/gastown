package update

import (
	"context"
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
	p := &fakeProbes{installed: installed, main: mainSHA, published: true}

	steps, _, err := BuildPlan(context.Background(), p, PlanOptions{PodTarget: true})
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
}
