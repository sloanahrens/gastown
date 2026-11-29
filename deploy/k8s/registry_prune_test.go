package k8s

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// registryPruneFile is the checked-in pruning CronJob, read from the package directory.
const registryPruneFile = "registry-prune.yaml"

type registryPruneDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Spec       struct {
		Suspend bool `yaml:"suspend"`
	} `yaml:"spec"`
}

func readRegistryPrune(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(registryPruneFile))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRegistryPruneFileIsOneDocument(t *testing.T) {
	t.Parallel()
	if docs := splitDocuments(readRegistryPrune(t)); len(docs) != 1 {
		t.Fatalf("%s holds %d documents, want 1", registryPruneFile, len(docs))
	}
}

func TestRegistryPruneIsCronJob(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	if doc.APIVersion != "batch/v1" || doc.Kind != "CronJob" {
		t.Fatalf("%s is %s %s, want batch/v1 CronJob", registryPruneFile, doc.APIVersion, doc.Kind)
	}
}

func TestRegistryPruneIsSuspended(t *testing.T) {
	t.Parallel()
	var doc registryPruneDoc
	if err := yaml.Unmarshal(readRegistryPrune(t), &doc); err != nil {
		t.Fatalf("%s is not a YAML object: %v", registryPruneFile, err)
	}
	if !doc.Spec.Suspend {
		t.Fatalf("%s spec.suspend is false, want true: the overseer switches it on after the dry run", registryPruneFile)
	}
}
