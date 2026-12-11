package sbx

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
)

const openshellFixturePath = "testdata/openshell-trimmed.yaml"

func readChartFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(openshellFixturePath)
	if err != nil {
		t.Fatalf("reading %s: %v", openshellFixturePath, err)
	}
	return raw
}

// outputRunner returns raw and records every call, so a test can hold the
// render to the one command it may run.
func outputRunner(calls *[]runnerCall, raw []byte, err error) Runner {
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, runnerCall{name: name, args: args})
		return raw, err
	}
}

type runnerCall struct {
	name string
	args []string
}

// chartOf joins documents the way helm does, so each row changes only the
// document it is about.
func chartOf(docs ...string) []byte {
	return []byte(strings.Join(docs, "\n---\n"))
}

const openshellServiceDoc = `apiVersion: v1
kind: Service
metadata:
  name: openshell
  namespace: openshell
spec:
  ports:
    - port: 50051
`

const (
	openshellUnnamedServiceDoc     = "apiVersion: v1\nkind: Service\nmetadata:\n  name: openshell-gateway\nspec:\n  ports:\n    - port: 50051\n"
	openshellUnnamedStatefulSetDoc = "apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: openshell\nspec:\n  serviceName: openshell\n  template:\n    spec:\n      containers:\n        - name: openshell\n"
	openshellNamedServiceDoc       = "apiVersion: v1\nkind: Service\nmetadata:\n  name: elsewhere\n  namespace: other\nspec:\n  ports:\n    - port: 50051\n"
	openshellClusterRoleDoc        = "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: openshell-reader\n"
	// openshellNetworkPolicyDoc is the NetworkPolicy the pinned chart renders
	// by default, with no metadata.namespace so the render fills one.
	openshellNetworkPolicyDoc = "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata:\n  name: openshell-sandbox-ssh\nspec:\n  podSelector: {}\n"
)

// certgenJobDoc is the hook Job with podSpec as its spec.template.spec.
func certgenJobDoc(podSpec string) string {
	return `apiVersion: batch/v1
kind: Job
metadata:
  name: openshell-certgen
  namespace: openshell
  annotations:
    helm.sh/hook: pre-install,pre-upgrade
spec:
  template:
    spec:
` + podSpec
}

// The render runs exactly one command, `helm template` with the argv the design
// pins, and no other verb.
func TestOpenShellChartRunsHelmTemplateOnce(t *testing.T) {
	t.Parallel()
	var calls []runnerCall
	const chartDir = "deploy/cache/openshell"
	const valuesPath = "deploy/k8s/values/kind.yaml"
	if _, err := OpenShell(context.Background(), outputRunner(&calls, readChartFixture(t), nil), chartDir, valuesPath); err != nil {
		t.Fatalf("OpenShell(): %v", err)
	}
	want := runnerCall{
		name: "helm",
		args: []string{
			"template", "openshell", chartDir,
			"--namespace", "openshell",
			"-f", valuesPath,
			"--set", "agentSandbox.preflight.enabled=false",
		},
	}
	if len(calls) != 1 {
		t.Fatalf("the runner was called %d times (%v), want once", len(calls), calls)
	}
	if got := calls[0]; got.name != want.name || !slices.Equal(got.args, want.args) {
		t.Errorf("the runner was called with %s %q, want %s %q", got.name, got.args, want.name, want.args)
	}
}

// A failing helm is returned wrapped with what it wrote to stderr, and nothing
// is read as a chart.
func TestOpenShellChartRefusesARunnerFailure(t *testing.T) {
	t.Parallel()
	run := func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New(`Error: chart "openshell" version "0.1.4" not found: the stderr text`)
	}
	chart, err := OpenShell(context.Background(), run, "chart", "values.yaml")
	if err == nil || !strings.Contains(err.Error(), "the stderr text") {
		t.Fatalf("OpenShell() = %+v, %v; want the runner's stderr text", chart, err)
	}
	if chart.Objects != nil || chart.Secrets != nil || chart.Hooks != nil {
		t.Errorf("OpenShell() returned %+v beside the error", chart)
	}
}

