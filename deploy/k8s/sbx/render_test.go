package sbx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
)

const (
	renderChartDir   = "deploy/cache/openshell"
	renderValuesPath = "deploy/k8s/values/kind.yaml"
)

// renderValues is the values file every render test hashes into the marker.
var renderValues = []byte("agentSandbox:\n  preflight:\n    enabled: true\n")

// renderInputs is Inputs over the two trimmed fixtures and renderValues, with
// the runner's calls recorded into calls.
func renderInputs(sandbox, chartRaw []byte, calls *[]runnerCall) Inputs {
	return Inputs{
		Read: func(path string) ([]byte, error) {
			switch path {
			case fixturePath:
				return sandbox, nil
			case renderValuesPath:
				return renderValues, nil
			}
			return nil, fmt.Errorf("unexpected read of %s", path)
		},
		Run:              outputRunner(calls, chartRaw, nil),
		AgentSandboxPath: fixturePath,
		ChartDir:         renderChartDir,
		ValuesPath:       renderValuesPath,
	}
}

// joinDocs is the ordered list as one byte stream, so two renders compare byte
// for byte.
func joinDocs(objects []k8s.StaticObject) []byte {
	var out []byte
	for _, object := range objects {
		out = append(out, object.Doc...)
		out = append(out, "\n---\n"...)
	}
	return out
}

func objectKeys(objects []k8s.StaticObject) []string {
	keys := make([]string, len(objects))
	for i, object := range objects {
		keys[i] = objectKey(object)
	}
	return keys
}

// agentSandboxKeys is the key of each fixture document in document order, except
// the Namespace the render places ahead of the PriorityClasses.
func agentSandboxKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var keys []string
	for _, doc := range splitDocuments(raw) {
		var document struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal(doc, &document); err != nil {
			t.Fatalf("parsing a fixture document: %v", err)
		}
		key := document.Kind + "/" + document.Metadata.Name
		if document.Metadata.Namespace != "" {
			key = document.Kind + "/" + document.Metadata.Namespace + "/" + document.Metadata.Name
		}
		if document.Kind != "Namespace" {
			keys = append(keys, key)
		}
	}
	return keys
}

// The composed set places every object in the apply order, from the namespaces
// through the bootstrap marker.
func TestSbxRenderOrder(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	want := []string{
		"Namespace/agent-sandbox-system",
		"Namespace/openshell",
		"PriorityClass/gt-control-plane",
		"PriorityClass/gt-sandbox",
		"PriorityClass/gt-ci-gate",
		"PriorityClass/gt-ci",
	}
	want = append(want, agentSandboxKeys(t, sandbox)...)
	want = append(want,
		"StatefulSet/openshell/openshell",
		"Service/openshell/openshell",
		"Service/openshell/openshell-nodeport",
		"Service/openshell/control-plane",
		"Service/openshell/forgejo",
		"Service/openshell/tracker",
		"PersistentVolumeClaim/openshell/gt-cache",
		"ConfigMap/openshell/gt-bootstrap",
	)
	if got := objectKeys(set.Objects); !slices.Equal(got, want) {
		t.Errorf("Objects = %q,\nwant %q", got, want)
	}
}

// The openshell Namespace is built with the label the live one carries.
func TestSbxRenderOpenshellNamespace(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	var namespace struct {
		Metadata struct {
			Labels map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
	}
	object, ok := findStatic(set.Objects, "Namespace", openshellName)
	if !ok {
		t.Fatalf("Objects holds no Namespace %s", openshellName)
	}
	if err := yaml.Unmarshal(object.Doc, &namespace); err != nil {
		t.Fatalf("parsing the openshell Namespace: %v", err)
	}
	if namespace.Metadata.Labels["name"] != openshellName {
		t.Errorf("the openshell Namespace labels = %v, want name=%s", namespace.Metadata.Labels, openshellName)
	}
}

// Two renders of the same inputs are byte-identical.
func TestSbxRenderDeterministic(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	chartRaw := readChartFixture(t)
	var firstCalls, secondCalls []runnerCall
	first, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &firstCalls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("first renderSet(): %v", err)
	}
	second, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &secondCalls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("second renderSet(): %v", err)
	}
	if len(first.Objects) != len(second.Objects) {
		t.Fatalf("the renders hold %d and %d objects", len(first.Objects), len(second.Objects))
	}
	if !bytes.Equal(joinDocs(first.Objects), joinDocs(second.Objects)) {
		t.Errorf("two renders of the same inputs differ")
	}
	if !slices.Equal(first.Secrets, second.Secrets) {
		t.Errorf("Secrets = %q and %q", first.Secrets, second.Secrets)
	}
}

