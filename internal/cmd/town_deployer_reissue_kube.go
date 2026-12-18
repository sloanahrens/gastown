package cmd

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"

	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// breakGlassKube is the reissue's Kube, through the break-glass kubeconfig at path.
func breakGlassKube(path string, run func(*exec.Cmd) error) deployerreissue.Kube {
	return func(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
		out, _, err := runKubeClient(ctx, path, stdin, args, run)
		if err != nil {
			return nil, err
		}
		return out, nil
	}
}

// newKubeconfigProbe is the reissue's Probe, through the kubeconfig it is given. auth
// can-i exits 1 for no, so exit 1 with stdout "no" (trimmed) is the answer.
func newKubeconfigProbe(run func(*exec.Cmd) error) deployerreissue.Probe {
	return func(ctx context.Context, kubeconfig string, args ...string) (string, error) {
		out, status, err := runKubeClient(ctx, kubeconfig, nil, args, run)
		if err == nil || (status == 1 && strings.TrimSpace(string(out)) == "no") {
			return string(out), nil
		}
		return "", err
	}
}

// runKubeClient runs the cluster client with --kubeconfig first, then args. A failing
// exit is an error naming the exit and the scrubbed first line of the retained tail of
// stderr (the last podExecStderrBuffer bytes). Stdout comes back with it, and
// breakGlassKube and the probe keep it out of the error.
func runKubeClient(ctx context.Context, kubeconfig string, stdin []byte, args []string, run func(*exec.Cmd) error) ([]byte, int, error) {
	if err := refuseKubeconfigExec(kubeconfig, append([]string{runnerKubeClient}, args...)); err != nil {
		return nil, 0, err
	}
	cmd := exec.CommandContext(ctx, runnerKubeClient, append([]string{"--kubeconfig", kubeconfig}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout bytes.Buffer
	stderr := &tailWriter{max: podExecStderrBuffer}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	err := run(cmd)
	status := -1
	var exit interface{ ExitCode() int } // exec.ExitError, and a test's stand-in
	if errors.As(err, &exit) {
		status = exit.ExitCode()
	}
	first, _, _ := strings.Cut(string(stderr.buf), "\n")
	return podExecOutcome(ctx, runnerKubeClient, stdout.Bytes(), []byte(first), status, err)
}
