package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

const bdgwRecordTimeout = 5 * time.Second

// bdgwRecorder appends one JSON line per new closed gateway window to
// <metrics>/bdgw/<UTC date>.jsonl. The last seq written lives in memory.
type bdgwRecorder struct {
	metricsDir string
	read       func(context.Context) (bdgateway.GatewayStats, error)
	now        func() time.Time
	lastSeq    uint64
	seeded     bool
}

func newBDGWRecorder(d *Daemon) *bdgwRecorder {
	return &bdgwRecorder{
		metricsDir: filepath.Join(d.config.TownRoot, ".runtime", "metrics"),
		read:       d.gatewayStatsRead,
		now:        func() time.Time { return d.clk().Now() },
	}
}

func (r *bdgwRecorder) record(ctx context.Context) error {
	stats, err := r.read(ctx)
	if err != nil {
		return err
	}
	if stats.WindowSeq == nil || stats.WindowPeak == nil || stats.Capacity == nil {
		return nil
	}
	seq := *stats.WindowSeq
	if !r.seeded {
		if err := r.seedLastSeq(r.now()); err != nil {
			return err
		}
	}
	if seq == 0 || seq == r.lastSeq {
		return nil
	}
	now := r.now()
	line := fmt.Sprintf(`{"ts":%q,"window_seq":%d,"window_peak":%d,"capacity":%d,"refused":%d}`+"\n",
		now.UTC().Format("2006-01-02T15:04:05Z"), seq, *stats.WindowPeak, *stats.Capacity, stats.TooManyCalls)
	if err := r.appendLine(now, line); err != nil {
		return err
	}
	r.lastSeq = seq
	return nil
}

// seedLastSeq sets lastSeq from today's last complete line, or yesterday's when
// today's has none; a torn tail is truncated and an unparsable line is an error.
func (r *bdgwRecorder) seedLastSeq(now time.Time) error {
	if r.metricsDir == "" {
		r.seeded = true
		return nil
	}
	for _, d := range []time.Time{now.UTC(), now.UTC().AddDate(0, 0, -1)} {
		path := filepath.Join(r.metricsDir, "bdgw", d.Format("2006-01-02")+".jsonl")
		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if end := strings.LastIndexByte(string(data), '\n'); end < len(data)-1 {
			if err := os.Truncate(path, int64(end+1)); err != nil {
				return err
			}
			data = data[:end+1]
		}
		if text := strings.TrimRight(string(data), "\n"); text != "" {
			var e struct {
				WindowSeq uint64 `json:"window_seq"`
			}
			if err := json.Unmarshal([]byte(text[strings.LastIndex(text, "\n")+1:]), &e); err != nil {
				return fmt.Errorf("bdgw record: parse last line of %s: %w", path, err)
			}
			r.lastSeq = e.WindowSeq
			break
		}
	}
	r.seeded = true
	return nil
}

func (r *bdgwRecorder) appendLine(now time.Time, line string) error {
	if r.metricsDir == "" {
		return fmt.Errorf("bdgw record: metrics directory is empty")
	}
	dir := filepath.Join(r.metricsDir, "bdgw")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, now.UTC().Format("2006-01-02")+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeBDGWLine(f, line)
}

func writeBDGWLine(w io.Writer, line string) error {
	_, err := io.WriteString(w, line)
	return err
}

// triggerBDGWRecord dispatches one gateway stats read from the resource sampler
// patrol, never two at once, and only when a gateway is configured.
func (d *Daemon) triggerBDGWRecord(p *resourceSamplerPatrol) {
	if d.env(bdgateway.WorkspaceURLEnv) == "" || !p.bdgwBusy.CompareAndSwap(false, true) {
		return
	}
	d.diskMaintenanceSeams().dispatch(func() {
		defer p.bdgwBusy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), bdgwRecordTimeout)
		defer cancel()
		if err := p.bdgw.record(ctx); err != nil {
			d.ciCacheTrimLogf("bdgw record", "bdgw record: %v", err)
		}
	})
}
