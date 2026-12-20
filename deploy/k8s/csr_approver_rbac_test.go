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

// csrApproverRBACFile is the ServiceAccount, ClusterRole and ClusterRoleBinding the approver runs as.
const csrApproverRBACFile = "csr-approver-rbac.yaml"
const csrApproverSigner = "kubernetes.io/kube-apiserver-client"

var csrApproverWriteVerbs = []string{"create", "delete", "patch", "escalate", "bind"}

type csrApproverRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	ResourceNames []string `yaml:"resourceNames"`
	Verbs         []string `yaml:"verbs"`
}

type csrApproverDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Rules   []csrApproverRule `yaml:"rules"`
	RoleRef struct {
		APIGroup string `yaml:"apiGroup"`
		Kind     string `yaml:"kind"`
		Name     string `yaml:"name"`
	} `yaml:"roleRef"`
	Subjects []struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"subjects"`
}

// csrApproverWantRules is the exact grant the ClusterRole may hold, in order.
var csrApproverWantRules = []csrApproverRule{
	{APIGroups: []string{"certificates.k8s.io"}, Resources: []string{"certificatesigningrequests"}, Verbs: []string{"get", "list", "watch"}},
	{APIGroups: []string{"certificates.k8s.io"}, Resources: []string{"certificatesigningrequests/approval"}, ResourceNames: []string{"gt-deployer-apply", "gt-deployer-ops"}, Verbs: []string{"update"}},
	{APIGroups: []string{"certificates.k8s.io"}, Resources: []string{"signers"}, ResourceNames: []string{csrApproverSigner}, Verbs: []string{"approve"}},
}

// csrApproverProblems parses raw, refusing a field these types do not name, and reports every departure from the contract.
func csrApproverProblems(raw []byte) []string {
	var docs []csrApproverDoc
	for _, doc := range splitDocuments(raw) {
		var d csrApproverDoc
		dec := yaml.NewDecoder(bytes.NewReader(doc))
		dec.KnownFields(true)
		if err := dec.Decode(&d); err != nil {
			return []string{err.Error()}
		}
		docs = append(docs, d)
	}
	if len(docs) != 3 {
		return []string{fmt.Sprintf("file holds %d objects, want 3", len(docs))}
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	role, binding := docs[1], docs[2]
	wants := []struct{ kind, name, namespace string }{{"ServiceAccount", "csr-approver", "gt"}, {"ClusterRole", "gt-csr-approver", ""}, {"ClusterRoleBinding", "gt-csr-approver", ""}}
	for i, d := range docs {
		if d.Kind != wants[i].kind || d.Metadata.Name != wants[i].name || d.Metadata.Namespace != wants[i].namespace {
			add("object %d is %s %s/%s, want %s %s/%s", i+1, d.Kind, d.Metadata.Namespace, d.Metadata.Name, wants[i].kind, wants[i].namespace, wants[i].name)
		}
	}
	if !reflect.DeepEqual(role.Rules, csrApproverWantRules) {
		add("rules are %+v, want %+v", role.Rules, csrApproverWantRules)
	}
	if binding.RoleRef.APIGroup != "rbac.authorization.k8s.io" || binding.RoleRef.Kind != "ClusterRole" || binding.RoleRef.Name != "gt-csr-approver" {
		add("ClusterRoleBinding roleRef is %s %s/%s, want ClusterRole rbac.authorization.k8s.io/gt-csr-approver", binding.RoleRef.Kind, binding.RoleRef.APIGroup, binding.RoleRef.Name)
	}
	if len(binding.Subjects) != 1 || binding.Subjects[0].Kind != "ServiceAccount" || binding.Subjects[0].Name != "csr-approver" || binding.Subjects[0].Namespace != "gt" {
		add("ClusterRoleBinding subjects are %+v, want only ServiceAccount gt/csr-approver", binding.Subjects)
	}
	return problems
}

// TestCSRApproverRBAC holds the checked-in file to the three kinds in order, the rules table and every check in csrApproverProblems.
func TestCSRApproverRBAC(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(csrApproverRBACFile))
	if err != nil {
		t.Fatal(err)
	}
	if problems := csrApproverProblems(raw); len(problems) > 0 {
		t.Fatalf("%s: %q", csrApproverRBACFile, problems)
	}
}

// TestCSRApproverRBACRefusals edits the file one change at a time and asserts each edit is refused with the specific problem it causes.
func TestCSRApproverRBACRefusals(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(csrApproverRBACFile))
	if err != nil {
		t.Fatal(err)
	}
	if problems := csrApproverProblems(raw); len(problems) > 0 {
		t.Fatalf("%s: control refused the unedited file: %q", csrApproverRBACFile, problems)
	}
	const approval = `resourceNames: ["gt-deployer-apply", "gt-deployer-ops"]`
	const signers = `resourceNames: ["kubernetes.io/kube-apiserver-client"]`
	const subject = `  - {kind: ServiceAccount, name: csr-approver, namespace: gt}`
	const saMeta = `metadata: {name: csr-approver, namespace: gt}`
	type row struct{ name, old, new, want string }
	rows := []row{
		{"policy identity", approval, `resourceNames: ["gt-deployer-apply", "gt-deployer-ops", "gt-deployer-policy"]`, "ResourceNames:[gt-deployer-apply gt-deployer-ops gt-deployer-policy]"},
		{"hook identity", approval, `resourceNames: ["gt-deployer-apply", "gt-deployer-ops", "gt-deployer-hook"]`, "ResourceNames:[gt-deployer-apply gt-deployer-ops gt-deployer-hook]"},
		{"wildcard apiGroup", `apiGroups: ["certificates.k8s.io"]`, `apiGroups: ["*"]`, "APIGroups:[*]"},
		{"wildcard resource", `resources: ["certificatesigningrequests"]`, `resources: ["certificatesigningrequests", "*"]`, "Resources:[certificatesigningrequests *]"},
		{"wildcard resourceName", approval, `resourceNames: ["gt-deployer-apply", "gt-deployer-ops", "*"]`, "ResourceNames:[gt-deployer-apply gt-deployer-ops *]"},
		{"wildcard verb", `verbs: ["get", "list", "watch"]`, `verbs: ["get", "list", "watch", "*"]`, "Verbs:[get list watch *]"},
		{"another signer", signers, `resourceNames: ["example.com/other"]`, "ResourceNames:[example.com/other]"},
		{"a Secret resource", `resources: ["certificatesigningrequests"]`, `resources: ["certificatesigningrequests", "secrets"]`, "Resources:[certificatesigningrequests secrets]"},
		{"a second binding subject", subject, subject + "\n  - {kind: User, name: gt-deployer-policy, namespace: gt}", "Name:gt-deployer-policy"},
		{"a subject outside gt", subject, `  - {kind: ServiceAccount, name: csr-approver, namespace: other}`, "Namespace:other"},
		{"a wrong roleRef", `roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: gt-csr-approver}`, `roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cluster-admin}`, "rbac.authorization.k8s.io/cluster-admin"},
		{"a ServiceAccount secrets field", saMeta, saMeta + "\nsecrets: [{name: x}]", "secrets"},
		{"a ServiceAccount imagePullSecrets field", saMeta, saMeta + "\nimagePullSecrets: [{name: x}]", "imagePullSecrets"},
	}
	for _, verb := range csrApproverWriteVerbs {
		rows = append(rows, row{"write verb " + verb, `verbs: ["get", "list", "watch"]`, `verbs: ["get", "list", "watch", "` + verb + `"]`, "Verbs:[get list watch " + verb})
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(string(raw), tc.old) {
				t.Fatalf("%s has no %q to edit", csrApproverRBACFile, tc.old)
			}
			edited := []byte(strings.Replace(string(raw), tc.old, tc.new, 1))
			if problems := csrApproverProblems(edited); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Fatalf("%s: edit for %s gave %q, want a problem naming %q", csrApproverRBACFile, tc.name, problems, tc.want)
			}
		})
	}
}
