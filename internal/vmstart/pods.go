package vmstart

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// ScalePods scales deploy/daemon and deploy/dashboard to one replica after a
// drained stop: one try. The launchd job sets no KUBECONFIG, so the kubeconfig
// under home is passed explicitly (gt-kpj87h).
func ScalePods(ctx context.Context, run Runner, sleep func(time.Duration), home string) (Report, error) {
	if run == nil || sleep == nil {
		return nil, errors.New("ScalePods: nil runner or sleep")
	}
	kubeconfig := filepath.Join(home, "gt", ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")
	argv := []string{"kubectl", "--kubeconfig", kubeconfig, "--context", "gt-deployer-ops",
		"-n", "gt", "scale", "deploy/daemon", "deploy/dashboard", "--replicas=1"}
	command := strings.Join(argv, " ")
	_, err := run(ctx, argv[0], argv[1:]...)
	report := Report{{Profile: profileControl, Command: command, Err: err}}
	if err != nil {
		return report, fmt.Errorf("%s: %w", command, err)
	}
	return report, nil
}
