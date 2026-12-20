package k8s

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const csrRenewerRBACFile = "csr-renewer-rbac.yaml"

var csrRenewerIdentities = []struct{ suffix, user string }{{"apply", "gt-deployer-apply"}, {"ops", "gt-deployer-ops"}}

type csrRenewerRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string
	ResourceNames []string `yaml:"resourceNames"`
	Verbs         []string
}

type csrRenewerSubject struct {
	Kind     string `yaml:"kind"`
	Name     string `yaml:"name"`
	APIGroup string `yaml:"apiGroup"`
}

type csrRenewerDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string
	Metadata   struct{ Name string }
	Rules      []csrRenewerRule
	RoleRef    struct {
		APIGroup   string `yaml:"apiGroup"`
		Kind, Name string
	} `yaml:"roleRef"`
	Subjects []csrRenewerSubject
}

// csrRenewerProblems parses raw, refusing a field these types do not name, and reports every departure from the contract: create on any name, get and delete on the identity's own name only.
func csrRenewerProblems(raw []byte) []string {
	var docs []csrRenewerDoc
	for _, doc := range splitDocuments(raw) {
		var d csrRenewerDoc
		dec := yaml.NewDecoder(bytes.NewReader(doc))
		dec.KnownFields(true)
		if err := dec.Decode(&d); err != nil {
			return []string{err.Error()}
		}
		docs = append(docs, d)
	}
	if len(docs) != 2*len(csrRenewerIdentities) {
		return []string{fmt.Sprintf("file holds %d objects, want %d", len(docs), 2*len(csrRenewerIdentities))}
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	for i, id := range csrRenewerIdentities {
		role, binding := docs[2*i], docs[2*i+1]
		name := "gt-csr-renewer-" + id.suffix
		if role.Kind != "ClusterRole" || role.Metadata.Name != name || binding.Kind != "ClusterRoleBinding" || binding.Metadata.Name != name {
			add("%s objects are %s %s and %s %s, want ClusterRole and ClusterRoleBinding", name, role.Kind, role.Metadata.Name, binding.Kind, binding.Metadata.Name)
		}
		want := []csrRenewerRule{
			{APIGroups: []string{"certificates.k8s.io"}, Resources: []string{"certificatesigningrequests"}, Verbs: []string{"create"}},
			{APIGroups: []string{"certificates.k8s.io"}, Resources: []string{"certificatesigningrequests"}, ResourceNames: []string{id.user}, Verbs: []string{"get", "delete"}},
		}
		if !reflect.DeepEqual(role.Rules, want) {
			add("%s rules are %+v, want %+v", name, role.Rules, want)
		}
		if binding.RoleRef.APIGroup != "rbac.authorization.k8s.io" || binding.RoleRef.Kind != "ClusterRole" || binding.RoleRef.Name != name {
			add("%s roleRef is %s %s/%s, want ClusterRole rbac.authorization.k8s.io/%s", name, binding.RoleRef.Kind, binding.RoleRef.APIGroup, binding.RoleRef.Name, name)
		}
		if wantSubject := []csrRenewerSubject{{"User", id.user, "rbac.authorization.k8s.io"}}; !reflect.DeepEqual(binding.Subjects, wantSubject) {
			add("%s subjects are %+v, want only User %s", name, binding.Subjects, id.user)
		}
	}
	return problems
}

func TestCSRRenewerRBACRefusals(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(csrRenewerRBACFile))
	if err != nil {
		t.Fatal(err)
	}
	if problems := csrRenewerProblems(raw); len(problems) > 0 {
		t.Fatalf("%s: control refused the unedited file: %q", csrRenewerRBACFile, problems)
	}
	const user = `{kind: User, name: gt-deployer-apply, apiGroup: rbac.authorization.k8s.io}`
	type row struct{ name, old, new, want string }
	rows := []row{
		{"policy identity", `resourceNames: ["gt-deployer-apply"]`, `resourceNames: ["gt-deployer-apply", "gt-deployer-policy"]`, "ResourceNames:[gt-deployer-apply gt-deployer-policy]"},
		{"hook identity", `resourceNames: ["gt-deployer-apply"]`, `resourceNames: ["gt-deployer-apply", "gt-deployer-hook"]`, "ResourceNames:[gt-deployer-apply gt-deployer-hook]"},
		{"wildcard name", `resourceNames: ["gt-deployer-apply"]`, `resourceNames: ["gt-deployer-apply", "*"]`, "ResourceNames:[gt-deployer-apply *]"},
		{"ops name in apply", `resourceNames: ["gt-deployer-apply"]`, `resourceNames: ["gt-deployer-apply", "gt-deployer-ops"]`, "ResourceNames:[gt-deployer-apply gt-deployer-ops]"},
		{"apply name in ops", `resourceNames: ["gt-deployer-ops"]`, `resourceNames: ["gt-deployer-ops", "gt-deployer-apply"]`, "ResourceNames:[gt-deployer-ops gt-deployer-apply]"},
		{"approval subresource", `resources: ["certificatesigningrequests"]`, `resources: ["certificatesigningrequests", "certificatesigningrequests/approval"]`, "certificatesigningrequests/approval"},
		{"status subresource", `resources: ["certificatesigningrequests"]`, `resources: ["certificatesigningrequests", "certificatesigningrequests/status"]`, "certificatesigningrequests/status"},
		{"signers", `resources: ["certificatesigningrequests"]`, `resources: ["certificatesigningrequests", "signers"]`, "Resources:[certificatesigningrequests signers]"},
		{"group binding", user, user + "\n  - {kind: Group, name: gt-deployers, apiGroup: rbac.authorization.k8s.io}", "Kind:Group Name:gt-deployers"},
		{"another user binding", `name: gt-deployer-apply, apiGroup`, `name: gt-deployer-ops, apiGroup`, "Name:gt-deployer-ops"},
	}
	for _, verb := range []string{"list", "watch", "update", "patch", "approve", "sign"} {
		rows = append(rows, row{"verb " + verb, `verbs: ["get", "delete"]`, `verbs: ["get", "delete", "` + verb + `"]`, "Verbs:[get delete " + verb + "]"})
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(string(raw), tc.old) {
				t.Fatalf("%s has no %q to edit", csrRenewerRBACFile, tc.old)
			}
			edited := []byte(strings.Replace(string(raw), tc.old, tc.new, 1))
			if problems := csrRenewerProblems(edited); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("%s: edit for %s gave %q, want a problem naming %q", csrRenewerRBACFile, tc.name, problems, tc.want)
			}
		})
	}
}
