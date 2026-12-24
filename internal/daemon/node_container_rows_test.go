package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
)

// containerStatsSummary is a stats summary of one pod with two containers.
func containerStatsSummary(node, cpuAt string, runnerNs, dindNs int64) string {
	return fmt.Sprintf(`{"node":{"nodeName":%q},"pods":[{"podRef":{"name":"runner-1","namespace":"gastown"},"containers":[`+
		`{"name":"runner","cpu":{"time":%q,"usageCoreNanoSeconds":%d},"memory":{"workingSetBytes":536870912}},`+
		`{"name":"dind","cpu":{"time":%q,"usageCoreNanoSeconds":%d},"memory":{"workingSetBytes":536870912}}]}]}`,
		node, cpuAt, runnerNs, cpuAt, dindNs)
}

// The second read, given the first read's kept readings, measures cpu_pct.
func TestReadNodeContainerRowsCPUPct(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 13, 30, 0, 0, time.UTC)
	t1 := t0.Add(60 * time.Second)
	summary := containerStatsSummary("node-a", t0.Format(time.RFC3339), 1000000000, 0)
	cli := newFakeCLI(func(args []string) cliReply {
		if len(args) == 0 || args[len(args)-1] != "/api/v1/nodes/node-a/proxy/stats/summary" {
			return cliReply{code: 1, stderr: "unexpected call"}
		}
		return cliReply{stdout: summary}
	})
	d := nodeDiskDaemon(t, cli, nil)
	d.clock = clockwork.NewFakeClockAt(t1)

	first, keep, err := d.readNodeContainerRows(context.Background(), "/kube/config", "control", "node-a", nil)
	if err != nil || len(first) != 2 || first[0].Name != "runner-1/runner" || first[1].Name != "runner-1/dind" {
		t.Fatalf("first read = %+v, %v; want one row per container", first, err)
	}
	if first[0].CPUPct != nil || first[1].CPUPct != nil {
		t.Fatalf("first read has a cpu_pct; want null with no previous reading")
	}

	summary = containerStatsSummary("node-a", t1.Format(time.RFC3339), 31000000000, 15000000000)
	second, _, err := d.readNodeContainerRows(context.Background(), "/kube/config", "control", "node-a", keep)
	if err != nil || len(second) != 2 || second[0].CPUPct == nil || *second[0].CPUPct != 50 || second[1].CPUPct == nil || *second[1].CPUPct != 25 {
		t.Fatalf("second read = %+v, %v; want cpu_pct 50 and 25 over the 60 s between reads", second, err)
	}
}

// A failed read and an unparsable summary return an error and no rows, and the
// error never holds the stderr the kubectl run printed.
func TestReadNodeContainerRowsFailuresKeepStderrOut(t *testing.T) {
	t.Parallel()
	const marker = "stderr-marker-7f3a"
	for _, tc := range []struct {
		name  string
		reply cliReply
	}{
		{name: "failed read", reply: cliReply{stderr: "kubectl: forbidden " + marker, code: 1}},
		{name: "unparsable summary", reply: cliReply{stdout: `{"pods":[`, stderr: "warning " + marker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := nodeDiskDaemon(t, newFakeCLI(func([]string) cliReply { return tc.reply }), nil)
			rows, _, err := d.readNodeContainerRows(context.Background(), "/kube/config", "control", "node-a", nil)
			if err == nil || rows != nil {
				t.Fatalf("readNodeContainerRows = %d rows, %v; want no rows and an error", len(rows), err)
			}
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("error %q holds the stderr text %q; want none", err, marker)
			}
		})
	}
}
