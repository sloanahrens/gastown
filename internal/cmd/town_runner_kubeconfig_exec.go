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
		if flag, _, _ := strings.Cut(arg, "="); slices.Contains(kubeconfigPinnedFlags, flag) || shorthandReachesServer(arg) {
			return errors.New("kubeconfig exec pins its kubeconfig, context, server, user, cluster, token and as flags itself, so nothing was run")
		}
	}
	return nil
}

// kubectlValueShorthands are kubectl's one-letter flags that take the rest of their
// cluster as the value (-ojson, -nkube-system), so a scan stops at one of them.
const kubectlValueShorthands = "nolfcpkLv"

// shorthandReachesServer reports whether a one-dash cluster reaches -s, the server
// shorthand, as kubectl's flag parser reads it: "-shttps://x", "-s=x", and "-its..."
// after boolean shorthands. Letters are read left to right until -s (pinned) or a
// shorthand that takes the rest as its value (not pinned). Any other letter is read
// as a boolean and the scan goes on, so an unknown shorthand fails closed.
func shorthandReachesServer(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	for _, c := range arg[1:] {
		switch {
		case c == 's':
			return true
		case strings.ContainsRune(kubectlValueShorthands, c), c == '=':
			return false
		}
	}
	return false
}
