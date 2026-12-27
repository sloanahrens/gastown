package k8s

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/testutil"
)

// The deployer credentials' cluster access is written down in
// deploy/k8s/deployer-rbac.yaml: the apply Role and its binding, the policy
// ClusterRole and its binding, and the read supplement bound to the certificate
// group. The tests below hold each grant to an allowlist, the file to the grants
// the design forbids, and the bindings to the subjects the certificates carry, in
// the style of TestSweepRBACClusterGrantIsReadOnly.
const (
	deployerRBACManifest = "deployer-rbac.yaml"
	deployerApplyRole    = "deployer-apply"
	deployerPolicyRole   = "deployer-policy"
	deployerReaderRole   = "gt-deployer-reader-extra"
	deployerOpsRole      = "deployer-ops"
	birdReadRole         = "bird-read"
	deployerApplyUser    = "gt-deployer-apply"
	deployerPolicyUser   = "gt-deployer-policy"
	deployerOpsUser      = "gt-deployer-ops"
	birdReadUser         = "gt-bird-read"
	deployerGroup        = "gt-deployers"
	deployerNamespace    = "gt"
	// deployerOpsForgejoNamespace is where the disk monitor execs into the
	// forgejo runner's dind container, so the second deployer-ops Role lives there.
	deployerOpsForgejoNamespace = "forgejo"

	deployerHookRole = "deployer-hook"
	deployerHookUser = "gt-deployer-hook"

	deployerApplyRunnerRole = "deployer-apply-runner"

	deployerRBACGroup      = "rbac.authorization.k8s.io"
	deployerAdmissionGroup = "admissionregistration.k8s.io"
	deployerSchedGroup     = "scheduling.k8s.io"
)

// deployerGrant is what a role may grant one resource: the API group it belongs
// to and the verbs the credential needs on it.
type deployerGrant struct {
	group string
	verbs []string
}

var (
	// deployerApplyVerbs is every verb deployer-apply may grant: it writes the
	// namespaced workload kinds and removes none of them.
	deployerApplyVerbs = []string{"get", "list", "watch", "create", "update", "patch"}
	// deployerPolicyVerbs is every verb deployer-policy may grant on the kinds it
	// writes.
	deployerPolicyVerbs = []string{"get", "list", "watch", "create", "update", "patch"}
	// deployerRoleOwnerVerbs adds the two verbs a credential needs to create a
	// role wider than its own: creating or widening one is escalate, and making
	// it reach a subject is bind.
	deployerRoleOwnerVerbs = []string{"get", "list", "watch", "create", "update", "patch", "escalate", "bind"}
	// deployerReaderVerbs is what the supplement reads with: the drift audit reads
	// and never writes.
	deployerReaderVerbs = []string{"get", "list"}
	// deployerOpsReadVerbs is what deployer-ops lists and reads pods and
	// Deployments with.
	deployerOpsReadVerbs = []string{"get", "list"}
	// deployerRunnerVerbs is every verb deployer-apply-runner may grant: it creates and removes nothing.
	deployerRunnerVerbs = []string{"get", "list", "watch", "update", "patch"}
)

// deployerApplyAllowed is the exact set the Role deployer-apply in gt may grant:
// the five namespaced workload kinds, and nothing in any other group.
var deployerApplyAllowed = map[string]deployerGrant{
	"serviceaccounts":        {"", deployerApplyVerbs},
	"services":               {"", deployerApplyVerbs},
	"persistentvolumeclaims": {"", deployerApplyVerbs},
	"deployments":            {"apps", deployerApplyVerbs},
	"cronjobs":               {"batch", deployerApplyVerbs},
	"networkpolicies":        {"networking.k8s.io", deployerApplyVerbs},
}

// deployerPolicyAllowed is the exact set the ClusterRole deployer-policy may
// grant: RBAC, admission policies, priority classes and namespaces, with
// escalate and bind on the two role kinds only.
var deployerPolicyAllowed = map[string]deployerGrant{
	"roles":                             {deployerRBACGroup, deployerRoleOwnerVerbs},
	"rolebindings":                      {deployerRBACGroup, deployerPolicyVerbs},
	"clusterroles":                      {deployerRBACGroup, deployerRoleOwnerVerbs},
	"clusterrolebindings":               {deployerRBACGroup, deployerPolicyVerbs},
	"validatingadmissionpolicies":       {deployerAdmissionGroup, deployerPolicyVerbs},
	"validatingadmissionpolicybindings": {deployerAdmissionGroup, deployerPolicyVerbs},
	"priorityclasses":                   {deployerSchedGroup, deployerPolicyVerbs},
	"namespaces":                        {"", deployerPolicyVerbs},
}

// deployerEscalateAllowed is the exact resourceNames an escalate or bind rule
// must carry, per resource: the gt Roles and ClusterRoles the deployer bind
// list names, with cluster-admin excluded (gt-924m6x). deployer-secret-names is
// the daemon render's Role (daemon.SecretNamesRole), not one of deploy/k8s's
// files. A role joins its list in the same change that adds it.
var deployerEscalateAllowed = map[string][]string{
	"roles":        {"bird-read", "deployer-apply", "deployer-apply-runner", "deployer-hook", "deployer-ops", "deployer-secret-names", "gt-ci-cache-trim", "gt-drift-reader-people-eater", "gt-update", "gt-update-launch", "mac-watch", "sweep-runner"},
	"clusterroles": {"deployer-policy", "gt-deployer-reader-extra", "gt-drift-reader", "gt-sweep-reader", "gt-update-drift-reader"},
}

// deployerReaderAllowed is the exact set the read supplement may grant: the
// kinds the all-objects drift compare reads, so a deployer certificate can run
// the same reads, and the Roles, RoleBindings and admission policies the
// deployer's plan reads with its apply certificate (gt-2mjk4b). The daemon's
// own grant, gt-drift-reader, names several of these kinds too, for a different
// subject; the two grants may name the same kind and each is held to its own
// allowlist (gt-w6g6ok).
var deployerReaderAllowed = map[string]deployerGrant{
	"roles":                             {deployerRBACGroup, deployerReaderVerbs},
	"rolebindings":                      {deployerRBACGroup, deployerReaderVerbs},
	"clusterroles":                      {deployerRBACGroup, deployerReaderVerbs},
	"clusterrolebindings":               {deployerRBACGroup, deployerReaderVerbs},
	"validatingadmissionpolicies":       {deployerAdmissionGroup, deployerReaderVerbs},
	"validatingadmissionpolicybindings": {deployerAdmissionGroup, deployerReaderVerbs},
	"priorityclasses":                   {deployerSchedGroup, deployerReaderVerbs},
	"namespaces":                        {"", deployerReaderVerbs},
}

// deployerOpsDeploymentNames are the gt Deployments deployer-ops may read: the
// four the overseer's routine reads and execs reach. They are part of the
// allowlist beside deployerOpsAllowed; the forgejo Role reads every Deployment in
// its namespace, so it names none.
var deployerOpsDeploymentNames = []string{"daemon", "dashboard", "bd-gateway", "trackerd"}

// deployerOpsScaleNames are the Deployments the gt deployer-ops Role may scale:
// daemon and dashboard. A deployments/scale rule in any Role it checks names
// exactly these.
var deployerOpsScaleNames = []string{"daemon", "dashboard"}

var deployerHookDeploymentNames = []string{"forgejo"}

// deployerOpsAllowed is the exact set the forgejo deployer-ops Role may grant; it names no Deployment because the disk monitor lists every Deployment there.
var deployerOpsAllowed = map[string]deployerGrant{
	"pods":        {"", deployerOpsReadVerbs},
	"pods/log":    {"", []string{"get"}},
	"pods/exec":   {"", []string{"create"}},
	"deployments": {"apps", deployerOpsReadVerbs},
}

// deployerOpsGTAllowed is deployerOpsAllowed plus watch on pods, the scale
// subresource on daemon and dashboard, and create on pods/portforward.
var deployerOpsGTAllowed = map[string]deployerGrant{
	"pods": {"", []string{"get", "list", "watch"}}, "pods/log": {"", []string{"get"}}, "pods/exec": {"", []string{"create"}},
	"deployments": {"apps", deployerOpsReadVerbs}, "deployments/scale": {"apps", []string{"get", "patch", "update"}},
	"pods/portforward": {"", []string{"create"}},
}

// deployerBirdReadAllowed is the exact set the gt bird-read Role may grant: pods,
// pod logs, the four Deployments' reads, and the reads of the CronJobs, Jobs and
// Roles the overseer checks after an apply, with no watch, no exec and no
// port-forward.
var deployerBirdReadAllowed = map[string]deployerGrant{
	"pods":        {"", deployerOpsReadVerbs},
	"pods/log":    {"", []string{"get"}},
	"deployments": {"apps", deployerOpsReadVerbs},
	"cronjobs":    {"batch", deployerOpsReadVerbs},
	"jobs":        {"batch", deployerOpsReadVerbs},
	"roles":       {deployerRBACGroup, deployerOpsReadVerbs},
}

// deployerHookAllowed is the exact set the forgejo deployer-hook Role may grant.
var deployerHookAllowed = map[string]deployerGrant{"deployments": {"apps", []string{"get"}}, "pods": {"", deployerOpsReadVerbs}, "pods/exec": {"", []string{"create"}}}

// deployerApplyRunnerAllowed is the exact set the forgejo Role deployer-apply-runner may grant, each resource by the names deployerApplyRunnerNames gives it.
var deployerApplyRunnerAllowed = map[string]deployerGrant{"configmaps": {"", deployerRunnerVerbs}, "persistentvolumeclaims": {"", deployerRunnerVerbs}, "deployments": {"apps", deployerRunnerVerbs}}

// deployerApplyRunnerNames are the exact name sets each deployer-apply-runner rule is bounded to, by resource: the runner objects the render writes and the one Forgejo server Deployment apply may roll (gt-retau8). Each rule carries one set, and the Role grants each set once.
var deployerApplyRunnerNames = map[string][][]string{
	"configmaps":             {{"forgejo-runner-config", "forgejo-runner-aux-config"}},
	"persistentvolumeclaims": {{"forgejo-runner-dind", "forgejo-runner-data", "forgejo-runner-aux-dind", "forgejo-runner-aux-data"}},
	"deployments":            {{"forgejo-runner", "forgejo-runner-aux"}, {"forgejo"}},
}

// deployerWorkloadKinds are the kinds only deployer-apply writes; the policy
// credential may name none of them.
var deployerWorkloadKinds = []string{"serviceaccounts", "services", "persistentvolumeclaims", "deployments", "cronjobs"}

// deployerPrivilegedKinds are the RBAC and admission kinds and the Secret kind;
// an apply rule names none of them.
var deployerPrivilegedKinds = []string{
	"roles", "rolebindings", "clusterroles", "clusterrolebindings",
	"validatingadmissionpolicies", "validatingadmissionpolicybindings",
	"secrets",
}

// deployerRemoveVerbs are the verbs that take an object away, which no deployer
// credential runs.
var deployerRemoveVerbs = []string{"delete", "deletecollection"}

