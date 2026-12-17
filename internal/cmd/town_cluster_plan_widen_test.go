package cmd

import (
	"reflect"
	"testing"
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
