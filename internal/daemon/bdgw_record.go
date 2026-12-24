package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
