package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// planApplyRole is the Role whose rules grant the plan's own objects.
const planApplyRole = "deployer-apply"

// planGrantedObject is an object a file declares: its group, resource and namespace.
type planGrantedObject struct{ Group, Resource, Namespace string }

// planApplyGrants returns the set of "group/resource" that the planApplyRole Role in
// namespace grants create, get and patch on. Any other Role grants nothing, and a body
// that cannot be read is an error.
func planApplyGrants(bodies [][]byte, namespace string) (map[string]bool, error) {
	grants := map[string]bool{}
	for _, body := range bodies {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Rules []struct {
				APIGroups []string `yaml:"apiGroups"`
				Resources []string `yaml:"resources"`
				Verbs     []string `yaml:"verbs"`
			} `yaml:"rules"`
		}
		if err := yaml.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("cannot read a rendered file to find the resources the plan's Role grants: %w", err)
		}
		if doc.Kind != "Role" || doc.Metadata.Name != planApplyRole || doc.Metadata.Namespace != namespace {
			continue
		}
		for _, rule := range doc.Rules {
			if !slices.Contains(rule.Verbs, "create") || !slices.Contains(rule.Verbs, "get") || !slices.Contains(rule.Verbs, "patch") {
				continue
			}
			for _, group := range rule.APIGroups {
				for _, resource := range rule.Resources {
					grants[group+"/"+resource] = true
				}
			}
		}
	}
	return grants, nil
}

// planFileGrants returns the object each YAML document of body declares, and true only
// when body holds a document and every object's "group/resource" is in grants.
func planFileGrants(body []byte, grants map[string]bool) ([]planGrantedObject, bool, error) {
	var objects []planGrantedObject
	decoder := yaml.NewDecoder(bytes.NewReader(body))
	for {
		var doc struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
			Metadata   struct {
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
		}
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, fmt.Errorf("cannot read a rendered document to find the objects it creates: %w", err)
		}
		group, _, _ := strings.Cut(doc.APIVersion, "/")
		if !strings.Contains(doc.APIVersion, "/") {
			group = ""
		}
		objects = append(objects, planGrantedObject{group, planResourceOf(doc.Kind), doc.Metadata.Namespace})
	}
	granted := len(objects) > 0
	for _, object := range objects {
		granted = granted && grants[object.Group+"/"+object.Resource]
	}
	return objects, granted, nil
}

// planResourceOf pluralizes a kind: a trailing y becomes ies, a trailing s gets es, and
// any other kind gets s.
func planResourceOf(kind string) string {
	lower := strings.ToLower(kind)
	switch {
	case strings.HasSuffix(lower, "y"):
		return strings.TrimSuffix(lower, "y") + "ies"
	case strings.HasSuffix(lower, "s"):
		return lower + "es"
	}
	return lower + "s"
}
