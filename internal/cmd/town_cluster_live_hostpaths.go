package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveHostPaths is the daemon pod's host directories; each is empty when absent.
type liveHostPaths struct {
	doltBackup, townStateBackup, cloudReports, cloudReleases string
}

// liveDaemonHostPaths reads the hostPath.path of the daemon pod's four host
// volumes; a volume that is not a hostPath volume with a path is an error
// naming it, since a record that dropped it would render a different pod.
func liveDaemonHostPaths(obj map[string]any) (liveHostPaths, error) {
	var paths liveHostPaths
	for _, v := range []struct {
		name string
		path *string
	}{
		{k8sdaemon.DoltBackupClaim, &paths.doltBackup},
		{k8sdaemon.TownStateBackupVolume, &paths.townStateBackup},
		{k8sdaemon.CloudReportsVolume, &paths.cloudReports},
		{k8sdaemon.CloudReleasesVolume, &paths.cloudReleases},
	} {
		volume, present, err := liveVolume(obj, v.name)
		if err != nil {
			return liveHostPaths{}, err
		}
		if !present {
			continue
		}
		hostPath, _ := volume["hostPath"].(map[string]any)
		path, ok := hostPath["path"].(string)
		if !ok || path == "" {
			return liveHostPaths{}, fmt.Errorf("volume %q is not a hostPath volume with a path, so it is not read", v.name)
		}
		*v.path = path
	}
	return paths, nil
}
