package cmd

import "errors"

// liveDaemonContainer is the daemon container's name in a decoded Deployment.
const liveDaemonContainer = "daemon"

// liveSizes is the daemon container's share as its live Deployment records it.
// cpuRequest is empty when the request equals cpu, the value --cpu-request
// leaves empty. hostGateway is the ip of the host.docker.internal host alias,
// and forgeHost the value after --forge-host in the container's args.
type liveSizes struct {
	cpu, cpuRequest, memory string
	hostGateway, forgeHost  string
}

// liveDaemonSizes reads the daemon container's cpu limit, cpu request, memory
// limit, host gateway and forge host from a decoded Deployment. A missing cpu,
// memory, host gateway or forge host is an error naming the flag it would have
// filled, since a live render needs all four.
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
	hostGateway, ok, err := liveHostAliasIP(obj, "host.docker.internal")
	if err != nil {
		return liveSizes{}, err
	}
	if !ok || hostGateway == "" {
		return liveSizes{}, errors.New("no hostAliases entry gives host.docker.internal an ip, so --host-gateway has no live value")
	}
	forgeHost, ok, err := liveArgAfter(container, "--forge-host")
	if err != nil {
		return liveSizes{}, err
	}
	if !ok || forgeHost == "" {
		return liveSizes{}, errors.New("the daemon container has no --forge-host value, so --forge-host has no live value")
	}
	return liveSizes{cpu: cpu, cpuRequest: cpuRequest, memory: memory, hostGateway: hostGateway, forgeHost: forgeHost}, nil
}
