package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveTrackerFlags is trackerd's and its dump CronJob's recorded flags.
type liveTrackerFlags struct {
	tracker            bool
	trackerDSNSecret   string
	trackerBackup      bool
	trackerBackupImage string
}

// liveTracker reads trackerd's flags from deploy and the dump CronJob's from
// backup, decoded as kubectl -o json answers them; a nil deploy is no tracker,
// and a backup beside no trackerd is refused rather than dropped. Piece 9 calls it.
func liveTracker(deploy, backup map[string]any) (liveTrackerFlags, error) {
	if deploy == nil {
		if backup != nil {
			return liveTrackerFlags{}, fmt.Errorf("a %s CronJob is live with no %s Deployment", k8sdaemon.TrackerBackupName, k8sdaemon.TrackerName)
		}
		return liveTrackerFlags{}, nil
	}
	container, err := liveContainer(deploy, k8sdaemon.TrackerName, false)
	if err != nil {
		return liveTrackerFlags{}, err
	}
	if container == nil {
		return liveTrackerFlags{}, fmt.Errorf("the live object has no %q container", k8sdaemon.TrackerName)
	}
	secret, err := liveTrackerDSNSecret(container)
	if err != nil {
		return liveTrackerFlags{}, err
	}
	flags := liveTrackerFlags{tracker: true, trackerDSNSecret: secret}
	if backup == nil {
		return flags, nil
	}
	// A CronJob nests its pod spec under jobTemplate, one level deeper than a
	// Deployment, so liveContainer reads it from that object.
	spec, _ := backup["spec"].(map[string]any)
	job, _ := spec["jobTemplate"].(map[string]any)
	container, err = liveContainer(job, k8sdaemon.TrackerBackupDumpContainer, false)
	if err != nil {
		return liveTrackerFlags{}, err
	}
	image, ok := container["image"].(string)
	if !ok || image == "" {
		return liveTrackerFlags{}, fmt.Errorf("the backup CronJob has no %q container image", k8sdaemon.TrackerBackupDumpContainer)
	}
	flags.trackerBackup, flags.trackerBackupImage = true, image
	return flags, nil
}

// liveTrackerDSNSecret is the name on the trackerd container's TRACKER_DSN
// secretKeyRef; the key and every value stay unread.
func liveTrackerDSNSecret(container map[string]any) (string, error) {
	env, _ := container["env"].([]any)
	for _, item := range env {
		entry, ok := item.(map[string]any)
		if !ok {
			return "", fmt.Errorf("the %q container's env holds an entry that is not an object", k8sdaemon.TrackerName)
		}
		if entry["name"] != k8sdaemon.TrackerDSNEnv {
			continue
		}
		source, _ := entry["valueFrom"].(map[string]any)
		ref, _ := source["secretKeyRef"].(map[string]any)
		name, ok := ref["name"].(string)
		if !ok || name == "" {
			return "", fmt.Errorf("the %q container's %s entry has no secretKeyRef name", k8sdaemon.TrackerName, k8sdaemon.TrackerDSNEnv)
		}
		return name, nil
	}
	return "", fmt.Errorf("the %q container has no %s entry", k8sdaemon.TrackerName, k8sdaemon.TrackerDSNEnv)
}