// The hook documents and the Secrets are left out of Objects and named instead.
func TestOpenShellChartDropsHooksAndSecrets(t *testing.T) {
	t.Parallel()
	var calls []runnerCall
	chart, err := OpenShell(context.Background(), outputRunner(&calls, readChartFixture(t), nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(fixture): %v", err)
	}
	wantObjects := []struct {
		kind, name, namespace string
		cluster               bool
	}{
		{"StatefulSet", "openshell", "openshell", false},
		{"Service", "openshell", "openshell", false},
	}
	if len(chart.Objects) != len(wantObjects) {
		t.Fatalf("Objects = %d, want the fixture's %d kept documents", len(chart.Objects), len(wantObjects))
	}
	for i, want := range wantObjects {
		got := chart.Objects[i]
		if got.Kind != want.kind || got.Name != want.name || got.Namespace != want.namespace || got.Cluster != want.cluster {
			t.Errorf("object %d = %s %s (namespace %q, cluster %v), want %s %s (namespace %q, cluster %v)",
				i, got.Kind, got.Name, got.Namespace, got.Cluster, want.kind, want.name, want.namespace, want.cluster)
		}
	}

	wantHooks := []string{
		"ServiceAccount/openshell-certgen",
		"Role/openshell-certgen",
		"RoleBinding/openshell-certgen",
		"Job/openshell-certgen",
	}
	if !slices.Equal(chart.Hooks, wantHooks) {
		t.Errorf("Hooks = %q, want %q", chart.Hooks, wantHooks)
	}

	wantSecrets := []string{
		"openshell-credential-storage-key-encryption-key",
		"openshell-server-tls",
		"openshell-client-tls",
		"openshell-jwt-keys",
	}
	if !slices.Equal(chart.Secrets, wantSecrets) {
		t.Errorf("Secrets = %q, want %q", chart.Secrets, wantSecrets)
	}

	for _, object := range chart.Objects {
		if hasHookNode(object.Doc) {
			t.Errorf("%s %s in Objects carries the hook annotation", object.Kind, object.Name)
		}
	}
}

// hasHookNode re-reads a kept document for the hook annotation, so the
// assertion does not trust the drop it checks. An annotation that is not a
// scalar counts as a hook, so the assertion fails on it.
func hasHookNode(doc []byte) bool {
	node, err := documentNode(doc)
	if err != nil {
		return false
	}
	hook, err := hasHookAnnotation(node)
	return hook || err != nil
}

// No rejected document ever reaches the rendered output.
func TestOpenShellChartHoldsNoSecret(t *testing.T) {
	t.Parallel()
	raw := readChartFixture(t)
	if !bytes.Contains(raw, []byte("kind: Secret")) {
		t.Fatal("the fixture holds no Secret, so the drop is not exercised")
	}
	var calls []runnerCall
	chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(fixture): %v", err)
	}
	for _, object := range chart.Objects {
		if object.Kind == "Secret" || bytes.Contains(object.Doc, []byte("kind: Secret")) {
			t.Errorf("Objects holds the Secret %s", object.Name)
		}
	}
}

// The render fills a missing metadata.namespace with the release namespace in
// the object and the document; a cluster-scoped object gets none.
func TestOpenShellChartFillsAMissingNamespace(t *testing.T) {
	t.Parallel()
	var calls []runnerCall
	raw := chartOf(certgenJobDoc(certgenPodSpec), openshellUnnamedStatefulSetDoc,
		openshellUnnamedServiceDoc, openshellClusterRoleDoc)
	chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(): %v", err)
	}
	objects := make(map[string]k8s.StaticObject, len(chart.Objects))
	for _, object := range chart.Objects {
		objects[object.Kind+"/"+object.Name] = object
	}
	for _, key := range []string{"Service/openshell-gateway", "StatefulSet/openshell"} {
		object, ok := objects[key]
		if !ok {
			t.Fatalf("Objects = %+v, want %s", chart.Objects, key)
		}
		if object.Namespace != openshellName {
			t.Errorf("%s Namespace = %q, want %q", key, object.Namespace, openshellName)
		}
		if metadata, ok := decodeDoc(t, object.Doc)["metadata"].(map[string]any); !ok || metadata["namespace"] != openshellName {
			t.Errorf("%s document metadata = %v, want namespace %q", key, metadata, openshellName)
		}
	}
	var gateway statefulSetDoc
	if err := yaml.Unmarshal(objects["StatefulSet/openshell"].Doc, &gateway); err != nil {
		t.Fatalf("parsing the sized StatefulSet: %v", err)
	}
	want := map[string]string{"cpu": gatewayCPU, "memory": gatewayMemory}
	for _, container := range gateway.Spec.Template.Spec.Containers {
		if !maps.Equal(container.Resources.Requests, want) || !maps.Equal(container.Resources.Limits, want) {
			t.Errorf("container %s resources = %v/%v, want %v", container.Name, container.Resources.Requests, container.Resources.Limits, want)
		}
	}
	if role, ok := objects["ClusterRole/openshell-reader"]; !ok || role.Namespace != "" || !role.Cluster {
		t.Fatalf("ClusterRole openshell-reader = %+v, want cluster-scoped with no namespace", role)
	} else if metadata, ok := decodeDoc(t, role.Doc)["metadata"].(map[string]any); !ok || metadata["namespace"] != nil {
		t.Errorf("ClusterRole document metadata = %v, want no namespace", metadata)
	}
}

