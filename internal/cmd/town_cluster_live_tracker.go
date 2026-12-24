package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveTrackerFlags is trackerd's and its dump CronJob's recorded flags.
type liveTrackerFlags struct {
	tracker               bool
	trackerDSNSecret      string
	trackerBackup         bool
	trackerBackupImage    string
	trackerBackupHostPath string
	// noDaemonURL records that the daemon's env has no TRACKER_URL while
	// trackerd renders; liveFlagsFromObjects sets it from liveDaemonTrackerURL.
	noDaemonURL bool
}

// liveTracker reads trackerd's flags from deploy and the dump CronJob's from
// backup, each decoded as kubectl -o json answers it. A nil deploy answers the
// zero flags; a backup with no trackerd, a TRACKER_DSN entry with no
// secretKeyRef name, a dump container with no image, and a hostPath dump
// volume with no path are refused.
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
	// A CronJob's pod spec sits at spec.jobTemplate.spec.template.spec, two
	// objects deeper than a Deployment's spec.template.spec; liveContainer reads
	// it from the jobTemplate object.
	spec, _ := backup["spec"].(map[string]any)
	job, _ := spec["jobTemplate"].(map[string]any)
	container, err = liveContainer(job, k8sdaemon.TrackerBackupDumpContainer, false)
	if err != nil {
		return liveTrackerFlags{}, err
	}
	if container == nil {
		return liveTrackerFlags{}, fmt.Errorf("the backup CronJob has no %q container, so the dump image is not read", k8sdaemon.TrackerBackupDumpContainer)
	}
	image, ok := container["image"].(string)
	if !ok || image == "" {
		return liveTrackerFlags{}, fmt.Errorf("the backup CronJob has no %q container image", k8sdaemon.TrackerBackupDumpContainer)
	}
	hostPath, err := liveTrackerBackupHostPath(job)
	if err != nil {
		return liveTrackerFlags{}, err
	}
	flags.trackerBackup, flags.trackerBackupImage, flags.trackerBackupHostPath = true, image, hostPath
	return flags, nil
}

// liveTrackerBackupHostPath is the dump CronJob's hostPath path for the claim's
// volume name, empty when the volume is absent or a claim, and refused when a
// hostPath volume has no path.
func liveTrackerBackupHostPath(job map[string]any) (string, error) {
	volume, present, err := liveVolume(job, k8sdaemon.TrackerBackupClaim)
	if err != nil || !present {
		return "", err
	}
	raw, isHostPath := volume["hostPath"]
	if !isHostPath {
		return "", nil
	}
	hostPath, _ := raw.(map[string]any)
	path, ok := hostPath["path"].(string)
	if !ok || path == "" {
		return "", fmt.Errorf("the %q volume is a hostPath volume with no path, so the dump path is not read", k8sdaemon.TrackerBackupClaim)
	}
	return path, nil
}

// liveTrackerDSNSecret is the name on the trackerd container's TRACKER_DSN
// secretKeyRef; the key and every value stay unread, and two entries of that
// name are refused rather than resolved to the first.
func liveTrackerDSNSecret(container map[string]any) (string, error) {
	raw, present := container["env"]
	if !present || raw == nil {
		return "", fmt.Errorf("the %q container has no %s entry", k8sdaemon.TrackerName, k8sdaemon.TrackerDSNEnv)
	}
	env, ok := raw.([]any)
	if !ok {
		return "", fmt.Errorf("the %q container's env is not a list", k8sdaemon.TrackerName)
	}
	var entry map[string]any
	for _, item := range env {
		each, ok := item.(map[string]any)
		if !ok {
			return "", fmt.Errorf("the %q container's env holds an entry that is not an object", k8sdaemon.TrackerName)
		}
		if each["name"] != k8sdaemon.TrackerDSNEnv {
			continue
		}
		if entry != nil {
			return "", fmt.Errorf("the %q container names %s twice, so the live entry is not read", k8sdaemon.TrackerName, k8sdaemon.TrackerDSNEnv)
		}
		entry = each
	}
	if entry == nil {
		return "", fmt.Errorf("the %q container has no %s entry", k8sdaemon.TrackerName, k8sdaemon.TrackerDSNEnv)
	}
	source, _ := entry["valueFrom"].(map[string]any)
	ref, _ := source["secretKeyRef"].(map[string]any)
	name, ok := ref["name"].(string)
	if !ok || name == "" {
		return "", fmt.Errorf("the %q container's %s entry has no secretKeyRef name", k8sdaemon.TrackerName, k8sdaemon.TrackerDSNEnv)
	}
	return name, nil
}

// liveDaemonTrackerTokenSecretVolume is the volume that mounts the daemon's tracker
// token Secret. The render names it daemon-tracker-token-secret; the emptyDir
// beside it is the copy the init container fills.
const liveDaemonTrackerTokenSecretVolume = "daemon-tracker-token-secret" //nolint:gosec // a volume name, not a credential

// liveDaemonTrackerTokenSecret is the daemon's tracker token Secret, read from the
// name of its daemon-tracker-token-secret volume and never from a value. An absent
// volume answers "". A volume of that name with no secretName is an error, since
// the render would drop a tracker token it cannot name.
func liveDaemonTrackerTokenSecret(daemon map[string]any) (string, error) {
	volume, present, err := liveVolume(daemon, liveDaemonTrackerTokenSecretVolume)
	if err != nil {
		return "", err
	}
	if !present {
		return "", nil
	}
	name := liveSecretName(volume)
	if name == "" {
		return "", fmt.Errorf("the %q volume has no secretName, so the daemon tracker token Secret is not read", liveDaemonTrackerTokenSecretVolume)
	}
	return name, nil
}

// liveDaemonTrackerURL reports whether the daemon container's env holds a
// TRACKER_URL entry, which the daemon carries when the tracker is rendered; the
// entry's value is never read. A nil daemon object, a missing daemon container,
// an env that is absent or not a list, and an entry that is not an object are
// refused, so a daemon that cannot be read never reads as lacking TRACKER_URL.
func liveDaemonTrackerURL(daemon map[string]any) (bool, error) {
	if daemon == nil {
		return false, fmt.Errorf("the live daemon object is missing, so %s is not read", k8sdaemon.TrackerURLEnv)
	}
	container, err := liveContainer(daemon, liveDaemonContainer, false)
	if err != nil {
		return false, err
	}
	if container == nil {
		return false, fmt.Errorf("the live daemon object has no %q container, so %s is not read", liveDaemonContainer, k8sdaemon.TrackerURLEnv)
	}
	env, ok := container["env"].([]any)
	if !ok {
		return false, fmt.Errorf("the %q container's env is absent or not a list, so %s is not read", liveDaemonContainer, k8sdaemon.TrackerURLEnv)
	}
	found := false
	for _, item := range env {
		each, ok := item.(map[string]any)
		if !ok {
			return false, fmt.Errorf("the %q container's env holds an entry that is not an object", liveDaemonContainer)
		}
		if each["name"] == k8sdaemon.TrackerURLEnv {
			found = true
		}
	}
	return found, nil
}
