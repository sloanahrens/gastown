package daemon

import (
	"context"
	"fmt"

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