// clusterRoleNamedNamespaceDoc is the cluster-scoped ClusterRole with a
// metadata.namespace written, which Kubernetes ignores on a cluster-scoped kind.
const clusterRoleNamedNamespaceDoc = "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: openshell-reader\n  namespace: other\n"

// A namespaced document naming a namespace other than the release namespace is
// refused, with the error naming the kind, the name and both namespaces: the
// applier would place it outside the release. A document in the release
// namespace and a cluster-scoped kind still parse.
func TestReadChartObjectRefusesAForeignNamespace(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, doc string
		wantErr   string
		wantNS    string
		wantClus  bool
	}{
		{
			"a foreign namespace",
			openshellNamedServiceDoc,
			`namespaced Service elsewhere names namespace "other", not the release namespace "openshell"`,
			"", false,
		},
		{
			"the release namespace",
			openshellServiceDoc,
			"", openshellName, false,
		},
		{
			"a cluster-scoped kind naming a namespace",
			clusterRoleNamedNamespaceDoc,
			"", "", true,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := []byte(strings.TrimSpace(row.doc))
			node, err := documentNode(doc)
			if err != nil {
				t.Fatalf("documentNode(): %v", err)
			}
			object, err := readChartObject(doc, node, yaml.Marshal)
			if row.wantErr != "" {
				if err == nil {
					t.Fatalf("readChartObject() = %+v, nil error; want a refusal naming %s", object, row.wantErr)
				}
				if !strings.Contains(err.Error(), row.wantErr) {
					t.Errorf("error %q does not name %s", err, row.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("readChartObject() = %+v, %v; want the document parsed", object, err)
			}
			if object.Namespace != row.wantNS || object.Cluster != row.wantClus {
				t.Errorf("readChartObject() = namespace %q cluster %v, want namespace %q cluster %v",
					object.Namespace, object.Cluster, row.wantNS, row.wantClus)
			}
		})
	}
}

// The chart's default NetworkPolicy is a namespaced object this render keeps,
// and its document gets the release namespace like any other namespaced one.
// Without the kind's row in openshellObjectScopes the render refuses the chart.
func TestOpenShellChartAcceptsANetworkPolicy(t *testing.T) {
	t.Parallel()
	var calls []runnerCall
	raw := chartOf(certgenJobDoc(certgenPodSpec), gatewayStatefulSetDoc(gatewayPod), openshellNetworkPolicyDoc)
	chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(): %v", err)
	}
	objects := make(map[string]k8s.StaticObject, len(chart.Objects))
	for _, object := range chart.Objects {
		objects[object.Kind+"/"+object.Name] = object
	}
	const key = "NetworkPolicy/openshell-sandbox-ssh"
	policy, ok := objects[key]
	if !ok {
		t.Fatalf("Objects = %+v, want %s", chart.Objects, key)
	}
	if policy.Namespace != openshellName || policy.Cluster {
		t.Errorf("%s = namespace %q cluster %v, want namespace %q and not cluster-scoped", key, policy.Namespace, policy.Cluster, openshellName)
	}
	if metadata, ok := decodeDoc(t, policy.Doc)["metadata"].(map[string]any); !ok || metadata["namespace"] != openshellName {
		t.Errorf("%s document metadata = %v, want namespace %q", key, metadata, openshellName)
	}
}

