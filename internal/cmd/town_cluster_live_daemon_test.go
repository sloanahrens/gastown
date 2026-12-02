package cmd

import (
	"strings"
	"testing"
)

// TestLiveDaemonSizes holds liveDaemonSizes to the daemon container's cpu limit,
// cpu request and memory limit, and refuses a live daemon with no cpu or memory limit.
func TestLiveDaemonSizes(t *testing.T) {
	t.Parallel()
	daemon := func(resources string) string {
		return `{"name":"daemon","args":["--forge-host","forgejo:3000"],"resources":` + resources + `}`
	}
	deployment := func(containers string) string {
		return `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"192.168.5.2","hostnames":["host.docker.internal"]}],"containers":[` + containers + `]}}}}`
	}
	cases := []struct {
		name, live, wantErr string
		want                liveSizes
	}{
		{name: "the daemon limits and cpu request are read", live: deployment(daemon(`{"requests":{"cpu":"1","memory":"6Gi"},"limits":{"cpu":"3","memory":"6Gi"}}`)), want: liveSizes{cpu: "3", cpuRequest: "1", memory: "6Gi"}},
		{name: "a cpu request equal to the cpu limit answers empty", live: deployment(daemon(`{"requests":{"cpu":"3"},"limits":{"cpu":"3","memory":"6Gi"}}`)), want: liveSizes{cpu: "3", memory: "6Gi"}},
		{name: "an absent cpu request answers empty", live: deployment(daemon(`{"limits":{"cpu":"3","memory":"6Gi"}}`)), want: liveSizes{cpu: "3", memory: "6Gi"}},
		{name: "a missing cpu limit is refused", live: deployment(daemon(`{"requests":{"cpu":"1","memory":"6Gi"},"limits":{"memory":"6Gi"}}`)), wantErr: "--cpu has no live value"},
		{name: "a missing memory limit is refused, requests.memory is not read", live: deployment(daemon(`{"requests":{"cpu":"1","memory":"6Gi"},"limits":{"cpu":"3"}}`)), wantErr: "--memory has no live value"},
		{name: "an absent daemon container is refused", live: deployment(`{"name":"trackerd"}`), wantErr: "--cpu has no live value"},
		{name: "a containers field that is not a list is refused", live: `{"spec":{"template":{"spec":{"containers":"daemon"}}}}`, wantErr: "spec.template.spec.containers is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := liveDaemonSizes(liveDecoded(t, tc.live))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("liveDaemonSizes() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("liveDaemonSizes() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("liveDaemonSizes() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
