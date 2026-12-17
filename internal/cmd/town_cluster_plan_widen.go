package cmd

import (
	"maps"
	"slices"
)

// planPolicyName is the ClusterRole whose escalate and bind rules a permission
// widening changes.
const planPolicyName = "deployer-policy"

// planAddedBindNames returns, by resource (roles or clusterroles), the resourceNames
// the rendered deployer-policy adds to its escalate and bind rules: each name a
// rendered rule with the escalate or bind verb lists for that resource, which no live
// rule lists for that resource. Names are sorted and a resource with none is absent
// from the map. A policy the cluster does not hold, or a read that is not the
// ClusterRole deployer-policy, adds nothing. A missing or wrongly typed field reads
// as no names.
func planAddedBindNames(policy planLiveDeployment) map[string][]string {
	added := map[string][]string{}
	if policy.Absent || policy.Kind != clusterRoleKind || policy.Name != planPolicyName {
		return added
	}
	rendered := planRules(policy.Rendered)
	live := planRules(policy.Live)
	for _, resource := range []string{"roles", "clusterroles"} {
		liveNames := map[string]bool{}
		for _, rule := range live {
			if slices.Contains(planStrings(rule["resources"]), resource) {
				for _, name := range planStrings(rule["resourceNames"]) {
					liveNames[name] = true
				}
			}
		}
		names := map[string]bool{}
		for _, rule := range rendered {
			if !planBindVerb(rule) || !slices.Contains(planStrings(rule["resources"]), resource) {
				continue
			}
			for _, name := range planStrings(rule["resourceNames"]) {
				if !liveNames[name] {
					names[name] = true
				}
			}
		}
		if len(names) > 0 {
			added[resource] = slices.Sorted(maps.Keys(names))
		}
	}
	return added
}

// planWaitsForPolicy reports whether read cannot pass a server dry run until the
// widened deployer-policy is live: a Role or a ClusterRole (other than
// deployer-policy itself) named in added, or a RoleBinding or ClusterRoleBinding
// whose roleRef names one of those roles. A binding's roleRef is read from its
// rendered body. Every other kind waits for nothing.
func planWaitsForPolicy(read planLiveDeployment, added map[string][]string) bool {
	switch read.Kind {
	case roleKind:
		return slices.Contains(added["roles"], read.Name)
	case clusterRoleKind:
		return read.Name != planPolicyName && slices.Contains(added["clusterroles"], read.Name)
	case roleBindingKind, clusterRoleBindingKind:
		roleRef, _ := read.Rendered["roleRef"].(map[string]any)
		kind, _ := roleRef["kind"].(string)
		name, _ := roleRef["name"].(string)
		switch kind {
		case roleKind:
			return slices.Contains(added["roles"], name)
		case clusterRoleKind:
			return slices.Contains(added["clusterroles"], name)
		}
	}
	return false
}

// planRules returns the rules of a decoded ClusterRole body. A body with no rules
// list, or an entry that is not a map, contributes no rule.
func planRules(doc map[string]any) []map[string]any {
	raw, _ := doc["rules"].([]any)
	rules := make([]map[string]any, 0, len(raw))
	for _, entry := range raw {
		if rule, ok := entry.(map[string]any); ok {
			rules = append(rules, rule)
		}
	}
	return rules
}

// planBindVerb reports whether a rule grants escalate or bind.
func planBindVerb(rule map[string]any) bool {
	verbs := planStrings(rule["verbs"])
	return slices.Contains(verbs, "escalate") || slices.Contains(verbs, "bind")
}

// planStrings returns the string entries of a decoded list. Anything that is not a
// list of strings reads as no strings.
func planStrings(value any) []string {
	raw, _ := value.([]any)
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		if s, ok := entry.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