// noNamespaceConfigMap is the OpenShell ConfigMap as helm prints it: no
// metadata.namespace, and data.gateway.toml a block scalar with a blank line
// after the marker and a final clip newline (gt-o0ffax).
const noNamespaceConfigMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: openshell-config\ndata:\n  gateway.toml: |\n\n    [openshell]\n    version = 2\n    [openshell.drivers.kubernetes]\n"

// configMapValue returns the rendered ConfigMap document's data.gateway.toml.
func configMapValue(t *testing.T, doc []byte) string {
	t.Helper()
	data, ok := decodeDoc(t, doc)["data"].(map[string]any)
	if !ok {
		t.Fatalf("the rendered ConfigMap holds no data mapping")
	}
	value, ok := data["gateway.toml"].(string)
	if !ok {
		t.Fatalf("the rendered ConfigMap holds no data.gateway.toml string")
	}
	return value
}

// annotationValue returns the document's metadata.annotations key.
func annotationValue(t *testing.T, doc []byte, key string) string {
	t.Helper()
	metadata, ok := decodeDoc(t, doc)["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("the document holds no metadata mapping")
	}
	annotations, ok := metadata["annotations"].(map[string]any)
	if !ok {
		t.Fatalf("metadata holds no annotations mapping")
	}
	value, ok := annotations[key].(string)
	if !ok {
		t.Fatalf("annotations holds no %s string", key)
	}
	return value
}

