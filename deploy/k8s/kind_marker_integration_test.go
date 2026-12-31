//go:build integration

package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// TestIntegrationKindMarker holds the gt-bootstrap marker and release-list
// cases kind_test.sh ran: a cluster with no release, a first install that
// stopped before the two applies, and a failed helm list.
func TestIntegrationKindMarker(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	sum := sha256.Sum256([]byte(readFile(h.root + "/deploy/k8s/values/kind.yaml")))
	marker := "0.1.12:" + hex.EncodeToString(sum[:])
	patchArgs := `-n agent-sandbox-system patch deployment agent-sandbox-controller --type merge -p {"spec":{"template":{"spec":{"nodeSelector":{"gt.dev/pool":"core"}}}}}`

	t.Run("a cluster with no openshell release is a first install", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, h.up)
		rt := s.home + "/gt/.runtime/sbx-k8s"
		reportFailedChecks(t, []kindCheck{
			{"a cluster with no release exits 0", code == 0},
			{"the priority classes are applied once", callsWith(calls, "priority-classes.yaml") == 1},
			{"the priority classes are applied before the chart", before(calls, "priority-classes.yaml", "helm upgrade --install")},
			{"the agent-sandbox manifest is applied once", callsWith(calls, "kubectl apply -f "+rt+"/agent-sandbox-v1.0.7.yaml") == 1},
			{"the controller gets the core nodeSelector once", callsWith(calls, patchArgs) == 1},
			{"the controller is patched once with the guaranteed pair", callsWith(calls, "patch deployment/agent-sandbox-controller") == 1},
			{"the controller rollout is awaited", strings.Contains(calls, "rollout status deployment/agent-sandbox-controller")},
			{"the chart is installed once", callsWith(calls, "helm upgrade --install") == 1},
			{"the NodePort is applied once on a first install", callsWith(calls, "gateway-nodeport.yaml") == 1},
			{"the control-plane Services are applied once on a first install", callsWith(calls, "values/kind/control-plane-services.yaml") == 1},
			{"the gt-bootstrap marker is written once on a first install", callsWith(calls, "create configmap gt-bootstrap") == 1},
			{"the marker follows the two applies", before(calls, "values/kind/control-plane-services.yaml", "create configmap gt-bootstrap")},
			{"the marker records the chart version and values digest", readFileOr(s.state+"/marker", "") == marker},
			{"the metrics-server flag is patched on a first install", callsWith(calls, "patch deployment metrics-server") == 1},
			{"the registry mirror is written to hosts.toml on a first install", strings.Contains(readFileOr(s.state+"/hosts.toml", ""), `server = "http://gt-registry:5000"`)},
			{"the client key is exported as mode 600 on a first install", hasPerm(rt+"/xdg/openshell/gateways/k8s/mtls/tls.key", 0o600)},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, nil,
			[]absentText{{"a first install prints no deployer line", "gt town cluster apply"}}), out, calls)
	})

	t.Run("a first install that stopped before the two applies is completed by the next run", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, []string{"STUB_NODEPORT_APPLY_FAILS=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a first run whose NodePort apply fails exits non-zero", code != 0},
			{"the failed run has installed the chart", callsWith(calls, "helm upgrade --install") == 1},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out,
			[]absentFile{{"the failed run leaves no gt-bootstrap marker", s.state + "/marker"}},
			nil, nil), out, calls)

		writeStateFile(s.calls, "")
		out, code, calls = s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the next run exits 0", code == 0},
			{"the next run says it is not running helm", strings.Contains(out, "not running helm")},
			{"the next run applies the gateway NodePort", callsWith(calls, "gateway-nodeport.yaml") == 1},
			{"the next run applies the control-plane Services", callsWith(calls, "values/kind/control-plane-services.yaml") == 1},
			{"the next run writes the gt-bootstrap marker", callsWith(calls, "create configmap gt-bootstrap") == 1},
			{"the next run records the chart marker", readFileOr(s.state+"/marker", "") == marker},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil,
			[]absentText{{"the next run makes no helm upgrade", "helm upgrade"}}, nil), out, calls)
	})

	t.Run("a failed helm list is not a first install: the run stops before anything is applied", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		out, code, calls := s.run(t, h, []string{"STUB_HELM_LIST_FAILS_FROM=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a helm list that exits non-zero stops the run", code != 0},
			{"the failure names the helm list query", strings.Contains(out, "helm list --namespace openshell --deployed failed")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"no apply runs after a failed helm list", "kubectl apply"},
			{"no patch runs after a failed helm list", "patch"},
			{"no helm upgrade runs after a failed helm list", "helm upgrade"},
		}, nil), out, calls)
	})
}
