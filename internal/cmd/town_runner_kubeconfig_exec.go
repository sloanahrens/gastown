package cmd

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// kubeconfigPinnedFlags name the credential, the cluster or the identity kubectl
// uses. The caller's argv may not carry one, in either form, so the kubeconfig
// given here is the only credential the call can reach.
var kubeconfigPinnedFlags = []string{"--kubeconfig", "--context", "--server", "-s", "--user", "--cluster", "--token", "--as", "--as-group"}

// kubeconfigPodExec runs a kubectl argv through the named kubeconfig, with no --context pin.
func kubeconfigPodExec(kubeconfig string) podExec {
	return kubeconfigPodExecWith(kubeconfig, (*exec.Cmd).Run)
}

// kubeconfigPodExecWith is kubeconfigPodExec with its run step passed in, so a test starts no process.
func kubeconfigPodExecWith(kubeconfig string, run func(*exec.Cmd) error) podExec {
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, int, error) {
		if err := refuseKubeconfigExec(kubeconfig, argv); err != nil {
			return nil, 0, err
		}
		cmd := exec.CommandContext(ctx, runnerKubeClient, append([]string{"--kubeconfig", kubeconfig}, argv[1:]...)...)
		cmd.Stdin = bytes.NewReader(stdin)
		return collectPodExec(ctx, cmd, runnerKubeClient, run)
	}
}

// refuseKubeconfigExec names why a call must not run. Its errors never repeat the path or the argv.
func refuseKubeconfigExec(kubeconfig string, argv []string) error {
	switch {
	case !filepath.IsAbs(kubeconfig):
		return errors.New("kubeconfig is not an absolute path, so nothing was run")
	case checkClusterKubeconfig(kubeconfig) != nil:
		return errors.New("kubeconfig refused by checkClusterKubeconfig (a flag-shaped or control-character path), so nothing was run")
	case len(argv) == 0 || argv[0] != runnerKubeClient:
		return errors.New("kubeconfig exec runs only kubectl, so nothing was run")
	}
	for _, arg := range argv[1:] {
		if flag, _, _ := strings.Cut(arg, "="); slices.Contains(kubeconfigPinnedFlags, flag) {
			return errors.New("kubeconfig exec pins its kubeconfig, context, server, user, cluster, token and as flags itself, so nothing was run")
		}
	}
	return nil
}