// A block scalar decodes to the exact text helm's output decodes to: in the
// middle and last of helm's documents, with a keep-chomped scalar's blank line,
// and whether or not the render fills its namespace (gt-o0ffax). A block scalar
// on the gateway StatefulSet and the controller Deployment survives the
// re-encode that patches those documents, and the trim drops only the blank
// lines a value does not own.
func TestOpenShellChartKeepsBlockScalar(t *testing.T) {
	t.Parallel()
	const want = "\n[openshell]\nversion = 2\n[openshell.drivers.kubernetes]\n"
	named := strings.Replace(noNamespaceConfigMap, "  name: openshell-config\n", "  name: openshell-config\n  namespace: "+openshellName+"\n", 1)
	edited := strings.Replace(noNamespaceConfigMap, "version = 2", "version = 3", 1)
	// keep is the ConfigMap with a keep-chomped scalar. chartWith joins with
	// "\n---\n", so its one appended blank line is the only one when keep is
	// the output's last document; before a separator the join adds a second.
	keep := strings.Replace(noNamespaceConfigMap, "gateway.toml: |\n", "gateway.toml: |+\n", 1) + "\n"
	strip := strings.Replace(noNamespaceConfigMap, "gateway.toml: |\n", "gateway.toml: |-\n", 1)
	rows := []struct{ name, raw, want string }{
		{"the middle document", chartWith(noNamespaceConfigMap, gatewayStatefulSetDoc(gatewayPod)), want},
		{"the last document", chartWith(gatewayStatefulSetDoc(gatewayPod), noNamespaceConfigMap), want},
		{"a ConfigMap that names its namespace", chartWith(named, gatewayStatefulSetDoc(gatewayPod)), want},
		{"an edited TOML", chartWith(edited, gatewayStatefulSetDoc(gatewayPod)), strings.Replace(want, "version = 2", "version = 3", 1)},
		{"a keep-chomped last document", chartWith(gatewayStatefulSetDoc(gatewayPod), keep), want + "\n"},
		{"a keep-chomped scalar followed by two blank lines", chartWith(keep, gatewayStatefulSetDoc(gatewayPod)), want + "\n\n"},
		{"a clip scalar followed by two blank lines at the end", chartWith(gatewayStatefulSetDoc(gatewayPod), noNamespaceConfigMap+"\n\n"), want},
		{"a strip scalar at the document's end", chartWith(strip, gatewayStatefulSetDoc(gatewayPod)), strings.TrimSuffix(want, "\n")},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			chart, err := OpenShell(context.Background(), outputRunner(new([]runnerCall), []byte(row.raw), nil), "chart", "values.yaml")
			if err != nil {
				t.Fatalf("OpenShell(): %v", err)
			}
			object, ok := findStatic(chart.Objects, "ConfigMap", "openshell-config")
			if !ok {
				t.Fatalf("Objects = %+v, want the ConfigMap openshell-config", chart.Objects)
			}
			if got := configMapValue(t, object.Doc); got != row.want {
				t.Errorf("data[gateway.toml] = %q, want %q", got, row.want)
			}
		})
	}

	t.Run("the gateway StatefulSet's block scalar survives the sizing re-encode", func(t *testing.T) {
		t.Parallel()
		raw := chartWith(statefulSetWithScalarDoc)
		chart, err := OpenShell(context.Background(), outputRunner(new([]runnerCall), []byte(raw), nil), "chart", "values.yaml")
		if err != nil {
			t.Fatalf("OpenShell(): %v", err)
		}
		object, ok := findStatic(chart.Objects, "StatefulSet", gatewayStatefulSet)
		if !ok {
			t.Fatalf("Objects = %+v, want the gateway StatefulSet", chart.Objects)
		}
		if got, wantNote := annotationValue(t, object.Doc, "note"), "\n[openshell]\nversion = 2\n"; got != wantNote {
			t.Errorf("metadata.annotations.note = %q, want %q", got, wantNote)
		}
	})

	t.Run("the controller Deployment's block scalars survive the patch", func(t *testing.T) {
		t.Parallel()
		for _, style := range []string{"|", ">"} {
			raw := []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: " + controllerDeployment + "\n  namespace: agent-sandbox-system\n  annotations:\n    note: " + style + "\n\n      [openshell]\n      version = 2\nspec:\n  template:\n    spec:\n      containers:\n        - name: c\n")
			objects, err := agentSandbox(readerOf(raw), "manifest.yaml", digestOf(raw), yaml.Marshal)
			if err != nil {
				t.Fatalf("agentSandbox(%s): %v", style, err)
			}
			object, ok := findStatic(objects, "Deployment", controllerDeployment)
			if !ok {
				t.Fatalf("objects = %+v, want the controller Deployment", objects)
			}
			if got, wantNote := annotationValue(t, object.Doc, "note"), annotationValue(t, raw, "note"); got != wantNote {
				t.Errorf("%s: metadata.annotations.note = %q, want the input's %q", style, got, wantNote)
			}
		}
	})

	t.Run("trimDocument ends a document in one newline unless a block scalar owns its trailing lines", func(t *testing.T) {
		t.Parallel()
		rows := []struct{ name, raw, want string }{
			{"a blank-only document", " \t\n\n", ""},
			{"a document that does not decode", "  apiVersion: [  \n\n", "apiVersion: ["},
			{"a plain mapping with blank lines after it", "a: 1\n\n\n", "a: 1\n"},
			{"a plain mapping with no final newline", "a: 1", "a: 1\n"},
			{"a clip scalar at the end", "k: |\n\n  x\n\n", "k: |\n\n  x\n"},
			{"a keep scalar keeps every trailing blank line", "k: |+\n\n  x\n\n\n", "k: |+\n\n  x\n\n\n"},
			{"a strip scalar at the end", "k: |-\n\n  x\n\n", "k: |-\n\n  x\n"},
			{"a keep scalar with no final newline", "k: |+\n  x", "k: |+\n  x"},
		}
		for _, row := range rows {
			if got := string(trimDocument([]byte(row.raw))); got != row.want {
				t.Errorf("%s: trimDocument(%q) = %q, want %q", row.name, row.raw, got, row.want)
			}
		}
	})
}

// statefulSetWithScalarDoc is the gateway StatefulSet carrying a literal scalar
// that starts with a newline, so the sizing re-encode has a value to keep.
const statefulSetWithScalarDoc = "apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: openshell\n  namespace: openshell\n  annotations:\n    note: |\n\n      [openshell]\n      version = 2\nspec:\n  serviceName: openshell\n  template:\n    spec:\n      containers:\n        - name: openshell\n"

