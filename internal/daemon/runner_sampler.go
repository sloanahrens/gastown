package daemon

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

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
