package daemon

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/steveyegge/gastown/internal/scheduler/capacity"
	"github.com/steveyegge/gastown/internal/schedulerrun"
)

// The daemon's automatic dispatch — the spec dispatcher and the queued-work
// dispatch — stands down while the operator's town-wide hold file exists
// (gt-ifijm). Each test uses a temp town root; the real ~/gt/seat-refill.hold
// is never read.

func writeOperatorHold(t *testing.T, townRoot string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(townRoot, "seat-refill.hold"), nil, 0644); err != nil {
		t.Fatalf("write hold: %v", err)
	}
}

// countContaining returns how many lines contain every fragment.
func countContaining(lines []string, fragments ...string) int {
	n := 0
	for _, l := range lines {
		ok := true
		for _, f := range fragments {
			if !strings.Contains(l, f) {
				ok = false
				break
			}
		}
		if ok {
			n++
		}
	}
	return n
}

// lineLogger is a *log.Logger whose output is split into lines on read.
func lineLogger() (*log.Logger, func() []string) {
	var buf bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	})
	return log.New(w, "", 0), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Split(strings.TrimSpace(buf.String()), "\n")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestDispatchQueuedWork_OperatorHold_SkipsDispatchAndLogsOnce covers
// heartbeat step 14: the scheduled-dispatch pass slings queued beads
// (executeSling) and must stand down under the hold, logging once per
// hold-state change. It runs in process since gt-638go.9, so the tick forks
// nothing: the assertion that no gt subprocess appears is the point.
func TestDispatchQueuedWork_OperatorHold_SkipsDispatchAndLogsOnce(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeOperatorHold(t, townRoot)
	logger, lines := lineLogger()
	gt := newFakeCLI(nil)
	d := &Daemon{
		config:        &Config{TownRoot: townRoot},
		logger:        logger,
		execCmd:       gt.run,
		schedulerDeps: schedulerDepsForTest(),
	}

	for i := 0; i < 3; i++ {
		d.dispatchQueuedWork()
	}
	if calls := gt.argvs(); len(calls) != 0 {
		t.Fatalf("the daemon forked gt during an operator hold: %q", calls)
	}
	if n := countContaining(lines(), "scheduler dispatch", "seat-refill.hold"); n != 1 {
		t.Errorf("hold logged %d times over 3 ticks, want once; log: %v", n, lines())
	}

	if err := os.Remove(filepath.Join(townRoot, "seat-refill.hold")); err != nil {
		t.Fatal(err)
	}
	// A malformed scheduler state file stops the pass inside planning, before
	// it reads any store: this is the unit tier, where reaching bd at all is a
	// tripwire failure. What the tick proves here is that it runs the pass in
	// this process — the log line is the run, and the empty gt argv is the
	// absence of the subprocess this change removed.
	if err := os.MkdirAll(filepath.Join(townRoot, ".runtime"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, ".runtime", "scheduler-state.json"), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	d.dispatchQueuedWork()
	if calls := gt.argvs(); len(calls) != 0 {
		t.Errorf("scheduled dispatch still shells out to gt: %q", calls)
	}
	if n := countContaining(lines(), "Scheduler dispatch failed"); n != 1 {
		t.Errorf("after the hold lifted, the tick did not run a dispatch pass; log: %v", lines())
	}
	if n := countContaining(lines(), "scheduler dispatch", "hold lifted"); n != 1 {
		t.Errorf("hold lift logged %d times, want once; log: %v", n, lines())
	}
}

// The hold-lifted line names the dispatchers that came back and whether each
// is on, so the operator reading daemon.log learns what resumed without a
// second lookup (gt-xiw7o).
func TestDispatchQueuedWork_HoldLiftedLineNamesTheDispatchers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		spec bool
		want string
	}{
		{"spec_dispatch on", true, "(spec_dispatch on)"},
		{"spec_dispatch off", false, "(spec_dispatch off)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			townRoot := t.TempDir()
			writeOperatorHold(t, townRoot)
			logger, lines := lineLogger()
			d := &Daemon{
				config: &Config{TownRoot: townRoot},
				logger: logger,
				patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
					SpecDispatch: &SpecDispatchConfig{Enabled: boolPtr(tc.spec)},
				}},
				schedulerDeps: schedulerDepsForTest(),
			}

			d.dispatchQueuedWork() // logs the hold once
			if err := os.Remove(filepath.Join(townRoot, "seat-refill.hold")); err != nil {
				t.Fatal(err)
			}
			// A malformed scheduler state file stops the pass inside planning,
			// before it reads any store: this is the unit tier.
			if err := os.MkdirAll(filepath.Join(townRoot, ".runtime"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(townRoot, ".runtime", "scheduler-state.json"), []byte("{not json"), 0644); err != nil {
				t.Fatal(err)
			}
			d.dispatchQueuedWork()

			want := "Resuming scheduler dispatch: operator dispatch hold lifted " + tc.want
			if n := countContaining(lines(), want); n != 1 {
				t.Errorf("hold lift logged %q %d times, want once; log: %v", want, n, lines())
			}
		})
	}
}

// schedulerDepsForTest is a scheduler deps set that dispatches nothing: the
// tests that drive the heartbeat tick care about the gate, not the sling.
func schedulerDepsForTest() schedulerrun.Deps {
	return schedulerrun.Deps{
		Sling: func(context.Context, string, capacity.PendingBead) (schedulerrun.SlingOutcome, error) {
			return schedulerrun.SlingOutcome{}, nil
		},
		Seats: func(string, bool) (schedulerrun.Seats, error) { return schedulerrun.Seats{}, nil },
	}
}
