package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// recorderLog captures the recorder's log lines. The recorder logs on the
// goroutine the test calls it on, so no lock is needed.
type recorderLog struct{ lines []string }

func (l *recorderLog) logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *recorderLog) contains(sub string) bool {
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			return true
		}
	}
	return false
}

// gateRunRecorderRoot is a town root a row is appended under: t.TempDir is 0777
// less the umask, and the gate runs it as 000, so the root is made private.
func gateRunRecorderRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	//testpolicy:allow no-exec-files — a directory, not a file: its owner search bit lets the append reach the row file
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("make the town root private: %v", err)
	}
	return root
}

// gateRunRecorderRows reads the rows the recorder appended.
func gateRunRecorderRows(t *testing.T, root string) []land.GateRun {
	t.Helper()
	runs, unparsed, err := land.ReadGateRuns(root)
	if err != nil {
		t.Fatalf("read the gate runs: %v", err)
	}
	if unparsed != 0 {
		t.Fatalf("the gate run log holds %d unparsed line(s)", unparsed)
	}
	return runs
}

func assertUnmeasured(t *testing.T, runs []land.GateRun) {
	t.Helper()
	if len(runs) != 1 {
		t.Fatalf("the recorder appended %d row(s), want 1", len(runs))
	}
	if p, th, us, uu, cs, cf, ms, mf := runs[0].RunnerPeriods, runs[0].RunnerThrottled, runs[0].RunnerThrottledUsec, runs[0].RunnerUsageUsec, runs[0].RunnerCPUSomeUsec, runs[0].RunnerCPUFullUsec, runs[0].RunnerMemorySomeUsec, runs[0].RunnerMemoryFullUsec; p != -1 || th != -1 || us != -1 || uu != -1 || cs != -1 || cf != -1 || ms != -1 || mf != -1 {
		t.Errorf("counters = (%d, %d, %d, %d) and pressure totals = (%d, %d, %d, %d), want all -1 for an unmeasured reading", p, th, us, uu, cs, cf, ms, mf)
	}
}

// TestGateRunRecorderAppends: one recorded run appends one row carrying the
// throttle counters, and the run's own fields survive.
func TestGateRunRecorderAppends(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	var log recorderLog
	var reports []error
	const pressureExtra = "/sys/fs/cgroup/io.pressure:some total=9\n"
	rec := NewGateRunRecorder(recorderExec("usage_usec 9100000\nnr_periods 40\nnr_throttled 7\nthrottled_usec 3100\n", func(context.Context) (string, error) { return pressureOut + pressureExtra, nil }), root, log.logf, func(err error) { reports = append(reports, err) }, nil)
	rec(land.GateRun{Rig: "gastown", Bead: "gt-a", SHA: "c0ffee", RunID: "bob/42", Passed: true, Runner: "ci-base"})
	if len(reports) != 1 || reports[0] != nil {
		t.Errorf("the recorder reported %v after a successful append, want one nil (the attention item is cleared by it, gt-nwea8n)", reports)
	}
	runs := gateRunRecorderRows(t, root)
	if len(runs) != 1 {
		t.Fatalf("the recorder appended %d row(s), want 1", len(runs))
	}
	got := runs[0]
	if p, th, us, uu, cs, cf, ms, mf := got.RunnerPeriods, got.RunnerThrottled, got.RunnerThrottledUsec, got.RunnerUsageUsec, got.RunnerCPUSomeUsec, got.RunnerCPUFullUsec, got.RunnerMemorySomeUsec, got.RunnerMemoryFullUsec; p != 40 || th != 7 || us != 3100 || uu != 9100000 || cs != 11 || cf != 22 || ms != 33 || mf != 44 {
		t.Errorf("counters = (%d, %d, %d, %d) and pressure totals = (%d, %d, %d, %d), want (40, 7, 3100, 9100000) and (11, 22, 33, 44)", p, th, us, uu, cs, cf, ms, mf)
	}
	if got.Bead != "gt-a" || got.SHA != "c0ffee" || got.RunID != "bob/42" || !got.Passed {
		t.Errorf("the row lost the run's fields: %+v", got)
	}
	if want := "gate run recorder: runner pressure: 1 unknown line(s)"; len(log.lines) != 1 || log.lines[0] != want {
		t.Errorf("the log holds %q, want exactly %q", log.lines, want)
	}
}

