package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveGatewayFlags is the bd gateway Deployment's recorded flags: its replica
// count, its CPU request (empty when it has none), its max-concurrent total (0
// when the flag is absent), its token Secret (empty for the default), and the
// daemon's gateway URL, which the daemon half of liveGateway fills.
type liveGatewayFlags struct {
	bdGatewayReplicas      int
	bdGatewayCPURequest    string
	bdGatewayMaxConcurrent int
	bdGatewayTokenSecret   string
	daemonBdGatewayURL     string
}

// liveGateway reads the bd gateway Deployment's flags from the decoded obj and the
// daemon's gateway URL from daemonObj. A nil gateway records no flags and reads no daemon.
func liveGateway(obj, daemonObj map[string]any, namespace string) (liveGatewayFlags, error) {
	if obj == nil {
		return liveGatewayFlags{}, nil
	}
	container, err := liveContainer(obj, k8sdaemon.BdGatewayName, false)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	if container == nil {
		return liveGatewayFlags{}, fmt.Errorf("the live object has no %q container, so the gateway flags are not read", k8sdaemon.BdGatewayName)
	}
	replicas, err := liveGatewayReplicas(obj)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	maxConcurrent, err := liveGatewayMaxConcurrent(container)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	tokenSecret, err := liveGatewayTokenSecret(obj)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	// An absent request reads as "", so the presence flag is not needed.
	cpu, _ := liveResource(container, "requests", "cpu")
	daemonURL, err := liveDaemonGatewayURL(daemonObj, namespace)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	return liveGatewayFlags{
		bdGatewayReplicas:      replicas,
		bdGatewayCPURequest:    cpu,
		bdGatewayMaxConcurrent: maxConcurrent,
		bdGatewayTokenSecret:   tokenSecret,
		daemonBdGatewayURL:     daemonURL,
	}, nil
}
