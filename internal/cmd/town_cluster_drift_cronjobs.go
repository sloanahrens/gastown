package cmd

import (
	"fmt"
	"maps"
	"slices"

	"github.com/steveyegge/gastown/deploy/k8s"
)

// cronJobDriftTargetsFrom builds each hand-applied CronJob target from kind, name, namespace, spec.schedule and spec.suspend only, never the image placeholder (gt-bx9c02).
func cronJobDriftTargetsFrom(docs map[string][]byte) ([]driftTarget, error) {
	var targets []driftTarget
	for _, file := range slices.Sorted(maps.Keys(docs)) {
		parsed, err := parsePolicyFile(file, docs[file])
		if err != nil {
			return nil, err
		}
		var d staticPolicyDoc
		if len(parsed) == 1 {
			d = parsed[0]
		}
		spec, _ := d.body["spec"].(map[string]any)
		schedule, scheduleOK := spec["schedule"].(string)
		suspend, suspendOK := spec["suspend"].(bool)
		if d.kind != "CronJob" || d.namespace == "" || !scheduleOK || !suspendOK {
			return nil, fmt.Errorf("%s does not hold one namespaced CronJob with spec.schedule and spec.suspend", file)
		}
		object := map[string]any{"kind": d.kind, "metadata": map[string]any{"name": d.name, "namespace": d.namespace}, "spec": map[string]any{"schedule": schedule, "suspend": suspend}}
		targets = append(targets, driftTarget{kind: d.kind, resource: "cronjob/" + d.name, namespace: d.namespace, absentIsDrift: true, object: object})
	}
	return targets, nil
}
