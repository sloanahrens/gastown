package cmd

// liveFlagsFromObjects turns the decoded live objects into the render flags:
// each object reader on main reads its object, and the parts they answer are
// assembled into flags. A nil dashboard, tracker, backup or people-eater object
// is read as absent by its reader, so it records false or "". Any reader's
// refusal is returned with the zero flags, since a record built from part of
// the cluster would replay a render the host does not run.
func liveFlagsFromObjects(objs liveObjects, namespace string, getenv func(string) string, home func() (string, error)) (clusterRenderFlags, error) {
	var parts liveParts
	var err error
	if parts.sizes, err = liveDaemonSizes(objs.daemon); err != nil {
		return clusterRenderFlags{}, err
	}
	if parts.dashboard, err = liveDashboard(objs.dashboard, namespace); err != nil {
		return clusterRenderFlags{}, err
	}
	if parts.hostPaths, err = liveDaemonHostPaths(objs.daemon); err != nil {
		return clusterRenderFlags{}, err
	}
	if parts.relays, err = liveDaemonRelays(objs.daemon); err != nil {
		return clusterRenderFlags{}, err
	}
	if parts.tracker, err = liveTracker(objs.tracker, objs.backup); err != nil {
		return clusterRenderFlags{}, err
	}
	// --no-daemon-tracker-url applies only while trackerd renders, so the daemon
	// env is read only then, and its reader's refusal is returned unchanged. The
	// daemon's token Secret rides on TRACKER_URL, so it is read only then too.
	if parts.tracker.tracker {
		present, err := liveDaemonTrackerURL(objs.daemon)
		if err != nil {
			return clusterRenderFlags{}, err
		}
		parts.tracker.noDaemonURL = !present
		if parts.daemonTrackerTokenSecret, err = liveDaemonTrackerTokenSecret(objs.daemon); err != nil {
			return clusterRenderFlags{}, err
		}
	}
	if parts.mountedSecrets, parts.mountedSecretsGiven, err = liveMountedSecrets(objs.daemon); err != nil {
		return clusterRenderFlags{}, err
	}
	// liveGateway reads the daemon object too, for the daemon's gateway URL.
	if parts.gateway, err = liveGateway(objs.gateway, objs.daemon, namespace); err != nil {
		return clusterRenderFlags{}, err
	}
	if parts.peopleEaterImage, err = livePeopleEaterImage(objs.peopleEater); err != nil {
		return clusterRenderFlags{}, err
	}
	return assembleLiveFlags(parts, getenv, home)
}