// deployerRole is one grant-bearing object the manifest must hold, with the set
// its rules are held to.
type deployerRole struct {
	kind, name, namespace string
	allowed               map[string]deployerGrant
}

// deployerRoles is every grant-bearing object the file must hold. A Role or
// ClusterRole it holds beyond these fails: the allowlist names no grant for it.
var deployerRoles = []deployerRole{
	{"Role", deployerApplyRole, deployerNamespace, deployerApplyAllowed},
	{"ClusterRole", deployerPolicyRole, "", deployerPolicyAllowed},
	{"ClusterRole", deployerReaderRole, "", deployerReaderAllowed},
	{"Role", deployerOpsRole, deployerNamespace, deployerOpsGTAllowed},
	{"Role", deployerOpsRole, deployerOpsForgejoNamespace, deployerOpsAllowed},
	{"Role", birdReadRole, deployerNamespace, deployerBirdReadAllowed},
	{"Role", deployerHookRole, deployerOpsForgejoNamespace, deployerHookAllowed},
	{"Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace, deployerApplyRunnerAllowed},
}

// deployerBinding is one binding the file must hold: the role it refs and the
// single subject the certificate carries.
type deployerBinding struct {
	kind, name, namespace    string
	roleKind, roleName       string
	subjectKind, subjectName string
}

// deployerBindings is every binding the certificates rely on. The Users are the
// names their certificates carry; the Group is the organization both deployer
// certificates carry.
var deployerBindings = []deployerBinding{
	{"RoleBinding", deployerApplyRole, deployerNamespace, "Role", deployerApplyRole, "User", deployerApplyUser},
	{"ClusterRoleBinding", deployerPolicyRole, "", "ClusterRole", deployerPolicyRole, "User", deployerPolicyUser},
	{"ClusterRoleBinding", deployerReaderRole, "", "ClusterRole", deployerReaderRole, "Group", deployerGroup},
	{"RoleBinding", deployerOpsRole, deployerNamespace, "Role", deployerOpsRole, "User", deployerOpsUser},
	{"RoleBinding", deployerOpsRole, deployerOpsForgejoNamespace, "Role", deployerOpsRole, "User", deployerOpsUser},
	{"RoleBinding", birdReadRole, deployerNamespace, "Role", birdReadRole, "User", birdReadUser},
	{"RoleBinding", deployerHookRole, deployerOpsForgejoNamespace, "Role", deployerHookRole, "User", deployerHookUser},
	{"RoleBinding", deployerApplyRunnerRole, deployerOpsForgejoNamespace, "Role", deployerApplyRunnerRole, "User", deployerApplyUser},
}

// deployerRBACRule is one rule of a Role or ClusterRole.
type deployerRBACRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	ResourceNames []string `yaml:"resourceNames"`
	Verbs         []string `yaml:"verbs"`
}

