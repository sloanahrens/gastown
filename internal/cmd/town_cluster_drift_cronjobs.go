package cmd

import (
	"fmt"
	"maps"
	"slices"
)

// pruneKeepDigestArgsPath is the registry prune container's args list in a
// hand-applied CronJob. Its element after --keep-digest is the live digest a
// roll writes, where the manifest holds a placeholder, so only that element is
// not compared (gt-wattsi).
const pruneKeepDigestArgsPath = "spec.jobTemplate.spec.template.spec.containers[name=" + registryPruneContainer + "].args"

// keepDigestArgIgnored reports whether entry i of the rendered args list at path
// is the value after --keep-digest in the registry prune CronJob (gt-wattsi).
func keepDigestArgIgnored(path string, rendered []any, i int) bool {
	return path == pruneKeepDigestArgsPath && i > 0 && rendered[i-1] == pruneKeepDigestFlag
}

// cronJobDriftTargetsFrom builds each hand-applied CronJob target from its whole
// embedded document, whose container images the compare skips, except the
// registry prune arg after --keep-digest that a roll writes (gt-bx9c02, gt-wattsi).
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
		_, scheduleOK := spec["schedule"].(string)
		_, suspendOK := spec["suspend"].(bool)
		if d.kind != "CronJob" || d.namespace == "" || !scheduleOK || !suspendOK {
			return nil, fmt.Errorf("%s does not hold one namespaced CronJob with spec.schedule and spec.suspend", file)
		}
		targets = append(targets, driftTarget{kind: d.kind, resource: "cronjob/" + d.name, namespace: d.namespace, absentIsDrift: true, object: d.body})
	}
	return targets, nil
}
