package cmd

import (
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// TestLiveDashboard holds liveDashboard to the dashboard Deployment's flags and
// to each refusal it makes.
func TestLiveDashboard(t *testing.T) {
	t.Parallel()
	const namespace = "gt"
	container := func(extra string) string {
		return `{"spec":{"template":{"spec":{"containers":[{"name":"` + k8sdaemon.DashboardName + `"` + extra + `}]}}}}`
	}
	gateway := func(url string) string {
		return `,"env":[{"name":"BD_GATEWAY_URL","value":"` + url + `"}],"resources":{"requests":{"cpu":"100m"}}`
	}
	cases := []struct {
		name, live, wantErr string
		want                liveDashboardFlags
	}{
		{name: "the default gateway URL answers empty and the cpu request is read", live: container(gateway(inClusterBdGatewayURL(namespace))), want: liveDashboardFlags{dashboard: true, dashboardCPURequest: "100m"}},
		{name: "the memory request is read", live: container(`,"resources":{"requests":{"cpu":"100m","memory":"512Mi"}}`), want: liveDashboardFlags{dashboard: true, dashboardCPURequest: "100m", dashboardMemoryRequest: "512Mi"}},
		{name: "another gateway URL is kept", live: container(gateway("http://host.docker.internal:7440")), want: liveDashboardFlags{dashboard: true, dashboardCPURequest: "100m", bdGatewayURL: "http://host.docker.internal:7440"}},
		{name: "no gateway env answers no URL", live: container(""), want: liveDashboardFlags{dashboard: true}},
		{name: "a nil object is no dashboard", live: `null`, want: liveDashboardFlags{}},
		{name: "a gateway entry with no plain value is refused", live: container(`,"env":[{"name":"BD_GATEWAY_URL","valueFrom":{"secretKeyRef":{"name":"s","key":"k"}}}]`), wantErr: "BD_GATEWAY_URL entry has no plain value"},
		{name: "an env that is not a list is refused", live: container(`,"env":"BD_GATEWAY_URL"`), wantErr: "env is not a list"},
		{name: "an env entry that is not an object is refused", live: container(`,"env":["BD_GATEWAY_URL"]`), wantErr: "env[0] is not an object"},
		{name: "a deployment without the dashboard container is refused", live: `{"spec":{"template":{"spec":{"containers":[{"name":"daemon"}]}}}}`, wantErr: `no "dashboard" container`},
		{name: "a containers field that is not a list is refused", live: `{"spec":{"template":{"spec":{"containers":"dashboard"}}}}`, wantErr: "containers is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveDashboard(liveDecoded(t, tc.live), namespace)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != (liveDashboardFlags{}) {
					t.Fatalf("liveDashboard() = %+v, %v; want an error containing %q and no flags", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("liveDashboard() = %+v, %v; want %+v, no error", got, err, tc.want)
			}
		})
	}
}
