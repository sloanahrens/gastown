//go:build unix

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"

	"github.com/steveyegge/gastown/internal/deployerreissue"
)

const colimaClientProgram, colimaControlProfile = "colima", "gt-control"

// colimaFetcher reads the control VM's admin kubeconfig; run is the exec step so tests start no process.
func colimaFetcher(run func(*exec.Cmd) error) deployerreissue.Fetcher {
	return func(ctx context.Context) ([]byte, error) {
		argv := colimaKubeconfigArgv()
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		var stdout bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, io.Discard
		if err := run(cmd); err != nil {
			return nil, fmt.Errorf("colima ssh read exited %d", exitCodeOf(err))
		}
		return stdout.Bytes(), nil
	}
}

func colimaKubeconfigArgv() []string {
	return []string{colimaClientProgram, "ssh", "-p", colimaControlProfile, "--", "cat", "/etc/rancher/k3s/k3s.yaml"}
}
