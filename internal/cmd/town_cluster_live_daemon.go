package cmd

import "errors"

// liveDaemonContainer is the daemon container's name in a decoded Deployment.
const liveDaemonContainer = "daemon"

// liveSizes is the daemon container's share as its live Deployment records it.
// cpuRequest is empty when the request equals cpu, the value --cpu-request
// leaves empty. hostGateway and forgeHost are left empty here; the host alias
// and --forge-host reads fill them.
type liveSizes struct {
	cpu, cpuRequest, memory string
	hostGateway, forgeHost  string
}

// liveDaemonSizes reads the daemon container's cpu limit, cpu request and memory
// limit from a decoded Deployment. A missing cpu or memory limit is an error
// naming the flag it would have filled, since a live render needs both.
func liveDaemonSizes(obj map[string]any) (liveSizes, error) {
	container, err := liveContainer(obj, liveDaemonContainer, false)
	if err != nil {
		return liveSizes{}, err
	}
	cpu, ok := liveResource(container, "limits", "cpu")
	if !ok {
		return liveSizes{}, errors.New("the daemon container has no resources.limits.cpu, so --cpu has no live value")
	}
	memory, ok := liveResource(container, "limits", "memory")
	if !ok {
		return liveSizes{}, errors.New("the daemon container has no resources.limits.memory, so --memory has no live value")
	}
	cpuRequest, _ := liveResource(container, "requests", "cpu")
	if cpuRequest == cpu {
		cpuRequest = ""
	}
	return liveSizes{cpu: cpu, cpuRequest: cpuRequest, memory: memory}, nil
}