// deployerRBACDoc is the part of one manifest document the checks read.
type deployerRBACDoc struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Rules   []deployerRBACRule `yaml:"rules"`
	RoleRef struct {
		Kind string `yaml:"kind"`
		Name string `yaml:"name"`
	} `yaml:"roleRef"`
	Subjects []struct {
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"subjects"`
}

// parseDeployerRBAC decodes the objects of one manifest file; a file that is not
// valid YAML is an error.
func parseDeployerRBAC(raw []byte) ([]deployerRBACDoc, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var docs []deployerRBACDoc
	var err error
	for !errors.Is(err, io.EOF) {
		var doc deployerRBACDoc
		if err = dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if doc.Kind != "" {
			docs = append(docs, doc)
		}
	}
	return docs, nil
}

// loadDeployerRBAC parses every document of the manifest. A file that is not
// valid YAML fails here, and so does an empty one, which would otherwise pass
// every check for the wrong reason.
func loadDeployerRBAC(t *testing.T) []deployerRBACDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(deployerRBACManifest))
	if err != nil {
		t.Fatalf("reading %s: %v", deployerRBACManifest, err)
	}
	docs, err := parseDeployerRBAC(raw)
	if err != nil {
		t.Fatalf("%s is not valid YAML: %v", deployerRBACManifest, err)
	}
	if len(docs) == 0 {
		t.Fatalf("%s holds no objects, so the checks would pass for the wrong reason", deployerRBACManifest)
	}
	return docs
}

// findDeployerRBAC returns the document of the kind, name and namespace, or nil.
func findDeployerRBAC(docs []deployerRBACDoc, kind, name, namespace string) *deployerRBACDoc {
	for i := range docs {
		d := &docs[i]
		if d.Kind == kind && d.Metadata.Name == name && d.Metadata.Namespace == namespace {
			return d
		}
	}
	return nil
}

// deployerRoleRules returns the rules of the Role or ClusterRole named, failing
// when the manifest has no such object.
func deployerRoleRules(t *testing.T, docs []deployerRBACDoc, name string) []deployerRBACRule {
	t.Helper()
	for _, d := range docs {
		if (d.Kind == "Role" || d.Kind == "ClusterRole") && d.Metadata.Name == name {
			return d.Rules
		}
	}
	t.Fatalf("%s has no Role or ClusterRole %q", deployerRBACManifest, name)
	return nil
}

// deployerViolationKind is the kind of one violation.
type deployerViolationKind int

const (
	deployerWildcardAPIGroup deployerViolationKind = iota
	deployerWildcardResource
	deployerWildcardVerb
	deployerUnknownResource
	deployerWrongAPIGroup
	deployerVerbOutsideBound
	deployerMissingGrant
	deployerMissingRole
	deployerUnlistedRole
	deployerSecretsResource
	deployerRemoveVerb
	deployerPolicyWorkloadKind
	deployerApplyPrivilegedKind
	deployerEscalateNameMismatch
	deployerOpsNameMismatch
)

// deployerViolation is one grant in the file the design does not hold. The
// fields name the role, the rule and what it grants, so a test asserts on them
// rather than on the wording of a message.
type deployerViolation struct {
	Role     string
	Rule     int // the rule's 1-based position in the role, 0 for a whole-object refusal
	Kind     deployerViolationKind
	APIGroup string
	Resource string
	Verb     string
}

func (v deployerViolation) String() string {
	switch v.Kind {
	case deployerWildcardAPIGroup:
		return fmt.Sprintf("%s rule %d grants every API group with a wildcard", v.Role, v.Rule)
	case deployerWildcardResource:
		return fmt.Sprintf("%s rule %d grants every resource with a wildcard", v.Role, v.Rule)
	case deployerWildcardVerb:
		return fmt.Sprintf("%s rule %d grants every verb with a wildcard", v.Role, v.Rule)
	case deployerUnknownResource:
		return fmt.Sprintf("%s rule %d grants resource %q, which its allowlist does not name", v.Role, v.Rule, v.Resource)
	case deployerWrongAPIGroup:
		return fmt.Sprintf("%s rule %d grants %q in API group %q, which is not its group", v.Role, v.Rule, v.Resource, v.APIGroup)
	case deployerVerbOutsideBound:
		return fmt.Sprintf("%s rule %d grants %q on %q, which the credential never runs", v.Role, v.Rule, v.Verb, v.Resource)
	case deployerMissingGrant:
		return fmt.Sprintf("%s grants no %q on %s, so the credential cannot write it", v.Role, v.Verb, deployerResourceName(v.APIGroup, v.Resource))
	case deployerMissingRole:
		return fmt.Sprintf("%s has no Role or ClusterRole %q", deployerRBACManifest, v.Role)
	case deployerUnlistedRole:
		return fmt.Sprintf("%s holds a Role or ClusterRole %q, which the allowlist does not name", deployerRBACManifest, v.Role)
	case deployerSecretsResource:
		return fmt.Sprintf("%s rule %d grants resource %q; this refusal covers the rules in this file, and deployer-policy's escalate and bind reach past it to cluster-admin", v.Role, v.Rule, v.Resource)
	case deployerRemoveVerb:
		return fmt.Sprintf("%s rule %d grants %q on %q, and a deployer removes nothing", v.Role, v.Rule, v.Verb, v.Resource)
	case deployerPolicyWorkloadKind:
		return fmt.Sprintf("%s rule %d grants workload kind %q, which only deployer-apply writes", v.Role, v.Rule, v.Resource)
	case deployerApplyPrivilegedKind:
		return fmt.Sprintf("%s rule %d grants %q, which is RBAC, admission or Secret and belongs to deployer-policy", v.Role, v.Rule, v.Resource)
	case deployerEscalateNameMismatch:
		return fmt.Sprintf("%s rule %d grants escalate or bind on %q without exactly the resourceNames the design allows", v.Role, v.Rule, v.Resource)
	case deployerOpsNameMismatch:
		return fmt.Sprintf("%s rule %d grants %q with resourceNames other than the names it is bounded to", v.Role, v.Rule, v.Resource)
	}
	return fmt.Sprintf("%s has an unknown violation", v.Role)
}

// deployerResourceName names a resource with its API group, spelling the empty
// API group "core" so a refusal names a group rather than a bare slash.
func deployerResourceName(group, resource string) string {
	if group == "" {
		return "core/" + resource
	}
	return group + "/" + resource
}

// deployerAllows reports whether one of the rules grants verb on group's
// resource. A wildcard is not understood, so a rule that uses one grants
// nothing here.
func deployerAllows(rules []deployerRBACRule, group, resource, verb string) bool {
	for _, r := range rules {
		if slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource) && slices.Contains(r.Verbs, verb) {
			return true
		}
	}
	return false
}

// deployerWidenings reports every grant in a role's rules that its allowlist
// does not hold: a wildcard in any of the three places a rule names one, a
// resource outside the allowlist, one in the wrong API group, and a verb the
// allowlist does not give it.
func deployerWidenings(rules []deployerRBACRule, role string, allowed map[string]deployerGrant) []deployerViolation {
	var widened []deployerViolation
	for i, rule := range rules {
		n := i + 1
		if slices.Contains(rule.APIGroups, "*") {
			widened = append(widened, deployerViolation{Role: role, Rule: n, Kind: deployerWildcardAPIGroup, APIGroup: "*"})
		}
		if slices.Contains(rule.Resources, "*") {
			widened = append(widened, deployerViolation{Role: role, Rule: n, Kind: deployerWildcardResource, Resource: "*"})
		}
		if slices.Contains(rule.Verbs, "*") {
			widened = append(widened, deployerViolation{Role: role, Rule: n, Kind: deployerWildcardVerb, Verb: "*"})
		}
		for _, resource := range rule.Resources {
			grant, known := allowed[resource]
			if !known {
				widened = append(widened, deployerViolation{Role: role, Rule: n, Kind: deployerUnknownResource, Resource: resource})
				continue
			}
			for _, g := range rule.APIGroups {
				if g != "*" && g != grant.group {
					widened = append(widened, deployerViolation{Role: role, Rule: n, Kind: deployerWrongAPIGroup, APIGroup: g, Resource: resource})
				}
			}
			for _, verb := range rule.Verbs {
				if verb != "*" && !slices.Contains(grant.verbs, verb) {
					widened = append(widened, deployerViolation{Role: role, Rule: n, Kind: deployerVerbOutsideBound, Resource: resource, Verb: verb})
				}
			}
		}
	}
	return widened
}

// deployerMissingGrants reports every resource and verb in a role's allowlist
// that its rules do not grant, so a grant the credential cannot do its job
// without cannot be dropped silently.
func deployerMissingGrants(rules []deployerRBACRule, role string, allowed map[string]deployerGrant) []deployerViolation {
	var missing []deployerViolation
	for _, resource := range slices.Sorted(maps.Keys(allowed)) {
		grant := allowed[resource]
		for _, verb := range grant.verbs {
			if !deployerAllows(rules, grant.group, resource, verb) {
				missing = append(missing, deployerViolation{
					Role: role, Kind: deployerMissingGrant, APIGroup: grant.group, Resource: resource, Verb: verb,
				})
			}
		}
	}
	return missing
}

// deployerEscalateNameViolations reports every rule that grants escalate or bind
// on a resource the allowlist does not name, or whose resourceNames are not
// exactly the names the allowlist gives it. A rule naming another set,
// cluster-admin among them, is refused.
func deployerEscalateNameViolations(rules []deployerRBACRule, role string) []deployerViolation {
	var violations []deployerViolation
	for i, rule := range rules {
		if !slices.Contains(rule.Verbs, "escalate") && !slices.Contains(rule.Verbs, "bind") {
			continue
		}
		n := i + 1
		for _, resource := range rule.Resources {
			allowed, known := deployerEscalateAllowed[resource]
			if !known || !sameDeployerNames(rule.ResourceNames, allowed) {
				violations = append(violations, deployerViolation{Role: role, Rule: n, Kind: deployerEscalateNameMismatch, Resource: resource})
			}
		}
	}
	return violations
}

// sameDeployerNames reports whether got and want hold the same names in any
// order.
func sameDeployerNames(got, want []string) bool {
	g, w := slices.Clone(got), slices.Clone(want)
	slices.Sort(g)
	slices.Sort(w)
	return slices.Equal(g, w)
}

// deployerDeploymentNameViolations holds each deployer-ops Role's and the
// bird-read Role's Deployment read to the names its namespace's design bounds it
// to: the four named Deployments in gt, and no resourceNames in forgejo, where
// the disk monitor lists every Deployment and a list cannot be bounded by name.
// The deployer-hook Role's read names exactly forgejo. Any rule naming
// deployments/scale must name exactly daemon and dashboard.
func deployerDeploymentNameViolations(docs []deployerRBACDoc) []deployerViolation {
	var violations []deployerViolation
	for _, role := range docs {
		if role.Kind != "Role" || (role.Metadata.Name != deployerOpsRole && role.Metadata.Name != birdReadRole && role.Metadata.Name != deployerHookRole) {
			continue
		}
		want := deployerOpsDeploymentNames
		if role.Metadata.Namespace == deployerOpsForgejoNamespace {
			want = nil
		}
		if role.Metadata.Name == deployerHookRole {
			want = deployerHookDeploymentNames
		}
		for i, rule := range role.Rules {
			for _, check := range []struct {
				resource string
				names    []string
			}{{"deployments", want}, {"deployments/scale", deployerOpsScaleNames}} {
				if slices.Contains(rule.Resources, check.resource) && !sameDeployerNames(rule.ResourceNames, check.names) {
					violations = append(violations, deployerViolation{
						Role: role.Metadata.Name + " in " + role.Metadata.Namespace, Rule: i + 1,
						Kind: deployerOpsNameMismatch, Resource: check.resource,
					})
				}
			}
		}
	}
	return violations
}

// deployerRunnerNameViolations holds each deployer-apply-runner rule to an exact name
// set of its resource, and requires every set once: an unnamed rule grants every
// object of its kind in forgejo, and a missing set drops a granted object.
func deployerRunnerNameViolations(docs []deployerRBACDoc) []deployerViolation {
	role := findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
	if role == nil {
		return nil
	}
	var violations []deployerViolation
	seen := map[string]int{}
	for i, rule := range role.Rules {
		for _, resource := range rule.Resources {
			matched := slices.IndexFunc(deployerApplyRunnerNames[resource], func(names []string) bool {
				return sameDeployerNames(rule.ResourceNames, names)
			})
			if matched < 0 {
				violations = append(violations, deployerViolation{Role: deployerApplyRunnerRole, Rule: i + 1, Kind: deployerOpsNameMismatch, Resource: resource})
				continue
			}
			seen[fmt.Sprintf("%s/%d", resource, matched)]++
		}
	}
	for _, resource := range slices.Sorted(maps.Keys(deployerApplyRunnerNames)) {
		for j := range deployerApplyRunnerNames[resource] {
			if seen[fmt.Sprintf("%s/%d", resource, j)] != 1 {
				violations = append(violations, deployerViolation{Role: deployerApplyRunnerRole, Kind: deployerOpsNameMismatch, Resource: resource})
			}
		}
	}
	return violations
}

// deployerGrantViolations holds every grant-bearing object in docs to its
// allowlist, and reports an object the allowlist does not name and one it names
// that is missing.
func deployerGrantViolations(docs []deployerRBACDoc) []deployerViolation {
	var violations []deployerViolation
	named := map[string]bool{}
	for _, role := range deployerRoles {
		d := findDeployerRBAC(docs, role.kind, role.name, role.namespace)
		if d == nil {
			violations = append(violations, deployerViolation{Role: role.name, Kind: deployerMissingRole})
			continue
		}
		named[role.kind+"/"+role.namespace+"/"+role.name] = true
		violations = append(violations, deployerWidenings(d.Rules, role.name, role.allowed)...)
		violations = append(violations, deployerMissingGrants(d.Rules, role.name, role.allowed)...)
		violations = append(violations, deployerEscalateNameViolations(d.Rules, role.name)...)
	}
	violations = append(violations, deployerDeploymentNameViolations(docs)...)
	violations = append(violations, deployerRunnerNameViolations(docs)...)
	for _, d := range docs {
		if d.Kind != "Role" && d.Kind != "ClusterRole" {
			continue
		}
		if !named[d.Kind+"/"+d.Metadata.Namespace+"/"+d.Metadata.Name] {
			violations = append(violations, deployerViolation{Role: d.Metadata.Name, Kind: deployerUnlistedRole})
		}
	}
	return violations
}

// deployerGrantProblems reports every way a role's grant leaves its allowlist.
func deployerGrantProblems(docs []deployerRBACDoc) []string {
	var problems []string
	for _, v := range deployerGrantViolations(docs) {
		problems = append(problems, v.String())
	}
	return problems
}

// deployerRefusalViolations reports every grant the design forbids whatever role
// it sits in: a Secret, a wildcard, a removing verb, a workload kind in the
// policy role, an RBAC, admission or Secret kind in the apply role, and an
// escalate or bind rule whose resourceNames are not the ones the design allows.
// It does not bound what escalate and bind on those named roles can reach;
// deployer-rbac.yaml's header states that reach and what bounds it. The read
// supplement is held to its own allowlist, deployerReaderAllowed, and may name a
// kind the daemon's drift read grant also names: the two grants serve different
// subjects (gt-w6g6ok).
func deployerRefusalViolations(docs []deployerRBACDoc) []deployerViolation {
	var refusals []deployerViolation
	for _, d := range docs {
		if d.Kind != "Role" && d.Kind != "ClusterRole" {
			continue
		}
		role := d.Metadata.Name
		for i, rule := range d.Rules {
			n := i + 1
			if slices.Contains(rule.APIGroups, "*") {
				refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerWildcardAPIGroup, APIGroup: "*"})
			}
			if slices.Contains(rule.Resources, "*") {
				refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerWildcardResource, Resource: "*"})
			}
			if slices.Contains(rule.Verbs, "*") {
				refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerWildcardVerb, Verb: "*"})
			}
			for _, resource := range rule.Resources {
				switch {
				case resource == "secrets":
					refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerSecretsResource, Resource: resource})
				case role == deployerPolicyRole && slices.Contains(deployerWorkloadKinds, resource):
					refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerPolicyWorkloadKind, Resource: resource})
				case role == deployerApplyRole && slices.Contains(deployerPrivilegedKinds, resource):
					refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerApplyPrivilegedKind, Resource: resource})
				}
				for _, verb := range rule.Verbs {
					if slices.Contains(deployerRemoveVerbs, verb) {
						refusals = append(refusals, deployerViolation{Role: role, Rule: n, Kind: deployerRemoveVerb, Resource: resource, Verb: verb})
					}
				}
			}
		}
		refusals = append(refusals, deployerEscalateNameViolations(d.Rules, role)...)
	}
	return refusals
}

// deployerRefusalProblems reports every grant the design forbids.
func deployerRefusalProblems(docs []deployerRBACDoc) []string {
	var problems []string
	for _, v := range deployerRefusalViolations(docs) {
		problems = append(problems, v.String())
	}
	return problems
}

// deployerSubjectProblems holds the bindings to deployerBindings: each refs the
// role the credential's grant lives in, binds exactly the one subject its
// certificate carries, and no other binding in the file binds a subject the
// certificates do not carry.
func deployerSubjectProblems(docs []deployerRBACDoc) []string {
	var problems []string
	named := map[string]bool{}
	for _, want := range deployerBindings {
		b := findDeployerRBAC(docs, want.kind, want.name, want.namespace)
		if b == nil {
			problems = append(problems, fmt.Sprintf("%s has no %s %q", deployerRBACManifest, want.kind, want.name))
			continue
		}
		named[want.kind+"/"+want.namespace+"/"+want.name] = true
		if b.RoleRef.Kind != want.roleKind || b.RoleRef.Name != want.roleName {
			problems = append(problems, fmt.Sprintf("%s %q refs %s %q, want %s %q",
				want.kind, want.name, b.RoleRef.Kind, b.RoleRef.Name, want.roleKind, want.roleName))
		}
		switch {
		case len(b.Subjects) != 1:
			problems = append(problems, fmt.Sprintf("%s %q binds %d subjects, want only %s %q",
				want.kind, want.name, len(b.Subjects), want.subjectKind, want.subjectName))
		case b.Subjects[0].Kind != want.subjectKind || b.Subjects[0].Name != want.subjectName:
			problems = append(problems, fmt.Sprintf("%s %q binds %s %q, want %s %q",
				want.kind, want.name, b.Subjects[0].Kind, b.Subjects[0].Name, want.subjectKind, want.subjectName))
		}
	}
	for _, d := range docs {
		if d.Kind != "RoleBinding" && d.Kind != "ClusterRoleBinding" {
			continue
		}
		if !named[d.Kind+"/"+d.Metadata.Namespace+"/"+d.Metadata.Name] {
			problems = append(problems, fmt.Sprintf("%s holds a %s %q, which binds no subject the certificates carry",
				deployerRBACManifest, d.Kind, d.Metadata.Name))
		}
	}
	return problems
}

// cloneDeployerDocs returns a copy of docs whose rules and subjects a test can
// edit without touching the manifest the other tests read.
func cloneDeployerDocs(docs []deployerRBACDoc) []deployerRBACDoc {
	out := slices.Clone(docs)
	for i := range out {
		rules := make([]deployerRBACRule, len(out[i].Rules))
		for j, r := range out[i].Rules {
			rules[j] = deployerRBACRule{
				APIGroups:     slices.Clone(r.APIGroups),
				Resources:     slices.Clone(r.Resources),
				ResourceNames: slices.Clone(r.ResourceNames),
				Verbs:         slices.Clone(r.Verbs),
			}
		}
		out[i].Rules = rules
		out[i].Subjects = slices.Clone(out[i].Subjects)
	}
	return out
}

// editDeployerRole returns docs with edit applied to every Role or ClusterRole
// named.
func editDeployerRole(docs []deployerRBACDoc, name string, edit func(*deployerRBACDoc)) []deployerRBACDoc {
	for i := range docs {
		if (docs[i].Kind == "Role" || docs[i].Kind == "ClusterRole") && docs[i].Metadata.Name == name {
			edit(&docs[i])
		}
	}
	return docs
}

// deployerOpsRule returns the 1-based position of the rule in the gt deployer-ops
// Role that grants resource; the forgejo Role shares the first four rules.
func deployerOpsRule(t *testing.T, docs []deployerRBACDoc, resource string) int {
	t.Helper()
	return deployerRoleRule(t, docs, deployerOpsRole, resource)
}

// deployerRoleRule returns the 1-based position of the rule in the gt Role named
// that grants resource, so a test names the rule by what it grants.
func deployerRoleRule(t *testing.T, docs []deployerRBACDoc, roleName, resource string) int {
	t.Helper()
	role := findDeployerRBAC(docs, "Role", roleName, deployerNamespace)
	if role == nil {
		t.Fatalf("%s has no Role %q in namespace %q", deployerRBACManifest, roleName, deployerNamespace)
	}
	for i, rule := range role.Rules {
		if slices.Contains(rule.Resources, resource) {
			return i + 1
		}
	}
	t.Fatalf("%s Role %q in %q grants no %q", deployerRBACManifest, roleName, deployerNamespace, resource)
	return 0
}

// deployerEscalateRule returns the 1-based position of the escalate or bind
// rule of the Role or ClusterRole named that grants resource, so a test names
// the rule by what it grants, not by where it sits.
func deployerEscalateRule(t *testing.T, docs []deployerRBACDoc, name, resource string) int {
	t.Helper()
	for _, d := range docs {
		if (d.Kind != "Role" && d.Kind != "ClusterRole") || d.Metadata.Name != name {
			continue
		}
		for i, rule := range d.Rules {
			if slices.Contains(rule.Resources, resource) &&
				(slices.Contains(rule.Verbs, "escalate") || slices.Contains(rule.Verbs, "bind")) {
				return i + 1
			}
		}
	}
	t.Fatalf("%s has no Role or ClusterRole %q granting escalate or bind on %q", deployerRBACManifest, name, resource)
	return 0
}

// appendDeployerRule returns docs with one rule added to the role named, so a
// mutation is one deliberate widening.
func appendDeployerRule(docs []deployerRBACDoc, name string, rule deployerRBACRule) []deployerRBACDoc {
	return editDeployerRole(docs, name, func(d *deployerRBACDoc) { d.Rules = append(d.Rules, rule) })
}

// dropDeployerRoles returns docs with every Role or ClusterRole named removed,
// keeping the bindings, so the missing-role refusal is driven alone.
func dropDeployerRoles(docs []deployerRBACDoc, name string) []deployerRBACDoc {
	return slices.DeleteFunc(docs, func(d deployerRBACDoc) bool {
		return (d.Kind == "Role" || d.Kind == "ClusterRole") && d.Metadata.Name == name
	})
}

// TestDeployerRBACRoles holds each role's grant to its allowlist, then drives
// every refusal that allowlist makes on a clone with one widening applied. The
// unmutated manifest passes.
func TestDeployerRBACRoles(t *testing.T) {
	t.Parallel()
	docs := loadDeployerRBAC(t)
	if problems := deployerGrantProblems(docs); len(problems) > 0 {
		t.Fatalf("the manifest as written is refused: %q", problems)
	}
	applyRules := len(deployerRoleRules(t, docs, deployerApplyRole))
	policyRules := len(deployerRoleRules(t, docs, deployerPolicyRole))
	readerRules := len(deployerRoleRules(t, docs, deployerReaderRole))
	rolesEscalate := deployerEscalateRule(t, docs, deployerPolicyRole, "roles")
	clusterrolesEscalate := deployerEscalateRule(t, docs, deployerPolicyRole, "clusterroles")
	opsPodsRule := deployerOpsRule(t, docs, "pods")
	opsExecRule := deployerOpsRule(t, docs, "pods/exec")
	opsDeployRule := deployerOpsRule(t, docs, "deployments")
	opsScaleRule := deployerOpsRule(t, docs, "deployments/scale")
	opsPortforwardRule := deployerOpsRule(t, docs, "pods/portforward")
	birdRules := len(deployerRoleRules(t, docs, birdReadRole))
	birdPodsRule := deployerRoleRule(t, docs, birdReadRole, "pods")
	birdDeployRule := deployerRoleRule(t, docs, birdReadRole, "deployments")
	birdCronRule := deployerRoleRule(t, docs, birdReadRole, "cronjobs")
	birdJobRule := deployerRoleRule(t, docs, birdReadRole, "jobs")
	birdRolesRule := deployerRoleRule(t, docs, birdReadRole, "roles")
	hookDeployRule := slices.IndexFunc(findDeployerRBAC(docs, "Role", deployerHookRole, deployerOpsForgejoNamespace).Rules, func(r deployerRBACRule) bool { return slices.Contains(r.Resources, "deployments") }) + 1
	runnerConfigRule := slices.IndexFunc(findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace).Rules, func(r deployerRBACRule) bool { return slices.Contains(r.Resources, "configmaps") }) + 1
	runnerDeployRule := slices.IndexFunc(findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace).Rules, func(r deployerRBACRule) bool { return slices.Contains(r.Resources, "deployments") }) + 1
	scaleRule := deployerRBACRule{
		APIGroups: []string{"apps"}, Resources: []string{"deployments/scale"},
		ResourceNames: deployerOpsScaleNames, Verbs: []string{"get", "patch", "update"},
	}
	tests := []struct {
		name string
		edit func(docs []deployerRBACDoc) []deployerRBACDoc
		want deployerViolation
	}{
		{
			name: "a resource outside the apply allowlist",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerApplyRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: applyRules + 1, Kind: deployerUnknownResource, Resource: "configmaps"},
		},
		{
			name: "a verb outside the apply allowlist",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerApplyRole, func(d *deployerRBACDoc) {
					d.Rules[0].Verbs = append(d.Rules[0].Verbs, "delete")
				})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: 1, Kind: deployerVerbOutsideBound, Resource: "serviceaccounts", Verb: "delete"},
		},
		{
			name: "an apply resource in the wrong API group",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerApplyRole, func(d *deployerRBACDoc) {
					d.Rules[1].APIGroups = []string{"batch"}
				})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: 2, Kind: deployerWrongAPIGroup, APIGroup: "batch", Resource: "deployments"},
		},
		{
			name: "a wildcard resource in the policy role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerPolicyRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"*"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: policyRules + 1, Kind: deployerWildcardResource, Resource: "*"},
		},
		{
			name: "a wildcard API group in the policy role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerPolicyRole, deployerRBACRule{APIGroups: []string{"*"}, Resources: []string{"namespaces"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: policyRules + 1, Kind: deployerWildcardAPIGroup, APIGroup: "*"},
		},
		{
			name: "a wildcard verb in the read supplement",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerReaderRole, deployerRBACRule{APIGroups: []string{deployerRBACGroup}, Resources: []string{"clusterroles"}, Verbs: []string{"*"}})
			},
			want: deployerViolation{Role: deployerReaderRole, Rule: readerRules + 1, Kind: deployerWildcardVerb, Verb: "*"},
		},
		{
			name: "a granted verb removed",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerApplyRole, func(d *deployerRBACDoc) {
					d.Rules[0].Verbs = slices.DeleteFunc(slices.Clone(d.Rules[0].Verbs), func(v string) bool { return v == "patch" })
				})
			},
			want: deployerViolation{Role: deployerApplyRole, Kind: deployerMissingGrant, APIGroup: "", Resource: "serviceaccounts", Verb: "patch"},
		},
		{
			name: "a role the manifest drops",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return dropDeployerRoles(docs, deployerPolicyRole)
			},
			want: deployerViolation{Role: deployerPolicyRole, Kind: deployerMissingRole},
		},
		{
			name: "a role the allowlist does not name",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerApplyRole, func(d *deployerRBACDoc) {
					d.Metadata.Name = "deployer-apply-2"
				})
			},
			want: deployerViolation{Role: "deployer-apply-2", Kind: deployerUnlistedRole},
		},
		{
			name: "a resource outside the supplement allowlist",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerReaderRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerReaderRole, Rule: readerRules + 1, Kind: deployerUnknownResource, Resource: "configmaps"},
		},
		{
			name: "a write verb on the supplement's role reads",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerReaderRole, func(d *deployerRBACDoc) {
					d.Rules[0].Verbs = append(d.Rules[0].Verbs, "create")
				})
			},
			want: deployerViolation{Role: deployerReaderRole, Rule: 1, Kind: deployerVerbOutsideBound, Resource: "roles", Verb: "create"},
		},
		{
			name: "a write verb on the supplement's admission policy reads",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerReaderRole, func(d *deployerRBACDoc) {
					d.Rules[2].Verbs = append(d.Rules[2].Verbs, "update")
				})
			},
			want: deployerViolation{Role: deployerReaderRole, Rule: 3, Kind: deployerVerbOutsideBound, Resource: "validatingadmissionpolicies", Verb: "update"},
		},
		{
			name: "a name removed from the roles escalate list",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerPolicyRole, func(d *deployerRBACDoc) {
					d.Rules[rolesEscalate-1].ResourceNames = slices.DeleteFunc(slices.Clone(d.Rules[rolesEscalate-1].ResourceNames), func(name string) bool { return name == "sweep-runner" })
				})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: rolesEscalate, Kind: deployerEscalateNameMismatch, Resource: "roles"},
		},
		{
			name: "the resourceNames removed from the clusterroles escalate rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerPolicyRole, func(d *deployerRBACDoc) {
					d.Rules[clusterrolesEscalate-1].ResourceNames = nil
				})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: clusterrolesEscalate, Kind: deployerEscalateNameMismatch, Resource: "clusterroles"},
		},
		{
			name: "a write verb on the deployer-ops pods rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerOpsRole, func(d *deployerRBACDoc) {
					d.Rules[opsPodsRule-1].Verbs = append(d.Rules[opsPodsRule-1].Verbs, "create")
				})
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsPodsRule, Kind: deployerVerbOutsideBound, Resource: "pods", Verb: "create"},
		},
		{
			name: "a write verb on the deployer-ops pods/exec rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerOpsRole, func(d *deployerRBACDoc) {
					d.Rules[opsExecRule-1].Verbs = append(d.Rules[opsExecRule-1].Verbs, "update")
				})
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsExecRule, Kind: deployerVerbOutsideBound, Resource: "pods/exec", Verb: "update"},
		},
		{
			name: "a pods/exec rule on a Role the allowlist does not name",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				extra := deployerRBACDoc{
					Kind:  "Role",
					Rules: []deployerRBACRule{{APIGroups: []string{""}, Resources: []string{"pods/exec"}, Verbs: []string{"create"}}},
				}
				extra.Metadata.Name = "deployer-ops-extra"
				extra.Metadata.Namespace = deployerNamespace
				return append(docs, extra)
			},
			want: deployerViolation{Role: "deployer-ops-extra", Kind: deployerUnlistedRole},
		},
		{name: "the watch verb removed from the gt deployer-ops pods rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsPodsRule-1].Verbs = slices.DeleteFunc(d.Rules[opsPodsRule-1].Verbs, func(v string) bool { return v == "watch" })
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Kind: deployerMissingGrant, Resource: "pods", Verb: "watch"}},
		{name: "the create verb removed from the gt deployer-ops pods/portforward rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsPortforwardRule-1].Verbs = slices.DeleteFunc(d.Rules[opsPortforwardRule-1].Verbs, func(v string) bool { return v == "create" })
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Kind: deployerMissingGrant, Resource: "pods/portforward", Verb: "create"}},
		{name: "a pods/portforward rule planted in the forgejo deployer-ops role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerOpsForgejoNamespace)
				d.Rules = append(d.Rules, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"pods/portforward"}, Verbs: []string{"create"}})
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: len(findDeployerRBAC(docs, "Role", deployerOpsRole, deployerOpsForgejoNamespace).Rules) + 1, Kind: deployerUnknownResource, Resource: "pods/portforward"}},
		{name: "the watch verb added to the forgejo deployer-ops pods rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerOpsForgejoNamespace)
				d.Rules[opsPodsRule-1].Verbs = append(d.Rules[opsPodsRule-1].Verbs, "watch")
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsPodsRule, Kind: deployerVerbOutsideBound, Resource: "pods", Verb: "watch"}},
		{name: "a read verb added to the gt deployer-ops pods/portforward rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsPortforwardRule-1].Verbs = append(d.Rules[opsPortforwardRule-1].Verbs, "get")
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsPortforwardRule, Kind: deployerVerbOutsideBound, Resource: "pods/portforward", Verb: "get"}},
		{
			name: "a Deployment name outside the four in gt",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerOpsRole, func(d *deployerRBACDoc) {
					d.Rules[opsDeployRule-1].ResourceNames = append(d.Rules[opsDeployRule-1].ResourceNames, "forgejo-server")
				})
			},
			want: deployerViolation{Role: deployerOpsRole + " in " + deployerNamespace, Rule: opsDeployRule, Kind: deployerOpsNameMismatch, Resource: "deployments"},
		},
		{
			name: "a watch verb added to the bird-read pods rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, birdReadRole, func(d *deployerRBACDoc) {
					d.Rules[birdPodsRule-1].Verbs = append(d.Rules[birdPodsRule-1].Verbs, "watch")
				})
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdPodsRule, Kind: deployerVerbOutsideBound, Resource: "pods", Verb: "watch"},
		},
		{
			name: "a secrets rule planted in the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, birdReadRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRules + 1, Kind: deployerUnknownResource, Resource: "secrets"},
		},
		{
			name: "a pods/portforward rule planted in the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, birdReadRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"pods/portforward"}, Verbs: []string{"create"}})
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRules + 1, Kind: deployerUnknownResource, Resource: "pods/portforward"},
		},
		{
			name: "a granted verb removed from the bird-read pods rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, birdReadRole, func(d *deployerRBACDoc) {
					d.Rules[birdPodsRule-1].Verbs = slices.DeleteFunc(slices.Clone(d.Rules[birdPodsRule-1].Verbs), func(v string) bool { return v == "list" })
				})
			},
			want: deployerViolation{Role: birdReadRole, Kind: deployerMissingGrant, APIGroup: "", Resource: "pods", Verb: "list"},
		},
		{
			name: "a pods/exec create rule planted in the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, birdReadRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"pods/exec"}, Verbs: []string{"create"}})
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRules + 1, Kind: deployerUnknownResource, Resource: "pods/exec"},
		},
		{
			name: "a Deployment name dropped from the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, birdReadRole, func(d *deployerRBACDoc) {
					d.Rules[birdDeployRule-1].ResourceNames = slices.DeleteFunc(slices.Clone(d.Rules[birdDeployRule-1].ResourceNames), func(n string) bool { return n == "trackerd" })
				})
			},
			want: deployerViolation{Role: birdReadRole + " in " + deployerNamespace, Rule: birdDeployRule, Kind: deployerOpsNameMismatch, Resource: "deployments"},
		},
		{
			name: "a Deployment name added to the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, birdReadRole, func(d *deployerRBACDoc) {
					d.Rules[birdDeployRule-1].ResourceNames = append(d.Rules[birdDeployRule-1].ResourceNames, "forgejo-server")
				})
			},
			want: deployerViolation{Role: birdReadRole + " in " + deployerNamespace, Rule: birdDeployRule, Kind: deployerOpsNameMismatch, Resource: "deployments"},
		},
		{
			name: "a bird-read Role planted in forgejo",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				extra := deployerRBACDoc{Kind: "Role", Rules: []deployerRBACRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}}}}
				extra.Metadata.Name = birdReadRole
				extra.Metadata.Namespace = deployerOpsForgejoNamespace
				return append(docs, extra)
			},
			want: deployerViolation{Role: birdReadRole, Kind: deployerUnlistedRole},
		},
		{name: "a deployer-hook deployments rule without resourceNames", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			findDeployerRBAC(docs, "Role", deployerHookRole, deployerOpsForgejoNamespace).Rules[hookDeployRule-1].ResourceNames = nil
			return docs
		}, want: deployerViolation{Role: deployerHookRole + " in " + deployerOpsForgejoNamespace, Rule: hookDeployRule, Kind: deployerOpsNameMismatch, Resource: "deployments"}},
		{name: "a deployer-hook deployments rule naming forgejo-runner too", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			r := &findDeployerRBAC(docs, "Role", deployerHookRole, deployerOpsForgejoNamespace).Rules[hookDeployRule-1]
			r.ResourceNames = append(slices.Clone(r.ResourceNames), "forgejo-runner")
			return docs
		}, want: deployerViolation{Role: deployerHookRole + " in " + deployerOpsForgejoNamespace, Rule: hookDeployRule, Kind: deployerOpsNameMismatch, Resource: "deployments"}},
		{name: "the deployments get removed from the deployer-hook Role", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			findDeployerRBAC(docs, "Role", deployerHookRole, deployerOpsForgejoNamespace).Rules[hookDeployRule-1].Verbs = nil
			return docs
		}, want: deployerViolation{Role: deployerHookRole, Kind: deployerMissingGrant, APIGroup: "apps", Resource: "deployments", Verb: "get"}},
		{
			name: "the deployments/scale rule removed",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules = slices.DeleteFunc(d.Rules, func(r deployerRBACRule) bool {
					return slices.Contains(r.Resources, "deployments/scale")
				})
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Kind: deployerMissingGrant, APIGroup: "apps", Resource: "deployments/scale", Verb: "get"},
		},
		{
			name: "a Deployment name added to the deployments/scale rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsScaleRule-1].ResourceNames = append(d.Rules[opsScaleRule-1].ResourceNames, "bd-gateway")
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole + " in " + deployerNamespace, Rule: opsScaleRule, Kind: deployerOpsNameMismatch, Resource: "deployments/scale"},
		},
		{
			name: "a Deployment name dropped from the deployments/scale rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsScaleRule-1].ResourceNames = slices.DeleteFunc(slices.Clone(d.Rules[opsScaleRule-1].ResourceNames), func(n string) bool { return n == "dashboard" })
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole + " in " + deployerNamespace, Rule: opsScaleRule, Kind: deployerOpsNameMismatch, Resource: "deployments/scale"},
		},
		{
			name: "a delete verb added to the deployments/scale rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsScaleRule-1].Verbs = append(d.Rules[opsScaleRule-1].Verbs, "delete")
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsScaleRule, Kind: deployerVerbOutsideBound, Resource: "deployments/scale", Verb: "delete"},
		},
		{
			name: "a patch verb added to the gt deployer-ops deployments rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerNamespace)
				d.Rules[opsDeployRule-1].Verbs = append(d.Rules[opsDeployRule-1].Verbs, "patch")
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsDeployRule, Kind: deployerVerbOutsideBound, Resource: "deployments", Verb: "patch"},
		},
		{
			name: "a deployments/scale rule planted in the forgejo deployer-ops Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", deployerOpsRole, deployerOpsForgejoNamespace)
				d.Rules = append(d.Rules, scaleRule)
				return docs
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: len(findDeployerRBAC(docs, "Role", deployerOpsRole, deployerOpsForgejoNamespace).Rules) + 1, Kind: deployerUnknownResource, Resource: "deployments/scale"},
		},
		{
			name: "a deployments/scale rule planted in the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, birdReadRole, scaleRule)
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRules + 1, Kind: deployerUnknownResource, Resource: "deployments/scale"},
		},
		{name: "a create verb added to the bird-read cronjobs rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", birdReadRole, deployerNamespace)
				d.Rules[birdCronRule-1].Verbs = append(d.Rules[birdCronRule-1].Verbs, "create")
				return docs
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdCronRule, Kind: deployerVerbOutsideBound, Resource: "cronjobs", Verb: "create"}},
		{name: "a watch verb added to the bird-read jobs rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", birdReadRole, deployerNamespace)
				d.Rules[birdJobRule-1].Verbs = append(d.Rules[birdJobRule-1].Verbs, "watch")
				return docs
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdJobRule, Kind: deployerVerbOutsideBound, Resource: "jobs", Verb: "watch"}},
		{name: "a delete verb added to the bird-read roles rule",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", birdReadRole, deployerNamespace)
				d.Rules[birdRolesRule-1].Verbs = append(d.Rules[birdRolesRule-1].Verbs, "delete")
				return docs
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRolesRule, Kind: deployerVerbOutsideBound, Resource: "roles", Verb: "delete"}},
		{name: "the bird-read roles rule in the core API group",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", birdReadRole, deployerNamespace)
				d.Rules[birdRolesRule-1].APIGroups = []string{""}
				return docs
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRolesRule, Kind: deployerWrongAPIGroup, APIGroup: "", Resource: "roles"}},
		{name: "the bird-read jobs rule removed",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				d := findDeployerRBAC(docs, "Role", birdReadRole, deployerNamespace)
				d.Rules = slices.DeleteFunc(d.Rules, func(r deployerRBACRule) bool { return slices.Contains(r.Resources, "jobs") })
				return docs
			},
			want: deployerViolation{Role: birdReadRole, Kind: deployerMissingGrant, APIGroup: "batch", Resource: "jobs", Verb: "get"}},
		{name: "a rolebindings rule planted in the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, birdReadRole, deployerRBACRule{APIGroups: []string{deployerRBACGroup}, Resources: []string{"rolebindings"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRules + 1, Kind: deployerUnknownResource, Resource: "rolebindings"}},
		{name: "a create verb added to the runner deployments rule", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			d := findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
			d.Rules[runnerDeployRule-1].Verbs = append(d.Rules[runnerDeployRule-1].Verbs, "create")
			return docs
		}, want: deployerViolation{Role: deployerApplyRunnerRole, Rule: runnerDeployRule, Kind: deployerVerbOutsideBound, Resource: "deployments", Verb: "create"}},
		{name: "the runner deployments rule without resourceNames grants an unnamed write", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			d := findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
			d.Rules[runnerDeployRule-1].ResourceNames = nil
			return docs
		}, want: deployerViolation{Role: deployerApplyRunnerRole, Rule: runnerDeployRule, Kind: deployerOpsNameMismatch, Resource: "deployments"}},
		{name: "a name outside the runner list added to the configmaps rule", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			d := findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
			d.Rules[runnerConfigRule-1].ResourceNames = append(d.Rules[runnerConfigRule-1].ResourceNames, "forgejo-server")
			return docs
		}, want: deployerViolation{Role: deployerApplyRunnerRole, Rule: runnerConfigRule, Kind: deployerOpsNameMismatch, Resource: "configmaps"}},
		{name: "the forgejo server Deployment rule removed", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			d := findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
			d.Rules = slices.DeleteFunc(d.Rules, func(r deployerRBACRule) bool { return slices.Contains(r.ResourceNames, "forgejo") })
			return docs
		}, want: deployerViolation{Role: deployerApplyRunnerRole, Kind: deployerOpsNameMismatch, Resource: "deployments"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !slices.Contains(deployerGrantViolations(tc.edit(cloneDeployerDocs(docs))), tc.want) {
				t.Errorf("with %s the role was not refused as %q; got %q",
					tc.name, tc.want, deployerGrantProblems(tc.edit(cloneDeployerDocs(docs))))
			}
		})
	}
}

// TestDeployerApplyForgejoServerRule pins the rule that lets deployer-apply roll
// the Forgejo server Deployment (gt-retau8): apps/deployments named forgejo only,
// exactly the runner verbs, and no create or delete.
func TestDeployerApplyForgejoServerRule(t *testing.T) {
	t.Parallel()
	docs := loadDeployerRBAC(t)
	role := findDeployerRBAC(docs, "Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
	if role == nil {
		t.Fatalf("%s has no Role %q in %q", deployerRBACManifest, deployerApplyRunnerRole, deployerOpsForgejoNamespace)
	}
	want := []string{"get", "list", "watch", "update", "patch"}
	var got []deployerRBACRule
	for _, rule := range role.Rules {
		if slices.Contains(rule.Resources, "deployments") &&
			(len(rule.ResourceNames) == 0 || slices.Contains(rule.ResourceNames, "forgejo")) {
			got = append(got, rule)
		}
	}
	if len(got) != 1 {
		t.Fatalf("Role %q in %q has %d rules granting deployments on forgejo, want exactly one", deployerApplyRunnerRole, deployerOpsForgejoNamespace, len(got))
	}
	rule := got[0]
	if !sameDeployerNames(rule.APIGroups, []string{"apps"}) || !sameDeployerNames(rule.Resources, []string{"deployments"}) ||
		!sameDeployerNames(rule.ResourceNames, []string{"forgejo"}) || !sameDeployerNames(rule.Verbs, want) {
		t.Errorf("the forgejo Deployment rule is %+v, want apps/deployments named forgejo with verbs %v", rule, want)
	}
}

// TestDeployerRBACRefusals holds the file to the grants the design forbids
// whatever role they sit in, then drives every refusal on a clone with one
// planted grant. The unmutated manifest passes. The refusal covers every Role
// and ClusterRole in the file, not what escalate and bind can reach;
// deployer-rbac.yaml's header states that reach and what bounds it.
func TestDeployerRBACRefusals(t *testing.T) {
	t.Parallel()
	docs := loadDeployerRBAC(t)
	if problems := deployerRefusalProblems(docs); len(problems) > 0 {
		t.Fatalf("the manifest as written is refused: %q", problems)
	}
	applyRules := len(deployerRoleRules(t, docs, deployerApplyRole))
	policyRules := len(deployerRoleRules(t, docs, deployerPolicyRole))
	readerRules := len(deployerRoleRules(t, docs, deployerReaderRole))
	opsRules := len(deployerRoleRules(t, docs, deployerOpsRole))
	birdRules := len(deployerRoleRules(t, docs, birdReadRole))
	rolesEscalate := deployerEscalateRule(t, docs, deployerPolicyRole, "roles")
	tests := []struct {
		name string
		edit func(docs []deployerRBACDoc) []deployerRBACDoc
		want deployerViolation
	}{
		{
			name: "a secrets rule planted in the apply role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerApplyRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: applyRules + 1, Kind: deployerSecretsResource, Resource: "secrets"},
		},
		{
			name: "a secrets rule planted in the policy role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerPolicyRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"create"}})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: policyRules + 1, Kind: deployerSecretsResource, Resource: "secrets"},
		},
		{
			name: "a secrets rule planted in a deployer-ops role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerOpsRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerOpsRole, Rule: opsRules + 1, Kind: deployerSecretsResource, Resource: "secrets"},
		},
		{
			name: "a secrets rule planted in the bird-read Role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, birdReadRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: birdReadRole, Rule: birdRules + 1, Kind: deployerSecretsResource, Resource: "secrets"},
		},
		{
			name: "a wildcard API group",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerPolicyRole, deployerRBACRule{APIGroups: []string{"*"}, Resources: []string{""}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: policyRules + 1, Kind: deployerWildcardAPIGroup, APIGroup: "*"},
		},
		{
			name: "a wildcard resource",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerReaderRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{"*"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerReaderRole, Rule: readerRules + 1, Kind: deployerWildcardResource, Resource: "*"},
		},
		{
			name: "a wildcard verb",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerApplyRole, func(d *deployerRBACDoc) {
					d.Rules[0].Verbs = append(d.Rules[0].Verbs, "*")
				})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: 1, Kind: deployerWildcardVerb, Verb: "*"},
		},
		{
			name: "a delete verb on the apply role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerApplyRole, deployerRBACRule{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{"delete"}})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: applyRules + 1, Kind: deployerRemoveVerb, Resource: "deployments", Verb: "delete"},
		},
		{
			name: "a deletecollection verb on the policy role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerPolicyRole, deployerRBACRule{APIGroups: []string{deployerRBACGroup}, Resources: []string{"rolebindings"}, Verbs: []string{"deletecollection"}})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: policyRules + 1, Kind: deployerRemoveVerb, Resource: "rolebindings", Verb: "deletecollection"},
		},
		{
			name: "a workload kind in the policy role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerPolicyRole, deployerRBACRule{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: policyRules + 1, Kind: deployerPolicyWorkloadKind, Resource: "deployments"},
		},
		{
			name: "an RBAC kind in the apply role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerApplyRole, deployerRBACRule{APIGroups: []string{deployerRBACGroup}, Resources: []string{"roles"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: applyRules + 1, Kind: deployerApplyPrivilegedKind, Resource: "roles"},
		},
		{
			name: "an admission kind in the apply role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return appendDeployerRule(docs, deployerApplyRole, deployerRBACRule{APIGroups: []string{deployerAdmissionGroup}, Resources: []string{"validatingadmissionpolicies"}, Verbs: []string{"get"}})
			},
			want: deployerViolation{Role: deployerApplyRole, Rule: applyRules + 1, Kind: deployerApplyPrivilegedKind, Resource: "validatingadmissionpolicies"},
		},
		{
			name: "cluster-admin added to the roles escalate list",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return editDeployerRole(docs, deployerPolicyRole, func(d *deployerRBACDoc) {
					d.Rules[rolesEscalate-1].ResourceNames = append(d.Rules[rolesEscalate-1].ResourceNames, "cluster-admin")
				})
			},
			want: deployerViolation{Role: deployerPolicyRole, Rule: rolesEscalate, Kind: deployerEscalateNameMismatch, Resource: "roles"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !slices.Contains(deployerRefusalViolations(tc.edit(cloneDeployerDocs(docs))), tc.want) {
				t.Errorf("with %s the grant was not refused as %q; the refusal covers every Role and ClusterRole in the file, not what escalate and bind can reach; got %q",
					tc.name, tc.want, deployerRefusalProblems(tc.edit(cloneDeployerDocs(docs))))
			}
		})
	}
}

// TestDeployerRBACSubjects holds the bindings to the subjects the certificates
// carry, drives each subject refusal on a clone, and proves Static() lists the
// file's twelve objects, so the manifest is part of the renderer's static set.
func TestDeployerRBACSubjects(t *testing.T) {
	t.Parallel()
	docs := loadDeployerRBAC(t)
	if problems := deployerSubjectProblems(docs); len(problems) > 0 {
		t.Fatalf("the manifest as written is refused: %q", problems)
	}
	tests := []struct {
		name string
		edit func(docs []deployerRBACDoc) []deployerRBACDoc
		want string
	}{
		{
			name: "a binding the file drops",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				return slices.DeleteFunc(docs, func(d deployerRBACDoc) bool {
					return d.Kind == "ClusterRoleBinding" && d.Metadata.Name == deployerReaderRole
				})
			},
			want: fmt.Sprintf("has no ClusterRoleBinding %q", deployerReaderRole),
		},
		{
			name: "a roleRef that names another role",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				for i := range docs {
					if docs[i].Kind == "ClusterRoleBinding" && docs[i].Metadata.Name == deployerPolicyRole {
						docs[i].RoleRef.Name = deployerApplyRole
					}
				}
				return docs
			},
			want: fmt.Sprintf("refs ClusterRole %q", deployerApplyRole),
		},
		{
			name: "a binding with a second subject",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				for i := range docs {
					if docs[i].Kind == "RoleBinding" && docs[i].Metadata.Name == deployerApplyRole {
						docs[i].Subjects = append(docs[i].Subjects, docs[i].Subjects[0])
					}
				}
				return docs
			},
			want: "binds 2 subjects",
		},
		{
			name: "a subject that names another user",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				for i := range docs {
					if docs[i].Kind == "ClusterRoleBinding" && docs[i].Metadata.Name == deployerPolicyRole {
						docs[i].Subjects[0].Name = "someone-else"
					}
				}
				return docs
			},
			want: fmt.Sprintf(`binds User "someone-else", want User %q`, deployerPolicyUser),
		},
		{
			name: "a deployer-ops binding to another user",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				for i := range docs {
					if docs[i].Kind == "RoleBinding" && docs[i].Metadata.Name == deployerOpsRole && docs[i].Metadata.Namespace == deployerOpsForgejoNamespace {
						docs[i].Subjects[0].Name = "someone-else"
					}
				}
				return docs
			},
			want: fmt.Sprintf(`RoleBinding %q binds User "someone-else", want User %q`, deployerOpsRole, deployerOpsUser),
		},
		{
			name: "a bird-read binding to another user",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				for i := range docs {
					if docs[i].Kind == "RoleBinding" && docs[i].Metadata.Name == birdReadRole {
						docs[i].Subjects[0].Name = "someone-else"
					}
				}
				return docs
			},
			want: fmt.Sprintf(`RoleBinding %q binds User "someone-else", want User %q`, birdReadRole, birdReadUser),
		},
		{name: "a deployer-hook binding to another user", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			findDeployerRBAC(docs, "RoleBinding", deployerHookRole, deployerOpsForgejoNamespace).Subjects[0].Name = "someone-else"
			return docs
		}, want: fmt.Sprintf(`RoleBinding %q binds User "someone-else", want User %q`, deployerHookRole, deployerHookUser)},
		{
			name: "a bird-read binding with a second subject",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				for i := range docs {
					if docs[i].Kind == "RoleBinding" && docs[i].Metadata.Name == birdReadRole {
						docs[i].Subjects = append(docs[i].Subjects, docs[i].Subjects[0])
					}
				}
				return docs
			},
			want: "binds 2 subjects",
		},
		{
			name: "a binding the file does not name",
			edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
				binding := findDeployerRBAC(docs, "RoleBinding", deployerApplyRole, deployerNamespace)
				unlisted := *binding
				unlisted.Metadata.Name = "deployer-apply-2"
				return append(docs, unlisted)
			},
			want: `holds a RoleBinding "deployer-apply-2"`,
		},
		{name: "a deployer-apply-runner binding to another user", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			findDeployerRBAC(docs, "RoleBinding", deployerApplyRunnerRole, deployerOpsForgejoNamespace).Subjects[0].Name = "someone-else"
			return docs
		}, want: fmt.Sprintf(`RoleBinding %q binds User "someone-else", want User %q`, deployerApplyRunnerRole, deployerApplyUser)},
		{name: "a deployer-apply-runner binding with a second subject", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			b := findDeployerRBAC(docs, "RoleBinding", deployerApplyRunnerRole, deployerOpsForgejoNamespace)
			b.Subjects = append(b.Subjects, b.Subjects[0])
			return docs
		}, want: "binds 2 subjects"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := deployerSubjectProblems(tc.edit(cloneDeployerDocs(docs)))
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Errorf("with %s the binding was not refused; want a problem containing %q, got %q", tc.name, tc.want, problems)
			}
		})
	}
	t.Run("Static lists the deployer documents", func(t *testing.T) {
		t.Parallel()
		objects, err := Static()
		if err != nil {
			t.Fatalf("Static(): %v", err)
		}
		want := []struct {
			kind, name, namespace string
			cluster               bool
		}{
			{"Role", deployerApplyRole, deployerNamespace, false},
			{"RoleBinding", deployerApplyRole, deployerNamespace, false},
			{"ClusterRole", deployerPolicyRole, "", true},
			{"ClusterRoleBinding", deployerPolicyRole, "", true},
			{"ClusterRole", deployerReaderRole, "", true},
			{"ClusterRoleBinding", deployerReaderRole, "", true},
			{"Role", deployerOpsRole, deployerNamespace, false},
			{"RoleBinding", deployerOpsRole, deployerNamespace, false},
			{"Role", deployerOpsRole, deployerOpsForgejoNamespace, false},
			{"RoleBinding", deployerOpsRole, deployerOpsForgejoNamespace, false},
			{"Role", birdReadRole, deployerNamespace, false},
			{"RoleBinding", birdReadRole, deployerNamespace, false},
			{"Role", deployerHookRole, deployerOpsForgejoNamespace, false},
			{"RoleBinding", deployerHookRole, deployerOpsForgejoNamespace, false},
			{"Role", deployerApplyRunnerRole, deployerOpsForgejoNamespace, false},
			{"RoleBinding", deployerApplyRunnerRole, deployerOpsForgejoNamespace, false},
		}
		for _, w := range want {
			if !slices.ContainsFunc(objects, func(o StaticObject) bool {
				return o.Kind == w.kind && o.Name == w.name && o.Namespace == w.namespace && o.Cluster == w.cluster
			}) {
				t.Errorf("Static() does not list %s %s in %q", w.kind, w.name, w.namespace)
			}
		}
	})
}

// deployerDaemonRenderedRoles is the one list name no deploy/k8s file defines:
// the daemon render's Role (SecretNamesRole), bound to gt-deployers by the render.
var deployerDaemonRenderedRoles = []string{"deployer-secret-names"}

// deployerBindLists returns the bind and escalate resourceNames of docs, keyed by
// the resource each rule names: "roles" and "clusterroles".
func deployerBindLists(docs []deployerRBACDoc) map[string]map[string]bool {
	lists := map[string]map[string]bool{"roles": {}, "clusterroles": {}}
	for _, d := range docs {
		for _, r := range d.Rules {
			if !slices.Contains(r.Verbs, "escalate") && !slices.Contains(r.Verbs, "bind") {
				continue
			}
			for _, res := range r.Resources {
				for _, name := range r.ResourceNames {
					if lists[res] != nil {
						lists[res][name] = true
					}
				}
			}
		}
	}
	return lists
}

// deployerBindProblems holds the bind and escalate resourceNames in docs to the
// Roles and ClusterRoles the named files define under dir.
func deployerBindProblems(dir string, files []string, docs []deployerRBACDoc) []string {
	lists := deployerBindLists(docs)
	kinds := map[string]string{"Role": "roles", "ClusterRole": "clusterroles"}
	defined := map[string]map[string]bool{"roles": {}, "clusterroles": {}}
	var problems []string
	for _, file := range files {
		raw, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s cannot be read: %v", file, err))
			continue
		}
		objs, err := parseDeployerRBAC(raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s is not valid YAML: %v", file, err))
			continue
		}
		for _, o := range objs {
			res, ok := kinds[o.Kind]
			if !ok {
				continue
			}
			defined[res][o.Metadata.Name] = true
			if !lists[res][o.Metadata.Name] {
				problems = append(problems, fmt.Sprintf("%s defines %s %q, which no bind or escalate list names", file, o.Kind, o.Metadata.Name))
			}
		}
	}
	for _, res := range []string{"roles", "clusterroles"} {
		for _, name := range slices.Sorted(maps.Keys(lists[res])) {
			if !defined[res][name] && !slices.Contains(deployerDaemonRenderedRoles, name) {
				problems = append(problems, fmt.Sprintf("%s lists %q for %s, which no file defines", deployerRBACManifest, name, res))
			}
		}
	}
	for _, name := range deployerDaemonRenderedRoles {
		if !lists["roles"][name] && !lists["clusterroles"][name] {
			problems = append(problems, fmt.Sprintf("deployerDaemonRenderedRoles names %q, which no list carries", name))
		}
	}
	return problems
}

// TestDeployerPolicyBindsEveryRole holds deployer-policy's bind and escalate
// resourceNames to the Roles and ClusterRoles of the files the deployer applies,
// so a role added under deploy/k8s joins the lists in the same change (gt-924m6x).
// want holds a substring each problem must contain, in order.
func TestDeployerPolicyBindsEveryRole(t *testing.T) {
	t.Parallel()
	docs := loadDeployerRBAC(t)
	lists := deployerBindLists(docs)
	var base strings.Builder
	for kind, res := range map[string]string{"Role": "roles", "ClusterRole": "clusterroles"} {
		for _, name := range slices.Sorted(maps.Keys(lists[res])) {
			if !slices.Contains(deployerDaemonRenderedRoles, name) {
				fmt.Fprintf(&base, "---\nkind: %s\nmetadata: {name: %s}\n", kind, name)
			}
		}
	}
	rolesEscalate := deployerEscalateRule(t, docs, deployerPolicyRole, "roles")
	clusterrolesEscalate := deployerEscalateRule(t, docs, deployerPolicyRole, "clusterroles")
	tests := []struct {
		name       string
		repo       bool              // the files of staticFileNames, in the package directory
		files      map[string]string // fixture files beside bind-fixture.yaml
		unreadable []string          // names the helper reads that no fixture writes
		edit       func([]deployerRBACDoc) []deployerRBACDoc
		want       []string
	}{
		{name: "the repo's own set", repo: true},
		{name: "a list carrying deployer-secret-names with no file"},
		{name: "a Role the lists do not name", files: map[string]string{"extra.yaml": "kind: Role\nmetadata: {name: gt-extra}\n"}, want: []string{`extra.yaml defines Role "gt-extra"`}},
		{name: "a ClusterRole the lists do not name", files: map[string]string{"extra.yaml": "kind: ClusterRole\nmetadata: {name: gt-extra}\n"}, want: []string{`extra.yaml defines ClusterRole "gt-extra"`}},
		{name: "a list name no file defines", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			return editDeployerRole(docs, deployerPolicyRole, func(d *deployerRBACDoc) {
				d.Rules[clusterrolesEscalate-1].ResourceNames = append(d.Rules[clusterrolesEscalate-1].ResourceNames, "gt-ghost")
			})
		}, want: []string{`lists "gt-ghost" for clusterroles`}},
		{name: "an allowance name no list carries", edit: func(docs []deployerRBACDoc) []deployerRBACDoc {
			return editDeployerRole(docs, deployerPolicyRole, func(d *deployerRBACDoc) {
				d.Rules[rolesEscalate-1].ResourceNames = slices.DeleteFunc(d.Rules[rolesEscalate-1].ResourceNames, func(n string) bool { return n == "deployer-secret-names" })
			})
		}, want: []string{`deployerDaemonRenderedRoles names "deployer-secret-names"`}},
		{name: "a fixture file that is not YAML", files: map[string]string{"broken.yaml": "kind: [\n"}, want: []string{"broken.yaml is not valid YAML"}},
		{name: "a fixture file that cannot be read", unreadable: []string{"missing.yaml"}, want: []string{"missing.yaml cannot be read"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rowDocs := docs
			if tc.edit != nil {
				rowDocs = tc.edit(cloneDeployerDocs(docs))
			}
			dir, files := ".", staticFileNames
			if !tc.repo {
				dir = testutil.PrivateTempDir(t)
				contents := map[string]string{"bind-fixture.yaml": base.String()}
				maps.Copy(contents, tc.files)
				for name, body := range contents {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				files = slices.Sorted(maps.Keys(contents))
			}
			got := deployerBindProblems(dir, slices.Concat(files, tc.unreadable), rowDocs)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d problems %q, want %d", len(got), got, len(tc.want))
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("problem %d is %q, want one containing %q", i, got[i], w)
				}
			}
		})
	}
}

// deployerPolicyDocs returns the named ValidatingAdmissionPolicy and its binding in deployer-rbac.yaml.
func deployerPolicyDocs(t *testing.T, name string) (policy, binding map[string]any) {
	for _, d := range decodeDocs(t, deployerRBACManifest) {
		if at(t, d, "metadata", "name") != name {
			continue
		}
		switch d["kind"] {
		case "ValidatingAdmissionPolicy":
			policy = d
		case "ValidatingAdmissionPolicyBinding":
			binding = d
		}
	}
	if policy == nil || binding == nil {
		t.Fatalf("%s has no ValidatingAdmissionPolicy and ValidatingAdmissionPolicyBinding named %q", deployerRBACManifest, name)
	}
	return policy, binding
}

// TestDeployerHookExecPolicyAndBinding pins failurePolicy and compares the rest of the policy and binding exactly (gt-xxuww4).
func TestDeployerHookExecPolicyAndBinding(t *testing.T) {
	t.Parallel()
	policy, binding := deployerPolicyDocs(t, "gt-deployer-hook-exec")
	rules, _ := at(t, policy, "spec", "matchConstraints", "resourceRules").([]any)
	conds, _ := at(t, policy, "spec", "matchConditions").([]any)
	vals, _ := at(t, policy, "spec", "validations").([]any)
	if len(rules) != 1 || len(conds) != 1 || len(vals) != 1 {
		t.Fatalf("the policy holds %d rules, %d conditions and %d validations, want one each", len(rules), len(conds), len(vals))
	}
	rule, okRule := rules[0].(map[string]any)
	cond, okCond := conds[0].(map[string]any)
	val, okVal := vals[0].(map[string]any)
	if !okRule || !okCond || !okVal {
		t.Fatalf("the rule, condition or validation is not a mapping: resourceRules[0] %T, matchConditions[0] %T, validations[0] %T", rules[0], conds[0], vals[0])
	}
	if at(t, policy, "spec", "failurePolicy") != "Fail" || !sameStrings(rule["apiGroups"], "") || !sameStrings(rule["apiVersions"], "v1") ||
		!sameStrings(rule["resources"], "pods/exec", "pods/attach") || !sameStrings(rule["operations"], "CONNECT") ||
		cond["expression"] != "request.userInfo.username == 'gt-deployer-hook'" ||
		val["expression"] != "request.namespace == 'forgejo' && has(object.container) && object.container == 'forgejo' && request.name.matches('^forgejo-[bcdfghjklmnpqrstvwxz2456789]+-[bcdfghjklmnpqrstvwxz2456789]{5}$')" ||
		at(t, binding, "spec", "policyName") != "gt-deployer-hook-exec" || !sameStrings(at(t, binding, "spec", "validationActions"), "Deny") {
		t.Errorf("policy = %v, binding = %v, want the gt-deployer-hook-exec policy and binding as written", policy["spec"], binding["spec"])
	}
}

// TestDeployerHookExecPatternNames takes the pattern out of the YAML validation and holds it to the names it admits and refuses (gt-xxuww4).
func TestDeployerHookExecPatternNames(t *testing.T) {
	t.Parallel()
	policy, _ := deployerPolicyDocs(t, "gt-deployer-hook-exec")
	vals, _ := at(t, policy, "spec", "validations").([]any)
	var expr string
	if len(vals) == 1 {
		expr, _ = vals[0].(map[string]any)["expression"].(string)
	}
	m := regexp.MustCompile(`matches\('([^']*)'\)`).FindStringSubmatch(expr)
	if m == nil {
		t.Fatalf("the validation expression %q names no matches('...') pattern", expr)
	}
	pattern, err := regexp.Compile(m[1])
	if err != nil {
		t.Fatalf("pattern %q does not compile: %v", m[1], err)
	}
	for pod, admit := range map[string]bool{
		"forgejo-567f796b96-x7k2p":        true,
		"forgejo-runner-567f796b96-x7k2p": false,
		"forgejo-db-0":                    false,
		"forgejo-admin-shell":             false,
		"daemon-567f796b96-x7k2p":         false,
	} {
		if got := pattern.MatchString(pod); got != admit {
			t.Errorf("%s matches %s = %v, want %v", pod, m[1], got, admit)
		}
	}
}

