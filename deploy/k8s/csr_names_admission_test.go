package k8s

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// csrNamesAdmissionFile is the policy and binding that say who may create a signing request named for a renewable identity (gt-3yw3tm).
const csrNamesAdmissionFile = "csr-names-admission.yaml"

// The policy's name, and the expressions it carries exactly: each names object.metadata.name, and the group clause is the break-glass reissue's path.
const (
	csrNamesPolicy     = "gt-csr-renewal-names"
	csrNamesMatch      = "object.metadata.name in ['gt-deployer-apply', 'gt-deployer-ops']"
	csrNamesValidation = "request.userInfo.username == object.metadata.name || 'system:masters' in request.userInfo.groups"
)

// csrNamesDoc holds the fields the policy and its binding use; the rest of each document is not read.
type csrNamesDoc struct {
	Kind     string                `yaml:"kind"`
	Metadata struct{ Name string } `yaml:"metadata"`
	Spec     struct {
		FailurePolicy     string   `yaml:"failurePolicy"`
		PolicyName        string   `yaml:"policyName"`
		ValidationActions []string `yaml:"validationActions"`
		MatchConstraints  struct {
			ResourceRules []struct{ Operations, Resources []string } `yaml:"resourceRules"`
		} `yaml:"matchConstraints"`
		MatchConditions []csrNamesExpr `yaml:"matchConditions"`
		Validations     []csrNamesExpr `yaml:"validations"`
	} `yaml:"spec"`
}

// csrNamesExpr is one matchConditions or validations entry.
type csrNamesExpr struct{ Expression string }

// csrNamesOnly returns the expression of the one entry, or "" when there is not exactly one.
func csrNamesOnly(es []csrNamesExpr) string {
	if len(es) != 1 {
		return ""
	}
	return es[0].Expression
}

// csrApproverApprovalNames returns the names the approver's approval rule holds. csr_approver_rbac_test.go
// holds csr-approver-rbac.yaml to csrApproverWantRules, so this is the file's grant.
func csrApproverApprovalNames() []string {
	for _, r := range csrApproverWantRules {
		if slices.Equal(r.Resources, []string{"certificatesigningrequests/approval"}) {
			return r.ResourceNames
		}
	}
	return nil
}

// csrNamesProblems reports every way raw departs from the renewal names rule, given the names the approver holds.
func csrNamesProblems(raw []byte, approvers []string) []string {
	var docs []csrNamesDoc
	for _, doc := range splitDocuments(raw) {
		var d csrNamesDoc
		if err := yaml.Unmarshal(doc, &d); err != nil {
			return []string{"is not valid YAML: " + err.Error()}
		}
		docs = append(docs, d)
	}
	if len(docs) != 2 || docs[0].Kind != "ValidatingAdmissionPolicy" || docs[1].Kind != "ValidatingAdmissionPolicyBinding" {
		return []string{fmt.Sprintf("the file holds %d documents, want the policy then its binding", len(docs))}
	}
	pol, bind := docs[0].Spec, docs[1].Spec
	match, expr := csrNamesOnly(pol.MatchConditions), csrNamesOnly(pol.Validations)
	var problems []string
	if pol.FailurePolicy != "Fail" {
		problems = append(problems, fmt.Sprintf("failurePolicy is %q, want Fail", pol.FailurePolicy))
	}
	if rules := pol.MatchConstraints.ResourceRules; len(rules) != 1 || !slices.Equal(rules[0].Operations, []string{"CREATE"}) || !slices.Equal(rules[0].Resources, []string{"certificatesigningrequests"}) {
		problems = append(problems, fmt.Sprintf("resourceRules is %v, want operations CREATE on certificatesigningrequests", rules))
	}
	if match != csrNamesMatch || expr != csrNamesValidation {
		problems = append(problems, fmt.Sprintf("matchConditions %q and validations %q, want %q and %q", match, expr, csrNamesMatch, csrNamesValidation))
	}
	var protected []string
	for _, m := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(match, -1) {
		protected = append(protected, m[1])
	}
	if !slices.Equal(slices.Sorted(slices.Values(protected)), slices.Sorted(slices.Values(approvers))) {
		problems = append(problems, fmt.Sprintf("protected names %q do not equal the approver's approval names %q", protected, approvers))
	}
	if docs[0].Metadata.Name != csrNamesPolicy || bind.PolicyName != csrNamesPolicy || !slices.Equal(bind.ValidationActions, []string{"Deny"}) {
		problems = append(problems, fmt.Sprintf("binding validationActions %v on policy %q, want [Deny] on %s", bind.ValidationActions, bind.PolicyName, csrNamesPolicy))
	}
	return problems
}

// TestCSRNamesAdmissionPolicy holds the renewal names policy to its exact form and refuses each variant that widens it (gt-3yw3tm).
func TestCSRNamesAdmissionPolicy(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.FromSlash(csrNamesAdmissionFile))
	if err != nil {
		t.Fatalf("reading %s: %v", csrNamesAdmissionFile, err)
	}
	tests := []struct {
		name, old, new string // old is replaced by new once in the file; empty leaves the file as written
		approvers      []string
		want           string // a problem must contain this; empty means the file must pass
	}{
		{name: "the file as written"},
		{name: "gt-deployer-policy added to the protected names", old: "'gt-deployer-ops']", new: "'gt-deployer-ops', 'gt-deployer-policy']", want: "matchConditions"},
		{name: "UPDATE added to the operations", old: `["CREATE"]`, new: `["CREATE", "UPDATE"]`, want: "resourceRules"},
		{name: "the validation drops the group clause", old: " || 'system:masters' in request.userInfo.groups", want: csrNamesValidation},
		{name: "the protected name is read from generateName", old: "object.metadata.name in", new: "object.metadata.generateName in", want: "generateName"},
		{name: "failurePolicy Ignore", old: "failurePolicy: Fail", new: "failurePolicy: Ignore", want: "failurePolicy"},
		{name: "the binding warns instead of denying", old: "validationActions: [Deny]", new: "validationActions: [Warn]", want: "validationActions"},
		{name: "an extra document beside the binding", old: "validationActions: [Deny]", new: "validationActions: [Deny]\n---\nkind: ConfigMap\nmetadata: {name: gt-extra}", want: "documents"},
		{name: "the approver holds a name the policy does not protect", approvers: []string{"gt-deployer-apply", "gt-deployer-ops", "gt-deployer-policy"}, want: "approval names"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := string(raw)
			if tc.old != "" {
				if !strings.Contains(text, tc.old) {
					t.Fatalf("%s has no %q to edit", csrNamesAdmissionFile, tc.old)
				}
				text = strings.Replace(text, tc.old, tc.new, 1)
			}
			approvers := tc.approvers
			if approvers == nil {
				approvers = csrApproverApprovalNames()
			}
			problems := csrNamesProblems([]byte(text), approvers)
			hit := slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) })
			if (tc.want == "") != (len(problems) == 0) || tc.want != "" && !hit {
				t.Fatalf("problems %q, want one containing %q", problems, tc.want)
			}
		})
	}
}
