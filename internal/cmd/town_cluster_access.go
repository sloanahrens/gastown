package cmd

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// clusterAccessEntry is one permission a saved plan needs from one deployer identity:
// verbs on one object, or on one Secret a planned Deployment mounts. Namespace is "" for a cluster-scoped object.
type clusterAccessEntry struct {
	Identity  deployercred.Identity
	Namespace string
	Resource  string
	Name      string
	Verbs     []string
}

// clusterAccessScoped holds the cluster-scoped kinds of clusterTargetKinds by singular spelling.
var clusterAccessScoped = map[string]bool{"namespace": true, "priorityclass": true, "customresourcedefinition": true, "clusterrole": true, "clusterrolebinding": true, "validatingadmissionpolicy": true, "validatingadmissionpolicybinding": true}

// clusterAccessIdentity is the deployer identity that applies each plan phase.
var clusterAccessIdentity = map[string]deployercred.Identity{planPhaseStatic: deployercred.IdentityPolicy, planPhaseWorkloads: deployercred.IdentityApply}

// clusterAccessNeeds lists, in the plan's file order, the permissions a saved plan needs
// per deployer identity: each object's, then get on each Secret a planned Deployment mounts.
// It reads no cluster, and a file it cannot read is an error, never skipped.
func clusterAccessNeeds(files []planRecordFile, bodies map[string][]byte) ([]clusterAccessEntry, error) {
	var entries []clusterAccessEntry
	var all [][]byte
	for _, file := range files {
		body, ok := bodies[file.Name]
		if !ok {
			return nil, fmt.Errorf("gt town cluster access: %s has no bytes, so its permissions cannot be listed", file.Name)
		}
		all = append(all, body)
		entry, err := clusterAccessObject(file, body)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	mounted, err := planMountedSecrets(all)
	if err != nil {
		return nil, fmt.Errorf("gt town cluster access: %w", err)
	}
	for _, mount := range mounted {
		entries = append(entries, clusterAccessEntry{Identity: deployercred.IdentityApply, Namespace: mount.namespace, Resource: "secrets", Name: mount.name, Verbs: []string{"get"}})
	}
	return entries, nil
}

// clusterAccessObject is one plan file's entry: get, create and patch on its resource,
// and list and watch too for a Deployment or StatefulSet.
func clusterAccessObject(file planRecordFile, body []byte) (clusterAccessEntry, error) {
	identity, ok := clusterAccessIdentity[file.Phase]
	if !ok {
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: %s is in phase %q, which is not a plan phase", file.Name, file.Phase)
	}
	var doc struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: cannot read %s, so its permissions cannot be listed: %w", file.Name, err)
	}
	resource, known := "", false
	for _, pair := range clusterTargetKinds {
		if pair.singular == strings.ToLower(doc.Kind) {
			resource, known = pair.plural, true
		}
	}
	if !known {
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: %s: the kind %q has no known resource name, so its permissions cannot be listed", file.Name, doc.Kind)
	}
	name, namespace := doc.Metadata.Name, doc.Metadata.Namespace
	cluster := clusterAccessScoped[strings.ToLower(doc.Kind)]
	switch {
	case name == "":
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: %s in %s has no name, so its permissions cannot be listed", doc.Kind, file.Name)
	case cluster && namespace != "":
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: cluster-scoped %s %s names namespace %q", doc.Kind, name, namespace)
	case !cluster && namespace == "":
		return clusterAccessEntry{}, fmt.Errorf("gt town cluster access: namespaced %s %s names no namespace", doc.Kind, name)
	}
	verbs := []string{"get", "create", "patch"}
	if doc.Kind == "Deployment" || doc.Kind == "StatefulSet" {
		verbs = append(verbs, "list", "watch")
	}
	return clusterAccessEntry{Identity: identity, Namespace: namespace, Resource: resource, Name: name, Verbs: verbs}, nil
}
