//go:build integration

package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// callsWith counts the call-log lines holding sub, as grep -c -F does.
func callsWith(calls, sub string) int {
	n := 0
	for _, line := range strings.Split(calls, "\n") {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

// TestIntegrationKindCallsWith counts matching call-log lines: none, one, a
// text repeated on one line and two lines.
func TestIntegrationKindCallsWith(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		calls string
		sub   string
		want  int
	}{
		{name: "no matching line", calls: "kubectl get nodes [", sub: "helm upgrade", want: 0},
		{name: "one matching line", calls: "kubectl apply -f priority-classes.yaml [", sub: "priority-classes.yaml", want: 1},
		{name: "a text twice on one line counts once", calls: "x a a [", sub: "a", want: 1},
		{name: "two matching lines", calls: "kubectl get nodes [\nkubectl get nodes [", sub: "get nodes", want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := callsWith(tc.calls, tc.sub); got != tc.want {
				t.Errorf("callsWith(%q, %q) = %d, want %d", tc.calls, tc.sub, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindFirstInstall holds the layout, first-install objects and
// gt-bootstrap read cases kind_test.sh ran.
func TestIntegrationKindFirstInstall(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)
	sum := sha256.Sum256([]byte(readFile(h.root + "/deploy/k8s/values/kind.yaml")))
	digest := hex.EncodeToString(sum[:])
	marker := "0.1.12:" + digest
	patchArgs := `-n agent-sandbox-system patch deployment agent-sandbox-controller --type merge -p {"spec":{"template":{"spec":{"nodeSelector":{"gt.dev/pool":"core"}}}}}`

	t.Run("an existing cluster without the three-node layout", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/no-layout", "")
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a cluster without the pools is refused", code != 0},
			{"the message says how to rebuild it", strings.Contains(out, "down.sh")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"nothing is installed into the half-configured cluster", "helm upgrade --install"},
			{"the priority classes are not applied to it either", "priority-classes.yaml"},
		}, []absentText{
			{"a missing layout is reported as missing, not as a kubectl error", "cannot list the nodes"},
		}), out, calls)
	})

	t.Run("an existing cluster whose node query fails", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/kubectl-down", "")
		out, code, calls := s.run(t, h, nil, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a failing node query fails the run", code != 0},
			{"the failure names the kubectl error, not a missing layout", strings.Contains(out, "cannot list the nodes")},
			{"the kubectl error text is shown", strings.Contains(out, "connection to the server")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil,
			[]absentText{{"nothing is installed after a failing node query", "helm upgrade --install"}},
			[]absentText{{"a failing node query does not claim the layout is missing", "lacks the core and sandbox nodes"}}), out, calls)
	})

	t.Run("a deployed release is not a first install", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		writeStateFile(s.state+"/helm-release", "")
		writeStateFile(s.state+"/marker", marker)
		out, code, calls := s.run(t, h, nil, h.up)
		rt := s.home + "/gt/.runtime/sbx-k8s"
		reportFailedChecks(t, []kindCheck{
			{"a rerun on a deployed release exits 0", code == 0},
			{"the rerun names the deployer for the in-cluster objects", strings.Contains(out, "gt town cluster apply --cluster gt-sbx")},
			{"the rerun still applies metrics-server", callsWith(calls, "kubectl apply -f "+rt+"/metrics-server-v0.9.0.yaml") == 1},
			{"the rerun still patches the metrics-server flag", callsWith(calls, "patch deployment metrics-server") == 1},
			{"the rerun still waits on the metrics-server rollout", strings.Contains(calls, "rollout status deployment/metrics-server")},
			{"the rerun still writes the registry mirror to hosts.toml", strings.Contains(readFileOr(s.state+"/hosts.toml", ""), `server = "http://gt-registry:5000"`)},
			{"the rerun still exports the client key as mode 600", hasPerm(rt+"/xdg/openshell/gateways/k8s/mtls/tls.key", 0o600)},
			{"the deployer line names the NodePort and the control-plane Services", strings.Contains(out, "the gateway NodePort and the control-plane Services are applied by gt town cluster apply")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"the rerun applies no priority classes", "priority-classes.yaml"},
			{"the rerun downloads no agent-sandbox manifest", "agent-sandbox/releases/download"},
			{"the rerun applies no agent-sandbox manifest", "kubectl apply -f " + rt + "/agent-sandbox-v1.0.7.yaml"},
			{"the rerun patches no agent-sandbox controller", "agent-sandbox-controller"},
			{"the rerun sets no controller nodeSelector", "nodeSelector"},
			{"the rerun waits on no agent-sandbox rollout", "rollout status deployment/agent-sandbox-controller"},
			{"the rerun makes no helm call for an unchanged chart", "helm upgrade"},
			{"the rerun applies no gateway NodePort", "gateway-nodeport.yaml"},
			{"the rerun applies no control-plane Services", "values/kind/control-plane-services.yaml"},
			{"the rerun writes no gt-bootstrap marker", "create configmap gt-bootstrap"},
		}, nil), out, calls)
	})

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

	t.Run("a failing gt-bootstrap read stops the run", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, []string{"STUB_BOOTSTRAP_READ_FAILS=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"a failing gt-bootstrap read stops the run", code != 0},
			{"the failure names the gt-bootstrap read", strings.Contains(out, "cannot read the gt-bootstrap ConfigMap")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out, nil, []absentText{
			{"no helm call runs before the gt-bootstrap read", "helm list"},
			{"no apply runs after a failed gt-bootstrap read", "apply"},
			{"no helm upgrade runs after a failed gt-bootstrap read", "helm upgrade"},
		}, nil), out, calls)
	})
}