func deployerPolicyLiteral(t *testing.T, expr, pat string) string {
	m := regexp.MustCompile(pat).FindStringSubmatch(expr)
	if m == nil {
		t.Fatalf("the validation expression %q matches no %s", expr, pat)
	}
	return m[1]
}

// birdReadExecRules returns the rules of every Role named bird-read, in any
// namespace, that name pods/exec or pods/attach. A missing gt Role fails here.
func birdReadExecRules(t *testing.T, docs []deployerRBACDoc) []deployerRBACRule {
	t.Helper()
	deployerRoleRules(t, docs, birdReadRole)
	var execRules []deployerRBACRule
	for _, d := range docs {
		if d.Kind != "Role" || d.Metadata.Name != birdReadRole {
			continue
		}
		for _, r := range d.Rules {
			if slices.Contains(r.Resources, "pods/exec") || slices.Contains(r.Resources, "pods/attach") {
				execRules = append(execRules, r)
			}
		}
	}
	return execRules
}

// TestDeployerBirdReadHoldsNoExec holds the bird-read Role to no exec: neither
// pods/exec nor pods/attach is named in it, and a planted rule naming one is found.
func TestDeployerBirdReadHoldsNoExec(t *testing.T) {
	t.Parallel()
	docs := loadDeployerRBAC(t)
	if got := birdReadExecRules(t, docs); len(got) > 0 {
		t.Fatalf("%s holds %d rule(s) naming pods/exec or pods/attach, want none: %v", birdReadRole, len(got), got)
	}
	for _, tc := range []struct{ name, resource string }{
		{"a pods/exec create rule planted in bird-read", "pods/exec"},
		{"a pods/attach create rule planted in bird-read", "pods/attach"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			edited := appendDeployerRule(cloneDeployerDocs(docs), birdReadRole, deployerRBACRule{APIGroups: []string{""}, Resources: []string{tc.resource}, Verbs: []string{"create"}})
			if got := birdReadExecRules(t, edited); len(got) != 1 {
				t.Errorf("with %s the Role holds %d exec rules, want 1", tc.name, len(got))
			}
		})
	}
}

