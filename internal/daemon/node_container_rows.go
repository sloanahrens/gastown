package daemon

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

// readNodeContainerRows reads one control node's stats summary as readNodeDisk
// does (same context, kubeconfig and grant, its own hostNodeReadContext
// deadline) and returns one row per container via resourcesampler.ContainerRows.
// cpu_pct is measured against prev, the readings the last read kept; the
// returned readings are the next read's prev. The kubectl stderr is never read
// into an error.
func (d *Daemon) readNodeContainerRows(ctx context.Context, kubeconfig, kubeContext, name string, prev []resourcesampler.ContainerReading) ([]resourcesampler.Row, []resourcesampler.ContainerReading, error) {
	runCtx, cancel := d.hostNodeReadContext(ctx)
	defer cancel()
	summary, _, err := d.ciCacheTrimKubectlRun(runCtx, kubeconfig, kubeContext,
		"get", "--raw", "/api/v1/nodes/"+name+"/proxy/stats/summary")
	if err != nil {
		return nil, nil, fmt.Errorf("reading node %s container stats summary: %w", name, err)
	}
	cur, err := resourcesampler.ParseStatsSummary(string(summary))
	if err != nil {
		return nil, nil, fmt.Errorf("node %s container stats summary: %w", name, err)
	}
	rows, keep := resourcesampler.ContainerRows(cur, prev, d.clk().Now())
	return rows, keep, nil
}

// nodeContainerPrev holds each control node's last container readings by node
// name, so a later call measures cpu_pct against the same node's previous read.
type nodeContainerPrev map[string][]resourcesampler.ContainerReading

// appendNodeContainerRows appends every control node's container rows to the
// resource sampler file through AppendRow, returning prev updated with each
// node's readings for the next call. Node names come from controlNodeList and
// each node's read from readNodeContainerRows. A failed listing, read or write
// is logged and the rest still runs; with no control cluster context it does
// nothing.
func (d *Daemon) appendNodeContainerRows(ctx context.Context, prev nodeContainerPrev) nodeContainerPrev {
	if prev == nil {
		prev = nodeContainerPrev{}
	}
	kubeContext, configured, err := ciCacheTrimContext(d.patrol())
	if !configured {
		return prev
	}
	if err != nil {
		d.logger.Printf("control node containers: %v", err)
		return prev
	}
	kubeconfig := diskMaintKubeconfig(d.config.TownRoot, d.diskMaintenanceSeams().getenv)
	now := d.clk().Now()
	names, err := d.controlNodeList(ctx, kubeconfig, kubeContext, now)
	if err != nil {
		d.logger.Printf("control node containers: %v", err)
		return prev
	}
	metricsDir := filepath.Join(d.config.TownRoot, ".runtime", "metrics")
	for _, name := range names {
		rows, keep, err := d.readNodeContainerRows(ctx, kubeconfig, kubeContext, name, prev[name])
		if err != nil {
			d.logger.Printf("control node containers %s: %v", name, err)
			continue
		}
		for _, row := range rows {
			if err := resourcesampler.AppendRow(metricsDir, row, now); err != nil {
				d.logger.Printf("control node containers %s: appending %s: %v", name, row.Name, err)
			}
		}
		prev[name] = keep
	}
	return prev
}
