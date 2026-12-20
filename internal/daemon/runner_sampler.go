package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

// runnerSamplerContainers are the two containers of a runner pod the sampler reads.
var runnerSamplerContainers = []string{"dind", "runner"}

type runnerSampler struct {
	d    *Daemon
	prev map[string]resourcesampler.RunnerSample
}

func newRunnerSampler(d *Daemon) *runnerSampler {
	return &runnerSampler{d: d, prev: map[string]resourcesampler.RunnerSample{}}
}

func (s *runnerSampler) record(r ciCacheRunner, container string, reading resourcesampler.RunnerReading, now time.Time) error {
	key, cur := r.deployment+"/"+container, resourcesampler.RunnerSample{Reading: reading, At: now}
	var prev *resourcesampler.RunnerSample
	if p, ok := s.prev[key]; ok {
		prev = &p
	}
	for _, row := range resourcesampler.RunnerRows(r.deployment, container, cur, prev) {
		if err := resourcesampler.AppendRow(filepath.Join(s.d.config.TownRoot, ".runtime", "metrics"), row, now); err != nil {
			return fmt.Errorf("runner sampler: appending %s row: %w", container, err)
		}
	}
	s.prev[key] = cur
	return nil
}

// sampleRunner reads each container of the runner's pod and records the readings.
// A container whose read or record fails is skipped, and the other is still
// sampled; the failures come back joined, each naming its container.
func (s *runnerSampler) sampleRunner(ctx context.Context, r ciCacheRunner, kubeconfig, kubeContext string, now time.Time) error {
	pod, err := s.d.ciCacheTrimPod(ctx, r, kubeconfig, kubeContext)
	if err != nil {
		return fmt.Errorf("runner sampler: finding the pod: %w", err)
	}
	at := ciCacheExecTarget{runner: r, kubeconfig: kubeconfig, kubeContext: kubeContext, pod: pod}
	var errs []error
	for _, container := range runnerSamplerContainers {
		reading, err := s.d.runnerContainerReading(ctx, at, container)
		if err == nil {
			err = s.record(r, container, reading, now)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("runner sampler: %s container: %w", container, err))
		}
	}
	return errors.Join(errs...)
}

// tick samples each runner's containers once, running nothing when the town
// has no kubernetes runner; one runner's failure does not stop the other.
func (s *runnerSampler) tick(ctx context.Context) error {
	kubeContext, configured, err := ciCacheTrimContext(s.d.patrol())
	if err != nil || !configured {
		return err
	}
	seams := s.d.diskMaintenanceSeams()
	kubeconfig, now := diskMaintKubeconfig(s.d.config.TownRoot, seams.getenv), seams.now()
	var errs []error
	for _, r := range ciCacheRunners {
		if err := s.sampleRunner(ctx, r, kubeconfig, kubeContext, now); err != nil {
			s.d.ciCacheTrimLogf("runner sampler"+r.trimTag(), "runner sampler: %s: %v", r.deployment, err)
			errs = append(errs, fmt.Errorf("runner sampler: %s: %w", r.deployment, err))
		}
	}
	return errors.Join(errs...)
}
