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

// liveGateway reads the bd gateway Deployment's flags from obj, decoded as
// kubectl -o json answers it; a nil object is a render with no gateway, so it
// records no flags. The daemon URL stays empty here.
func liveGateway(obj map[string]any) (liveGatewayFlags, error) {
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
	return liveGatewayFlags{
		bdGatewayReplicas:      replicas,
		bdGatewayCPURequest:    cpu,
		bdGatewayMaxConcurrent: maxConcurrent,
		bdGatewayTokenSecret:   tokenSecret,
	}, nil
}
