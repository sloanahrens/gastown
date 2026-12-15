package cmd

import k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"

// liveMountedSecrets lists the optional Secret mounts whose volumes the daemon
// pod holds, by the mount names the render uses, in the render's order. The
// list is never nil, and given is always true so a replay never probes the host.
func liveMountedSecrets(obj map[string]any) ([]string, bool, error) {
	listed := []string{}
	for _, m := range [...]struct{ mount, volume string }{
		{secretMountHMConfig, k8sdaemon.HMConfigSecretName},
		{secretMountDeepSeek, k8sdaemon.DeepSeekBalanceSecretName},
		{secretMountCloudCheck, k8sdaemon.CloudCheckKeySecretName},
		{secretMountSMTPPassword, k8sdaemon.SMTPSecretName},
	} {
		_, present, err := liveVolume(obj, m.volume)
		if err != nil {
			return nil, false, err
		}
		if present {
			listed = append(listed, m.mount)
		}
	}
	return listed, true, nil
}
