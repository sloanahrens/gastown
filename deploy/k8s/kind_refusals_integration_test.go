//go:build integration

package k8s

import (
	"fmt"
	"strings"
	"testing"
)

type kindRefusal struct {
	name    string
	env     []string
	setup   func(*kindScenario)
	want    string
	forbid  string
	noCalls bool
	check   func(*testing.T, *kindScenario, string)
}

// refusalViolations returns every absence check a refusal broke: a call in a
// noCalls case, the forbidden call text, a cluster created, and a kind config
// written.
func refusalViolations(calls string, noCalls bool, forbid string, hasCluster, hasConfig bool) []string {
	var violations []string
	if noCalls && calls != "" {
		violations = append(violations, "a noCalls case recorded a call")
	}
	if forbid != "" && strings.Contains(calls, forbid) {
		violations = append(violations, fmt.Sprintf("the call log holds forbid %q", forbid))
	}
	if strings.Contains(calls, "kind create") || hasCluster {
		violations = append(violations, "a cluster was created")
	}
	if hasConfig {
		violations = append(violations, "a kind config was written")
	}
	return violations
}

// TestIntegrationKindRefusalViolations drives every absence check to one
// violation and a clean refusal to none.
func TestIntegrationKindRefusalViolations(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		calls      string
		noCalls    bool
		forbid     string
		hasCluster bool
		hasConfig  bool
		want       int
	}{
		{name: "a noCalls case recorded a call", calls: "colima status", noCalls: true, want: 1},
		{name: "a log holding the forbid text", calls: "docker run -d registry:2", forbid: "docker run", want: 1},
		{name: "a log holding kind create", calls: "kind create cluster", want: 1},
		{name: "a cluster exists", hasCluster: true, want: 1},
		{name: "a kind config exists", hasConfig: true, want: 1},
		{name: "a clean refusal", calls: "colima status", forbid: "docker run", want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := refusalViolations(tc.calls, tc.noCalls, tc.forbid, tc.hasCluster, tc.hasConfig)
			if len(got) != tc.want {
				t.Errorf("refusalViolations(%q, noCalls=%v forbid=%q hasCluster=%v hasConfig=%v) = %q, want %d violations",
					tc.calls, tc.noCalls, tc.forbid, tc.hasCluster, tc.hasConfig, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindRefusals holds the up.sh refusals kind_test.sh ran before
// any cluster exists (gt-dti348.22): each names its message and creates no cluster or kind config.
func TestIntegrationKindRefusals(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	busy := func(port string) func(*kindScenario) {
		return func(s *kindScenario) {
			writeStateFile(s.state+"/busy-port", port+"\n")
			writeStateFile(s.state+"/colima-running", "")
		}
	}
	running := func(s *kindScenario) { writeStateFile(s.state+"/colima-running", "") }
	cases := []kindRefusal{
		{name: "colima fails after flipping the docker context", env: []string{"STUB_CTX_FLIP=colima-gt-sbx", "STUB_COLIMA_FAIL=1"}, want: "colima start gt-sbx failed", forbid: "docker run", check: checkColimaFail},
		{name: "someone else owns the gateway port", setup: busy("28443"), want: "28443"},
		{name: "someone else owns the API server port", setup: busy("28444"), want: "GT_K8S_API_PORT"},
		{name: "the API port equals the gateway port", setup: running, env: []string{"GT_K8S_API_PORT=28443"}, want: "GT_K8S_API_PORT and GT_K8S_GATEWAY_PORT"},
		{name: "the API port equals the registry port", setup: running, env: []string{"GT_K8S_API_PORT=5001"}, want: "GT_K8S_API_PORT"},
		{name: "the port probe cannot run", setup: running, env: []string{"STUB_LSOF_FAIL=1"}, want: "cannot probe", forbid: "docker run"},
	}
	for _, port := range []string{"29002&x", "2900a", "0", "65536", "99999", "080"} {
		cases = append(cases, kindRefusal{name: "GT_K8S_API_PORT=" + port, env: []string{"GT_K8S_API_PORT=" + port}, want: "GT_K8S_API_PORT", noCalls: true})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKindScenario(t)
			if tc.setup != nil {
				tc.setup(s)
			}
			out, code, calls := s.run(t, h, tc.env, h.up)
			if code == 0 {
				t.Fatalf("up.sh exited 0, want a refusal; output:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out)
			}
			violations := refusalViolations(calls, tc.noCalls, tc.forbid,
				exists(s.state+"/cluster"), exists(s.state+"/kind-config.yaml"))
			for _, v := range violations {
				t.Errorf("%s; output:\n%s\ncalls:\n%s", v, out, calls)
			}
			if tc.check != nil {
				tc.check(t, s, calls)
			}
		})
	}
}

func checkColimaFail(t *testing.T, s *kindScenario, calls string) {
	if got := strings.TrimSpace(readFile(s.state + "/ctx")); got != "desktop-linux" {
		t.Errorf("docker context = %q after the failed start, want desktop-linux", got)
	}
	for _, frag := range []string{"colima start gt-sbx --activate=false", "docker context use desktop-linux [",
		"DOCKER_HOST= KUBECONFIG=" + s.home + "/gt/.runtime/sbx-k8s/kubeconfig",
		"XDG=" + s.home + "/gt/.runtime/sbx-k8s/xdg", "UMASK="} {
		if !strings.Contains(calls, frag) {
			t.Errorf("call log lacks %q:\n%s", frag, calls)
		}
	}
}
