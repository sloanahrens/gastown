package cmd

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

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
// not args. Only the flag-and-value pair the render writes is accepted; the
// "=" form, a duplicate flag, and a non-string or negative value are refused
// rather than read as absent, so a malformed command is never a live value.
func liveGatewayMaxConcurrent(container map[string]any) (int, error) {
	raw, present := container["command"]
	if !present || raw == nil {
		return 0, nil
	}
	command, ok := raw.([]any)
	if !ok {
		return 0, fmt.Errorf("the %q container's command is not a list, so the max-concurrent flag is not read", k8sdaemon.BdGatewayName)
	}
	args := make([]string, len(command))
	for index, rawArg := range command {
		arg, ok := rawArg.(string)
		if !ok {
			return 0, fmt.Errorf("the %q container's command[%d] is not a string", k8sdaemon.BdGatewayName, index)
		}
		args[index] = arg
	}
	flagAt := -1
	for index, arg := range args {
		if strings.HasPrefix(arg, "--max-concurrent=") {
			return 0, fmt.Errorf("the %q container's command writes --max-concurrent in one entry; the flag and its value are two", k8sdaemon.BdGatewayName)
		}
		if arg != "--max-concurrent" {
			continue
		}
		if flagAt >= 0 {
			return 0, fmt.Errorf("the %q container's command carries --max-concurrent more than once", k8sdaemon.BdGatewayName)
		}
		flagAt = index
	}
	if flagAt < 0 {
		return 0, nil
	}
	if flagAt+1 == len(args) {
		return 0, fmt.Errorf("the %q container's command has no value after --max-concurrent", k8sdaemon.BdGatewayName)
	}
	number, err := strconv.Atoi(args[flagAt+1])
	if err != nil {
		return 0, fmt.Errorf("the %q container's --max-concurrent value is not a whole number", k8sdaemon.BdGatewayName)
	}
	if number < 0 {
		return 0, fmt.Errorf("the %q container's --max-concurrent value is negative, so the gateway flags are not read", k8sdaemon.BdGatewayName)
	}
	return number, nil
}
