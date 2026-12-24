package k8s

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// peopleEaterRBACManifest grants the drift compare get on the two people-eater
// NetworkPolicies, and nothing else.
const peopleEaterRBACManifest = "drift-people-eater-rbac.yaml"

// peopleEaterAPIVersion is the API version both documents must carry.
const peopleEaterAPIVersion = "rbac.authorization.k8s.io/v1"

// peopleEaterDoc is the part of each document the grant's checks read.
type peopleEaterDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string
	Metadata   map[string]string
	Rules      []struct {
		APIGroups     []string `yaml:"apiGroups"`
		Resources     []string
		ResourceNames []string `yaml:"resourceNames"`
		Verbs         []string
	}
	RoleRef  map[string]string `yaml:"roleRef"`
	Subjects []map[string]string
}

func loadPeopleEaterRBAC(t *testing.T) []peopleEaterDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(peopleEaterRBACManifest))
	if err != nil {
		t.Fatalf("reading %s: %v", peopleEaterRBACManifest, err)
	}
	var docs []peopleEaterDoc
	for _, part := range strings.Split(string(raw), "\n---\n") {
		var doc peopleEaterDoc
		if err := yaml.Unmarshal([]byte(part), &doc); err != nil {
			t.Fatalf("%s is not valid YAML: %v", peopleEaterRBACManifest, err)
		}
		docs = append(docs, doc)
	}
	return docs
}

// peopleEaterGranted reports whether docs are exactly the one grant: a Role in gt
// whose one rule gets the two named policies and nothing else, and a RoleBinding
// that binds that Role to the daemon's service account alone.
func peopleEaterGranted(docs []peopleEaterDoc) bool {
	if len(docs) != 2 || len(docs[0].Rules) != 1 {
		return false
	}
	role, rule, bind := docs[0], docs[0].Rules[0], docs[1]
	names := slices.Clone(rule.ResourceNames)
	slices.Sort(names)
	const name = "gt-drift-reader-people-eater"
	subject := map[string]string{"kind": "ServiceAccount", "name": driftDaemonSA, "namespace": driftDaemonNS}
	return role.APIVersion == peopleEaterAPIVersion && role.Kind == "Role" && role.Metadata["name"] == name && role.Metadata["namespace"] == driftDaemonNS &&
		slices.Equal(rule.APIGroups, []string{"networking.k8s.io"}) && slices.Equal(rule.Resources, []string{"networkpolicies"}) &&
		slices.Equal(names, []string{"people-eater", "people-eater-funnel"}) && slices.Equal(rule.Verbs, []string{"get"}) &&
		bind.APIVersion == peopleEaterAPIVersion && bind.Kind == "RoleBinding" && bind.Metadata["name"] == name && bind.Metadata["namespace"] == driftDaemonNS &&
		bind.RoleRef["apiGroup"] == "rbac.authorization.k8s.io" && bind.RoleRef["kind"] == "Role" && bind.RoleRef["name"] == name &&
		len(bind.Subjects) == 1 && maps.Equal(bind.Subjects[0], subject)
}

// TestDriftPeopleEaterRBACIsOnlyTheGrant holds the file to the one grant. Each row
// widens one field of a fresh load, so each refusal has a row that turns it red.
func TestDriftPeopleEaterRBACIsOnlyTheGrant(t *testing.T) {
	t.Parallel()
	if !peopleEaterGranted(loadPeopleEaterRBAC(t)) {
		t.Fatalf("%s is not the one grant", peopleEaterRBACManifest)
	}
	tests := []struct {
		name string
		edit func(d []peopleEaterDoc)
	}{
		{"list beside get", func(d []peopleEaterDoc) { d[0].Rules[0].Verbs = []string{"get", "list"} }},
		{"watch beside get", func(d []peopleEaterDoc) { d[0].Rules[0].Verbs = []string{"get", "watch"} }},
		{"a wildcard verb", func(d []peopleEaterDoc) { d[0].Rules[0].Verbs = []string{"*"} }},
		{"a third name", func(d []peopleEaterDoc) {
			d[0].Rules[0].ResourceNames = append(d[0].Rules[0].ResourceNames, "people-eater-canary")
		}},
		{"no names, so every policy", func(d []peopleEaterDoc) { d[0].Rules[0].ResourceNames = nil }},
		{"another resource", func(d []peopleEaterDoc) { d[0].Rules[0].Resources = []string{"networkpolicies", "secrets"} }},
		{"a wildcard API group", func(d []peopleEaterDoc) { d[0].Rules[0].APIGroups = []string{"*"} }},
		{"a second rule", func(d []peopleEaterDoc) { d[0].Rules = append(d[0].Rules, d[0].Rules[0]) }},
		{"a ClusterRole", func(d []peopleEaterDoc) { d[0].Kind = "ClusterRole" }},
		{"a Role on another API version", func(d []peopleEaterDoc) { d[0].APIVersion = "rbac.authorization.k8s.io/v1beta1" }},
		{"a RoleBinding on another API version", func(d []peopleEaterDoc) { d[1].APIVersion = "rbac.authorization.k8s.io/v1beta1" }},
		{"a second subject", func(d []peopleEaterDoc) { d[1].Subjects = append(d[1].Subjects, d[1].Subjects[0]) }},
		{"another subject", func(d []peopleEaterDoc) { d[1].Subjects[0]["name"] = "gt-update" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			docs := loadPeopleEaterRBAC(t)
			tt.edit(docs)
			if peopleEaterGranted(docs) {
				t.Fatal("the widened grant is accepted, want it refused")
			}
		})
	}
}