// A chart output with a comment-only document renders: helm and kubectl read it
// as no object (gt-eaqof1).
func TestSplitDocumentsCommentOnlyChartRenders(t *testing.T) {
	t.Parallel()
	comments := "# Source: helm-chart/templates/backend-tls-policy.yaml\n# SPDX-FileCopyrightText: NVIDIA\n# SPDX-License-Identifier: Apache-2.0"
	raw := chartOf(certgenJobDoc(certgenPodSpec), openshellServiceDoc, comments, gatewayStatefulSetDoc(gatewayPod))
	chart, err := OpenShell(context.Background(), outputRunner(new([]runnerCall), raw, nil), "chart", "values.yaml")
	if err != nil {
		t.Fatalf("OpenShell(chart printing a comment-only document): %v", err)
	}
	if len(chart.Objects) != 2 {
		t.Fatalf("Objects = %+v, want the Service and the StatefulSet beside the comment-only document", chart.Objects)
	}
}

// A document the render cannot re-encode to fill its namespace is refused,
// naming the object, with no chart returned.
func TestOpenShellChartRefusesAnUnencodableDocument(t *testing.T) {
	t.Parallel()
	chart, err := parseChartWith([]byte(openshellUnnamedServiceDoc), func(any) ([]byte, error) { return nil, errors.New("planted failure") })
	if err == nil || !strings.Contains(err.Error(), "Service openshell-gateway") || !strings.Contains(err.Error(), "planted failure") {
		t.Fatalf("parseChartWith() = %+v, %v; want a refusal naming the Service and the encoder's error", chart, err)
	}
	if chart.Objects != nil || chart.Secrets != nil || chart.Hooks != nil {
		t.Errorf("parseChartWith() returned %+v beside the error", chart)
	}
}

// Every input the render cannot read, and every document it cannot place, is
// refused with no chart returned.
func TestOpenShellChartRefusals(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name                 string
		raw                  string
		noRunner             bool
		chartDir, valuesPath string
		want                 string
	}{
		{"no runner", "", true, "chart", "values.yaml", "no runner"},
		{"an empty chart directory", openshellServiceDoc, false, "", "values.yaml", "no chart directory"},
		{"a chart directory helm would read as a flag", openshellServiceDoc, false, "--set", "values.yaml", "read it as a flag"},
		{"an empty values file", openshellServiceDoc, false, "chart", "", "no values file"},
		{"a values file helm would read as a flag", openshellServiceDoc, false, "chart", "-f", "read it as a flag"},
		{"helm printing no document", "", false, "chart", "values.yaml", "printed no document"},
		{"helm printing only comments", "# Source: helm-chart/templates/hpa.yaml\n# SPDX-FileCopyrightText: NVIDIA\n# SPDX-License-Identifier: Apache-2.0\n", false, "chart", "values.yaml", "printed no document"},
		{"a document that is not YAML", "apiVersion: [\n", false, "chart", "values.yaml", "not a YAML object"},
		{"a document that is not a mapping", "- one\n- two\n", false, "chart", "values.yaml", "not a YAML mapping"},
		{"no apiVersion", "kind: Service\nmetadata:\n  name: x\n  namespace: openshell\n", false, "chart", "values.yaml", "no apiVersion"},
		{"no kind", "apiVersion: v1\nmetadata:\n  name: x\n  namespace: openshell\n", false, "chart", "values.yaml", "no kind"},
		{"no metadata.name", "apiVersion: v1\nkind: Service\nmetadata:\n  namespace: openshell\n", false, "chart", "values.yaml", "no metadata.name"},
		{"a kind the chart does not carry", "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: x\n  namespace: openshell\n", false, "chart", "values.yaml", "kind Ingress"},
		{"a namespaced object in another namespace", "apiVersion: v1\nkind: Service\nmetadata:\n  name: x\n  namespace: other\n", false, "chart", "values.yaml", "not the release namespace"},
		{"every document dropped", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: one\n  namespace: openshell\n---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: two\n  namespace: openshell\n", false, "chart", "values.yaml", "no object to apply"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var run Runner
			if !row.noRunner {
				var calls []runnerCall
				run = outputRunner(&calls, []byte(row.raw), nil)
			}
			chart, err := OpenShell(context.Background(), run, row.chartDir, row.valuesPath)
			if err == nil {
				t.Fatalf("OpenShell() = %+v, nil error; want a refusal naming %s", chart, row.want)
			}
			if chart.Objects != nil || chart.Secrets != nil || chart.Hooks != nil {
				t.Errorf("OpenShell() returned %+v beside the error", chart)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Errorf("error %q does not name %s", err, row.want)
			}
		})
	}
}

