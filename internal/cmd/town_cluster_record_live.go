package cmd

import (
	"context"
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	k8speopleeater "github.com/steveyegge/gastown/deploy/k8s/peopleeater"
)

// liveObjects is the six objects a live render's flags come from; a nil map is
// an object the cluster does not hold.
type liveObjects struct {
	daemon, dashboard, tracker, gateway, backup, peopleEater map[string]any
}

// readLiveObjects reads the daemon's, dashboard's, trackerd's, bd gateway's and
// people-eater's Deployments and the tracker backup CronJob through
// readLiveObject. The dashboard, trackerd, people-eater and CronJob may be
// absent; the daemon and gateway are required, since a live render without
// either would record flags for a cluster the host does not run. A read that
// fails returns no objects.
func readLiveObjects(ctx context.Context, d clusterDriftDeps, namespace string) (liveObjects, error) {
	var live liveObjects
	for _, read := range []struct {
		resource string
		required bool
		into     *map[string]any
	}{
		{"deployment/" + k8sdaemon.Name, true, &live.daemon},
		{"deployment/" + k8sdaemon.DashboardName, false, &live.dashboard},
		{"deployment/" + k8sdaemon.TrackerName, false, &live.tracker},
		{"deployment/" + k8sdaemon.BdGatewayName, true, &live.gateway},
		{"cronjob/" + k8sdaemon.TrackerBackupName, false, &live.backup},
		{"deployment/" + k8speopleeater.Name, false, &live.peopleEater},
	} {
		object, absent, err := readLiveObject(ctx, d, read.resource, namespace, false)
		if err != nil {
			return liveObjects{}, err
		}
		if absent {
			if read.required {
				return liveObjects{}, fmt.Errorf("the cluster does not hold the %s, so the live render flags were not read", read.resource)
			}
			continue
		}
		*read.into = object
	}
	return live, nil
}
