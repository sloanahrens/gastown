//go:build integration

package k8s

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// guaranteed reports whether the recorded patch sets requests and limits of
// kind[index] to cpu and memory. The ops are split onto their own lines first,
// so the op for that path must carry both pairs: a container with no requests
// or a different limit fails.
func guaranteed(body, kind string, index int, cpu, mem string) bool {
	path := `"path":"/spec/template/spec/` + kind + `/` + strconv.Itoa(index) + `/resources"`
	var ops []string
	for _, op := range strings.Split(strings.ReplaceAll(body, `},{"op"`, "}\n{\"op\""), "\n") {
		if strings.Contains(op, path) {
			ops = append(ops, op)
		}
	}
	joined := strings.Join(ops, "\n")
	return strings.Contains(joined, `"requests":{"cpu":"`+cpu+`","memory":"`+mem+`"}`) &&
		strings.Contains(joined, `"limits":{"cpu":"`+cpu+`","memory":"`+mem+`"}`)
}

// opsOn counts the resources ops a recorded patch carries, one per container
// or init container.
func opsOn(body string) int {
	return strings.Count(body, `/resources"`)
}

// absentFile is a patch file a run must not write, named for the check that
// reports it.
type absentFile struct {
	name, path string
}

// absentText is a call-log line or output text a run must not produce, named
// for the check that reports it.
type absentText struct {
	name, text string
}

// resourceAbsence returns the names of the absence checks a run broke: each
// named file that exists, each named call text in the call log and each named
// output text.
func resourceAbsence(calls, out string, files []absentFile, forbidCalls, forbidOuts []absentText) []string {
	var v []string
	for _, f := range files {
		if exists(f.path) {
			v = append(v, f.name)
		}
	}
	for _, c := range forbidCalls {
		if strings.Contains(calls, c.text) {
			v = append(v, c.name)
		}
	}
	for _, o := range forbidOuts {
		if strings.Contains(out, o.text) {
			v = append(v, o.name)
		}
	}
	return v
}

