package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/steveyegge/gastown/internal/deployerreissue"
	"github.com/steveyegge/gastown/internal/report"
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

// runKubeClient runs the cluster client with --kubeconfig first, then args. A failure
// names the exit and the scrubbed first stderr line; stdout is never in an error.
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
	if err == nil {
		return stdout.Bytes(), 0, nil
	}
	var exit interface{ ExitCode() int } // *exec.ExitError, or a test's stand-in
	if !errors.As(err, &exit) {
		return stdout.Bytes(), -1, fmt.Errorf("running %s: %w", runnerKubeClient, err)
	}
	first, _, _ := strings.Cut(string(stderr.buf), "\n")
	return stdout.Bytes(), exit.ExitCode(), fmt.Errorf("%s exited %d: %s", runnerKubeClient, exit.ExitCode(), report.Scrub(first))
}
