package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveBdGatewayTokenSecretVolume is the volume that mounts the gateway's token
// Secret. The volume named bd-gateway-tokens beside it is the emptyDir the init
// container fills.
const liveBdGatewayTokenSecretVolume = "bd-gateway-token-secret" //nolint:gosec // a volume name, not a credential

// liveBdGatewayTokensVolume is the volume that holds the token Secret in the
// older chart layout (gt-2zfxxx). The current chart names it the emptyDir instead.
const liveBdGatewayTokensVolume = "bd-gateway-tokens" //nolint:gosec // a volume name, not a credential

// liveGatewayTokenSecret is the live gateway's token Secret name, empty when it
// is defaultBdGatewayTokenSecret. An absent volume or one with no secretName is
// an error, since the live render needs it. Only when bd-gateway-token-secret is
// absent does it read the older layout (gt-2zfxxx): the bd-gateway-tokens volume,
// and only when that volume has a secretName. A bd-gateway-tokens emptyDir is
// refused, so it is never taken for a Secret.
func liveGatewayTokenSecret(obj map[string]any) (string, error) {
	volume, present, err := liveVolume(obj, liveBdGatewayTokenSecretVolume)
	if err != nil {
		return "", err
	}
	if !present {
		volume, present, err = liveVolume(obj, liveBdGatewayTokensVolume)
		if err != nil {
			return "", err
		}
		if !present || liveSecretName(volume) == "" {
			return "", fmt.Errorf("the live object has no %q volume, so the gateway token Secret is not read", liveBdGatewayTokenSecretVolume)
		}
	}
	name := liveSecretName(volume)
	if name == "" {
		return "", fmt.Errorf("the %q volume has no secretName, so the gateway token Secret is not read", liveBdGatewayTokenSecretVolume)
	}
	if name == defaultBdGatewayTokenSecret {
		return "", nil
	}
	return name, nil
}

// liveSecretName is the secretName of a volume's secret source, empty when the
// volume has no secret source or the source names no Secret.
func liveSecretName(volume map[string]any) string {
	secret, _ := volume["secret"].(map[string]any)
	name, _ := secret["secretName"].(string)
	return name
}

// liveDaemonGatewayURL is the daemon container's BD_GATEWAY_URL, empty when it
// is inClusterBdGatewayURL(namespace) or absent (the live cluster today). A
// missing object or container, an env that is not a list, an entry that is not
// an object and an entry with no plain value are errors.
func liveDaemonGatewayURL(daemonObj map[string]any, namespace string) (string, error) {
	if daemonObj == nil {
		return "", fmt.Errorf("the live daemon object is missing, so %s is not read", k8sdaemon.BdGatewayURLEnv)
	}
	container, err := liveContainer(daemonObj, liveDaemonContainer, false)
	if err != nil {
		return "", err
	}
	if container == nil {
		return "", fmt.Errorf("the live daemon object has no %q container, so %s is not read", liveDaemonContainer, k8sdaemon.BdGatewayURLEnv)
	}
	var url string
	raw, present := container["env"]
	if present && raw != nil {
		env, ok := raw.([]any)
		if !ok {
			return "", fmt.Errorf("the daemon container's env is not a list")
		}
		for index, item := range env {
			entry, ok := item.(map[string]any)
			if !ok {
				return "", fmt.Errorf("the daemon container's env[%d] is not an object", index)
			}
			if entry["name"] != k8sdaemon.BdGatewayURLEnv {
				continue
			}
			// Compared below and never written to an error: a Deployment env can
			// hold a credential.
			if url, ok = entry["value"].(string); !ok {
				return "", fmt.Errorf("the daemon container's %s entry has no plain value", k8sdaemon.BdGatewayURLEnv)
			}
		}
	}
	if url == inClusterBdGatewayURL(namespace) {
		url = ""
	}
	return url, nil
}