// TestGateRunRecorderBlockedRead: a reader that never returns is abandoned at
// the bound, logged, and the row is appended with all three counters at -1.
func TestGateRunRecorderBlockedRead(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var log recorderLog
	rec := newGateRunRecorder(func(context.Context, ...string) (string, error) {
		<-release
		return "", errors.New("the read was released")
	}, root, log.logf, time.Millisecond, nil, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second): //testpolicy:allow no-sleep — a hang guard only: the reader never returns, so only the recorder's own bound can end it, and one with none fails here
		t.Fatal("the recorder did not return at its throttle bound")
	}
	if !log.contains("abandoned") {
		t.Errorf("the abandoned read was not logged: %v", log.lines)
	}
	assertUnmeasured(t, gateRunRecorderRows(t, root))
}

// TestGateRunRecorderFailures: a failed read appends the row with the counters
// at -1 and logs; a failed append logs and returns.
func TestGateRunRecorderFailures(t *testing.T) {
	t.Parallel()
	okExec := runnerExec("pod/"+runnerPod+"\n", "nr_periods 4\nnr_throttled 1\nthrottled_usec 20\n")
	notADir := filepath.Join(t.TempDir(), "town")
	if err := os.WriteFile(notADir, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("seed a file where the town root goes: %v", err)
	}
	cases := []struct {
		name     string
		exec     func(context.Context, ...string) (string, error)
		townRoot string
		wantLog  string
	}{
		{"read fails", readError(errors.New("cpu.stat is unreadable")), "", "cpu.stat is unreadable"},
		{"append fails", okExec, notADir, "appending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := tc.townRoot
			if root == "" {
				root = gateRunRecorderRoot(t)
			}
			var log recorderLog
			newGateRunRecorder(tc.exec, root, log.logf, time.Second, nil, nil)(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
			if !log.contains(tc.wantLog) {
				t.Errorf("the failure was not logged as %q: %v", tc.wantLog, log.lines)
			}
			if tc.townRoot != "" {
				return // the root is a file, so no row could be appended
			}
			assertUnmeasured(t, gateRunRecorderRows(t, root))
		})
	}
}

// TestPatrolGuardGateRunRecorder: a panic in the throttle read is recovered and
// read as a failed read: the caller takes its failure branch, logs the one line,
// and appends the row with -1 counters, and onPanic runs once with the value.
// The caller runs synchronously in the bubble, and its select on the
// read channel is the join, so no wait is needed. The seam panics before any I/O.
// The append is a plain file write that does not block, so the bubble sees no
// durable block.
func TestPatrolGuardGateRunRecorder(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	var log recorderLog
	var panics []any
	synctest.Test(t, func(t *testing.T) {
		rec := newGateRunRecorder(func(context.Context, ...string) (string, error) {
			panic("exec boom")
		}, root, log.logf, time.Second, nil, func(r any) { panics = append(panics, r) })
		rec(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
	})
	// synctest.Test waits for the bubble's goroutines to exit, so the onPanic call
	// made by the helper's defer is read here, after the join.
	if want := "gate run recorder: reading the runner throttle: panic: exec boom"; len(log.lines) != 1 || log.lines[0] != want {
		t.Errorf("the log holds %q, want exactly %q", log.lines, want)
	}
	if len(panics) != 1 || panics[0] != "exec boom" {
		t.Errorf("onPanic ran with %v, want once with exec boom", panics)
	}
	assertUnmeasured(t, gateRunRecorderRows(t, root))
}

// TestGateRunPanicHookIsWired: the hook the landing worker passes to the recorder is
// a Daemon method, and its call records one patrol:gate_run_recorder record with the
// panic value. The row names the step, so a hook that names another step
// or is not wired at the call site has no row to pass through. The call is
// synchronous: it logs and records, with no goroutine or wait.
func TestGateRunPanicHookIsWired(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0)}
	d.gateRunPanicHook()("wiring boom")
	if recs := d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:gate_run_recorder" || recs[0].value != "wiring boom" {
		t.Errorf("heartbeat panics = %+v, want one patrol:gate_run_recorder record with wiring boom", recs)
	}
}

