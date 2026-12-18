package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/update"
)

// planWidenList is a decoded YAML list of strings.
func planWidenList(items ...string) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

// planWidenRule is one decoded ClusterRole rule naming resourceNames.
func planWidenRule(verbs, resources []string, names ...string) map[string]any {
	return map[string]any{
		"verbs":         planWidenList(verbs...),
		"resources":     planWidenList(resources...),
		"resourceNames": planWidenList(names...),
	}
}

// planWidenBody is a decoded ClusterRole body holding the rules.
func planWidenBody(rules ...map[string]any) map[string]any {
	list := make([]any, len(rules))
	for i, rule := range rules {
		list[i] = rule
	}
	return map[string]any{"rules": list}
}

// planWidenRoleRef is a decoded binding body whose roleRef names kind and name.
func planWidenRoleRef(kind, name string) map[string]any {
	return map[string]any{"roleRef": map[string]any{"kind": kind, "name": name}}
}

// TestPlanAddedBindNames: the names the rendered deployer-policy adds to its roles
// and clusterroles escalate and bind rules, against what the cluster holds.
func TestPlanAddedBindNames(t *testing.T) {
	t.Parallel()
	escalate := []string{"escalate"}
	bind := []string{"bind"}
	roles := []string{"roles"}
	clusterRoles := []string{"clusterroles"}
	policy := func(rendered, live map[string]any) planLiveDeployment {
		return planLiveDeployment{Kind: clusterRoleKind, Name: planPolicyName, Rendered: rendered, Live: live}
	}
	tests := []struct {
		name   string
		policy planLiveDeployment
		want   map[string][]string
	}{
		{"a name added to roles", policy(
			planWidenBody(planWidenRule(escalate, roles, "gt-new-role")),
			planWidenBody(planWidenRule(escalate, roles, "gt-old-role"))),
			map[string][]string{"roles": {"gt-new-role"}}},
		{"a name added to clusterroles", policy(
			planWidenBody(planWidenRule(bind, clusterRoles, "gt-new-binder")),
			planWidenBody()),
			map[string][]string{"clusterroles": {"gt-new-binder"}}},
		{"nothing added when the cluster already lists the names", policy(
			planWidenBody(planWidenRule(bind, roles, "gt-role")),
			planWidenBody(planWidenRule(escalate, roles, "gt-role"))),
			nil},
		{"live Absent adds nothing", planLiveDeployment{
			Kind: clusterRoleKind, Name: planPolicyName, Absent: true,
			Rendered: planWidenBody(planWidenRule(bind, clusterRoles, "gt-new-binder")),
		}, nil},
		{"a rule without escalate or bind is ignored", policy(
			planWidenBody(planWidenRule([]string{"get", "list"}, roles, "gt-new-role")),
			planWidenBody()),
			nil},
		{"another ClusterRole adds nothing", planLiveDeployment{
			Kind: clusterRoleKind, Name: "gt-other",
			Rendered: planWidenBody(planWidenRule(bind, clusterRoles, "gt-new-binder")),
			Live:     planWidenBody(),
		}, nil},
		{"a Role named deployer-policy adds nothing", planLiveDeployment{
			Kind: roleKind, Name: planPolicyName,
			Rendered: planWidenBody(planWidenRule(bind, roles, "gt-new-role")),
			Live:     planWidenBody(),
		}, nil},
		{"names come back sorted and without repeats", policy(
			planWidenBody(planWidenRule(bind, roles, "gt-b", "gt-a", "gt-b")),
			planWidenBody()),
			map[string][]string{"roles": {"gt-a", "gt-b"}}},
		{"a live name on the other resource does not cover it", policy(
			planWidenBody(planWidenRule(bind, roles, "gt-x")),
			planWidenBody(planWidenRule(bind, clusterRoles, "gt-x"))),
			map[string][]string{"roles": {"gt-x"}}},
		{"a bind rule on another resource is ignored", policy(
			planWidenBody(planWidenRule(bind, []string{"secrets"}, "gt-x")),
			planWidenBody()),
			nil},
		{"a rules field that is not a list reads as no names", policy(
			map[string]any{"rules": "escalate roles gt-new-role"},
			planWidenBody()),
			nil},
		{"a resourceNames field that is not a list reads as no names", policy(
			planWidenBody(map[string]any{
				"verbs":         planWidenList("escalate"),
				"resources":     planWidenList("roles"),
				"resourceNames": "gt-new-role",
			}),
			planWidenBody()),
			nil},
		{"a rule entry that is not a map is skipped", policy(
			map[string]any{"rules": []any{"junk", planWidenRule(bind, roles, "gt-new-role")}},
			planWidenBody()),
			map[string][]string{"roles": {"gt-new-role"}}},
		{"a resourceName that is not a string is skipped", policy(
			planWidenBody(map[string]any{
				"verbs":         planWidenList("bind"),
				"resources":     planWidenList("clusterroles"),
				"resourceNames": []any{7, "gt-new-binder"},
			}),
			planWidenBody()),
			map[string][]string{"clusterroles": {"gt-new-binder"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := planAddedBindNames(tt.policy)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("planAddedBindNames: got %v, want %v", got, tt.want)
			}
		})
	}
}