// TestDeployerBirdReadExecPolicyAndBinding pins the gt-bird-read-exec policy and binding as written.
func TestDeployerBirdReadExecPolicyAndBinding(t *testing.T) {
	t.Parallel()
	policy, binding := deployerPolicyDocs(t, "gt-bird-read-exec")
	rules, _ := at(t, policy, "spec", "matchConstraints", "resourceRules").([]any)
	conds, _ := at(t, policy, "spec", "matchConditions").([]any)
	vals, _ := at(t, policy, "spec", "validations").([]any)
	if len(rules) != 1 || len(conds) != 1 || len(vals) != 1 {
		t.Fatalf("the policy holds %d rules, %d conditions and %d validations, want one each", len(rules), len(conds), len(vals))
	}
	rule, _ := rules[0].(map[string]any)
	cond, _ := conds[0].(map[string]any)
	val, _ := vals[0].(map[string]any)
	if at(t, policy, "spec", "failurePolicy") != "Fail" || !sameStrings(rule["apiGroups"], "") || !sameStrings(rule["apiVersions"], "v1") ||
		!sameStrings(rule["resources"], "pods/exec", "pods/attach") || !sameStrings(rule["operations"], "CONNECT") ||
		cond["name"] != "bird-read-user" || cond["expression"] != "request.userInfo.username == 'gt-bird-read'" ||
		val["expression"] != "request.namespace == 'gt' && has(object.container) && object.container == 'daemon' && request.name.matches('^daemon-[bcdfghjklmnpqrstvwxz2456789]+-[bcdfghjklmnpqrstvwxz2456789]{5}$')" ||
		val["message"] != "gt-bird-read may exec or attach only the daemon container of a pod in namespace gt named daemon-<hash>-<5 chars>" ||
		at(t, binding, "spec", "policyName") != "gt-bird-read-exec" || !sameStrings(at(t, binding, "spec", "validationActions"), "Deny") {
		t.Errorf("policy = %v, binding = %v, want the gt-bird-read-exec policy and binding as written", policy["spec"], binding["spec"])
	}
}