// A second object with the same kind, namespace and name is refused, naming it.
func TestSbxRenderRefusesADuplicate(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	// The chart output carrying its own gt-bootstrap ConfigMap collides with
	// the marker the render writes.
	chartRaw := chartOf(string(readChartFixture(t)), `apiVersion: v1
kind: ConfigMap
metadata:
  name: gt-bootstrap
  namespace: openshell
data:
  helm: "0.1.4:planted"
`)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &calls), k8s.SbxStatic, digestOf(sandbox))
	if err == nil {
		t.Fatalf("renderSet() = %d objects, nil error; want the duplicate refusal", len(set.Objects))
	}
	if want := "ConfigMap/openshell/gt-bootstrap"; !strings.Contains(err.Error(), "duplicate object "+want) {
		t.Errorf("error %q does not name the duplicate %s", err, want)
	}
	if len(set.Objects) != 0 || set.Secrets != nil {
		t.Errorf("renderSet() returned %+v beside the error", set)
	}
}

// The marker carries the chart version and the values file's digest, no Secret
// is placed, and Secrets names the chart's Secrets and nothing else.
func TestSbxRenderBootstrapMarker(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	object, ok := findStatic(set.Objects, "ConfigMap", bootstrapConfigMap)
	if !ok {
		t.Fatalf("Objects holds no ConfigMap %s", bootstrapConfigMap)
	}
	var configMap struct {
		Metadata struct {
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
		Data map[string]string `yaml:"data"`
	}
	if err := yaml.Unmarshal(object.Doc, &configMap); err != nil {
		t.Fatalf("parsing %s: %v", bootstrapConfigMap, err)
	}
	if want := openshellName; configMap.Metadata.Namespace != want {
		t.Errorf("%s namespace = %q, want %q", bootstrapConfigMap, configMap.Metadata.Namespace, want)
	}
	if want := ChartVersion + ":" + digestOf(renderValues); configMap.Data[bootstrapMarkerKey] != want {
		t.Errorf("%s data.%s = %q, want %q", bootstrapConfigMap, bootstrapMarkerKey, configMap.Data[bootstrapMarkerKey], want)
	}
	for _, object := range set.Objects {
		if object.Kind == "Secret" {
			t.Errorf("Objects holds the Secret %s", object.Name)
		}
	}
	wantSecrets := []string{
		"openshell-credential-storage-key-encryption-key",
		"openshell-server-tls",
		"openshell-client-tls",
		"openshell-jwt-keys",
	}
	if !slices.Equal(set.Secrets, wantSecrets) {
		t.Errorf("Secrets = %q, want %q", set.Secrets, wantSecrets)
	}
}

// Render itself checks the agent-sandbox bytes against the release's pin.
func TestSbxRenderChecksThePinnedManifest(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := Render(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls))
	if err == nil {
		t.Fatalf("Render(fixture) = %d objects, nil error; want the pin refusal", len(set.Objects))
	}
	if !strings.Contains(err.Error(), AgentSandboxSHA256) {
		t.Errorf("error %q does not name the pin %s", err, AgentSandboxSHA256)
	}
	if len(set.Objects) != 0 || set.Secrets != nil {
		t.Errorf("Render() returned %+v beside the error", set)
	}
}

// hasRef reports whether refs holds the named object.
func hasRef(refs []ObjectRef, kind, namespace, name string) bool {
	for _, ref := range refs {
		if ref.Kind == kind && ref.Namespace == namespace && ref.Name == name {
			return true
		}
	}
	return false
}

