package cmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s"
	"gopkg.in/yaml.v3"
)

// podSwapRoleRule is one rule of the gt-update Role.
type podSwapRoleRule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string
	ResourceNames []string `yaml:"resourceNames"`
	Verbs         []string
}

// podSwapKinds teaches each kind's group and resource, never a guessed group.
var podSwapKinds = map[string][2]string{
	"deployment": {"apps", "deployments"},
	"cronjob":    {"batch", "cronjobs"},
}

type podSwapRoleDoc struct {
	Kind     string
	Metadata struct{ Name, Namespace string }
	Rules    []podSwapRoleRule
}

// podSwapRoleRules returns the Role gt-update/gt's rules; unreadable yields none.
func podSwapRoleRules(roleYAML []byte) []podSwapRoleRule {
	dec := yaml.NewDecoder(strings.NewReader(string(roleYAML)))
	for {
		var doc podSwapRoleDoc
		if dec.Decode(&doc) != nil {
			return nil
		}
		if doc.Kind == "Role" && doc.Metadata.Name == "gt-update" && doc.Metadata.Namespace == "gt" {
			return doc.Rules
		}
	}
}

// podSwapUngranted names each call the Role does not grant, and each it cannot read.
func podSwapUngranted(roleYAML []byte, calls []podSwapCall) []string {
	rules := podSwapRoleRules(roleYAML)
	var lines []string
	for _, call := range calls {
		var tokens []string
		for i := 0; i < len(call.args); i++ {
			if call.args[i] == "--context" || call.args[i] == "-n" {
				i++
			} else if !strings.HasPrefix(call.args[i], "-") {
				tokens = append(tokens, call.args[i])
			}
		}
		if len(tokens) == 0 {
			lines = append(lines, "a call names no kubectl verb")
			continue
		}
		verb, target, needed := tokens[0], "", []string{tokens[0]}
		switch {
		case verb == "rollout" && len(tokens) > 2 && tokens[1] == "status":
			needed, target = []string{"get", "list", "watch"}, tokens[2]
		case (verb == "get" || verb == "patch") && len(tokens) > 1:
			target = tokens[1]
		case verb != "get" && verb != "patch" && verb != "rollout":
			lines = append(lines, fmt.Sprintf("%s: the verb %q is not one this check knows", strings.Join(tokens, " "), verb))
			continue
		}
		kind, name, found := strings.Cut(target, "/")
		k, known := podSwapKinds[kind]
		if !found || name == "" || !known {
			lines = append(lines, fmt.Sprintf("%s %s: not a kind/name this check knows", verb, target))
			continue
		}
		var missing []string
		for _, v := range needed {
			if !slices.ContainsFunc(rules, func(r podSwapRoleRule) bool {
				return slices.Contains(r.APIGroups, k[0]) && slices.Contains(r.Resources, k[1]) && slices.Contains(r.Verbs, v) && (len(r.ResourceNames) == 0 || slices.Contains(r.ResourceNames, name))
			}) {
				missing = append(missing, v)
			}
		}
		if len(missing) > 0 {
			lines = append(lines, strings.Join(missing, ",")+" "+k[1]+"/"+name)
		}
	}
	return lines
}

// TestPodDaemonSwapCallsAreGrantedByTheUpdateRole holds every call Apply makes to
// the gt-update Role (gt-0e5e79, gt-ohe0hs).
func TestPodDaemonSwapCallsAreGrantedByTheUpdateRole(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{gateway: "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("4", 64), tracker: true}
	if err := podSwapFor(fake).Apply(context.Background(), podSwapBdPair()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	calls := slices.Clone(fake.calls)
	for _, call := range fake.trackerCalls {
		calls = append(calls, call.podSwapCall)
	}
	if lines := podSwapUngranted(k8s.UpdateRBACYAML, calls); len(lines) != 0 {
		t.Errorf("the gt-update Role does not grant %d call(s) Apply makes:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, target := range []string{"deployment/daemon", "deployment/dashboard", "deployment/bd-gateway", "cronjob/" + registryPruneCronJob} {
		if !slices.ContainsFunc(calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") && containsArg(c.args, target) }) {
			t.Errorf("Apply issues no patch of %s, so the Role check has nothing to hold", target)
		}
	}
}

// TestPodSwapUngrantedNamesTheCallsNoRuleGrants holds each row to its problem line.
func TestPodSwapUngrantedNamesTheCallsNoRuleGrants(t *testing.T) {
	t.Parallel()
	const names = `resourceNames: ["daemon", "dashboard", "bd-gateway", "trackerd"]`
	const noName = `resourceNames: ["daemon", "dashboard", "bd-gateway"]`
	const verbs = `verbs: ["get", "list", "watch", "patch"]`
	const noPatch = `verbs: ["get", "list", "watch"]`
	const noWatch = `verbs: ["get", "list", "patch"]`
	call := func(args ...string) []podSwapCall {
		return []podSwapCall{{name: "kubectl", args: append([]string{"--context", podSwapContext, "-n", podSwapNamespace}, args...)}}
	}
	tests := []struct {
		name, before, after string
		calls               []podSwapCall
		want                []string
	}{
		{name: "the Deployment rule no longer names trackerd", before: names, after: noName, calls: call("patch", "deployment/trackerd"), want: []string{"patch deployments/trackerd"}},
		{name: "the Deployment rule no longer patches", before: verbs, after: noPatch, calls: call("patch", "deployment/daemon"), want: []string{"patch deployments/daemon"}},
		{name: "a CronJob the rule does not name", calls: call("patch", "cronjob/other-job"), want: []string{"patch cronjobs/other-job"}},
		{name: "a rollout the rule may not watch", before: verbs, after: noWatch, calls: call("rollout", "status", "deployment/dashboard"), want: []string{"watch deployments/dashboard"}},
		{name: "an unknown kind and an unknown verb", calls: append(call("patch", "statefulset/x"), call("delete", "deployment/daemon")...), want: []string{`patch statefulset/x: not a kind/name this check knows`, `delete deployment/daemon: the verb "delete" is not one this check knows`}},
		{name: "a granted get yields no line", calls: call("get", "deployment/daemon", "-o", "name", "--ignore-not-found")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manifest := k8s.UpdateRBACYAML
			if tt.before != "" {
				changed := strings.Replace(string(manifest), tt.before, tt.after, 1)
				if changed == string(manifest) {
					t.Fatalf("the manifest no longer holds %q, so this row checks nothing", tt.before)
				}
				manifest = []byte(changed)
			}
			if got := podSwapUngranted(manifest, tt.calls); !slices.Equal(got, tt.want) {
				t.Errorf("podSwapUngranted = %q, want %q", got, tt.want)
			}
		})
	}
}
