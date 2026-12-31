//go:build integration

package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// helmUpgradeCalls counts call-log lines that start with helm upgrade, as grep
// -c '^helm upgrade' does.
func helmUpgradeCalls(calls string) int {
	n := 0
	for _, line := range strings.Split(calls, "\n") {
		if strings.HasPrefix(line, "helm upgrade") {
			n++
		}
	}
	return n
}

// TestIntegrationKindHelmUpgradeCalls counts call-log lines with the helm
// upgrade prefix: none, a helm list call, a mention mid-line, one and two.
func TestIntegrationKindHelmUpgradeCalls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		calls string
		want  int
	}{
		{name: "no helm call", calls: "kubectl get nodes [", want: 0},
		{name: "a helm list call", calls: "helm list [", want: 0},
		{name: "a helm upgrade word mid-line", calls: "kubectl apply -f helm upgrade [", want: 0},
		{name: "one helm upgrade call", calls: "helm upgrade --install openshell [", want: 1},
		{name: "two helm upgrade calls", calls: "helm upgrade --install a [\nhelm upgrade b [", want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := helmUpgradeCalls(tc.calls); got != tc.want {
				t.Errorf("helmUpgradeCalls(%q) = %d, want %d", tc.calls, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindRelease holds the helm release cases kind_test.sh ran: an
// installed release is never upgraded, a set force flag on it is refused, and
// a marker without a deployed release stops the run instead of upgrading.
func TestIntegrationKindRelease(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	sum := sha256.Sum256([]byte(readFile(h.root + "/deploy/k8s/values/kind.yaml")))
	digest := hex.EncodeToString(sum[:])
	marker := "0.1.12:" + digest
	oldChart := "0.1.3:" + digest
	oldValues := "0.1.12:" + strings.Repeat("0", 64)
	const rebuild = "deploy/k8s/kind/down.sh && deploy/k8s/kind/up.sh"
	deployed := func(s *kindScenario) {
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		writeStateFile(s.state+"/marker", marker)
	}

	t.Run("a fresh cluster runs helm once and records the marker", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a fresh cluster exits 0", code == 0},
			{"a fresh cluster runs helm once", helmUpgradeCalls(calls) == 1},
			{"the marker records the chart version and the values digest", readFileOr(s.state+"/marker", "") == marker},
			{"the marker is written through a configmap named gt-bootstrap", strings.Contains(calls, "create configmap gt-bootstrap")},
		}, out, calls)
	})

	t.Run("an unchanged chart and values make no helm call on a deployed release", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		deployed(s)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"an unchanged chart and values make no helm call", helmUpgradeCalls(calls) == 0},
			{"the skip says why", strings.Contains(out, "not running helm")},
			{"the skipped run still succeeds and reaches a healthy gateway", code == 0},
			{"the marker is left as it was", readFileOr(s.state+"/marker", "") == marker},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"a skipped run on a finished install applies no NodePort", "gateway-nodeport.yaml"},
			{"a skipped run on a finished install writes no marker", "create configmap gt-bootstrap"},
		}, nil), out, calls)
	})

	t.Run("a changed values digest runs no helm on a deployed release", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		writeStateFile(s.state+"/marker", oldValues)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a changed values digest runs no helm on a deployed release", helmUpgradeCalls(calls) == 0},
			{"a changed values digest says it is not running helm", strings.Contains(out, "not running helm")},
			{"a changed values digest names the deployer", strings.Contains(out, "gt town cluster apply --cluster gt-sbx")},
			{"a changed values digest exits 0", code == 0},
			{"a changed values digest leaves the marker unchanged", readFileOr(s.state+"/marker", "") == oldValues},
		}, out, calls)
	})

	t.Run("a changed chart version runs no helm on a deployed release", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		writeStateFile(s.state+"/marker", oldChart)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a changed chart version runs no helm on a deployed release", helmUpgradeCalls(calls) == 0},
			{"a changed chart version says it is not running helm", strings.Contains(out, "not running helm")},
			{"a changed chart version names the deployer", strings.Contains(out, "gt town cluster apply --cluster gt-sbx")},
			{"a changed chart version exits 0", code == 0},
			{"a changed chart version leaves the marker unchanged", readFileOr(s.state+"/marker", "") == oldChart},
		}, out, calls)
	})

	t.Run("GT_K8S_FORCE_HELM on a deployed release is refused", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		deployed(s)
		out, code, calls := s.run(t, h, []string{"GT_K8S_FORCE_HELM=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"GT_K8S_FORCE_HELM on a deployed release fails the run", code != 0},
			{"the refusal names GT_K8S_FORCE_HELM", strings.Contains(out, "GT_K8S_FORCE_HELM")},
			{"the refusal says up.sh never upgrades an installed cluster", strings.Contains(out, "never upgrades an installed cluster")},
			{"GT_K8S_FORCE_HELM runs no helm upgrade", helmUpgradeCalls(calls) == 0},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"GT_K8S_FORCE_HELM applies no manifest", "kubectl apply"},
		}, nil), out, calls)
	})

	t.Run("GT_K8S_FORCE_HELM on a first install still installs the chart once", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"GT_K8S_FORCE_HELM=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"GT_K8S_FORCE_HELM on a first install still installs the chart once", helmUpgradeCalls(calls) == 1},
			{"GT_K8S_FORCE_HELM on a first install exits 0", code == 0},
		}, out, calls)
	})

	t.Run("a marker with no release stops the run", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/marker", marker)
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a marker with no release stops the run", code != 0},
			{"the stop names the marker and the missing deployed release", strings.Contains(out, "has a gt-bootstrap marker and no deployed openshell release")},
			{"the stop names the rebuild", strings.Contains(out, rebuild)},
			{"a marker with no release runs no helm upgrade", helmUpgradeCalls(calls) == 0},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"a marker with no release applies no manifest", "kubectl apply"},
		}, nil), out, calls)
	})

	t.Run("a marker with an undeployed release stops the run", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		deployed(s)
		out, code, calls := s.run(t, h, []string{"STUB_HELM_FAILED=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a marker with an undeployed release stops the run", code != 0},
			{"the stop on an undeployed release names the rebuild", strings.Contains(out, rebuild)},
			{"a marker with an undeployed release runs no helm upgrade", helmUpgradeCalls(calls) == 0},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"a marker with an undeployed release applies no manifest", "kubectl apply"},
		}, nil), out, calls)
	})

	t.Run("an undeployed release with no marker is a first install", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		out, code, calls := s.run(t, h, []string{"STUB_HELM_FAILED=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"an undeployed release with no marker is a first install", code == 0},
			{"an undeployed release with no marker runs helm upgrade --install once", callsWith(calls, "helm upgrade --install") == 1},
		}, out, calls)
	})
}
