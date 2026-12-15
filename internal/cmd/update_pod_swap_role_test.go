package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// podSwapRoleRules returns the rules of the Role named gt-update in namespace gt.
// It errors when a document is unreadable or the stream holds no such Role, so a
// caller never reads an unreadable Role as one that grants nothing.
func podSwapRoleRules(roleYAML []byte) ([]podSwapRoleRule, error) {
	dec := yaml.NewDecoder(strings.NewReader(string(roleYAML)))
	var doc podSwapRoleDoc
	for err := dec.Decode(&doc); !errors.Is(err, io.EOF); err = dec.Decode(&doc) {
		if err != nil {
			return nil, fmt.Errorf("the gt-update Role YAML is unreadable: %w", err)
		}
		if doc.Kind == "Role" && doc.Metadata.Name == "gt-update" && doc.Metadata.Namespace == "gt" {
			return doc.Rules, nil
		}
		doc = podSwapRoleDoc{}
	}
	return nil, errors.New("the YAML holds no Role named gt-update in namespace gt")
}

// podSwapUngranted names each call the Role does not grant, and each it cannot
// read. An unreadable Role is an error, never an ungranted call.
func podSwapUngranted(roleYAML []byte, calls []podSwapCall) ([]string, error) {
	rules, err := podSwapRoleRules(roleYAML)
	if err != nil {
		return nil, err
	}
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
	return lines, nil
}

// TestPodDaemonSwapCallsAreGrantedByTheUpdateRole holds every call Apply makes to
// the gt-update Role (gt-0e5e79, gt-ohe0hs).
func TestPodDaemonSwapCallsAreGrantedByTheUpdateRole(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{gateway: "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("4", 64), tracker: true, trackerBackupPresent: true}
	if err := podSwapFor(fake).Apply(context.Background(), podSwapBdPair()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	calls := slices.Clone(fake.calls)
	for _, call := range append(slices.Clone(fake.trackerCalls), fake.trackerBackupCalls...) {
		calls = append(calls, call.podSwapCall)
	}
	lines, err := podSwapUngranted(k8s.UpdateRBACYAML, calls)
	if err != nil {
		t.Fatalf("read the gt-update Role: %v", err)
	}
	if len(lines) != 0 {
		t.Errorf("the gt-update Role does not grant %d call(s) Apply makes:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, target := range []string{"deployment/daemon", "deployment/dashboard", "deployment/bd-gateway", "cronjob/" + registryPruneCronJob, "cronjob/tracker-backup"} {
		if !slices.ContainsFunc(calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") && containsArg(c.args, target) }) {
			t.Errorf("Apply issues no patch of %s, so the Role check has nothing to hold", target)
		}
	}
}

// TestPodSwapUngrantedNamesTheCallsNoRuleGrants holds each row to its problem line.
func TestPodSwapUngrantedNamesTheCallsNoRuleGrants(t *testing.T) {
	t.Parallel()
	// The Deployment rule of the real manifest, and the same block weakened one
	// property at a time. The block is replaced whole, so a change to any line of
	// the rule makes a row's replace a no-op rather than editing another rule.
	const deployRule = `    resources: ["deployments"]
    resourceNames: ["daemon", "dashboard", "bd-gateway", "trackerd"]
    verbs: ["get", "list", "watch", "patch"]`
	const noTracker = `    resources: ["deployments"]
    resourceNames: ["daemon", "dashboard", "bd-gateway"]
    verbs: ["get", "list", "watch", "patch"]`
	const noPatch = `    resources: ["deployments"]
    resourceNames: ["daemon", "dashboard", "bd-gateway", "trackerd"]
    verbs: ["get", "list", "watch"]`
	const noWatch = `    resources: ["deployments"]
    resourceNames: ["daemon", "dashboard", "bd-gateway", "trackerd"]
    verbs: ["get", "list", "patch"]`
	call := func(args ...string) []podSwapCall {
		return []podSwapCall{{name: "kubectl", args: append([]string{"--context", podSwapContext, "-n", podSwapNamespace}, args...)}}
	}
	tests := []struct {
		name, before, after string
		roleYAML            []byte
		calls               []podSwapCall
		want                []string
		wantErr             string
	}{
		{name: "the Deployment rule no longer names trackerd", before: deployRule, after: noTracker, calls: call("patch", "deployment/trackerd"), want: []string{"patch deployments/trackerd"}},
		{name: "the Deployment rule no longer patches", before: deployRule, after: noPatch, calls: call("patch", "deployment/daemon"), want: []string{"patch deployments/daemon"}},
		{name: "a CronJob the rule does not name", calls: call("patch", "cronjob/other-job"), want: []string{"patch cronjobs/other-job"}},
		{name: "a rollout the rule may not watch", before: deployRule, after: noWatch, calls: call("rollout", "status", "deployment/dashboard"), want: []string{"watch deployments/dashboard"}},
		{name: "an unknown kind and an unknown verb", calls: append(call("patch", "statefulset/x"), call("delete", "deployment/daemon")...), want: []string{`patch statefulset/x: not a kind/name this check knows`, `delete deployment/daemon: the verb "delete" is not one this check knows`}},
		{name: "a granted get yields no line", calls: call("get", "deployment/daemon", "-o", "name", "--ignore-not-found")},
		{name: "a call with no verb", calls: call("-o=name"), want: []string{"a call names no kubectl verb"}},
		{name: "a call with no name", calls: call("patch", "deployment"), want: []string{"patch deployment: not a kind/name this check knows"}},
		{name: "an undecodable Role is unreadable", roleYAML: []byte("kind: Role\nmetadata: [\n"), wantErr: "unreadable"},
		{name: "a stream with no gt-update Role", roleYAML: []byte("kind: ServiceAccount\nmetadata:\n  name: other\n"), wantErr: "no Role named gt-update"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			manifest := k8s.UpdateRBACYAML
			if tt.roleYAML != nil {
				manifest = tt.roleYAML
			}
			if tt.before != "" {
				changed := strings.Replace(string(manifest), tt.before, tt.after, 1)
				if changed == string(manifest) {
					t.Fatalf("the manifest no longer holds %q, so this row checks nothing", tt.before)
				}
				manifest = []byte(changed)
			}
			got, err := podSwapUngranted(manifest, tt.calls)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("podSwapUngranted error = %v, want one holding %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("podSwapUngranted: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("podSwapUngranted = %q, want %q", got, tt.want)
			}
		})
	}
}
