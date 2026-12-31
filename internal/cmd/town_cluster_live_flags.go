package cmd

import "errors"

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
	// peopleEaterImage is the people-eater container's image, empty when the cluster runs no people-eater.
	peopleEaterImage string
	// daemonTrackerTokenSecret is the daemon's tracker token Secret, empty when the daemon mounts none.
	daemonTrackerTokenSecret string
}

// liveFlagsValidateOut is the --out the assembler validates with. A live record
// carries no output directory, but validate requires --out, so a fixed
// placeholder stands in and never reaches the returned flags.
const liveFlagsValidateOut = "live-render"

// errLiveFlagsInvalid is what assembleLiveFlags returns when validate refuses the
// assembled flags. validate's text can print a value read from a live Deployment,
// so that text is never returned or wrapped.
var errLiveFlagsInvalid = errors.New("the flags read from the live Deployments do not validate")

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
	// liveGateway answers the zero value for a nil object, so a dashboard beside
	// a zero-value gateway has no gateway flags to record: replaying that record
	// would run a default gateway the live cluster never had.
	if parts.dashboard.dashboard && parts.gateway == (liveGatewayFlags{}) {
		return clusterRenderFlags{}, errors.New("the dashboard is live with no bd gateway flags: --dashboard reads bd through the gateway, so a record without its --bd-gateway-replicas and --bd-gateway-url would replay a gateway the cluster does not run")
	}
	flags := clusterRenderFlags{
		// Fixed: the operator's acknowledgement that a live pod owns the town. No Deployment records it.
		confirmStopped: true,
		// Fixed: the operator's statement that the live gateway Service exists. No Deployment records it.
		bdGatewayServicePolicyApplied: true,
		// Fixed: empty so the render applies its default namespace, gt. No Deployment records a namespace.
		namespace: "",
		// Fixed: a live render has no local paths, no rehearsal, no static set and no helper, and no Deployment records them.
		rehearsal: false, includeStatic: false, withHelper: false, dir: "", out: "",
		// Fixed: the control cluster, the only one a live Deployment is read from.
		cluster:                           clusterControl,
		configDir:                         configDir,
		openShellConfigDir:                openShellConfigDir,
		tracker:                           parts.tracker.tracker,
		trackerDSNSecret:                  parts.tracker.trackerDSNSecret,
		trackerBackup:                     parts.tracker.trackerBackup,
		trackerBackupImage:                parts.tracker.trackerBackupImage,
		trackerBackupHostPath:             parts.tracker.trackerBackupHostPath,
		noDaemonTrackerURL:                parts.tracker.noDaemonURL,
		dashboard:                         parts.dashboard.dashboard,
		dashboardCPURequest:               parts.dashboard.dashboardCPURequest,
		dashboardMemoryRequest:            parts.dashboard.dashboardMemoryRequest,
		bdGatewayURL:                      parts.dashboard.bdGatewayURL,
		cpu:                               parts.sizes.cpu,
		cpuRequest:                        parts.sizes.cpuRequest,
		memory:                            parts.sizes.memory,
		hostGateway:                       parts.sizes.hostGateway,
		forgeHost:                         parts.sizes.forgeHost,
		doltBackupHostPath:                parts.hostPaths.doltBackup,
		townStateBackupHostPath:           parts.hostPaths.townStateBackup,
		cloudReportsHostPath:              parts.hostPaths.cloudReports,
		cloudReleasesHostPath:             parts.hostPaths.cloudReleases,
		proxyImage:                        parts.relays.proxyImage,
		gatewayProxyCPU:                   parts.relays.gatewayProxyCPU,
		registryProxyCPU:                  parts.relays.registryProxyCPU,
		polecatImage:                      parts.relays.polecatImage,
		peopleEaterImage:                  parts.peopleEaterImage,
		mountedSecrets:                    parts.mountedSecrets,
		mountedSecretsGiven:               parts.mountedSecretsGiven,
		daemonTrackerTokenSecret:          parts.daemonTrackerTokenSecret,
		bdGatewayReplicas:                 parts.gateway.bdGatewayReplicas,
		bdGatewayCPURequest:               parts.gateway.bdGatewayCPURequest,
		bdGatewayMemoryRequest:            parts.gateway.bdGatewayMemoryRequest,
		bdGatewayMemoryLimit:              parts.gateway.bdGatewayMemoryLimit,
		bdGatewayGoMemLimit:               parts.gateway.bdGatewayGoMemLimit,
		bdGatewayMaxConcurrent:            parts.gateway.bdGatewayMaxConcurrent,
		bdGatewayHeapProfileBytes:         parts.gateway.bdGatewayHeapProfileBytes,
		bdGatewayChildMemoryLimit:         parts.gateway.bdGatewayChildMemoryLimit,
		bdGatewayTokenSecret:              parts.gateway.bdGatewayTokenSecret,
		bdGatewayDoltCredentialSecret:     parts.gateway.bdGatewayDoltCredentialSecret,
		bdGatewayTrackerTokenSecret:       parts.gateway.bdGatewayTrackerTokenSecret,
		bdGatewayReservedActorsSecret:     parts.gateway.bdGatewayReservedActorsSecret,
		bdGatewayDoltSQLCredentialSecret:  parts.gateway.bdGatewayDoltSQLCredentialSecret,
		bdGatewayRequireDoltSQLCredential: parts.gateway.bdGatewayRequireDoltSQLCredential,
		daemonBdGatewayURL:                parts.gateway.daemonBdGatewayURL,
		daemonBdGatewayURLSet:             parts.gateway.daemonBdGatewayURL != "",
	}
	// A record is only written when the render would accept it. validate asks for
	// --out, which the record never carries, so it is checked on a copy with the
	// placeholder and the returned flags keep it empty.
	probe := flags
	probe.out = liveFlagsValidateOut
	if probe.validate() != nil {
		return clusterRenderFlags{}, errLiveFlagsInvalid
	}
	return flags, nil
}