// TestPlanWaitsForPolicy: which planned objects cannot pass a dry run until the
// widened deployer-policy is applied.
func TestPlanWaitsForPolicy(t *testing.T) {
	t.Parallel()
	added := map[string][]string{"roles": {"gt-new-role"}, "clusterroles": {"gt-new-binder"}}
	tests := []struct {
		name  string
		read  planLiveDeployment
		added map[string][]string
		want  bool
	}{
		{"a Role named in added roles waits", planLiveDeployment{Kind: roleKind, Name: "gt-new-role"}, added, true},
		{"a Role not in added does not wait", planLiveDeployment{Kind: roleKind, Name: "gt-old-role"}, added, false},
		{"a ClusterRole named in added clusterroles waits", planLiveDeployment{Kind: clusterRoleKind, Name: "gt-new-binder"}, added, true},
		{"a ClusterRole named only in added roles does not wait", planLiveDeployment{Kind: clusterRoleKind, Name: "gt-new-role"}, added, false},
		{"deployer-policy itself never waits", planLiveDeployment{Kind: clusterRoleKind, Name: planPolicyName},
			map[string][]string{"clusterroles": {planPolicyName}}, false},
		{"a RoleBinding whose roleRef names an added role waits", planLiveDeployment{
			Kind: roleBindingKind, Name: "gt-bind", Rendered: planWidenRoleRef(roleKind, "gt-new-role"),
		}, added, true},
		{"a ClusterRoleBinding whose roleRef names an added clusterrole waits", planLiveDeployment{
			Kind: clusterRoleBindingKind, Name: "gt-bind", Rendered: planWidenRoleRef(clusterRoleKind, "gt-new-binder"),
		}, added, true},
		{"a binding to an unlisted role does not wait", planLiveDeployment{
			Kind: roleBindingKind, Name: "gt-bind", Rendered: planWidenRoleRef(roleKind, "gt-old-role"),
		}, added, false},
		{"a binding whose roleRef kind is not the list it names does not wait", planLiveDeployment{
			Kind: roleBindingKind, Name: "gt-bind", Rendered: planWidenRoleRef(clusterRoleKind, "gt-new-role"),
		}, added, false},
		{"a binding with no roleRef does not wait", planLiveDeployment{Kind: roleBindingKind, Name: "gt-bind"}, added, false},
		{"a roleRef that is not a map does not wait", planLiveDeployment{
			Kind: roleBindingKind, Name: "gt-bind",
			Rendered: map[string]any{"roleRef": "gt-new-role"},
		}, added, false},
		{"a Deployment does not wait even when its name is added", planLiveDeployment{Kind: "Deployment", Name: "gt-new-role"}, added, false},
		{"nothing added means nothing waits", planLiveDeployment{Kind: roleKind, Name: "gt-new-role"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := planWaitsForPolicy(tt.read, tt.added); got != tt.want {
				t.Errorf("planWaitsForPolicy(%s %s): got %t, want %t", tt.read.Kind, tt.read.Name, got, tt.want)
			}
		})
	}
}

// planHoldGet is the policy-hold fake's one non-runner call.
var planHoldGet = []string{"get", "clusterrole/deployer-policy", "--ignore-not-found", "-o", "json"}

