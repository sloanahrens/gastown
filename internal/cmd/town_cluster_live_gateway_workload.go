package cmd

import (
	"errors"
	"fmt"
	"strconv"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveGatewayReplicas is the gateway Deployment's spec.replicas. A count that is
// not a whole number of pods, or is above the most a render runs, is refused, so
// a record the render would refuse is never written.
func liveGatewayReplicas(obj map[string]any) (int, error) {
	spec, _ := obj["spec"].(map[string]any)
	replicas, ok := spec["replicas"].(float64)
	if !ok || replicas < 0 || replicas != float64(int(replicas)) {
		return 0, errors.New("the gateway Deployment's spec.replicas is not a whole pod count, so the gateway flags are not read")
	}
	if replicas > float64(k8sdaemon.BdGatewayMaxReplicas) {
		return 0, fmt.Errorf("the gateway Deployment's spec.replicas is above the %d a render runs, so the gateway flags are not read", k8sdaemon.BdGatewayMaxReplicas)
	}
	return int(replicas), nil
}

// liveGatewayMaxConcurrent is the whole number after --max-concurrent in the
// gateway container's command, and 0 when the flag is absent: a one-pod render
// with no total leaves the flag off rather than repeat the gateway's default, so
// absence is a live value rather than an unread one. The value is in command,
// not args.
func liveGatewayMaxConcurrent(container map[string]any) (int, error) {
	raw, present := container["command"]
	if !present || raw == nil {
		return 0, nil
	}
	command, ok := raw.([]any)
	if !ok {
		return 0, fmt.Errorf("the %q container's command is not a list, so the max-concurrent flag is not read", k8sdaemon.BdGatewayName)
	}
	for index, rawArg := range command {
		arg, ok := rawArg.(string)
		if !ok {
			return 0, fmt.Errorf("the %q container's command[%d] is not a string", k8sdaemon.BdGatewayName, index)
		}
		if arg != "--max-concurrent" {
			continue
		}
		if index+1 == len(command) {
			return 0, fmt.Errorf("the %q container's command has no value after --max-concurrent", k8sdaemon.BdGatewayName)
		}
		value, ok := command[index+1].(string)
		if !ok {
			return 0, fmt.Errorf("the %q container's command[%d] is not a string", k8sdaemon.BdGatewayName, index+1)
		}
		number, err := strconv.Atoi(value)
		if err != nil {
			return 0, fmt.Errorf("the %q container's --max-concurrent value is not a whole number", k8sdaemon.BdGatewayName)
		}
		return number, nil
	}
	return 0, nil
}