// Runtime names a member of each class of object the sandbox cluster creates
// itself, and not a lookalike of a bootstrap ClusterRole.
func TestSbxRuntimeNamesTheClusterObjects(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	// The gateway and cache-trim objects.
	for _, ref := range []ObjectRef{
		{Kind: "NetworkPolicy", Namespace: openshellName, Name: "openshell-sandbox-supervisors"},
		{Kind: "Job", Namespace: openshellName, Name: "gt-cache-trim-gt-cache"},
	} {
		if !hasRef(set.Runtime, ref.Kind, ref.Namespace, ref.Name) {
			t.Errorf("Runtime holds no %+v", ref)
		}
	}
	// The five namespaces.
	for _, name := range []string{"default", "kube-system", "kube-public", "kube-node-lease", "local-path-storage"} {
		if !hasRef(set.Runtime, "Namespace", "", name) {
			t.Errorf("Runtime holds no Namespace %s", name)
		}
	}
	// The local-path storage objects.
	if !hasRef(set.Runtime, "Deployment", "local-path-storage", "local-path-provisioner") {
		t.Errorf("Runtime holds no local-path provisioner")
	}
	// The fixed-name cluster-scoped objects.
	if !hasRef(set.Runtime, "ClusterRole", "", "admin") {
		t.Errorf("Runtime holds no ClusterRole admin")
	}
	if !hasRef(set.Runtime, "ClusterRoleBinding", "", "cluster-admin") {
		t.Errorf("Runtime holds no ClusterRoleBinding cluster-admin")
	}
	if hasRef(set.Runtime, "ClusterRole", "", "admin-reader") {
		t.Errorf("Runtime holds the lookalike ClusterRole admin-reader")
	}
}

// Runtime and the rendered Objects never name the same object.
func TestSbxRuntimeDoesNotOverlapObjects(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	rendered := make(map[string]bool, len(set.Objects))
	for _, object := range set.Objects {
		rendered[objectKey(object)] = true
	}
	for _, ref := range set.Runtime {
		key := objectKey(k8s.StaticObject{Kind: ref.Kind, Namespace: ref.Namespace, Name: ref.Name})
		if rendered[key] {
			t.Errorf("Runtime names the rendered object %s", key)
		}
	}
}

// A caller that changes the Runtime it got does not change the next render.
func TestSbxRuntimeIsACopy(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	chartRaw := readChartFixture(t)
	var firstCalls, secondCalls []runnerCall
	first, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &firstCalls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("first renderSet(): %v", err)
	}
	before := slices.Clone(first.Runtime)
	if len(before) == 0 {
		t.Fatal("Runtime is empty")
	}
	first.Runtime[0] = ObjectRef{Kind: "ClusterRole", Name: "planted"}
	second, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &secondCalls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("second renderSet(): %v", err)
	}
	if !slices.Equal(second.Runtime, before) {
		t.Errorf("a change to one render's Runtime changed the next render's Runtime")
	}
}

// IsRuntime is true for a member of each rule — an exact Runtime ref, an object
// in a system namespace, and a cluster-scoped ClusterRole or ClusterRoleBinding
// under a system: or kubeadm: prefix — and false for a lookalike outside them.
func TestSbxRuntimeIsRuntimeRules(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	exact := ObjectRef{Kind: "Deployment", Namespace: "local-path-storage", Name: "local-path-provisioner"}
	if !hasRef(set.Runtime, exact.Kind, exact.Namespace, exact.Name) {
		t.Fatalf("Runtime holds no %+v, so the exact-ref row cannot be tested", exact)
	}
	rows := []struct {
		name string
		ref  ObjectRef
		want bool
	}{
		{"a coredns Deployment in kube-system", ObjectRef{Kind: "Deployment", Namespace: "kube-system", Name: "coredns"}, true},
		{"a ConfigMap in kube-public", ObjectRef{Kind: "ConfigMap", Namespace: "kube-public", Name: "cluster-info"}, true},
		{"a Lease in kube-node-lease", ObjectRef{Kind: "Lease", Namespace: "kube-node-lease", Name: "kind-control-plane"}, true},
		{"a system: ClusterRole", ObjectRef{Kind: "ClusterRole", Name: "system:coredns"}, true},
		{"a kubeadm: ClusterRoleBinding", ObjectRef{Kind: "ClusterRoleBinding", Name: "kubeadm:node-proxier"}, true},
		{"an exact ref from Runtime", exact, true},
		{"the rendered openshell Namespace", ObjectRef{Kind: "Namespace", Name: openshellName}, false},
		{"a rendered Service", ObjectRef{Kind: "Service", Namespace: openshellName, Name: "openshell-nodeport"}, false},
		{"an extra object in the rendered namespace", ObjectRef{Kind: "Deployment", Namespace: openshellName, Name: "openshell-sandbox-extra"}, false},
		{"a ClusterRole outside the prefixes", ObjectRef{Kind: "ClusterRole", Name: "admin-reader"}, false},
		{"a Role with a system: name outside a system namespace", ObjectRef{Kind: "Role", Namespace: openshellName, Name: "system:reader"}, false},
		{"a ClusterRole given a namespace", ObjectRef{Kind: "ClusterRole", Namespace: openshellName, Name: "system:reader"}, false},
		{"a ConfigMap whose name starts with a prefix", ObjectRef{Kind: "ConfigMap", Name: "system:reader"}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := set.IsRuntime(row.ref); got != row.want {
				t.Errorf("IsRuntime(%+v) = %t, want %t", row.ref, got, row.want)
			}
		})
	}
}