// TestPlanHoldForPolicy: which reads a widened deployer-policy holds, against its one live get.
func TestPlanHoldForPolicy(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the apiserver refused the get")
	widen := planLiveDeployment{Kind: clusterRoleKind, Name: planPolicyName,
		Rendered: planWidenBody(planWidenRule([]string{"escalate"}, []string{"roles"}, "gt-new-role"))}
	waits := planLiveDeployment{Kind: roleBindingKind, Name: "gt-bind", Rendered: planWidenRoleRef(roleKind, "gt-new-role")}
	other := planLiveDeployment{Kind: "Secret", Name: "gt-secret"}
	tests := []struct {
		name      string
		reads     []planLiveDeployment
		live      string // the object the get answers with; empty when the cluster lacks it
		fail      error  // the get's failure, nil when it answers
		wantAt    int
		wantHeld  []int
		wantErr   bool
		wantCalls int
	}{
		{"narrowed when the widening adds a name a read waits for", []planLiveDeployment{waits, widen, other},
			`{"rules":[]}`, nil, 1, []int{0, 2}, false, 1},
		{"nothing narrowed when the cluster already lists the name", []planLiveDeployment{waits, widen, other},
			`{"rules":[{"verbs":["escalate"],"resources":["roles"],"resourceNames":["gt-new-role"]}]}`, nil, -1, nil, false, 1},
		{"nothing narrowed when the widening adds a name nothing waits for", []planLiveDeployment{other, widen},
			`{"rules":[]}`, nil, -1, nil, false, 1},
		{"nothing narrowed when the ClusterRole is absent in the cluster", []planLiveDeployment{waits, widen},
			"", nil, -1, nil, false, 1},
		{"a failed get is an error and narrows nothing", []planLiveDeployment{waits, widen},
			"", errRead, -1, nil, true, 1},
		{"no deployer-policy read makes no call", []planLiveDeployment{waits, other},
			"", nil, -1, nil, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			kube := planAnswerKube(t, planHoldGet, tt.live, tt.fail, &calls, "the plan reads only the deployer-policy with one get")
			policyAt, held, err := planHoldForPolicy(context.Background(), kube, tt.reads)
			if calls != tt.wantCalls {
				t.Errorf("planHoldForPolicy made %d calls, want %d", calls, tt.wantCalls)
			}
			if (err != nil) != tt.wantErr || (err != nil && !strings.HasPrefix(err.Error(), "gt town cluster plan:")) {
				t.Fatalf("planHoldForPolicy error = %v, want an error %t starting %q", err, tt.wantErr, "gt town cluster plan:")
			}
			if tt.fail != nil && !errors.Is(err, tt.fail) {
				t.Errorf("planHoldForPolicy error = %v, want it to wrap %v", err, tt.fail)
			}
			if policyAt != tt.wantAt || !slices.Equal(held, tt.wantHeld) {
				t.Errorf("planHoldForPolicy = %d, %v; want %d, %v", policyAt, held, tt.wantAt, tt.wantHeld)
			}
		})
	}
}

// planWidenedStatic is planStaticLive with deployer-ops dropped from the live
// policy's roles names, so the rendered policy adds it; the quoted name is in the
// policy's JSON once, and if the replace missed, nothing would wait and the row fails.
func planWidenedStatic(t *testing.T) map[string]string {
	t.Helper()
	live := planStaticLive(t)
	key := planStaticKey(clusterRoleKind, planPolicyName, "")
	live[key] = strings.Replace(live[key], `"deployer-ops",`, "", 1)
	return live
}

// TestClusterShapePlanHoldRunnerRead: the policy-hold fake answers a forgejo runner read as unchanged and fails a runner name in another namespace.
func TestClusterShapePlanHoldRunnerRead(t *testing.T) {
	t.Parallel()
	planFakeRunnerRead(t, func(rec planFailer) update.RunFunc {
		return planAnswerKube(rec, planHoldGet, "", nil, new(int), "the plan reads only the deployer-policy with one get")
	})
}

