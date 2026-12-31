package updatejob

import (
	"maps"
	"testing"
)

// TestUpdateJobRequests holds both containers to the scheduler request the roll
// asks for: 500m CPU and 512Mi memory, with no limit, so a roll is not BestEffort.
func TestUpdateJobRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		values Values
	}{
		{name: "golden", values: goldenValues()},
		{name: "bd gateway", values: bdGatewayValues()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := podOf(mustBuild(t, tc.values))
			want := map[string]string{"cpu": "500m", "memory": "512Mi"}
			for _, name := range []string{InitContainerName, ContainerName} {
				c := containerNamed(t, pod, name)
				if c.Resources == nil {
					t.Fatalf("container %q sets no resources", name)
				}
				if !maps.Equal(c.Resources.Requests, want) {
					t.Errorf("container %q requests %v, want %v", name, c.Resources.Requests, want)
				}
				if len(c.Resources.Limits) != 0 {
					t.Errorf("container %q sets limits %v, want none", name, c.Resources.Limits)
				}
			}
		})
	}
}