// recorderExec answers the pod lookup and cpu.stat, and the pressure grep with onPressure; runnerExec answers it with cpu.stat.
func recorderExec(stat string, onPressure func(context.Context) (string, error)) func(context.Context, ...string) (string, error) {
	return func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "get" {
			return "pod/" + runnerPod + "\n", nil
		}
		if argvEndsWith(args, runnerPressureArgs(runnerPod)) {
			return onPressure(ctx)
		}
		return stat, nil
	}
}

// TestGateRunRecorderPressureFailure: a failed pressure read appends the row with -1 in all four and logs one pressure line.
func TestGateRunRecorderPressureFailure(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	var log recorderLog
	exec := recorderExec(throttledCPUStat, func(context.Context) (string, error) { return "", errors.New("grep refused") })
	newGateRunRecorder(exec, root, log.logf, time.Second, nil, nil)(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
	runs := gateRunRecorderRows(t, root)
	want := "gate run recorder: reading the runner pressure: reading the runner's pressure: grep refused"
	if len(log.lines) != 1 || log.lines[0] != want || len(runs) != 1 || runs[0].RunnerCPUSomeUsec != -1 || runs[0].RunnerCPUFullUsec != -1 || runs[0].RunnerMemorySomeUsec != -1 || runs[0].RunnerMemoryFullUsec != -1 {
		t.Errorf("log = %q, rows = %+v, want one pressure failure line and -1 pressure totals", log.lines, runs)
	}
}

// TestGateRunRecorderFailedThrottleSkipsPressure: a failed throttle read writes -1 in all four pressure totals and makes no pressure call.
func TestGateRunRecorderFailedThrottleSkipsPressure(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	exec := recorderExec("", func(context.Context) (string, error) {
		t.Error("the recorder read the pressure after the throttle read failed")
		return pressureOut, nil
	})
	newGateRunRecorder(exec, root, func(string, ...any) {}, time.Second, nil, nil)(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
	assertUnmeasured(t, gateRunRecorderRows(t, root))
}

// assertCountersReadPressureUnmeasured: the row carries the throttle counters read and -1 in all four pressure totals.
func assertCountersReadPressureUnmeasured(t *testing.T, runs []land.GateRun) {
	t.Helper()
	if len(runs) != 1 {
		t.Fatalf("the recorder appended %d row(s), want 1", len(runs))
	}
	if p, th, us, uu, cs, cf, ms, mf := runs[0].RunnerPeriods, runs[0].RunnerThrottled, runs[0].RunnerThrottledUsec, runs[0].RunnerUsageUsec, runs[0].RunnerCPUSomeUsec, runs[0].RunnerCPUFullUsec, runs[0].RunnerMemorySomeUsec, runs[0].RunnerMemoryFullUsec; p != 480 || th != 12 || us != 3400000 || uu != 125000000 || cs != -1 || cf != -1 || ms != -1 || mf != -1 {
		t.Errorf("counters = (%d, %d, %d, %d) and pressure totals = (%d, %d, %d, %d), want (480, 12, 3400000, 125000000) and all -1", p, th, us, uu, cs, cf, ms, mf)
	}
}

// TestGateRunRecorderPressureOverdue: a pressure read that outlives its bound is abandoned,
// logged once, and the row is appended with the throttle counters read and -1 pressure totals.
// The read blocks on a channel closed after the recorder returns, so only the bound ends the wait.
func TestGateRunRecorderPressureOverdue(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	var log recorderLog
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		rec := newGateRunRecorder(recorderExec(throttledCPUStat, func(context.Context) (string, error) {
			select {
			case <-release:
			case <-time.After(time.Hour): //testpolicy:allow no-sleep — fake in the synctest bubble; release closes after the recorder returns
			}
			return pressureOut, nil
		}), root, log.logf, time.Second, nil, nil)
		rec(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
		close(release)
	})
	if want := "gate run recorder: reading the runner pressure: context deadline exceeded"; len(log.lines) != 1 || log.lines[0] != want {
		t.Errorf("the log holds %q, want exactly %q", log.lines, want)
	}
	assertCountersReadPressureUnmeasured(t, gateRunRecorderRows(t, root))
}

// TestGateRunRecorderPressurePanic: a panic in the pressure read is recovered and read as
// a failed read: the row is appended with the throttle counters read and -1 pressure totals,
// one log line is written, and onPanic runs once with the panic value.
func TestGateRunRecorderPressurePanic(t *testing.T) {
	t.Parallel()
	root := gateRunRecorderRoot(t)
	var log recorderLog
	var panics []any
	synctest.Test(t, func(t *testing.T) {
		rec := newGateRunRecorder(recorderExec(throttledCPUStat, func(context.Context) (string, error) {
			panic("pressure boom")
		}), root, log.logf, time.Second, nil, func(r any) { panics = append(panics, r) })
		rec(land.GateRun{Bead: "gt-a", Runner: "ci-base"})
	})
	// synctest.Test waits for the bubble's goroutines to exit, so the onPanic call
	// made by the helper's defer is read here, after the join.
	if want := "gate run recorder: reading the runner pressure: panic: pressure boom"; len(log.lines) != 1 || log.lines[0] != want {
		t.Errorf("the log holds %q, want exactly %q", log.lines, want)
	}
	if len(panics) != 1 || panics[0] != "pressure boom" {
		t.Errorf("onPanic ran with %v, want once with pressure boom", panics)
	}
	assertCountersReadPressureUnmeasured(t, gateRunRecorderRows(t, root))
}

// TestGateRunRecorderReadsTheRunnersOwnPod: each read looks up the pod by the pod label of the row's Runner, and execs into the pod that lookup returned.
func TestGateRunRecorderReadsTheRunnersOwnPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ runner, label string }{
		{"ci-aux", "app.kubernetes.io/name=forgejo-runner-aux"},
		{"ci-base", "app.kubernetes.io/name=forgejo-runner"},
	} {
		t.Run(tc.runner, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			exec := func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, args)
				if len(calls)%2 == 1 {
					return fmt.Sprintf("pod/forgejo-runner-pod-%d\n", len(calls)/2+1), nil
				}
				if len(calls) == 2 {
					return throttledCPUStat, nil
				}
				return pressureOut, nil
			}
			newGateRunRecorder(exec, gateRunRecorderRoot(t), func(string, ...any) {}, time.Second, nil, nil)(land.GateRun{Bead: "gt-a", Runner: tc.runner})
			if len(calls) != 4 {
				t.Fatalf("the recorder ran %d call(s), want a lookup and read for the throttle, then for the pressure: %q", len(calls), calls)
			}
			for i, at := range []int{0, 2} {
				if got, want := strings.Join(calls[at], " "), "get pods -n forgejo -l "+tc.label+" -o name"; got != want {
					t.Errorf("lookup %d ran %q, want %q", i+1, got, want)
				}
				if got, want := strings.Join(calls[at+1], " "), fmt.Sprintf("-n forgejo exec forgejo-runner-pod-%d -c dind -- ", i+1); !strings.HasPrefix(got, want) {
					t.Errorf("exec %d ran %q, want it naming the pod %q its lookup returned", i+1, got, want)
				}
			}
		})
	}
}

// TestGateRunRecorderRefusesAnUnknownRunner: a Runner not named in gateRunnerPodLabels makes no cluster call, logs one line, writes -1 in all eight counters and still appends the row.
func TestGateRunRecorderRefusesAnUnknownRunner(t *testing.T) {
	t.Parallel()
	for _, runner := range []string{"", "unknown", "deploy"} {
		root := gateRunRecorderRoot(t)
		var log recorderLog
		exec := func(context.Context, ...string) (string, error) {
			t.Errorf("the recorder called the cluster for Runner %q", runner)
			return "", nil
		}
		newGateRunRecorder(exec, root, log.logf, time.Second, nil, nil)(land.GateRun{Bead: "gt-a", Runner: runner})
		if want := fmt.Sprintf("gate run recorder: no runner is known for %q", runner); len(log.lines) != 1 || log.lines[0] != want {
			t.Errorf("Runner %q: the log holds %q, want exactly %q", runner, log.lines, want)
		}
		assertUnmeasured(t, gateRunRecorderRows(t, root))
	}
}
