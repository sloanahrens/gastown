package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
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

// Two calls append one row per container per node; the second call's rows carry
// cpu_pct measured against the same node's previous readings.
func TestAppendNodeContainerRowsTwoCalls(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 13, 30, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	firstA := containerStatsSummary("node-a", t0.Format(time.RFC3339), 1_000_000_000, 0)
	secondA := containerStatsSummary("node-a", t1.Format(time.RFC3339), 31_000_000_000, 15_000_000_000)
	firstB := containerStatsSummary("node-b", t0.Format(time.RFC3339), 2_000_000_000, 1_000_000_000)
	secondB := containerStatsSummary("node-b", t1.Format(time.RFC3339), 8_000_000_000, 4_000_000_000)
	seen := map[string]int{}
	cli := newFakeCLIFor(func(c cliCall) cliReply {
		if cacheTrimVerb(c.args) == "get nodes -o name" {
			return cliReply{stdout: "node/node-a\nnode/node-b\n"}
		}
		node, summaries := "node-a", [2]string{firstA, secondA}
		if strings.HasSuffix(c.args[len(c.args)-1], "/node-b/proxy/stats/summary") {
			node, summaries = "node-b", [2]string{firstB, secondB}
		}
		reply := cliReply{stdout: summaries[min(seen[node], 1)]}
		seen[node]++
		return reply
	})
	d := nodeDiskDaemon(t, cli, nodeDiskPatrol(ciCacheTestContext))
	metrics := filepath.Join(d.config.TownRoot, ".runtime", "metrics")
	d.clock = clockwork.NewFakeClockAt(t0)
	prev := d.appendNodeContainerRows(context.Background(), nil)
	if rows := sandboxSamplerDayRows(t, metrics, t0); len(rows) != 4 || rows[0].Name != "runner-1/runner" || rows[0].CPUPct != nil || rows[3].CPUPct != nil {
		t.Fatalf("first call rows = %+v, want four rows, one per container per node, without cpu_pct", rows)
	}
	d.clock = clockwork.NewFakeClockAt(t1)
	d.appendNodeContainerRows(context.Background(), prev)
	rows := sandboxSamplerDayRows(t, metrics, t1)
	if len(rows) != 8 {
		t.Fatalf("second call left %d rows, want 8", len(rows))
	}
	for i, want := range []float64{50, 25, 10, 5} {
		if got := rows[4+i].CPUPct; got == nil || *got != want {
			t.Errorf("second call row %d cpu_pct = %v, want %v", i, got, want)
		}
	}
}

// A failed listing, node read or write is logged and the rest still runs; a
// town with no control context reads nothing.
func TestAppendNodeContainerRowsFailuresLogged(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 13, 30, 0, 0, time.UTC)
	summaryA := containerStatsSummary("node-a", t0.Format(time.RFC3339), 1_000_000_000, 0)
	summaryB := containerStatsSummary("node-b", t0.Format(time.RFC3339), 2_000_000_000, 1_000_000_000)
	const listBoth = "node/node-a\nnode/node-b\n"
	answerNodes := func(a, b cliReply) func(cliCall) cliReply {
		return func(c cliCall) cliReply {
			if cacheTrimVerb(c.args) == "get nodes -o name" {
				return cliReply{stdout: listBoth}
			}
			if strings.HasSuffix(c.args[len(c.args)-1], "/node-a/proxy/stats/summary") {
				return a
			}
			return b
		}
	}
	for _, tt := range []struct {
		name      string
		patrol    *DaemonPatrolConfig
		noContext bool
		answer    func(cliCall) cliReply
		writeFile bool
		wantLog   []string
		wantCalls int
		wantRows  int
	}{
		{name: "no context reads nothing", noContext: true, answer: func(cliCall) cliReply { return cliReply{} }},
		{name: "invalid context", patrol: nodeDiskPatrol(""), answer: func(cliCall) cliReply { return cliReply{} }, wantLog: []string{"names no control cluster"}},
		{name: "failed listing", answer: func(cliCall) cliReply { return cliReply{code: 1} }, wantLog: []string{"listing the control cluster's nodes"}, wantCalls: 1},
		{name: "failed node read", answer: answerNodes(cliReply{code: 1}, cliReply{stdout: summaryB}), wantLog: []string{"control node containers node-a:", "reading node node-a"}, wantCalls: 3, wantRows: 2},
		{name: "failed write", answer: answerNodes(cliReply{stdout: summaryA}, cliReply{stdout: summaryB}), writeFile: true, wantLog: []string{"control node containers node-a: appending", "control node containers node-b: appending"}, wantCalls: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cli := newFakeCLIFor(tt.answer)
			patrol := tt.patrol
			if tt.noContext {
				patrol = nil
			} else if patrol == nil {
				patrol = nodeDiskPatrol(ciCacheTestContext)
			}
			d := nodeDiskDaemon(t, cli, patrol)
			d.clock = clockwork.NewFakeClockAt(t0)
			metrics := filepath.Join(d.config.TownRoot, ".runtime", "metrics")
			if tt.writeFile {
				if err := os.MkdirAll(filepath.Dir(metrics), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(metrics, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			d.logger = log.New(&logs, "", 0)
			d.appendNodeContainerRows(context.Background(), nodeContainerPrev{})
			if tt.noContext && logs.Len() != 0 {
				t.Errorf("no context logged %q, want nothing", logs.String())
			}
			for _, want := range tt.wantLog {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("logs = %q, want it to carry %q", logs.String(), want)
				}
			}
			if got := len(cli.recorded()); got != tt.wantCalls {
				t.Errorf("kubectl ran %d times, want %d", got, tt.wantCalls)
			}
			if !tt.writeFile {
				if rows := sandboxSamplerDayRows(t, metrics, t0); len(rows) != tt.wantRows {
					t.Errorf("rows = %d, want %d", len(rows), tt.wantRows)
				}
			}
		})
	}
}