// sbxOwnedBody is a live object whose metadata holds the ownerReferences given.
func sbxOwnedBody(owners any) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": "os-boundary-x", "ownerReferences": owners}}
}

// sbxSandboxOwner is one ownerReferences entry naming a Sandbox in apiVersion.
func sbxSandboxOwner(apiVersion string) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": "Sandbox", "name": "seat", "blockOwnerDeletion": false}
}

// TestSbxRuntimeOwnedBySandbox holds a PersistentVolumeClaim or Service owned by
// a Sandbox of group agents.x-k8s.io to runtime, and every other object, owner or
// malformed owner data to not: the label-only gt-cache shape is compared.
func TestSbxRuntimeOwnedBySandbox(t *testing.T) {
	t.Parallel()
	set := Set{Runtime: []ObjectRef{{Kind: "Job", Namespace: openshellName, Name: "gt-cache-trim-gt-cache"}}}
	sandboxOwned := []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": "seat", "controller": true}}
	pvc := ObjectRef{Kind: "PersistentVolumeClaim", Namespace: openshellName, Name: "workspace-default--seat"}
	svc := ObjectRef{Kind: "Service", Namespace: openshellName, Name: "os-boundary-x"}
	rows := []struct {
		name string
		ref  ObjectRef
		live map[string]any
		want bool
	}{
		{"a PVC owned by a Sandbox", pvc, sbxOwnedBody(sandboxOwned), true},
		{"a Service owned by a Sandbox with no controller field", svc, sbxOwnedBody([]any{sbxSandboxOwner("agents.x-k8s.io/v1beta1")}), true},
		{"a Sandbox owner after a non-mapping entry", svc, sbxOwnedBody([]any{"junk", sbxSandboxOwner("agents.x-k8s.io/v1beta1")}), true},
		{"the label-only gt-cache PVC", ObjectRef{Kind: "PersistentVolumeClaim", Namespace: openshellName, Name: "gt-cache"}, map[string]any{"metadata": map[string]any{"name": "gt-cache", "labels": map[string]any{"openshell.ai/sandbox-attachable-workspace": "default"}}}, false},
		{"a Service with no ownerReferences", svc, map[string]any{"metadata": map[string]any{"name": "hand-made"}}, false},
		{"a PVC owned by a StatefulSet", pvc, sbxOwnedBody([]any{map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "gateway"}}), false},
		{"a PVC owned by a Sandbox in example.com/v1", pvc, sbxOwnedBody([]any{sbxSandboxOwner("example.com/v1")}), false},
		{"a ConfigMap owned by a Sandbox", ObjectRef{Kind: "ConfigMap", Namespace: openshellName, Name: "os-boundary-x"}, sbxOwnedBody([]any{sbxSandboxOwner("agents.x-k8s.io/v1beta1")}), false},
		{"a nil live body", pvc, nil, false},
		{"metadata that is not a mapping", svc, map[string]any{"metadata": "os-boundary-x"}, false},
		{"ownerReferences as a string", svc, sbxOwnedBody("Sandbox"), false},
		{"an ownerReferences entry that is a string", svc, sbxOwnedBody([]any{"agents.x-k8s.io/v1beta1 Sandbox"}), false},
		{"a name IsRuntime already names, with a nil body", ObjectRef{Kind: "Job", Namespace: openshellName, Name: "gt-cache-trim-gt-cache"}, nil, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := set.IsRuntimeObject(row.ref, row.live); got != row.want {
				t.Errorf("IsRuntimeObject(%+v) = %t, want %t", row.ref, got, row.want)
			}
		})
	}
}

// No object the render places is IsRuntime, so one placed in a system namespace
// or given a system: name fails here rather than disappearing from the compare.
func TestSbxRuntimeNoRenderedObjectIsRuntime(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	set, err := renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	for _, object := range set.Objects {
		ref := ObjectRef{Kind: object.Kind, Namespace: object.Namespace, Name: object.Name}
		if set.IsRuntime(ref) {
			t.Errorf("IsRuntime(%+v) = true for a rendered object", ref)
		}
	}
}