// TestDeployerBirdReadExecExpression takes the three validation literals out of the expression and drives the rows against them.
func TestDeployerBirdReadExecExpression(t *testing.T) {
	t.Parallel()
	policy, _ := deployerPolicyDocs(t, "gt-bird-read-exec")
	vals, _ := at(t, policy, "spec", "validations").([]any)
	if len(vals) != 1 {
		t.Fatalf("the policy holds %d validations, want one", len(vals))
	}
	val, _ := vals[0].(map[string]any)
	expr, _ := val["expression"].(string)
	ns := deployerPolicyLiteral(t, expr, `request\.namespace == '([^']*)'`)
	container := deployerPolicyLiteral(t, expr, `object\.container == '([^']*)'`)
	pattern := deployerPolicyLiteral(t, expr, `request\.name\.matches\('([^']*)'\)`)
	if want := "request.namespace == '" + ns + "' && has(object.container) && object.container == '" + container + "' && request.name.matches('" + pattern + "')"; expr != want {
		t.Fatalf("the validation expression is %q, want the three clauses joined by &&: %q", expr, want)
	}
	re := regexp.MustCompile(pattern)
	for _, tc := range []struct {
		name, namespace, container, pod string
		hasContainer, admit             bool
	}{
		{"daemon pod and daemon container", "gt", "daemon", "daemon-567f796b96-x7k2p", true, true},
		{"bd-gateway pod", "gt", "daemon", "bd-gateway-d7f68694c-w797w", true, false},
		{"trackerd pod", "gt", "daemon", "trackerd-567f796b96-x7k2p", true, false},
		{"daemon pod and another container", "gt", "sidecar", "daemon-567f796b96-x7k2p", true, false},
		{"daemon pod and no container", "gt", "", "daemon-567f796b96-x7k2p", false, false},
		{"daemon pod in forgejo", "forgejo", "daemon", "daemon-567f796b96-x7k2p", true, false},
		{"daemon-admin-shell pod", "gt", "daemon", "daemon-admin-shell", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.namespace == ns && tc.hasContainer && tc.container == container && re.MatchString(tc.pod); got != tc.admit {
				t.Errorf("namespace %q container %q (present %v) pod %q = %v, want %v", tc.namespace, tc.container, tc.hasContainer, tc.pod, got, tc.admit)
			}
		})
	}
}

func TestDeployerBirdReadExecRules(t *testing.T) {
	t.Parallel()
	policy, _ := deployerPolicyDocs(t, "gt-bird-read-exec")
	rules, _ := at(t, policy, "spec", "matchConstraints", "resourceRules").([]any)
	for _, tc := range []struct {
		resource, verb string
		matched        bool
	}{
		{"pods/exec", "CONNECT", true},
		{"pods/attach", "CONNECT", true},
		{"pods", "get", false},
		{"pods/log", "get", false},
		{"deployments", "get", false},
	} {
		t.Run(tc.resource+" "+tc.verb, func(t *testing.T) {
			t.Parallel()
			got := slices.ContainsFunc(rules, func(r any) bool {
				m, _ := r.(map[string]any)
				res, _ := m["resources"].([]any)
				ops, _ := m["operations"].([]any)
				return slices.ContainsFunc(res, func(v any) bool { return v == tc.resource }) &&
					slices.ContainsFunc(ops, func(v any) bool { return v == tc.verb })
			})
			if got != tc.matched {
				t.Errorf("%s %s matched = %v, want %v", tc.resource, tc.verb, got, tc.matched)
			}
		})
	}
}
