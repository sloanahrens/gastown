package daemon

import (
	"context"
	"fmt"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

func (d *Daemon) runnerContainerReading(ctx context.Context, at ciCacheExecTarget, container string) (resourcesampler.RunnerReading, error) {
	stdout, stderr, err := d.ciCacheTrimKubectlRun(ctx, at.kubeconfig, at.kubeContext, "exec", "-n", at.runner.namespace, at.pod, "-c", container, "--", "sh", "-c", resourcesampler.RunnerCgroupScript)
	if err != nil {
		return resourcesampler.RunnerReading{}, fmt.Errorf("reading the %s container's cgroup: %w: %s", container, err, lastLine(string(stderr)))
	}
	reading, err := resourcesampler.ParseRunnerCgroup(string(stdout))
	if err != nil {
		return resourcesampler.RunnerReading{}, fmt.Errorf("reading the %s container's cgroup: %w", container, err)
	}
	return reading, nil
}
