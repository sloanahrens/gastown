package daemon

import (
	"maps"
	"testing"
)

// TestTrackerBackupRequests holds both containers of the nightly dump pod to the
// scheduler share they ask for: 100m CPU and 128Mi memory, and no limit.
func TestTrackerBackupRequests(t *testing.T) {
	t.Parallel()
	pod := mustBuild(t, trackerBackupValues(t)).TrackerBackupCronJob.Spec.JobTemplate.Spec.Template.Spec
	if len(pod.InitContainers) != 1 || len(pod.Containers) != 1 {
		t.Fatalf("the tracker backup pod has %d init and %d regular containers, want one of each", len(pod.InitContainers), len(pod.Containers))
	}
	want := map[string]string{"cpu": "100m", "memory": "128Mi"}
	for _, tc := range []struct {
		name string
		ctr  Container
	}{
		{"the copy init container", pod.InitContainers[0]},
		{"the dump container", pod.Containers[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := tc.ctr.Resources
			if res == nil || !maps.Equal(res.Requests, want) {
				t.Errorf("%s resources = %+v, want requests %v", tc.name, res, want)
			}
			if res != nil && len(res.Limits) != 0 {
				t.Errorf("%s limits = %v, want none", tc.name, res.Limits)
			}
		})
	}
}
