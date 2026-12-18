package cmd

import (
	"fmt"
	"strconv"
	"strings"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveGatewayFlags is the bd gateway Deployment's recorded flags: its replica
// count, its CPU request, memory request, memory limit and GOMEMLIMIT (each
// empty when the container sets none), its max-concurrent total and heap-profile
// bytes (0 when the flag is absent), its token Secret (empty for the default), its
// Dolt credential Secret (empty when it mounts none), its tracker token Secret
// (empty when it mounts none), and the daemon's gateway URL, which the daemon half
// of liveGateway fills.
type liveGatewayFlags struct {
	bdGatewayReplicas             int
	bdGatewayCPURequest           string
	bdGatewayMemoryRequest        string
	bdGatewayMemoryLimit          string
	bdGatewayGoMemLimit           string
	bdGatewayMaxConcurrent        int
	bdGatewayHeapProfileBytes     int
	bdGatewayTokenSecret          string
	bdGatewayDoltCredentialSecret string
	bdGatewayTrackerTokenSecret   string
	daemonBdGatewayURL            string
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
	// Read before --max-concurrent: that read would refuse the shapes both share
	// first, so the heap refusals would never reach the record.
	heapProfileBytes, err := liveGatewayHeapProfileBytes(container)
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
	doltCredentialSecret, err := liveGatewayDoltCredentialSecret(obj)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	trackerTokenSecret, err := liveGatewayTrackerTokenSecret(obj)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	// An absent request or limit reads as "", so the presence flag is not needed.
	cpu, _ := liveResource(container, "requests", "cpu")
	memoryRequest, _ := liveResource(container, "requests", "memory")
	memoryLimit, _ := liveResource(container, "limits", "memory")
	goMemLimit := liveGatewayGoMemLimit(container)
	daemonURL, err := liveDaemonGatewayURL(daemonObj, namespace)
	if err != nil {
		return liveGatewayFlags{}, err
	}
	return liveGatewayFlags{
		bdGatewayReplicas:             replicas,
		bdGatewayCPURequest:           cpu,
		bdGatewayMemoryRequest:        memoryRequest,
		bdGatewayMemoryLimit:          memoryLimit,
		bdGatewayGoMemLimit:           goMemLimit,
		bdGatewayMaxConcurrent:        maxConcurrent,
		bdGatewayHeapProfileBytes:     heapProfileBytes,
		bdGatewayTokenSecret:          tokenSecret,
		bdGatewayDoltCredentialSecret: doltCredentialSecret,
		bdGatewayTrackerTokenSecret:   trackerTokenSecret,
		daemonBdGatewayURL:            daemonURL,
	}, nil
}

// liveGatewayGoMemLimit is the gateway container's GOMEMLIMIT env value, empty
// when no entry has a string value. It refuses nothing: the render's validation
// decides whether the value is a valid record.
func liveGatewayGoMemLimit(container map[string]any) string {
	env, _ := container["env"].([]any)
	for _, item := range env {
		if entry, ok := item.(map[string]any); ok && entry["name"] == "GOMEMLIMIT" {
			value, _ := entry["value"].(string)
			return value
		}
	}
	return ""
}

// liveGatewayDoltCredentialSecret is the Dolt credential Secret the live gateway
// mounts, read from the name of its bd-gateway-dolt-credential-secret volume and
// never from a value. An absent volume answers "". A volume of that name with no
// secretName is an error, since the render would unmount the credential it cannot name.
func liveGatewayDoltCredentialSecret(obj map[string]any) (string, error) {
	volume, present, err := liveVolume(obj, k8sdaemon.BdGatewayDoltCredentialSecretVolume)
	if err != nil {
		return "", err
	}
	if !present {
		return "", nil
	}
	name := liveSecretName(volume)
	if name == "" {
		return "", fmt.Errorf("the %q volume has no secretName, so the gateway Dolt credential Secret is not read", k8sdaemon.BdGatewayDoltCredentialSecretVolume)
	}
	return name, nil
}

// liveGatewayTrackerTokenSecret is the tracker token Secret the live gateway
// mounts, read from the name of its bd-gateway-tracker-token-secret volume and
// never from a value. An absent volume answers "". A volume of that name with no
// secretName is an error, since the render would drop a tracker token it cannot name.
func liveGatewayTrackerTokenSecret(obj map[string]any) (string, error) {
	volume, present, err := liveVolume(obj, k8sdaemon.BdGatewayTrackerTokenSecretVolume)
	if err != nil {
		return "", err
	}
	if !present {
		return "", nil
	}
	name := liveSecretName(volume)
	if name == "" {
		return "", fmt.Errorf("the %q volume has no secretName, so the gateway tracker token Secret is not read", k8sdaemon.BdGatewayTrackerTokenSecretVolume)
	}
	return name, nil
}

// liveGatewayHeapProfileBytes is the whole number after --heap-profile-bytes in
// the bdgw container's command, and 0 when the flag is absent. It refuses a
// malformed command rather than reading it as absent or as a value: a command
// that is not a list, a non-string entry, the "=" form, a duplicate flag, a
// flag with no value, and a value that is not a whole number or is negative.
func liveGatewayHeapProfileBytes(container map[string]any) (int, error) {
	raw, present := container["command"]
	if !present || raw == nil {
		return 0, nil
	}
	command, ok := raw.([]any)
	if !ok {
		return 0, fmt.Errorf("the %q container's command is not a list, so the heap-profile flag is not read", k8sdaemon.BdGatewayName)
	}
	flagAt := -1
	for index, rawArg := range command {
		arg, ok := rawArg.(string)
		switch {
		case !ok:
			return 0, fmt.Errorf("the %q container's command[%d] is not a string", k8sdaemon.BdGatewayName, index)
		case strings.HasPrefix(arg, "--heap-profile-bytes="):
			return 0, fmt.Errorf("the %q container's command writes --heap-profile-bytes in one entry; the flag and its value are two", k8sdaemon.BdGatewayName)
		case arg == "--heap-profile-bytes" && flagAt >= 0:
			return 0, fmt.Errorf("the %q container's command carries --heap-profile-bytes more than once", k8sdaemon.BdGatewayName)
		case arg == "--heap-profile-bytes":
			flagAt = index
		}
	}
	if flagAt < 0 {
		return 0, nil
	}
	if flagAt+1 == len(command) {
		return 0, fmt.Errorf("the %q container's command has no value after --heap-profile-bytes", k8sdaemon.BdGatewayName)
	}
	value, _ := command[flagAt+1].(string)
	number, err := strconv.Atoi(value)
	if err != nil || number < 0 {
		return 0, fmt.Errorf("the %q container's --heap-profile-bytes value is not a whole number, or is negative, so the gateway flags are not read", k8sdaemon.BdGatewayName)
	}
	return number, nil
}