// A caller that changes the runtime namespace or prefix lists it got does not
// change the next render.
func TestSbxRuntimeListsAreCopies(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	chartRaw := readChartFixture(t)
	var firstCalls, secondCalls []runnerCall
	first, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &firstCalls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("first renderSet(): %v", err)
	}
	if len(first.RuntimeNamespaces) == 0 || len(first.RuntimeClusterPrefixes) == 0 {
		t.Fatal("RuntimeNamespaces or RuntimeClusterPrefixes is empty")
	}
	first.RuntimeNamespaces[0] = "planted"
	first.RuntimeClusterPrefixes[0] = "planted:"
	second, err := renderSet(context.Background(), renderInputs(sandbox, chartRaw, &secondCalls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("second renderSet(): %v", err)
	}
	if !second.IsRuntime(ObjectRef{Kind: "ConfigMap", Namespace: "kube-system", Name: "planted"}) {
		t.Errorf("a change to one render's RuntimeNamespaces changed the next render's")
	}
	if !second.IsRuntime(ObjectRef{Kind: "ClusterRole", Name: "system:planted"}) {
		t.Errorf("a change to one render's RuntimeClusterPrefixes changed the next render's")
	}
}

// The every-namespace objects and the StatefulSet's own claims are runtime, and a near miss is not.
func TestSbxRuntimeEveryNamespaceAndClaims(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	var calls []runnerCall
	gateway := strings.Replace(gatewayStatefulSetDoc(gatewayPod), "spec:\n", "spec:\n  replicas: 1\n  volumeClaimTemplates:\n    - metadata:\n        name: openshell-data\n", 1)
	set, err := renderSet(context.Background(), renderInputs(sandbox, []byte(chartWith(gateway)), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet(): %v", err)
	}
	two, err := renderSet(context.Background(), renderInputs(sandbox, []byte(chartWith(strings.Replace(gateway, "  replicas: 1\n", "  replicas: 2\n", 1))), &calls), k8s.SbxStatic, digestOf(sandbox))
	if err != nil {
		t.Fatalf("renderSet() at two replicas: %v", err)
	}
	rows := []struct {
		name string
		set  Set
		ref  ObjectRef
		want bool
	}{
		{"default ServiceAccount in openshell", set, ObjectRef{Kind: "ServiceAccount", Namespace: openshellName, Name: "default"}, true},
		{"default ServiceAccount in agent-sandbox-system", set, ObjectRef{Kind: "ServiceAccount", Namespace: "agent-sandbox-system", Name: "default"}, true},
		{"default ServiceAccount in an unrendered namespace", set, ObjectRef{Kind: "ServiceAccount", Namespace: "other", Name: "default"}, true},
		{"kube-root-ca.crt ConfigMap in openshell", set, ObjectRef{Kind: "ConfigMap", Namespace: openshellName, Name: "kube-root-ca.crt"}, true},
		{"a ServiceAccount of another name", set, ObjectRef{Kind: "ServiceAccount", Namespace: openshellName, Name: "default-extra"}, false},
		{"a ConfigMap of another name", set, ObjectRef{Kind: "ConfigMap", Namespace: openshellName, Name: "kube-root-ca.crt2"}, false},
		{"a cluster-scoped ServiceAccount default", set, ObjectRef{Kind: "ServiceAccount", Name: "default"}, false},
		{"the StatefulSet's first claim", set, ObjectRef{Kind: "PersistentVolumeClaim", Namespace: openshellName, Name: "openshell-data-openshell-0"}, true},
		{"a claim past the last ordinal at one replica", set, ObjectRef{Kind: "PersistentVolumeClaim", Namespace: openshellName, Name: "openshell-data-openshell-1"}, false},
		{"that claim at two replicas", two, ObjectRef{Kind: "PersistentVolumeClaim", Namespace: openshellName, Name: "openshell-data-openshell-1"}, true},
		{"a claim in another namespace", set, ObjectRef{Kind: "PersistentVolumeClaim", Namespace: "other", Name: "openshell-data-openshell-0"}, false},
		{"a workspace PVC", set, ObjectRef{Kind: "PersistentVolumeClaim", Namespace: openshellName, Name: "workspace-default--gt-furiosa"}, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := row.set.IsRuntime(row.ref); got != row.want {
				t.Errorf("IsRuntime(%+v) = %t, want %t", row.ref, got, row.want)
			}
		})
	}
	static, err := k8s.SbxStatic()
	if err != nil {
		t.Fatalf("k8s.SbxStatic(): %v", err)
	}
	broken := func() ([]k8s.StaticObject, error) {
		return append(static, k8s.StaticObject{Kind: "StatefulSet", Name: "broken", Namespace: openshellName, Doc: []byte("kind: [\n")}), nil
	}
	_, err = renderSet(context.Background(), renderInputs(sandbox, readChartFixture(t), &calls), broken, digestOf(sandbox))
	if err == nil || !strings.Contains(err.Error(), "StatefulSet/openshell/broken cannot be read as a StatefulSet") {
		t.Errorf("renderSet() with a StatefulSet Doc that is not YAML = %v, want a refusal naming it", err)
	}
}

