package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sidecarWaitCmds answers the runner's commands as the cluster does, except the
// dind cgroup read, which it answers here: one parsed reading when it succeeds,
// or a failed exec when the test makes it fail. Every sidecar read is counted,
// so a test sees one per poll. The run's other commands, the Progress step and
// the result copy among them, are left to the cluster.
type sidecarWaitCmds struct {
	cluster *runnerCluster
	fail    bool
	reads   int
}

func (c *sidecarWaitCmds) run(cmd *exec.Cmd) ([]byte, []byte, error) {
	if !sidecarReadArgv(cmd.Args) {
		return c.cluster.answer(cmd.Args)
	}
	c.reads++
	if c.fail {
		return nil, []byte("error: unable to exec into the dind sidecar\n"), errors.New("exit status 1")
	}
	return []byte("usage_usec 100\nthrottled_usec 10\nnr_throttled 1\n4096\n"), nil, nil
}

// sidecarReadArgv reports whether argv is the plan's Sidecar step: the one exec
// that reads the pod's cgroup counters.
func sidecarReadArgv(argv []string) bool {
	for _, arg := range argv {
		if strings.Contains(arg, "cpu.stat") {
			return true
		}
	}
	return false
}

// TestTierSweepWaitReadsTheSidecar: a run still going has its dind sidecar's
// cgroup read on each poll, and the result the copy brings back is folded as
// before.
func TestTierSweepWaitReadsTheSidecar(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cmds := &sidecarWaitCmds{cluster: &runnerCluster{
		t: t, status: "Complete", result: &result, goingReads: 2,
		progress: []byte(`{"tiers":["integration"]}`),
	}}
	d.execCmd = cmds.run
	d.tierSweepSeams.pollInterval = time.Millisecond
	d.tierSweepSeams.budgetTimer = runnerBudgetNeverEnds

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	if stage.reason != "" {
		t.Fatalf("stage = %+v, want the result folded: a sidecar read must not end the wait", stage)
	}
	if !strings.Contains(stage.output, "integration GREEN passed=66") {
		t.Errorf("stage output does not carry the copied verdict:\n%s", stage.output)
	}
	if cmds.reads != 2 {
		t.Errorf("sidecar reads = %d, want one on each of the two polls the run was still going", cmds.reads)
	}
	data, err := os.ReadFile(filepath.Join(spec.OutDir, "dind-cgroup.jsonl"))
	if err != nil {
		t.Fatalf("reading the stored readings: %v", err)
	}
	if n := len(strings.Split(strings.TrimSpace(string(data)), "\n")); n != 2 {
		t.Errorf("stored readings = %d, want one per read:\n%s", n, data)
	}
}

// TestTierSweepWaitSidecarFailureIsLoggedOnce: a sidecar read that fails is
// attempted on each poll, logged once for the run, and changes nothing: the wait
// still folds the result the copy brings back.
func TestTierSweepWaitSidecarFailureIsLoggedOnce(t *testing.T) {
	t.Parallel()
	now := atHour(time.Now(), 15)
	d, spec, st := runnerKubernetesDaemon(t, now)
	result := runnerTestResult(spec, now)
	cmds := &sidecarWaitCmds{fail: true, cluster: &runnerCluster{
		t: t, status: "Complete", result: &result, goingReads: 2,
		progress: []byte(`{"tiers":["integration"]}`),
	}}
	d.execCmd = cmds.run
	var logs bytes.Buffer
	d.logger = log.New(&logs, "", 0)
	d.tierSweepSeams.pollInterval = time.Millisecond
	d.tierSweepSeams.budgetTimer = runnerBudgetNeverEnds

	stage := d.tierSweepRunRunner(context.Background(), st, spec)

	if stage.reason != "" {
		t.Fatalf("stage = %+v, want the result folded: a failed sidecar read must not end the wait", stage)
	}
	if !strings.Contains(stage.output, "integration GREEN passed=66") {
		t.Errorf("stage output does not carry the copied verdict:\n%s", stage.output)
	}
	if cmds.reads != 2 {
		t.Errorf("sidecar reads = %d, want an attempt on each of the two polls the run was still going", cmds.reads)
	}
	want := "tier_sweep: gastown: reading run " + spec.RunID + "'s dind cgroup failed:"
	if n := strings.Count(logs.String(), want); n != 1 {
		t.Errorf("sidecar failure lines = %d, want 1:\n%s", n, logs.String())
	}
}