// TestIntegrationKindGuaranteed drives guaranteed through a matching pair, an
// init container, a second op, a different limit, a missing half and a missing
// index, kind or op.
func TestIntegrationKindGuaranteed(t *testing.T) {
	t.Parallel()
	const pair = `{"requests":{"cpu":"500m","memory":"1Gi"},"limits":{"cpu":"500m","memory":"1Gi"}}`
	op := func(kind string, index int, res string) string {
		return `{"op":"add","path":"/spec/template/spec/` + kind + `/` + strconv.Itoa(index) + `/resources","value":` + res + `}`
	}
	patch := func(ops ...string) string { return "[" + strings.Join(ops, ",") + "]" }
	cases := []struct {
		name  string
		body  string
		kind  string
		index int
		cpu   string
		mem   string
		want  bool
	}{
		{name: "a container with requests equal to limits", body: patch(op("containers", 0, pair)), kind: "containers", index: 0, cpu: "500m", mem: "1Gi", want: true},
		{name: "an init container with requests equal to limits", body: patch(op("initContainers", 0, pair)), kind: "initContainers", index: 0, cpu: "500m", mem: "1Gi", want: true},
		{name: "the second container on its own op", body: patch(op("containers", 0, pair), op("containers", 1, pair)), kind: "containers", index: 1, cpu: "500m", mem: "1Gi", want: true},
		{name: "a different limit", body: patch(op("containers", 0, `{"requests":{"cpu":"500m","memory":"1Gi"},"limits":{"cpu":"100m","memory":"1Gi"}}`)), kind: "containers", index: 0, cpu: "500m", mem: "1Gi", want: false},
		{name: "no requests", body: patch(op("containers", 0, `{"limits":{"cpu":"500m","memory":"1Gi"}}`)), kind: "containers", index: 0, cpu: "500m", mem: "1Gi", want: false},
		{name: "no limits", body: patch(op("containers", 0, `{"requests":{"cpu":"500m","memory":"1Gi"}}`)), kind: "containers", index: 0, cpu: "500m", mem: "1Gi", want: false},
		{name: "a pair on another index", body: patch(op("containers", 1, pair)), kind: "containers", index: 0, cpu: "500m", mem: "1Gi", want: false},
		{name: "a pair on another kind", body: patch(op("containers", 0, pair)), kind: "initContainers", index: 0, cpu: "500m", mem: "1Gi", want: false},
		{name: "an empty patch", body: "[]", kind: "containers", index: 0, cpu: "500m", mem: "1Gi", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := guaranteed(tc.body, tc.kind, tc.index, tc.cpu, tc.mem); got != tc.want {
				t.Errorf("guaranteed(%q, %q, %d, %q, %q) = %v, want %v", tc.body, tc.kind, tc.index, tc.cpu, tc.mem, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindOpsOn counts resources ops in recorded patches: none, one
// and one per container and init container.
func TestIntegrationKindOpsOn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want int
	}{
		{name: "an empty patch", body: "[]", want: 0},
		{name: "an op that sets no resources", body: `[{"op":"add","path":"/spec/template/spec/nodeSelector","value":{}}]`, want: 0},
		{name: "one container", body: `[{"op":"add","path":"/spec/template/spec/containers/0/resources","value":{}}]`, want: 1},
		{name: "two containers and an init container", body: `[{"op":"add","path":"/spec/template/spec/containers/0/resources","value":{}},{"op":"add","path":"/spec/template/spec/containers/1/resources","value":{}},{"op":"add","path":"/spec/template/spec/initContainers/0/resources","value":{}}]`, want: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := opsOn(tc.body); got != tc.want {
				t.Errorf("opsOn(%q) = %d, want %d", tc.body, got, tc.want)
			}
		})
	}
}

// TestIntegrationKindResourceAbsence drives each absence check to its violation
// and a clean run to none, comparing the exact names returned.
func TestIntegrationKindResourceAbsence(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	present, missing := d+"/patch-gateway", d+"/patch-controller"
	writeStateFile(present, "[]")
	call := absentText{"the gateway is not patched after the stop", "patch statefulset/openshell"}
	forbidOut := absentText{"a failed read is not reported as an empty pod", "has no containers to size"}
	cases := []struct {
		name  string
		calls string
		out   string
		path  string
		want  []string
	}{
		{name: "a clean run", path: missing},
		{name: "a patch file written", path: present, want: []string{"the controller is not patched"}},
		{name: "a forbidden call logged", calls: "kubectl patch statefulset/openshell [", path: missing, want: []string{call.name}},
		{name: "a forbidden output printed", out: "statefulset/openshell has no containers to size", path: missing, want: []string{forbidOut.name}},
		{name: "every broken check reported in order", calls: "kubectl patch statefulset/openshell [", out: "has no containers to size", path: present,
			want: []string{"the controller is not patched", call.name, forbidOut.name}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := resourceAbsence(tc.calls, tc.out,
				[]absentFile{{"the controller is not patched", tc.path}}, []absentText{call}, []absentText{forbidOut})
			if !slices.Equal(got, tc.want) {
				t.Errorf("resourceAbsence(...) = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestIntegrationKindResources holds the gateway and controller resource
// patches, a pod with a sidecar and an init container, a controller pod
// without the named container, and a pod whose containers cannot be read or are
// empty.
func TestIntegrationKindResources(t *testing.T) {
	t.Parallel()
	h := newKindHarness(t)

	t.Run("fresh up", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, nil, h.up)
		gw := readFileOr(s.state+"/patch-gateway", "")
		ct := readFileOr(s.state+"/patch-controller", "")
		reportFailedChecks(t, []kindCheck{
			{"fresh up exits 0", code == 0},
			{"the gateway statefulset is patched once", strings.Count(calls, "patch statefulset/openshell") == 1},
			{"the gateway is patched after the chart install", before(calls, "helm upgrade --install", "patch statefulset/openshell")},
			{"the gateway is patched before its rollout is awaited", before(calls, "patch statefulset/openshell", "rollout status statefulset/openshell")},
			{"the gateway's container has requests equal to limits (500m, 1Gi)", guaranteed(gw, "containers", 0, "500m", "1Gi")},
			{"the gateway patch covers its one container", opsOn(gw) == 1},
			{"the controller deployment is patched once with the pair", strings.Count(calls, "patch deployment/agent-sandbox-controller") == 1},
			{"the controller resources are patched before its rollout is awaited", before(calls, "patch deployment/agent-sandbox-controller", "rollout status deployment/agent-sandbox-controller")},
			{"the controller's container has requests equal to limits (100m, 128Mi)", guaranteed(ct, "containers", 0, "100m", "128Mi")},
			{"the controller patch covers its one container", opsOn(ct) == 1},
		}, out, calls)
	})

	t.Run("a cluster with no openshell release is a first install", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		existingCluster(s)
		out, code, calls := s.run(t, h, nil, h.up)
		ct := readFileOr(s.state+"/patch-controller", "")
		reportFailedChecks(t, []kindCheck{
			{"a cluster with no release exits 0", code == 0},
			{"the controller's container has requests equal to limits (100m, 128Mi)", guaranteed(ct, "containers", 0, "100m", "128Mi")},
		}, out, calls)
	})

	t.Run("every container and init container of a control-plane pod gets requests equal to limits", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_GATEWAY_CONTAINERS=openshell gateway-proxy", "STUB_GATEWAY_INIT=migrate"}, h.up)
		gw := readFileOr(s.state+"/patch-gateway", "")
		reportFailedChecks(t, []kindCheck{
			{"a pod with a sidecar and an init container still comes up", code == 0},
			{"the gateway container has the pair", guaranteed(gw, "containers", 0, "500m", "1Gi")},
			{"the sidecar container has the pair", guaranteed(gw, "containers", 1, "500m", "1Gi")},
			{"the init container has the pair", guaranteed(gw, "initContainers", 0, "500m", "1Gi")},
			{"the patch covers every container and init container", opsOn(gw) == 3},
		}, out, calls)
	})

	t.Run("a controller pod without the named container stops the run", func(t *testing.T) {
		t.Parallel()
		s := newKindScenario(t)
		out, code, calls := s.run(t, h, []string{"STUB_CONTROLLER_CONTAINERS=other-container"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the run stops", code != 0},
			{"the failure names the container it looked for", strings.Contains(out, "no container named agent-sandbox-controller")},
			{"the failure lists the containers present", strings.Contains(out, "it has: other-container")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out,
			[]absentFile{{"the controller is not patched", s.state + "/patch-controller"}},
			[]absentText{{"the gateway is not patched after the stop", "patch statefulset/openshell"}},
			nil), out, calls)
	})

	t.Run("a pod whose containers cannot be read is not reported as sized", func(t *testing.T) {
		t.Parallel()
		unreadable := newKindScenario(t)
		out, code, calls := unreadable.run(t, h, []string{"STUB_GATEWAY_READ_FAILS=1"}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the run stops when the read fails", code != 0},
			{"the failure is reported as an error naming the read", strings.Contains(out, "error: cannot read the containers of statefulset/openshell")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out,
			[]absentFile{{"no gateway patch is applied after a failed read", unreadable.state + "/patch-gateway"}},
			nil,
			[]absentText{{"a failed read is not reported as an empty pod", "has no containers to size"}}), out, calls)

		empty := newKindScenario(t)
		out, code, calls = empty.run(t, h, []string{"STUB_GATEWAY_CONTAINERS="}, h.up)
		reportFailedChecks(t, []kindCheck{
			{"the run stops on an empty container list", code != 0},
			{"the failure says the pod has no containers to size", strings.Contains(out, "has no containers to size")},
		}, out, calls)
		reportViolations(t, resourceAbsence(calls, out,
			[]absentFile{{"no gateway patch is applied to an empty list", empty.state + "/patch-gateway"}},
			nil, nil), out, calls)
	})
}