// Every input the render cannot read, and every static set it cannot place, is
// refused with no set returned.
func TestSbxRenderRefusals(t *testing.T) {
	t.Parallel()
	sandbox := readFixture(t)
	chartRaw := readChartFixture(t)
	static, err := k8s.SbxStatic()
	if err != nil {
		t.Fatalf("k8s.SbxStatic(): %v", err)
	}
	without := func(kind, name string) func() ([]k8s.StaticObject, error) {
		return func() ([]k8s.StaticObject, error) {
			var kept []k8s.StaticObject
			for _, object := range static {
				if object.Kind == kind && object.Name == name {
					continue
				}
				kept = append(kept, object)
			}
			return kept, nil
		}
	}
	rows := []struct {
		name   string
		in     func(Inputs) Inputs
		static func() ([]k8s.StaticObject, error)
		digest string
		want   []string
	}{
		{
			name: "no reader",
			in:   func(in Inputs) Inputs { in.Read = nil; return in },
			want: []string{"no reader"},
		},
		{
			name: "a values file that cannot be read",
			in: func(in Inputs) Inputs {
				base := in.Read
				in.Read = func(path string) ([]byte, error) {
					if path == renderValuesPath {
						return nil, errors.New("planted failure")
					}
					return base(path)
				}
				return in
			},
			want: []string{"reading the values file " + renderValuesPath, "planted failure"},
		},
		{
			name: "an agent-sandbox manifest that cannot be read",
			in: func(in Inputs) Inputs {
				base := in.Read
				in.Read = func(path string) ([]byte, error) {
					if path == fixturePath {
						return nil, errors.New("planted failure")
					}
					return base(path)
				}
				return in
			},
			want: []string{fixturePath, "planted failure"},
		},
		{
			name:   "an agent-sandbox manifest that is not the pinned release",
			digest: AgentSandboxSHA256,
			want:   []string{"not the pinned release"},
		},
		{
			name: "no runner",
			in:   func(in Inputs) Inputs { in.Run = nil; return in },
			want: []string{"no runner"},
		},
		{
			name: "a static source that fails",
			static: func() ([]k8s.StaticObject, error) {
				return nil, errors.New("planted failure")
			},
			want: []string{"static set", "planted failure"},
		},
		{
			name:   "a static set without the gateway NodePort",
			static: without("Service", "openshell-nodeport"),
			want:   []string{"no Service openshell-nodeport"},
		},
		{
			name: "a static object the order does not place",
			static: func() ([]k8s.StaticObject, error) {
				return append(slices.Clone(static), k8s.StaticObject{
					APIVersion: "v1", Kind: "Service", Name: "surprise", Namespace: openshellName,
					Doc: []byte("apiVersion: v1\nkind: Service\nmetadata:\n  name: surprise\n  namespace: openshell\n"),
				}), nil
			},
			want: []string{"does not place", "Service surprise"},
		},
		{
			name: "a static Secret",
			static: func() ([]k8s.StaticObject, error) {
				return append(slices.Clone(static), k8s.StaticObject{
					APIVersion: "v1", Kind: "Secret", Name: "planted", Namespace: openshellName,
					Doc: []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: planted\n  namespace: openshell\n"),
				}), nil
			},
			want: []string{"Secret/openshell/planted", "never applied"},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := renderInputs(sandbox, chartRaw, &[]runnerCall{})
			if row.in != nil {
				in = row.in(in)
			}
			staticSource := k8s.SbxStatic
			if row.static != nil {
				staticSource = row.static
			}
			digest := digestOf(sandbox)
			if row.digest != "" {
				digest = row.digest
			}
			set, err := renderSet(context.Background(), in, staticSource, digest)
			if err == nil {
				t.Fatalf("renderSet() = %d objects, nil error; want a refusal naming %q", len(set.Objects), row.want)
			}
			if len(set.Objects) != 0 || set.Secrets != nil {
				t.Errorf("renderSet() returned %+v beside the error", set)
			}
			for _, want := range row.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
		})
	}
}