// TestClusterShapePlanTwoPasses: a widening holds the deployer-policy alone and
// prints what waits; a plan with nothing waiting is whole, one dry run per file.
func TestClusterShapePlanTwoPasses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		kube     update.RunFunc
		wantHeld bool
	}{
		{"a widening holds the policy alone", planKubectlReading(t, planWidenedStatic(t), planRevisionAnswer(t)), true},
		{"a policy listing every name holds nothing", planKubectl(t), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dryRuns := 0
			kube := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if _, _, ok := planDryRunOf(name, args); ok {
					dryRuns++
				}
				return tt.kube(ctx, dir, env, name, args...)
			}
			dir, out := planOut(t), &bytes.Buffer{}
			if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			rec, _ := readPlanRecord(t, dir)
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			waits := slices.ContainsFunc(lines, func(line string) bool { return strings.HasSuffix(line, " waits for the next plan") })
			if dryRuns != len(rec.Files) || waits != tt.wantHeld {
				t.Errorf("the plan sent %d dry runs for %d files, and waiting lines = %t; want one dry run each and waiting lines = %t", dryRuns, len(rec.Files), waits, tt.wantHeld)
			}
			if !tt.wantHeld {
				if len(rec.Files) < 2 {
					t.Errorf("a plan with nothing waiting lists %d files, want the whole set", len(rec.Files))
				}
				return
			}
			if len(rec.Files) != 1 {
				t.Fatalf("plan.json lists %d files, want the deployer-policy alone", len(rec.Files))
			}
			if kind, _, name := planFileHead(t, planListedFiles(t, dir)[0]); kind != clusterRoleKind || name != planPolicyName {
				t.Errorf("plan.json lists %s %s, want the %s ClusterRole", kind, name, planPolicyName)
			}
			if n := len(lines); n < 2 || lines[n-2] != "apply this plan, then plan again" {
				t.Errorf("the output ends %q, want the apply line before the short id", lines)
			}
		})
	}
}

// TestClusterShapePlanPolicyReadFailureWritesNoPlan: a failed read of the live
// deployer-policy ends the plan with that error and writes no plan.json.
func TestClusterShapePlanPolicyReadFailureWritesNoPlan(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the apiserver refused the get")
	kube, gets := planKubectl(t), 0
	failing := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		// The first get is the static compare's; the second is the policy hold's.
		if resource, _, ok := planGetOf(name, args); ok && resource == "clusterrole/"+planPolicyName {
			gets++
			if gets == 2 {
				return "", 1, errRead
			}
		}
		return kube(ctx, dir, env, name, args...)
	}
	dir := planOut(t)
	err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), failing, &bytes.Buffer{}, dir, planTestKubeconfigs, atomicfile.WriteJSON)
	if !errors.Is(err, errRead) {
		t.Fatalf("runTownClusterPlan = %v, want the policy read's error", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("plan.json exists (stat error %v) after a failed policy read, want none written", statErr)
	}
}

// TestClusterShapePlanLiveVersionsRendersRoleBodies: a Role, RoleBinding or
// ClusterRole keeps its rendered body, read with no cluster call.
func TestClusterShapePlanLiveVersionsRendersRoleBodies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		kind string
		key  string
		want any
	}{
		{"a Role keeps its rules", "apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata: {name: gt-new-role, namespace: gt}\nrules: [{verbs: [escalate], resources: [roles], resourceNames: [gt-new-role]}]\n",
			roleKind, "rules", []any{planWidenRule([]string{"escalate"}, []string{"roles"}, "gt-new-role")}},
		{"a RoleBinding keeps its roleRef", "apiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata: {name: gt-bind, namespace: gt}\nroleRef: {kind: Role, name: gt-new-role}\n",
			roleBindingKind, "roleRef", planWidenRoleRef(roleKind, "gt-new-role")["roleRef"]},
		{"a ClusterRole keeps its rules", "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata: {name: gt-binder}\nrules: [{verbs: [bind], resources: [clusterroles], resourceNames: [gt-new-binder]}]\n",
			clusterRoleKind, "rules", []any{planWidenRule([]string{"bind"}, []string{"clusterroles"}, "gt-new-binder")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var kube update.RunFunc = func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
				t.Fatalf("kubectl %s %v: a %s read makes no cluster call", name, args, tt.kind)
				return "", 1, nil
			}
			got, err := planLiveVersions(context.Background(), kube, []byte(tt.body))
			if err != nil {
				t.Fatalf("planLiveVersions: unexpected error %v", err)
			}
			if !reflect.DeepEqual(got.Rendered[tt.key], tt.want) {
				t.Errorf("planLiveVersions Rendered[%q] = %v, want %v", tt.key, got.Rendered[tt.key], tt.want)
			}
		})
	}
}
