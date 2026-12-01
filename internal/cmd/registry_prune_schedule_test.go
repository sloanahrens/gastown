package cmd

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// registryPruneSchedule is the prune CronJob's schedule: minute 30, clear of
// Forgejo's @midnight cleanup at 00:00 UTC, which deletes package blobs while a
// minute-0 run lists them, so that run gets HTTP 500 and parks the prune.
const registryPruneSchedule = "30 * * * *"

// checkRegistryPruneSchedule returns why schedule may not govern the prune.
func checkRegistryPruneSchedule(schedule string) error {
	if schedule != registryPruneSchedule {
		return fmt.Errorf("schedule is %q, want %q so no run starts at minute 0", schedule, registryPruneSchedule)
	}
	return nil
}

// TestRegistryPruneSchedule holds the checked-in CronJob at minute 30 and refuses a schedule whose minute is 0 (gt-hhwre3).
func TestRegistryPruneSchedule(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../deploy/k8s/registry-prune.yaml")
	if err != nil {
		t.Fatal(err)
	}
	read := func(body []byte) string {
		var doc struct {
			Spec struct {
				Schedule string `yaml:"schedule"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(body, &doc); err != nil {
			t.Fatalf("the prune CronJob is not a YAML object: %v", err)
		}
		return doc.Spec.Schedule
	}
	if err := checkRegistryPruneSchedule(read(raw)); err != nil {
		t.Fatal(err)
	}
	mutated := []byte(strings.Replace(string(raw), registryPruneSchedule, "0 * * * *", 1))
	if err := checkRegistryPruneSchedule(read(mutated)); err == nil {
		t.Fatal("a schedule at minute 0 was not refused")
	}
}
