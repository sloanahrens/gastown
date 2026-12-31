package daemon

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/sweeprunner"
)

// tierSweepLogDindCgroup logs the dind sidecar's throttling and memory totals
// from a run's last dind-cgroup.jsonl reading. A missing file or one of blank
// lines logs nothing; any other read error or a bad last line logs that it is
// unreadable. The file is an instrument, so no stage verdict changes.
func (d *Daemon) tierSweepLogDindCgroup(spec sweeprunner.Spec) {
	path := filepath.Join(spec.OutDir, "dind-cgroup.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			d.logger.Printf("tier_sweep: %s: run %s dind cgroup unreadable: %v", spec.Rig, spec.RunID, err)
		}
		return
	}
	text := strings.TrimSpace(string(data))
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[i+1:])
	}
	if text == "" {
		return
	}
	var line *dindCgroupLine
	if err := json.Unmarshal([]byte(text), &line); err != nil || line == nil {
		d.logger.Printf("tier_sweep: %s: run %s dind cgroup unreadable: %s: last line is not a dind cgroup line", spec.Rig, spec.RunID, filepath.Base(path))
		return
	}
	field := func(p *int64, div int64, unit string) string {
		if p == nil {
			return "unread"
		}
		return strconv.FormatInt(*p/div, 10) + unit
	}
	d.logger.Printf("tier_sweep: %s: run %s dind cgroup: throttled %d periods (%s), memory peak %s, memory.events max %s, oom_kill %s",
		spec.Rig, spec.RunID, line.DeltaNrThrottled, time.Duration(line.DeltaThrottledUS)*time.Microsecond,
		field(line.MemoryPeak, 1048576, " MiB"), field(line.MemoryMaxEvents, 1, ""), field(line.OOMKill, 1, ""))
}
