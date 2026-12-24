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
// drained stop, retried as a VM start is: at boot the launchd job can run before
// the k3s API in gt-control answers (gt-2gvpwn). The launchd job sets no
// KUBECONFIG, so the kubeconfig under home is passed explicitly (gt-kpj87h).
func ScalePods(ctx context.Context, run Runner, sleep func(time.Duration), home string) (Report, error) {
	if run == nil || sleep == nil {
		return nil, errors.New("ScalePods: nil runner or sleep")
	}
	kubeconfig := filepath.Join(home, "gt", ".runtime", "overseer", "deployer-ops-current", "gt-deployer-ops.kubeconfig")
	argv := []string{"kubectl", "--kubeconfig", kubeconfig, "--context", "gt-deployer-ops",
		"-n", "gt", "scale", "deploy/daemon", "deploy/dashboard", "--replicas=1"}
	command := strings.Join(argv, " ")
	s := &startRun{ctx: ctx, run: run, sleep: sleep}
	if err := s.startWithRetries(profileControl, argv); err != nil {
		if ctx.Err() != nil {
			return s.report, fmt.Errorf("%s: canceled: %w: %w", command, ctx.Err(), err)
		}
		return s.report, fmt.Errorf("%s: %w", command, err)
	}
	return s.report, nil
}
