package cmd

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
)

// kubeconfigPodExec runs a kubectl argv with --kubeconfig <kubeconfig> and no --context pin; kubeconfigPodExecCommand refuses first.
func kubeconfigPodExec(kubeconfig string) podExec {
	return func(ctx context.Context, argv []string, stdin []byte) ([]byte, int, error) {
		command, err := kubeconfigPodExecCommand(kubeconfig, argv)
		if err != nil {
			return nil, 0, err
		}
		cmd := exec.CommandContext(ctx, command[0], command[1:]...)
		cmd.Stdin = bytes.NewReader(stdin)
		return collectPodExec(ctx, cmd, command[0], (*exec.Cmd).Run)
	}
}

func kubeconfigPodExecCommand(kubeconfig string, argv []string) ([]string, error) {
	if kubeconfig == "" || !filepath.IsAbs(kubeconfig) {
		return nil, errors.New("kubeconfig is not an absolute path, so nothing was run")
	}
	if err := checkClusterKubeconfig(kubeconfig); err != nil {
		return nil, errors.New("kubeconfig refused: " + err.Error())
	}
	if len(argv) == 0 || argv[0] != runnerKubeClient {
		return nil, errors.New("kubeconfig exec runs only kubectl, so nothing was run")
	}
	return append([]string{argv[0], "--kubeconfig", kubeconfig}, argv[1:]...), nil
}