// serviceAccountHookDoc is the certgen ServiceAccount with annotation written as
// its helm.sh/hook value, so each row changes only the annotation.
func serviceAccountHookDoc(annotation string) string {
	return "apiVersion: v1\nkind: ServiceAccount\nmetadata:\n  name: openshell-certgen\n  namespace: openshell\n  annotations:\n    helm.sh/hook: " + annotation + "\n"
}

// certgenArgs names the three Secrets the certgen Job creates, in the flags the
// render reads.
const certgenArgs = `      containers:
        - name: certgen
          args:
            - --server-secret-name=openshell-server-tls
            - --client-secret-name=openshell-client-tls
            - --jwt-secret-name=openshell-jwt-keys
`

// A helm.sh/hook annotation that is a mapping or a sequence is refused, naming
// the document and the annotation, and a scalar annotation stays a hook.
func TestParseChartRefusesANonScalarHook(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, annotation, want string
	}{
		{"a mapping", "{pre-install: true}", "helm.sh/hook is not a scalar"},
		{"a sequence", "[pre-install, pre-upgrade]", "helm.sh/hook is not a scalar"},
		{"a scalar", "pre-install,pre-upgrade", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw := chartOf(serviceAccountHookDoc(row.annotation), certgenJobDoc(certgenArgs), openshellServiceDoc)
			chart, err := parseChart(raw)
			if row.want == "" {
				if err != nil {
					t.Fatalf("parseChart(): %v", err)
				}
				if !slices.Contains(chart.Hooks, "ServiceAccount/openshell-certgen") {
					t.Errorf("Hooks = %q, want the scalar-annotated ServiceAccount", chart.Hooks)
				}
				return
			}
			if err == nil {
				t.Fatalf("parseChart() = %+v, nil error; want a refusal naming %s", chart, row.want)
			}
			if chart.Objects != nil || chart.Secrets != nil || chart.Hooks != nil {
				t.Errorf("parseChart() returned %+v beside the error", chart)
			}
			for _, want := range []string{"document 1", "ServiceAccount openshell-certgen", row.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
		})
	}
}

// secretDoc is a Secret named name, with the helm.sh/hook annotation when hook is
// set.
func secretDoc(name string, hook bool) string {
	doc := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: " + name + "\n  namespace: openshell\n"
	if hook {
		doc += "  annotations:\n    helm.sh/hook: pre-install\n"
	}
	return doc
}

// A hook Secret is dropped from Objects, kept in Hooks, and named in Secrets once
// in output order, as an unannotated Secret is.
func TestParseChartNamesAHookSecret(t *testing.T) {
	t.Parallel()
	certgenSecrets := []string{"openshell-server-tls", "openshell-client-tls", "openshell-jwt-keys"}
	rows := []struct {
		name, hook string
		raw        []byte
		want       []string
	}{
		{
			"a hook Secret alone",
			"openshell-hook-secret",
			chartOf(certgenJobDoc(certgenArgs), secretDoc("openshell-hook-secret", true), openshellServiceDoc),
			append([]string{"openshell-hook-secret"}, certgenSecrets...),
		},
		{
			"a hook Secret the certgen Job also names",
			"openshell-server-tls",
			chartOf(certgenJobDoc(certgenArgs), secretDoc("openshell-server-tls", true), openshellServiceDoc),
			certgenSecrets,
		},
		{
			"a hook Secret before an unannotated Secret",
			"first-hook",
			chartOf(certgenJobDoc(certgenArgs), secretDoc("first-hook", true), secretDoc("second-plain", false), openshellServiceDoc),
			append([]string{"first-hook", "second-plain"}, certgenSecrets...),
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			chart, err := parseChart(row.raw)
			if err != nil {
				t.Fatalf("parseChart(): %v", err)
			}
			if !slices.Equal(chart.Secrets, row.want) {
				t.Errorf("Secrets = %q, want %q", chart.Secrets, row.want)
			}
			if !slices.Contains(chart.Hooks, "Secret/"+row.hook) {
				t.Errorf("Hooks = %q, want Secret/%s", chart.Hooks, row.hook)
			}
			for _, object := range chart.Objects {
				if object.Kind == "Secret" {
					t.Errorf("Objects holds the Secret %s", object.Name)
				}
			}
		})
	}
}

