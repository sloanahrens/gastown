package daemon

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestDashboardMemoryRequest holds Values.DashboardMemoryRequest to the dashboard
// container beside the CPU request: each non-empty value renders as its request
// alone, with no limit, so the container is Burstable.
func TestDashboardMemoryRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, cpu, memory string
		want              map[string]string
	}{
		{"memory alone", "", "512Mi", map[string]string{"memory": "512Mi"}},
		{"cpu alone", "100m", "", map[string]string{"cpu": "100m"}},
		{"both", "100m", "512Mi", map[string]string{"cpu": "100m", "memory": "512Mi"}},
		{"neither", "", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := dashboardValues(t)
			v.DashboardCPURequest, v.DashboardMemoryRequest = tc.cpu, tc.memory
			res := mustBuild(t, v).DashboardDeployment.Spec.Template.Spec.Containers[0].Resources
			if tc.want == nil {
				if res != nil {
					t.Errorf("the dashboard renders resources %+v, want none when both requests are empty", res)
				}
				return
			}
			if res == nil {
				t.Fatalf("the dashboard renders no resources, want requests %v", tc.want)
			}
			if !reflect.DeepEqual(res.Requests, tc.want) {
				t.Errorf("the dashboard's requests are %v, want %v", res.Requests, tc.want)
			}
			if len(res.Limits) != 0 {
				t.Errorf("limits = %v, want none: the requests set requests alone", res.Limits)
			}
		})
	}
	t.Run("the daemon deployment is unchanged", func(t *testing.T) {
		t.Parallel()
		with := dashboardValues(t)
		with.DashboardMemoryRequest = "512Mi"
		without := dashboardValues(t)
		got := mustBuild(t, with).Deployment
		want := mustBuild(t, without).Deployment
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the daemon Deployment changed with the dashboard memory request: %+v, want %+v", got, want)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"512", "0Mi", "abc"} {
			for _, dashboard := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s dashboard=%t", value, dashboard), func(t *testing.T) {
					t.Parallel()
					v := goldenValues(t)
					if dashboard {
						v = dashboardValues(t)
					}
					v.DashboardMemoryRequest = value
					if _, err := Build(v); err == nil || !strings.Contains(err.Error(), "Values.DashboardMemoryRequest") {
						t.Errorf("Build(DashboardMemoryRequest %q, Dashboard %t) error = %v, want a refusal naming Values.DashboardMemoryRequest", value, dashboard, err)
					}
				})
			}
		}
	})
}
