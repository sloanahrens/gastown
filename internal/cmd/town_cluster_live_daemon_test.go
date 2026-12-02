package cmd

import (
	"strings"
	"testing"
)

// TestLiveDaemonSizes holds liveDaemonSizes to the daemon container's cpu limit,
// cpu request, memory limit, host gateway and --forge-host, and refuses a live
// daemon with no cpu or memory limit, no host alias ip, or no --forge-host value.
func TestLiveDaemonSizes(t *testing.T) {
	t.Parallel()
	daemonArgs := func(args, resources string) string {
		return `{"name":"daemon","args":` + args + `,"resources":` + resources + `}`
	}
	daemon := func(resources string) string {
		return daemonArgs(`["--forge-host","forgejo:3000"]`, resources)
	}
	deployment := func(containers string) string {
		return `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"192.168.5.2","hostnames":["host.docker.internal"]}],"containers":[` + containers + `]}}}}`
	}
	cases := []struct {
		name, live, wantErr string
		want                liveSizes
	}{
		{name: "the daemon limits, cpu request, host gateway and forge host are read", live: deployment(daemon(`{"requests":{"cpu":"1","memory":"6Gi"},"limits":{"cpu":"3","memory":"6Gi"}}`)), want: liveSizes{cpu: "3", cpuRequest: "1", memory: "6Gi", hostGateway: "192.168.5.2", forgeHost: "forgejo:3000"}},
		{name: "a cpu request equal to the cpu limit answers empty", live: deployment(daemon(`{"requests":{"cpu":"3"},"limits":{"cpu":"3","memory":"6Gi"}}`)), want: liveSizes{cpu: "3", memory: "6Gi", hostGateway: "192.168.5.2", forgeHost: "forgejo:3000"}},
		{name: "an absent cpu request answers empty", live: deployment(daemon(`{"limits":{"cpu":"3","memory":"6Gi"}}`)), want: liveSizes{cpu: "3", memory: "6Gi", hostGateway: "192.168.5.2", forgeHost: "forgejo:3000"}},
		{name: "a missing cpu limit is refused", live: deployment(daemon(`{"requests":{"cpu":"1","memory":"6Gi"},"limits":{"memory":"6Gi"}}`)), wantErr: "--cpu has no live value"},
		{name: "a missing memory limit is refused, requests.memory is not read", live: deployment(daemon(`{"requests":{"cpu":"1","memory":"6Gi"},"limits":{"cpu":"3"}}`)), wantErr: "--memory has no live value"},
		{name: "an absent daemon container is refused", live: deployment(`{"name":"trackerd"}`), wantErr: "--cpu has no live value"},
		{name: "a containers field that is not a list is refused", live: `{"spec":{"template":{"spec":{"containers":"daemon"}}}}`, wantErr: "spec.template.spec.containers is not a list"},
		{name: "a missing host alias is refused, naming --host-gateway", live: `{"spec":{"template":{"spec":{"containers":[` + daemon(`{"limits":{"cpu":"3","memory":"6Gi"}}`) + `]}}}}`, wantErr: "--host-gateway has no live value"},
		{name: "a host alias with an empty ip is refused, naming --host-gateway", live: `{"spec":{"template":{"spec":{"hostAliases":[{"ip":"","hostnames":["host.docker.internal"]}],"containers":[` + daemon(`{"limits":{"cpu":"3","memory":"6Gi"}}`) + `]}}}}`, wantErr: "--host-gateway has no live value"},
		{name: "a hostAliases field that is not a list is refused", live: `{"spec":{"template":{"spec":{"hostAliases":"host.docker.internal","containers":[` + daemon(`{"limits":{"cpu":"3","memory":"6Gi"}}`) + `]}}}}`, wantErr: "hostAliases is not a list"},
		{name: "an args field that is not a list is refused", live: deployment(daemonArgs(`"--forge-host"`, `{"limits":{"cpu":"3","memory":"6Gi"}}`)), wantErr: "args is not a list"},
		{name: "a missing --forge-host is refused, naming --forge-host", live: deployment(daemonArgs(`[]`, `{"limits":{"cpu":"3","memory":"6Gi"}}`)), wantErr: "--forge-host has no live value"},
		{name: "an empty --forge-host value is refused, naming --forge-host", live: deployment(daemonArgs(`["--forge-host",""]`, `{"limits":{"cpu":"3","memory":"6Gi"}}`)), wantErr: "--forge-host has no live value"},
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
