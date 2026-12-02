package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// dindCgroupLine is one dind-cgroup.jsonl reading and its growth over the first.
type dindCgroupLine struct {
	Time             string `json:"time"`
	UsageUS          int64  `json:"usage_usec"`
	ThrottledUS      int64  `json:"throttled_usec"`
	NrThrottled      int64  `json:"nr_throttled"`
	MemoryPeak       *int64 `json:"memory_peak,omitempty"`
	MemoryCurrent    *int64 `json:"memory_current,omitempty"`
	MemoryMaxEvents  *int64 `json:"memory_events_max,omitempty"`
	OOMKill          *int64 `json:"oom_kill,omitempty"`
	DeltaUsageUS     int64  `json:"delta_usage_usec"`
	DeltaThrottledUS int64  `json:"delta_throttled_usec"`
	DeltaNrThrottled int64  `json:"delta_nr_throttled"`
}

// dindCgroupBaseline is the first line's counters. Pointers make a missing
// field an error rather than a zero baseline.
type dindCgroupBaseline struct {
	UsageUS     *int64 `json:"usage_usec"`
	ThrottledUS *int64 `json:"throttled_usec"`
	NrThrottled *int64 `json:"nr_throttled"`
}

// appendDindCgroup appends one reading to dir/dind-cgroup.jsonl with its growth
// since the file's first line. A missing, zero-byte or whitespace-only file takes
// this reading as the first line, with zero deltas. A non-empty first line must be
// a JSON object carrying all three counters as numbers; anything else is an error,
// and nothing is appended.
//
// There is no lock: one writer per run directory. The caller is
// tierSweepRunnerSidecar (gt-ios201). Its wait loop in tier_sweep.go will make
// these reads one at a time, in one goroutine per run (gt-yshsyl adds that call),
// so two writers never race on the first line.
func appendDindCgroup(dir string, at time.Time, r dindCgroup) error {
	path := filepath.Join(dir, "dind-cgroup.jsonl")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var base *dindCgroupBaseline
	if trimmed := strings.TrimSpace(string(data)); trimmed != "" {
		line, _, _ := strings.Cut(trimmed, "\n")
		if err := json.Unmarshal([]byte(line), &base); err != nil ||
			base == nil || base.UsageUS == nil || base.ThrottledUS == nil || base.NrThrottled == nil {
			return fmt.Errorf("first line of %s is not a dind cgroup line", filepath.Base(path))
		}
	}
	rec := dindCgroupLine{
		Time:            at.Format(time.RFC3339),
		UsageUS:         r.UsageUS,
		ThrottledUS:     r.ThrottledUS,
		NrThrottled:     r.NrThrottled,
		MemoryPeak:      r.MemoryPeak,
		MemoryCurrent:   r.MemoryCurrent,
		MemoryMaxEvents: r.MemoryMaxEvents,
		OOMKill:         r.OOMKill,
	}
	if base != nil {
		rec.DeltaUsageUS = r.UsageUS - *base.UsageUS
		rec.DeltaThrottledUS = r.ThrottledUS - *base.ThrottledUS
		rec.DeltaNrThrottled = r.NrThrottled - *base.NrThrottled
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	werr := json.NewEncoder(f).Encode(rec)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
