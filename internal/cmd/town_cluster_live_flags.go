package cmd

// liveParts is what pieces 2 to 8 read from the live Deployments, joined by
// assembleLiveFlags.
type liveParts struct {
	tracker             liveTrackerFlags
	dashboard           liveDashboardFlags
	sizes               liveSizes
	hostPaths           liveHostPaths
	relays              liveRelays
	mountedSecrets      []string
	mountedSecretsGiven bool
	gateway             liveGatewayFlags
}

// assembleLiveFlags joins parts into the render's flags. The flags no Deployment
// holds are fixed here, each with the reason it cannot be read; the XDG config
// directories come from the host through getenv and home, as the render reads them.
func assembleLiveFlags(parts liveParts, getenv func(string) string, home func() (string, error)) (clusterRenderFlags, error) {
	configDir, err := xdgConfigSubdir("gt", getenv, home)
	if err != nil {
		return clusterRenderFlags{}, err
	}
	openShellConfigDir, err := xdgConfigSubdir("openshell", getenv, home)
	if err != nil {
		return clusterRenderFlags{}, err
	}
	return clusterRenderFlags{
		// Fixed: the operator's acknowledgement that a live pod owns the town. No Deployment records it.
		confirmStopped: true,
		// Fixed: the operator's statement that the live gateway Service exists. No Deployment records it.
		bdGatewayServicePolicyApplied: true,
		// Fixed: empty so the render applies its default namespace, gt. No Deployment records a namespace.
		namespace: "",
		// Fixed: a live render has no local paths, no rehearsal, no static set and no helper, and no Deployment records them.
		rehearsal: false, includeStatic: false, withHelper: false, dir: "", out: "",
		// Fixed: the control cluster, the only one a live Deployment is read from.
		cluster:                 clusterControl,
		configDir:               configDir,
		openShellConfigDir:      openShellConfigDir,
		tracker:                 parts.tracker.tracker,
		trackerDSNSecret:        parts.tracker.trackerDSNSecret,
		trackerBackup:           parts.tracker.trackerBackup,
		trackerBackupImage:      parts.tracker.trackerBackupImage,
		dashboard:               parts.dashboard.dashboard,
		dashboardCPURequest:     parts.dashboard.dashboardCPURequest,
		bdGatewayURL:            parts.dashboard.bdGatewayURL,
		cpu:                     parts.sizes.cpu,
		cpuRequest:              parts.sizes.cpuRequest,
		memory:                  parts.sizes.memory,
		hostGateway:             parts.sizes.hostGateway,
		forgeHost:               parts.sizes.forgeHost,
		doltBackupHostPath:      parts.hostPaths.doltBackup,
		townStateBackupHostPath: parts.hostPaths.townStateBackup,
		cloudReportsHostPath:    parts.hostPaths.cloudReports,
		cloudReleasesHostPath:   parts.hostPaths.cloudReleases,
		proxyImage:              parts.relays.proxyImage,
		gatewayProxyCPU:         parts.relays.gatewayProxyCPU,
		registryProxyCPU:        parts.relays.registryProxyCPU,
		polecatImage:            parts.relays.polecatImage,
		mountedSecrets:          parts.mountedSecrets,
		mountedSecretsGiven:     parts.mountedSecretsGiven,
		bdGatewayReplicas:       parts.gateway.bdGatewayReplicas,
		bdGatewayCPURequest:     parts.gateway.bdGatewayCPURequest,
		bdGatewayMaxConcurrent:  parts.gateway.bdGatewayMaxConcurrent,
		bdGatewayTokenSecret:    parts.gateway.bdGatewayTokenSecret,
		daemonBdGatewayURL:      parts.gateway.daemonBdGatewayURL,
		daemonBdGatewayURLSet:   parts.gateway.daemonBdGatewayURL != "",
	}, nil
}