// The certgen Job names its Secrets in either helm spelling, in the order the
// flags are read.
func TestOpenShellChartReadsCertgenSecretFlags(t *testing.T) {
	t.Parallel()
	wantSecrets := []string{"openshell-server-tls", "openshell-client-tls", "openshell-jwt-keys"}
	rows := []struct{ name, podSpec string }{
		{"equals spelling", `      containers:
        - name: certgen
          args:
            - --server-secret-name=openshell-server-tls
            - --client-secret-name=openshell-client-tls
            - --jwt-secret-name=openshell-jwt-keys
`},
		{"separate values", `      containers:
        - name: certgen
          args:
            - --server-secret-name
            - openshell-server-tls
            - --client-secret-name
            - openshell-client-tls
            - --jwt-secret-name
            - openshell-jwt-keys
`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls []runnerCall
			raw := chartOf(certgenJobDoc(row.podSpec), gatewayStatefulSetDoc(gatewayPod), openshellServiceDoc)
			chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
			if err != nil {
				t.Fatalf("OpenShell(): %v", err)
			}
			if !slices.Equal(chart.Secrets, wantSecrets) {
				t.Errorf("Secrets = %q, want %q", chart.Secrets, wantSecrets)
			}
		})
	}
}

// A certgen Job whose arguments cannot name its three Secrets is refused: the
// existence check would otherwise miss Secrets no document shows.
func TestOpenShellChartRefusesCertgenFlags(t *testing.T) {
	t.Parallel()
	rows := []struct{ name, chart, want string }{
		{
			"no hook Job",
			openshellServiceDoc,
			"gives no --server-secret-name",
		},
		{
			"a Job with no pod template",
			"apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: openshell-certgen\n  namespace: openshell\n  annotations:\n    helm.sh/hook: pre-install,pre-upgrade\nspec: {}\n",
			"no spec.template",
		},
		{
			"a Job with no containers",
			certgenJobDoc("      restartPolicy: Never\n"),
			"containers is missing or empty",
		},
		{
			"args that are not a sequence",
			certgenJobDoc("      containers:\n        - name: certgen\n          args: {}\n"),
			"args is not a sequence",
		},
		{
			"an arg that is not a scalar",
			certgenJobDoc("      containers:\n        - name: certgen\n          args:\n            - {}\n"),
			"arg is not a scalar",
		},
		{
			"a missing flag",
			certgenJobDoc(`      containers:
        - name: certgen
          args:
            - --server-secret-name=openshell-server-tls
            - --client-secret-name=openshell-client-tls
`),
			"gives no --jwt-secret-name",
		},
		{
			"an empty value",
			certgenJobDoc("      containers:\n        - name: certgen\n          args:\n            - --server-secret-name=\n            - --client-secret-name=c\n            - --jwt-secret-name=j\n"),
			"names an empty Secret",
		},
		{
			"a flag with no value",
			certgenJobDoc("      containers:\n        - name: certgen\n          args:\n            - --jwt-secret-name\n"),
			"names no value",
		},
		{
			"one flag naming two Secrets",
			certgenJobDoc(`      containers:
        - name: certgen
          args:
            - --server-secret-name=one
        - name: sidecar
          args:
            - --server-secret-name=two
            - --client-secret-name=c
            - --jwt-secret-name=j
`),
			"names both one and two",
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls []runnerCall
			raw := chartOf(row.chart, openshellServiceDoc)
			chart, err := OpenShell(context.Background(), outputRunner(&calls, raw, nil), "chart", "values.yaml")
			if err == nil {
				t.Fatalf("OpenShell() = %+v, nil error; want a refusal naming %s", chart, row.want)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Errorf("error %q does not name %s", err, row.want)
			}
		})
	}
}
