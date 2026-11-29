package k8s

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// registryPruneRBACFile is the checked-in ServiceAccount, Role and RoleBinding the prune Job runs as.
const registryPruneRBACFile = "registry-prune-rbac.yaml"

type pruneRBACDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string
	Metadata   struct{ Name, Namespace string }
	Rules      []struct {
		APIGroups        []string `yaml:"apiGroups"`
		Resources, Verbs []string
	}
	RoleRef struct {
		APIGroup   string `yaml:"apiGroup"`
		Kind, Name string
	} `yaml:"roleRef"`
	Subjects []struct{ Kind, Name, Namespace string }
}

// pruneRBACWant is exactly what pruneRBACDescribe emits for the checked-in file.
var pruneRBACWant = []string{
	"ServiceAccount gt/gt-registry-prune",
	"Role gt/gt-registry-prune apps/deployments/get apps/deployments/list batch/cronjobs/get batch/cronjobs/list batch/jobs/get batch/jobs/list core/pods/get core/pods/list",
	"RoleBinding gt/gt-registry-prune refs Role gt-registry-prune ServiceAccount gt/gt-registry-prune",
}

// pruneRBACDescribe renders one document's contract, so a changed grant, kind, name, namespace, roleRef or subject changes the text compared.
func pruneRBACDescribe(d pruneRBACDoc) string {
	head := d.Kind + " " + d.Metadata.Namespace + "/" + d.Metadata.Name
	for _, r := range d.Rules {
		for _, group := range r.APIGroups {
			if group == "" {
				group = "core"
			}
			for _, resource := range r.Resources {
				for _, verb := range r.Verbs {
					head += " " + group + "/" + resource + "/" + verb
				}
			}
		}
	}
	if d.RoleRef.Name != "" {
		head += " refs " + d.RoleRef.Kind + " " + d.RoleRef.Name
	}
	for _, s := range d.Subjects {
		head += " " + s.Kind + " " + s.Namespace + "/" + s.Name
	}
	return head
}

// pruneRBACProblems parses raw one document at a time, refusing a field these types do not name, and reports every way it departs from the contract.
func pruneRBACProblems(raw []byte) []string {
	var docs []pruneRBACDoc
	for _, doc := range splitDocuments(raw) {
		var d pruneRBACDoc
		dec := yaml.NewDecoder(bytes.NewReader(doc))
		dec.KnownFields(true)
		if err := dec.Decode(&d); err != nil {
			return []string{err.Error()}
		}
		docs = append(docs, d)
	}
	got := make([]string, len(docs))
	for i, d := range docs {
		got[i] = pruneRBACDescribe(d)
	}
	if slices.Equal(got, pruneRBACWant) {
		return nil
	}
	return []string{"documents are " + strings.Join(got, " | ") + ", want " + strings.Join(pruneRBACWant, " | ")}
}

// TestRegistryPruneRBACGrantsOnlyTheFourReads holds the file to the read-only grant and its one binding.
func TestRegistryPruneRBACGrantsOnlyTheFourReads(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(registryPruneRBACFile))
	if err != nil {
		t.Fatal(err)
	}
	if problems := pruneRBACProblems(raw); len(problems) > 0 {
		t.Fatalf("%s: %q", registryPruneRBACFile, problems)
	}
}

// TestRegistryPruneRBACRefusals proves the unedited file reads clean, then edits it one change at a time and asserts each edit is refused with the specific problem it causes.
func TestRegistryPruneRBACRefusals(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(registryPruneRBACFile))
	if err != nil {
		t.Fatal(err)
	}
	if problems := pruneRBACProblems(raw); len(problems) > 0 {
		t.Fatalf("%s: control refused the unedited file: %q", registryPruneRBACFile, problems)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"an added verb", `resources: ["deployments"], verbs: ["get", "list"]`, `resources: ["deployments"], verbs: ["get", "list", "update"]`, "apps/deployments/update"},
		{"an added resource", `resources: ["pods"]`, `resources: ["pods", "secrets"]`, "core/secrets/get"},
		{"a wildcard", `resources: ["pods"]`, `resources: ["*"]`, "core/*/get"},
		{"an ignored rule field", `resources: ["pods"]`, `resources: ["pods"], resourceNames: ["x"]`, "resourceNames"},
		{"a ClusterRole instead of a Role", "kind: Role\nmetadata:", "kind: ClusterRole\nmetadata:", "ClusterRole gt/gt-registry-prune"},
		{"another namespace", "kind: Role\nmetadata: {name: gt-registry-prune, namespace: gt}", "kind: Role\nmetadata: {name: gt-registry-prune, namespace: gt-other}", "Role gt-other/gt-registry-prune"},
		{"a second subject", "subjects:\n  - {kind: ServiceAccount, name: gt-registry-prune, namespace: gt}", "subjects:\n  - {kind: ServiceAccount, name: gt-registry-prune, namespace: gt}\n  - {kind: ServiceAccount, name: gt-other, namespace: gt}", "ServiceAccount gt/gt-other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(string(raw), tc.old) {
				t.Fatalf("%s has no %q to edit", registryPruneRBACFile, tc.old)
			}
			edited := []byte(strings.Replace(string(raw), tc.old, tc.new, 1))
			if problems := pruneRBACProblems(edited); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("%s: edit for %s gave %q, want a problem naming %q", registryPruneRBACFile, tc.name, problems, tc.want)
			}
		})
	}
}
