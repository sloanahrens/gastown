package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// passDaemon is a daemon with overrun_guard on and nothing else to read, so a
// pass finds no seats and ends at once.
func passDaemon(t *testing.T) *Daemon {
	t.Helper()
	return &Daemon{
		config:       &Config{TownRoot: t.TempDir()},
		logger:       log.New(io.Discard, "", 0),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: true}}},
	}
}

// TestOverrunPassStartMarker: a pass reads as running from its start until its
// completion record clears the mark, so a health read can tell a pass in flight
// from one that is merely overdue (gt-46l6ct).
func TestOverrunPassStartMarker(t *testing.T) {
	t.Parallel()

	t.Run("a held pass reads its start, and nothing after it ends", func(t *testing.T) {
		t.Parallel()
		d := passDaemon(t)
		if got := d.overrunGuardRun.RunningSince(); !got.IsZero() {
			t.Fatalf("RunningSince before any pass = %v, want zero", got)
		}

		start := time.Date(2026, 11, 26, 6, 0, 0, 0, time.UTC)
		fc := clockwork.NewFakeClockAt(start)
		d.clock = fc
		var during time.Time
		d.runOverrunGuardPass(func() {
			during = d.overrunGuardRun.RunningSince()
			fc.Advance(time.Minute)
		})

		if during.IsZero() {
			t.Fatal("RunningSince inside a started pass = zero, want the pass start")
		}
		if !during.Equal(start) {
			t.Errorf("RunningSince inside the pass = %v, want the fake clock's reading %v", during, start)
		}
		if got := d.overrunGuardRun.last(); !got.Equal(start.Add(time.Minute)) {
			t.Errorf("the completion record = %v, want the clock reading at the pass's end %v", got, start.Add(time.Minute))
		}
		if got := d.overrunGuardRun.RunningSince(); !got.IsZero() {
			t.Errorf("RunningSince after the pass ended = %v, want zero", got)
		}
	})

	t.Run("the guard's goroutine marks its pass", func(t *testing.T) {
		t.Parallel()
		// The pass runs on its own goroutine, as the trigger starts it, but over
		// the fake seams the sibling pass tests use: its cycle reads no rig, seat
		// or bead, and the only file it writes is this subtest's town dir. The
		// trigger hard-codes the production seams, so its own due-ness and its
		// flag release stay covered by TestOverrunGuardFailedSaveSuppressesTheRerun.
		synctest.Test(t, func(t *testing.T) {
			d := passDaemon(t)
			f := newOverrunFake(0)
			var during time.Time
			go d.runOverrunGuardPass(func() {
				during = d.overrunGuardRun.RunningSince()
				d.runOverrunGuard(f.seams())
			})
			// The bubble joins the pass goroutine, so the wait is not wall-clock.
			synctest.Wait()
			if during.IsZero() {
				t.Fatal("RunningSince inside the goroutine's pass = zero, want the pass start")
			}
			if d.overrunGuardRun.last().IsZero() {
				t.Fatal("the goroutine's pass recorded no completion, so no pass ran")
			}
			if got := d.overrunGuardRun.RunningSince(); !got.IsZero() {
				t.Errorf("RunningSince after the guard's pass = %v, want zero", got)
			}
		})
	})
}

// runningSinceFromFile is the file-backed read the health tick performs:
// healthSources.Ticks reads the whole record once and asks runningSinceOf. The
// start-marker test below reads through those same two seams, so removing the
// single-call wrapper another bead deletes (gt-jcdmm7) leaves the test intact.
// A missing record reads as no pass running, as that wrapper did.
func runningSinceFromFile(townRoot, patrol string, daemonStarted time.Time) (time.Time, error) {
	state, err := readPatrolLastRunFile(townRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return runningSinceOf(state, patrol, daemonStarted)
}

// TestOverrunPassStartMarkerFile: a pass persists its start to
// patrol_last_run.json while it runs, and its completion removes the entry. A
// start older than the daemon's own start reads as not running, so a pass a
// dead daemon left behind is not shown as in flight (gt-v9ynaw).
func TestOverrunPassStartMarkerFile(t *testing.T) {
	t.Parallel()

	t.Run("a started pass writes its start and its end removes it", func(t *testing.T) {
		t.Parallel()
		d := passDaemon(t)
		root := d.config.TownRoot
		before := time.Now()
		var during time.Time
		var duringErr error
		d.runOverrunGuardPass(func() {
			during, duringErr = runningSinceFromFile(root, "overrun_guard", before)
		})

		if duringErr != nil {
			t.Fatalf("runningSinceFromFile inside the pass: %v", duringErr)
		}
		if during.IsZero() {
			t.Fatal("the pass start inside a started pass = zero, want the start in the file")
		}
		runs, err := ReadPatrolLastRuns(root)
		if err != nil {
			t.Fatalf("ReadPatrolLastRuns after the pass: %v", err)
		}
		if runs["overrun_guard"].IsZero() {
			t.Fatal("the pass recorded no completion, so its end never cleared the marker")
		}
		got, err := runningSinceFromFile(root, "overrun_guard", before)
		if err != nil {
			t.Fatalf("runningSinceFromFile after the pass: %v", err)
		}
		if !got.IsZero() {
			t.Errorf("running_since after the pass = %v, want the entry removed", got)
		}
		state, err := readPatrolLastRunFile(root)
		if err != nil {
			t.Fatalf("read the last-run record after the pass: %v", err)
		}
		if since, ok := state.RunningSince["overrun_guard"]; ok {
			t.Errorf("the last-run record after the pass still carries a start for overrun_guard: %v", since)
		}
	})

	t.Run("a start older than the daemon's start reads as not running", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		old := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
		if err := savePatrolRunningSince(root, "overrun_guard", old); err != nil {
			t.Fatalf("savePatrolRunningSince: %v", err)
		}

		got, err := runningSinceFromFile(root, "overrun_guard", old.Add(time.Hour))
		if err != nil {
			t.Fatalf("runningSinceFromFile with a later daemon start: %v", err)
		}
		if !got.IsZero() {
			t.Errorf("running_since %v from before the daemon started = %v, want not running", old, got)
		}

		got, err = runningSinceFromFile(root, "overrun_guard", old.Add(-time.Hour))
		if err != nil {
			t.Fatalf("runningSinceFromFile with an earlier daemon start: %v", err)
		}
		if !got.Equal(old) {
			t.Errorf("running_since from after the daemon started = %v, want %v", got, old)
		}
	})

	t.Run("an unknown daemon start is an error, not a read", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := savePatrolRunningSince(root, "overrun_guard", time.Now()); err != nil {
			t.Fatalf("savePatrolRunningSince: %v", err)
		}
		if _, err := runningSinceFromFile(root, "overrun_guard", time.Time{}); err == nil {
			t.Error("runningSinceFromFile with no daemon start = nil error, want an error")
		}
	})

	t.Run("a corrupt file is reported, not read as idle", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		path := filepath.Join(root, "daemon", "patrol_last_run.json")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("{not json"), 0644); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}
		_, err := runningSinceFromFile(root, "overrun_guard", time.Now())
		if !errors.Is(err, ErrPatrolLastRunCorrupt) {
			t.Errorf("runningSinceFromFile on a corrupt file: err = %v, want ErrPatrolLastRunCorrupt", err)
		}
	})

	t.Run("an unreadable file is an error, not read as idle", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		// A directory where the record should be: the file exists but cannot be
		// read, which is not the missing-file case.
		if err := os.MkdirAll(patrolLastRunPath(root), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		_, err := runningSinceFromFile(root, "overrun_guard", time.Now())
		if err == nil {
			t.Error("runningSinceFromFile on an unreadable file = nil error, want an error")
		}
		if errors.Is(err, fs.ErrNotExist) {
			t.Errorf("runningSinceFromFile on an unreadable file: err = %v, want a read error, not a missing file", err)
		}
	})

	t.Run("a town with no record reads as not running", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		got, err := runningSinceFromFile(root, "overrun_guard", time.Now())
		if err != nil {
			t.Fatalf("runningSinceFromFile with no record: %v", err)
		}
		if !got.IsZero() {
			t.Errorf("running_since with no record = %v, want not running", got)
		}
	})
}

// TestOverrunPassTicksFillRunningSince: Ticks carries the overrun_guard pass
// start while it runs, and zero for other patrols and after it ends (gt-6yyt2j).
func TestOverrunPassTicksFillRunningSince(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, d *Daemon) map[string]time.Time {
		t.Helper()
		ticks, err := (&healthSources{d: d}).Ticks()
		if err != nil {
			t.Fatalf("Ticks: %v", err)
		}
		got := map[string]time.Time{}
		for _, tk := range ticks {
			got[tk.Name] = tk.RunningSince
		}
		return got
	}
	d := passDaemon(t)
	d.patrolConfig.Patrols.WispReaper = &WispReaperConfig{Enabled: true}
	start := time.Date(2026, 11, 26, 6, 0, 0, 0, time.UTC)
	d.clock = clockwork.NewFakeClockAt(start)
	if err := SaveState(d.config.TownRoot, &State{StartedAt: start.Add(-time.Hour)}); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	var during map[string]time.Time
	d.runOverrunGuardPass(func() { during = read(t, d) })
	if s := during["overrun_guard"]; !s.Equal(start) {
		t.Errorf("RunningSince for overrun_guard in its pass = %v, want the fake clock's reading %v", s, start)
	}
	if got, ok := during["wisp_reaper"]; !ok || !got.IsZero() {
		t.Errorf("RunningSince for wisp_reaper = %v (listed %v), want it listed and zero", got, ok)
	}
	if got := read(t, d)["overrun_guard"]; !got.IsZero() {
		t.Errorf("RunningSince for overrun_guard after its pass = %v, want zero", got)
	}
}

// TestOverrunPassTicksWithoutDaemonStart: an unknown daemon start blanks no
// tick. Only a marker in flight needs the start to be told from a stale one, so
// only a pass in flight reads UNKNOWN, and only for that patrol (gt-6yyt2j,
// gt-gg176y).
func TestOverrunPassTicksWithoutDaemonStart(t *testing.T) {
	t.Parallel()

	t.Run("no pass in flight reads every tick", func(t *testing.T) {
		t.Parallel()
		d := passDaemon(t)
		got, err := (&healthSources{d: d}).Ticks()
		if err != nil {
			t.Fatalf("Ticks with no daemon start and no pass in flight: %v", err)
		}
		listed := false
		for _, tk := range got {
			if tk.Name != "overrun_guard" {
				continue
			}
			listed = true
			if !tk.RunningSince.IsZero() {
				t.Errorf("RunningSince for overrun_guard = %v, want zero with no pass in flight", tk.RunningSince)
			}
		}
		if !listed {
			t.Errorf("Ticks = %+v, want overrun_guard listed", got)
		}
	})

	t.Run("a pass in flight is that patrol's UNKNOWN, not the read's", func(t *testing.T) {
		t.Parallel()
		d := passDaemon(t)
		d.patrolConfig.Patrols.WispReaper = &WispReaperConfig{Enabled: true}
		var logs bytes.Buffer
		d.logger = log.New(&logs, "", 0)
		var ticks []townhealth.Tick
		var err error
		d.runOverrunGuardPass(func() {
			ticks, err = (&healthSources{d: d}).Ticks()
			if err != nil {
				return
			}
			// A second read of the same state: the line is per change.
			_, err = (&healthSources{d: d}).Ticks()
		})
		if err != nil {
			t.Fatalf("Ticks with a pass in flight and no daemon start: %v", err)
		}
		byName := map[string]townhealth.Tick{}
		for _, tk := range ticks {
			byName[tk.Name] = tk
		}
		guard, ok := byName["overrun_guard"]
		if !ok {
			t.Fatalf("Ticks = %+v, want overrun_guard listed", ticks)
		}
		if guard.Err == nil {
			t.Errorf("overrun_guard tick Err = nil, want the unknown daemon start")
		}
		if reaper, ok := byName["wisp_reaper"]; !ok || reaper.Err != nil {
			t.Errorf("wisp_reaper tick = %+v (listed %v), want it listed with no error", reaper, ok)
		}
		want := "health ticks: overrun_guard: a pass is in flight and the daemon start is unknown; its tick is UNKNOWN"
		if got := strings.Count(logs.String(), want); got != 1 {
			t.Errorf("log carries the overrun_guard UNKNOWN line %d times, want once:\n%s", got, logs.String())
		}
		if strings.Contains(logs.String(), "health ticks: wisp_reaper:") {
			t.Errorf("log names wisp_reaper, whose tick is fine:\n%s", logs.String())
		}

		// The pass ended and cleared its marker: nothing is unknown, so a later
		// read is clean and logs nothing.
		logs.Reset()
		ticks, err = (&healthSources{d: d}).Ticks()
		if err != nil {
			t.Fatalf("Ticks after the pass: %v", err)
		}
		for _, tk := range ticks {
			if tk.Err != nil {
				t.Errorf("tick %s after the pass carries Err = %v, want none", tk.Name, tk.Err)
			}
		}
		if logs.Len() != 0 {
			t.Errorf("log after the pass = %q, want nothing", logs.String())
		}
	})

	t.Run("a read that fails clears the set, so the next UNKNOWN is logged again", func(t *testing.T) {
		t.Parallel()
		d := passDaemon(t)
		var logs bytes.Buffer
		d.logger = log.New(&logs, "", 0)
		path := filepath.Join(d.config.TownRoot, "daemon", "patrol_last_run.json")
		want := "health ticks: overrun_guard: a pass is in flight and the daemon start is unknown; its tick is UNKNOWN"
		var failErr error
		d.runOverrunGuardPass(func() {
			if _, err := (&healthSources{d: d}).Ticks(); err != nil {
				t.Errorf("first Ticks in the pass: %v", err)
				return
			}
			held, err := os.ReadFile(path)
			if err != nil {
				t.Errorf("reading the record the pass wrote: %v", err)
				return
			}
			if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
				t.Errorf("write corrupt record: %v", err)
				return
			}
			_, failErr = (&healthSources{d: d}).Ticks()
			if err := os.WriteFile(path, held, 0o644); err != nil {
				t.Errorf("restoring the record: %v", err)
				return
			}
			if _, err := (&healthSources{d: d}).Ticks(); err != nil {
				t.Errorf("Ticks after the record was restored: %v", err)
			}
		})
		if !errors.Is(failErr, ErrPatrolLastRunCorrupt) {
			t.Fatalf("Ticks on the corrupt record: err = %v, want ErrPatrolLastRunCorrupt", failErr)
		}
		if got := strings.Count(logs.String(), want); got != 2 {
			t.Errorf("log carries the overrun_guard UNKNOWN line %d times, want twice (once before the failed read, once after it recovered):\n%s", got, logs.String())
		}
	})

	t.Run("a corrupt record is an error, not an empty read", func(t *testing.T) {
		t.Parallel()
		d := passDaemon(t)
		path := filepath.Join(d.config.TownRoot, "daemon", "patrol_last_run.json")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("{not json"), 0644); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}
		_, err := (&healthSources{d: d}).Ticks()
		if !errors.Is(err, ErrPatrolLastRunCorrupt) {
			t.Errorf("Ticks on a corrupt record: err = %v, want ErrPatrolLastRunCorrupt", err)
		}
	})
}

// TestOverrunPassReadSeat: a pass's three per-seat reads come back from one
// function (overrunReadSeat), each answer and each error in its own field, made
// in order for the seat it was given, with the escalation wait read only
// outside a gate (gt-872lkl).
func TestOverrunPassReadSeat(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	answerErr, gateErr, waitErr := errors.New("answer unreadable"), errors.New("container-gate slot status: boom"), errors.New("escalation unreadable")
	seat := overrunSeat{Rig: "gastown", Polecat: "toast", Bead: "gt-872lkl"}
	who := "gastown/toast/gt-872lkl"

	tests := []struct {
		name                        string
		inGate, waiting             bool
		gateErr, waitErr, answerErr error
		answeredAt                  time.Time
		want                        overrunSeatReads
		wantWaitRead                bool
	}{
		{name: "outside a gate reads the escalation wait", waiting: true, answeredAt: answered,
			want: overrunSeatReads{waiting: true, answeredAt: answered}, wantWaitRead: true},
		{name: "inside a gate reads no escalation wait", inGate: true, waiting: true, answeredAt: answered,
			want: overrunSeatReads{inGate: true, answeredAt: answered}},
		{name: "each failed read keeps its own error", gateErr: gateErr, waitErr: waitErr, answerErr: answerErr,
			want: overrunSeatReads{gateErr: gateErr, waitingErr: waitErr, answeredErr: answerErr}, wantWaitRead: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			call := func(read string, got overrunSeat) {
				calls = append(calls, read+" "+got.Rig+"/"+got.Polecat+"/"+got.Bead)
			}
			s := overrunSeams{
				// A still clock: the reads take no time, so their times stay zero.
				now: func() time.Time { return answered },
				escalationAnsweredAt: func(got overrunSeat) (time.Time, error) {
					call("answered", got)
					return tc.answeredAt, tc.answerErr
				},
				gateRunning: func(got overrunSeat) (bool, error) { call("gate", got); return tc.inGate, tc.gateErr },
				escalationWaiting: func(got overrunSeat) (bool, error) {
					call("waiting", got)
					return tc.waiting, tc.waitErr
				},
			}

			if got := overrunReadSeat(s, seat); got != tc.want {
				t.Errorf("overrunReadSeat = %+v, want %+v", got, tc.want)
			}
			wantCalls := "answered " + who + ", gate " + who
			if tc.wantWaitRead {
				wantCalls += ", waiting " + who
			}
			if got := strings.Join(calls, ", "); got != wantCalls {
				t.Errorf("seam calls = %q, want %q", got, wantCalls)
			}
		})
	}
}

// TestOverrunPassSeatLoopReads: the seat loop makes the three per-seat reads
// through overrunReadSeat, in order, only for a seat whose overrun state it
// could read. A seat whose state cannot be read is skipped before any per-seat
// read, so it is never judged on a partial read (gt-872lkl).
func TestOverrunPassSeatLoopReads(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	judged := overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-ok111"}
	skipped := overrunSeat{Rig: "gastown", Polecat: "nux", Bead: "gt-bad22"}
	f := newOverrunFake(5*time.Minute, judged, skipped)

	// A state file that cannot be parsed: the seat is skipped before any read.
	path, err := overrunStatePath(d.config.TownRoot, skipped.Bead)
	if err != nil {
		t.Fatalf("overrunStatePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}

	var calls []string
	f.escalationAnsweredAt = func(seat overrunSeat) (time.Time, error) {
		calls = append(calls, "answered "+seat.Bead)
		return time.Time{}, nil
	}
	f.gateRunning = func(seat overrunSeat) (bool, error) {
		calls = append(calls, "gate "+seat.Bead)
		return false, nil
	}
	f.escalationWaiting = func(seat overrunSeat) (bool, error) {
		calls = append(calls, "waiting "+seat.Bead)
		return false, nil
	}

	d.runOverrunGuard(f.seams())

	want := "answered " + judged.Bead + ", gate " + judged.Bead + ", waiting " + judged.Bead
	if got := strings.Join(calls, ", "); got != want {
		t.Errorf("per-seat reads = %q, want %q (none for the unreadable-state seat)", got, want)
	}
	if !strings.Contains(buf.String(), "cannot read state for "+skipped.Bead) {
		t.Errorf("log does not report the unreadable state that skipped the seat:\n%s", buf.String())
	}
}

// TestOverrunPassSeatLoopUnreadableStateKeepsTheEscalationLog: a seat skipped
// for an unreadable overrun state makes no per-seat read, so it cannot use up
// the pass's one escalation-read log line. The unreadable seat comes first and
// a later judged seat's escalation read fails: the pass still logs that
// failure, naming the judged seat's bead (gt-tkoixy).
func TestOverrunPassSeatLoopUnreadableStateKeepsTheEscalationLog(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	skipped := overrunSeat{Rig: "gastown", Polecat: "nux", Bead: "gt-bad22"}
	judged := overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-ok111"}
	f := newOverrunFake(5*time.Minute, skipped, judged)

	// A state file that cannot be parsed: the seat is skipped before any read.
	path, err := overrunStatePath(d.config.TownRoot, skipped.Bead)
	if err != nil {
		t.Fatalf("overrunStatePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir state dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}

	var calls []string
	record := func(read string, seat overrunSeat) { calls = append(calls, read+" "+seat.Bead) }
	f.escalationAnsweredAt = func(seat overrunSeat) (time.Time, error) { record("answered", seat); return time.Time{}, nil }
	f.gateRunning = func(seat overrunSeat) (bool, error) { record("gate", seat); return false, nil }
	f.escalationWaiting = func(seat overrunSeat) (bool, error) {
		record("waiting", seat)
		return false, errors.New("escalation store unreadable")
	}

	// The fake clock is shared and calls is appended to, so read one seat at a time.
	s := f.seams()
	s.readPoolSize = 1
	d.runOverrunGuard(s)

	wantCalls := "answered " + judged.Bead + ", gate " + judged.Bead + ", waiting " + judged.Bead
	if got := strings.Join(calls, ", "); got != wantCalls {
		t.Errorf("per-seat reads = %q, want %q (none for the unreadable-state seat)", got, wantCalls)
	}
	if want := "cannot read the escalation state for " + judged.Bead; strings.Count(buf.String(), want) != 1 {
		t.Errorf("log has %d %q lines, want 1 (the skipped seat used none):\n%s", strings.Count(buf.String(), want), want, buf.String())
	}
}

// TestOverrunPassStats: a pass times each seat's three reads on its own clock
// and, when it ends, tells passDone how many seats it read, the wall time it
// took, the seat whose reads took longest with each read's time, and how many
// reads failed. A dry run is reported too (gt-m0c0im).
func TestOverrunPassStats(t *testing.T) {
	t.Parallel()

	t.Run("two seats: the slowest seat, its read times and no failed reads", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		slow := overrunSeat{Rig: "gastown", Polecat: "furiosa", Bead: "gt-slow11"}
		fast := overrunSeat{Rig: "gastown", Polecat: "toast", Bead: "gt-fast11"}
		// The quick seat is read first, so the slowest seat has to be chosen
		// from the read times, not from the seat order.
		f := newOverrunFake(5*time.Minute, fast, slow)
		// Each read advances the fake clock: slow's answer 7 s and gate 1 s,
		// fast's answer 2 s; every other read takes none.
		answerTook := map[string]time.Duration{slow.Bead: 7 * time.Second, fast.Bead: 2 * time.Second}
		f.escalationAnsweredAt = func(seat overrunSeat) (time.Time, error) {
			f.now = f.now.Add(answerTook[seat.Bead])
			return time.Time{}, nil
		}
		f.gateRunning = func(seat overrunSeat) (bool, error) {
			if seat.Bead == slow.Bead {
				f.now = f.now.Add(time.Second)
			}
			return false, nil
		}
		f.escalationWaiting = func(overrunSeat) (bool, error) { return false, nil }

		var got passStats
		calls := 0
		s := f.seams()
		// The fake clock is shared, so the reads run one at a time (gt-5ngy14).
		s.readPoolSize = 1
		s.passDone = func(stats passStats) { calls++; got = stats }
		d.runOverrunGuard(s)

		if calls != 1 {
			t.Fatalf("passDone calls = %d, want 1", calls)
		}
		if got.seats != 2 {
			t.Errorf("seats = %d, want 2", got.seats)
		}
		if got.failedReads != 0 {
			t.Errorf("failedReads = %d, want 0", got.failedReads)
		}
		if got.wall != 10*time.Second {
			t.Errorf("wall = %s, want 10s (the reads' own time on the pass clock)", got.wall)
		}
		want := passSeatReads{rig: slow.Rig, polecat: slow.Polecat, bead: slow.Bead,
			reads: overrunSeatReads{answeredTook: 7 * time.Second, gateTook: time.Second}}
		if got.slowest != want {
			t.Errorf("slowest = %+v, want %+v", got.slowest, want)
		}
	})

	t.Run("a failed gate read counts as one failed read", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, overrunSeat{Rig: "gastown", Polecat: "nux", Bead: "gt-fail11"})
		f.gateRunning = func(overrunSeat) (bool, error) {
			return false, errors.New("container-gate slot status: boom")
		}

		var got passStats
		s := f.seams()
		s.passDone = func(stats passStats) { got = stats }
		d.runOverrunGuard(s)

		if got.seats != 1 {
			t.Errorf("seats = %d, want 1", got.seats)
		}
		if got.failedReads != 1 {
			t.Errorf("failedReads = %d, want 1", got.failedReads)
		}
	})

	t.Run("a failed escalation-wait read counts as one failed read", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, overrunSeat{Rig: "gastown", Polecat: "nux", Bead: "gt-wait11"})
		// The seat is outside its gate, so its escalation-wait read is made and fails.
		f.escalationWaiting = func(overrunSeat) (bool, error) { return false, errors.New("bd list: connection refused") }
		var got passStats
		s := f.seams()
		s.passDone = func(stats passStats) { got = stats }
		d.runOverrunGuard(s)
		if got.seats != 1 || got.failedReads != 1 {
			t.Errorf("seats %d, failedReads %d; want 1 seat and the failed wait read", got.seats, got.failedReads)
		}
	})

	t.Run("a failed answered-time and gate read count both", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, overrunSeat{Rig: "gastown", Polecat: "nux", Bead: "gt-both11"})
		f.escalationAnsweredAt = func(overrunSeat) (time.Time, error) { return time.Time{}, errors.New("escalation store unreadable") }
		f.gateRunning = func(overrunSeat) (bool, error) { return false, errors.New("container-gate slot status: boom") }
		var got passStats
		s := f.seams()
		s.passDone = func(stats passStats) { got = stats }
		d.runOverrunGuard(s)
		if got.seats != 1 || got.failedReads != 2 {
			t.Errorf("seats %d, failedReads %d; want 1 seat and both failed reads", got.seats, got.failedReads)
		}
	})

	t.Run("a tie for the slowest seat keeps the earlier seat", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		first := overrunSeat{Rig: "gastown", Polecat: "furiosa", Bead: "gt-tie111"}
		f := newOverrunFake(5*time.Minute, first, overrunSeat{Rig: "gastown", Polecat: "toast", Bead: "gt-tie222"})
		// Every seat's timed reads take 2 s answering and 1 s reading its gate
		// state, so the two seats tie at 3 s and the earlier one is the slowest.
		f.escalationAnsweredAt = func(overrunSeat) (time.Time, error) { f.now = f.now.Add(2 * time.Second); return time.Time{}, nil }
		f.gateRunning = func(overrunSeat) (bool, error) { f.now = f.now.Add(time.Second); return false, nil }
		var got passStats
		s := f.seams()
		s.readPoolSize = 1 // the fake clock is shared (gt-5ngy14)
		s.passDone = func(stats passStats) { got = stats }
		d.runOverrunGuard(s)
		if got.seats != 2 || got.slowest.bead != first.Bead {
			t.Errorf("seats %d, slowest %q; want 2 seats and the earlier seat %q", got.seats, got.slowest.bead, first.Bead)
		}
	})

	t.Run("a seat list that cannot be read still reports", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		f := newOverrunFake(5 * time.Minute)

		var got passStats
		calls := 0
		s := f.seams()
		s.workingSeats = func() ([]overrunSeat, error) { return nil, errors.New("bd list: store unavailable") }
		s.passDone = func(stats passStats) { calls++; got = stats }
		d.runOverrunGuard(s)

		// The failure is logged; the pass still ends with the report it has.
		if calls != 1 {
			t.Fatalf("passDone calls = %d, want 1", calls)
		}
		if got.seats != 0 {
			t.Errorf("seats = %d, want 0", got.seats)
		}
	})

	t.Run("a dry run is reported too", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, true)
		f := newOverrunFake(5*time.Minute, overrunSeat{Rig: "gastown", Polecat: "toast", Bead: "gt-dry11"})

		var got passStats
		calls := 0
		s := f.seams()
		s.passDone = func(stats passStats) { calls++; got = stats }
		d.runOverrunGuard(s)

		if calls != 1 {
			t.Fatalf("passDone calls = %d, want 1", calls)
		}
		if got.seats != 1 {
			t.Errorf("seats = %d, want 1", got.seats)
		}
	})
}

// TestOverrunPassStatsNoSeats: a pass with no working seats still ends with a
// report: 0 seats, no slowest seat and no failed reads (gt-m0c0im).
func TestOverrunPassStatsNoSeats(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(5 * time.Minute)

	var got passStats
	calls := 0
	s := f.seams()
	s.passDone = func(stats passStats) { calls++; got = stats }
	d.runOverrunGuard(s)

	if calls != 1 {
		t.Fatalf("passDone calls = %d, want 1", calls)
	}
	if got.seats != 0 {
		t.Errorf("seats = %d, want 0", got.seats)
	}
	if got.slowest != (passSeatReads{}) {
		t.Errorf("slowest = %+v, want none", got.slowest)
	}
	if got.failedReads != 0 {
		t.Errorf("failedReads = %d, want 0", got.failedReads)
	}
}

// TestOverrunPassLine: the production passDone hook logs one line per pass: its
// seat count and wall time, the slowest seat with its exempt reads, and the
// reads that failed. A pass that read no seat has no slowest seat (gt-0r6j2r).
func TestOverrunPassLine(t *testing.T) {
	t.Parallel()
	// The slowest seat's three reads: 1 s answering, 7 s in its gate and 1 s
	// waiting on its escalation; the answer is inside the total.
	slow := passSeatReads{rig: "gastown", polecat: "furiosa", bead: "gt-slow11",
		reads: overrunSeatReads{answeredTook: time.Second, gateTook: 7 * time.Second, waitingTook: time.Second}}
	for _, tc := range []struct {
		name  string
		stats passStats
		want  string
	}{
		{"two seats, a slowest seat and a failed read",
			passStats{seats: 2, wall: 48 * time.Second, slowest: slow, failedReads: 1},
			"overrun_guard: pass: 2 seats in 48s; slowest gastown/furiosa 9s (gate 7s, escalation 1s); 1 read failed\n"},
		{"no seats", passStats{wall: time.Second}, "overrun_guard: pass: 0 seats in 1s\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, buf := newOverrunDaemon(t, false)
			// The production seam, so the wiring and the line are both under test.
			d.overrunProdSeams().passDone(tc.stats)
			if got := buf.String(); got != tc.want {
				t.Errorf("pass line = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestOverrunPassReadDeadline: a per-seat read past its 8 s deadline fails for that
// seat only, and the other seats are judged as usual (gt-jhthh0). That covers a read
// whose clock reading ran past the deadline, and one still running at it, which must
// not hold the pass.
func TestOverrunPassReadDeadline(t *testing.T) {
	t.Parallel()
	slow := overrunSeat{Rig: "gastown", Polecat: "furiosa", Bead: "gt-slow22"}
	fast := overrunSeat{Rig: "gastown", Polecat: "toast", Bead: "gt-fast22"}
	const deadline = "seat read ran past its deadline"

	t.Run("a gate read past the deadline on the pass clock", func(t *testing.T) {
		t.Parallel()
		d, buf := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, slow, fast)
		f.gateRunning = func(seat overrunSeat) (bool, error) {
			if seat.Bead == slow.Bead {
				f.now = f.now.Add(overrunSeatReadDeadline + time.Second)
			}
			return false, nil
		}
		var stats passStats
		s := f.seams()
		s.readPoolSize = 1
		s.passDone = func(got passStats) { stats = got }
		d.runOverrunGuard(s)
		if log := buf.String(); stats.seats != 2 || stats.failedReads != 1 || strings.Count(log, deadline) != 1 || !strings.Contains(log, "gate state for "+slow.Bead) {
			t.Errorf("seats %d, failed reads %d; want 2 seats and the slow gate read failed once:\n%s", stats.seats, stats.failedReads, log)
		}
	})

	t.Run("a read still running at the deadline", func(t *testing.T) {
		t.Parallel()
		d, buf := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, slow, fast)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		// The slow seat's answer is the first read, so only its timer fires.
		f.escalationAnsweredAt = func(seat overrunSeat) (time.Time, error) {
			if seat.Bead == slow.Bead {
				<-release
			}
			return time.Time{}, nil
		}
		fired := make(chan time.Time, 1)
		fired <- time.Time{}
		calls := 0
		s := f.seams()
		s.readPoolSize = 1
		s.after = func(time.Duration) <-chan time.Time {
			if calls++; calls == 1 {
				return fired
			}
			return make(chan time.Time)
		}
		var stats passStats
		s.passDone = func(got passStats) { stats = got }
		done := make(chan struct{})
		go func() { defer close(done); d.runOverrunGuard(s) }()
		select {
		case <-done:
		case <-time.After(workspaceHangGuard): //testpolicy:allow no-sleep — a hang guard only: the pass returns once every read is answered, so this fires only when a read still running holds it, the failure the test pins
			t.Fatalf("the pass did not return within %s: a read still running held it", workspaceHangGuard)
		}
		if log := buf.String(); stats.seats != 2 || stats.failedReads != 1 || strings.Count(log, deadline) != 1 || !strings.Contains(log, "escalation answer for "+slow.Bead) {
			t.Errorf("seats %d, failed reads %d; want 2 seats and the slow answer read failed once:\n%s", stats.seats, stats.failedReads, log)
		}
	})
}

// TestOverrunPassReadDeadlineRows pins the three parts of the per-seat read
// deadline the guard documents (gt-kduatg): the escalation-waiting read is
// bounded by the same hand-fired timer as the other two, a read's panic reaches
// the pass's caller instead of being swallowed, and the deadline itself is the
// 8 seconds the guard names, not any value the test reads back.
func TestOverrunPassReadDeadlineRows(t *testing.T) {
	t.Parallel()
	slow := overrunSeat{Rig: "gastown", Polecat: "furiosa", Bead: "gt-slow33"}
	fast := overrunSeat{Rig: "gastown", Polecat: "toast", Bead: "gt-fast33"}
	const deadline = "seat read ran past its deadline"

	t.Run("the escalation-waiting read still running at its timer fails once", func(t *testing.T) {
		t.Parallel()
		d, buf := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, slow, fast)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		// The gate read answers outside the gate, so the slow seat's waiting
		// read is the third read it makes, and the one left running until the
		// test cleanup releases it.
		f.escalationWaiting = func(seat overrunSeat) (bool, error) {
			if seat.Bead == slow.Bead {
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}
			return false, nil
		}
		fired := make(chan time.Time, 1)
		fired <- time.Time{}
		calls := 0
		s := f.seams()
		// One seat at a time, so the timer calls come in read order and the
		// third one is the slow seat's waiting read.
		s.readPoolSize = 1
		s.after = func(time.Duration) <-chan time.Time {
			if calls++; calls == 3 {
				return fired
			}
			return make(chan time.Time)
		}
		var stats passStats
		s.passDone = func(got passStats) { stats = got }
		done := make(chan struct{})
		go func() { defer close(done); d.runOverrunGuard(s) }()
		select {
		case <-done:
		case <-time.After(workspaceHangGuard): //testpolicy:allow no-sleep — a hang guard only: the pass returns once the waiting read's timer fires, so this fires only when that read is unbounded and holds it, the failure the test pins
			t.Fatalf("the pass did not return within %s: the waiting read was not bounded", workspaceHangGuard)
		}
		if log := buf.String(); stats.seats != 2 || stats.failedReads != 1 || strings.Count(log, deadline) != 1 || !strings.Contains(log, "escalation state for "+slow.Bead) {
			t.Errorf("seats %d, failed reads %d; want 2 seats and the slow waiting read failed once:\n%s", stats.seats, stats.failedReads, log)
		}
	})

	t.Run("a panicking read reaches the pass's caller", func(t *testing.T) {
		t.Parallel()
		d, _ := newOverrunDaemon(t, false)
		f := newOverrunFake(5*time.Minute, slow, fast)
		// The panic is raised inside overrunBoundedRead's own goroutine, so only
		// the re-raise in its caller carries it out to the pass.
		f.gateRunning = func(seat overrunSeat) (bool, error) {
			if seat.Bead == slow.Bead {
				panic("boom")
			}
			return false, nil
		}
		s := f.seams()
		var got any
		func() {
			defer func() { got = recover() }()
			d.runOverrunGuard(s)
		}()
		if got != "boom" {
			t.Fatalf("the pass recovered %v, want the read's panic value boom", got)
		}
	})

	// The deadline is pinned as a literal: every other row adds the constant to
	// the fake clock or in a message, so any value would otherwise pass.
	if overrunSeatReadDeadline != 8*time.Second {
		t.Errorf("overrunSeatReadDeadline = %s, want 8s", overrunSeatReadDeadline)
	}
}

// TestOverrunPassJudgesInSeatOrder: a pass whose six gate reads finish last
// seat first still nudges and logs in seat order, as a serial pass did (gt-n742vz).
func TestOverrunPassJudgesInSeatOrder(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	seats := make([]overrunSeat, 6)
	release := make([]chan struct{}, len(seats))
	at := map[string]int{}
	var want []string
	for i := range seats {
		seats[i] = overrunSeat{Rig: "gastown", Polecat: "p" + strconv.Itoa(i), Bead: "gt-ord" + strconv.Itoa(i)}
		release[i] = make(chan struct{})
		at[seats[i].Bead] = i
		want = append(want, seats[i].Rig+"/"+seats[i].Polecat)
	}
	f := newOverrunFake(13*time.Minute, seats...)
	stuck := make(chan struct{}, len(seats))
	f.gateRunning = func(seat overrunSeat) (bool, error) {
		select {
		case <-release[at[seat.Bead]]:
		case <-time.After(workspaceHangGuard): //testpolicy:allow no-sleep — the hang guard: a read never released is reported, not waited on
			stuck <- struct{}{}
		}
		if i := at[seat.Bead]; i > 0 {
			close(release[i-1]) // release the seat before this one, so the reads finish last seat first
		}
		return false, nil
	}
	f.escalationWaiting = func(overrunSeat) (bool, error) { return false, errors.New("escalation unreadable") }
	s := f.seams()
	s.readPoolSize = len(seats)
	close(release[len(seats)-1])
	runPoolBounded(t, "the judging pass", 1, 1, func(int) { d.runOverrunGuard(s) })
	if n := len(stuck); n != 0 {
		t.Fatalf("%d gate reads were never released within %s", n, workspaceHangGuard)
	}
	if got := strings.Join(overrunMarks(buf.String()), ","); got != strings.Join(want, ",") {
		t.Errorf("judged in order %q, want seat order %q", got, strings.Join(want, ","))
	}
	if out := buf.String(); strings.Count(out, "cannot read the escalation state") != 1 || !strings.Contains(out, "for gt-ord0,") {
		t.Errorf("escalation read not logged once, for the first seat in seat order:\n%s", out)
	}
}

// TestOverrunPassBudgetStops: a pass starts no seat read once its budget (the interval less
// a margin: 50 s) has passed on the pass clock, and logs how many seats it did not reach
// (gt-gn4roo). Each seat's two timed reads advance the fake clock 6 s each, under the read
// deadline, so a seat costs 12 s: the reads that begin at 0, 12, 24, 36 and 48 s run, the
// rest do not. The reads run one at a time (readPoolSize 1) because the clock is shared.
func TestOverrunPassBudgetStops(t *testing.T) {
	t.Parallel()
	const seatCount = 20
	seats := make([]overrunSeat, seatCount)
	for i := range seats {
		seats[i] = overrunSeat{Rig: "gastown", Polecat: fmt.Sprintf("b%02d", i), Bead: fmt.Sprintf("gt-bud%02d", i)}
	}
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(5*time.Minute, seats...)
	read := 0
	f.escalationAnsweredAt = func(overrunSeat) (time.Time, error) {
		read++
		f.now = f.now.Add(6 * time.Second)
		return time.Time{}, nil
	}
	f.gateRunning = func(overrunSeat) (bool, error) {
		f.now = f.now.Add(6 * time.Second)
		return false, nil
	}
	s := f.seams()
	s.readPoolSize = 1
	s.passDone = func(stats passStats) { d.logger.Printf("%s", overrunPassLine(stats)) }
	runPoolBounded(t, "the pass", 1, 1, func(int) { d.runOverrunGuard(s) })
	if read != 5 {
		t.Errorf("%d seats read, want the 5 whose reads begin within 50 s", read)
	}
	if log := buf.String(); !strings.Contains(log, "15 seats not reached") {
		t.Errorf("the pass line does not name the 15 seats not reached:\n%s", log)
	}
}

// TestOverrunPassBudgetEdges: a pass whose next read would begin at exactly the budget does not
// start it, and the seats the budget leaves unread are not judged. Each seat's two timed reads
// advance the fake clock 5 s each, 10 s a seat, so against the 60 s interval less its 10 s
// margin (50 s) the reads would begin at 0, 10, 20, 30, 40 and 50 s: five run, not six. The
// seats are slung past the nudge threshold, so a seat the loop judged would be marked; the 15
// the budget left unread are not (gt-5ke9ft).
func TestOverrunPassBudgetEdges(t *testing.T) {
	t.Parallel()
	const (
		seatCount = 20
		readSeats = 5 // the reads that begin before the 50 s budget
	)
	seats := make([]overrunSeat, seatCount)
	for i := range seats {
		seats[i] = overrunSeat{Rig: "gastown", Polecat: fmt.Sprintf("e%02d", i), Bead: fmt.Sprintf("gt-edge%02d", i)}
	}
	d, buf := newOverrunDaemon(t, false)
	// Past the nudge threshold, so an unread seat the loop judged would be marked.
	f := newOverrunFake(defaultOverrunGuardNudgeAfter+time.Minute, seats...)
	read := 0
	// Each timed read advances the shared clock 5 s, so a seat costs 10 s and the next
	// seat's read would begin 10 s later.
	f.escalationAnsweredAt = func(overrunSeat) (time.Time, error) {
		read++
		f.now = f.now.Add(5 * time.Second)
		return time.Time{}, nil
	}
	f.gateRunning = func(overrunSeat) (bool, error) {
		f.now = f.now.Add(5 * time.Second)
		return false, nil
	}
	s := f.seams()
	// The fake clock is shared, so the reads run one at a time.
	s.readPoolSize = 1
	s.passDone = func(stats passStats) { d.logger.Printf("%s", overrunPassLine(stats)) }
	runPoolBounded(t, "the pass", 1, 1, func(int) { d.runOverrunGuard(s) })

	if read != readSeats {
		t.Errorf("%d seats read, want %d: the read that would begin at exactly 50 s is not started", read, readSeats)
	}
	if log := buf.String(); !strings.Contains(log, "15 seats not reached") {
		t.Errorf("the pass line does not name the 15 seats not reached:\n%s", log)
	}

	marked := map[string]bool{}
	for _, who := range overrunMarks(buf.String()) {
		marked[who] = true
	}
	stopped := map[string]bool{}
	for _, who := range f.stops {
		stopped[who] = true
	}
	for i, seat := range seats {
		who := seat.Rig + "/" + seat.Polecat
		if i < readSeats {
			// The control: the reached seats are past the threshold, so a pass that
			// judged no seat at all cannot pass for one that judged only these.
			if !marked[who] {
				t.Errorf("the reached seat %s was not marked, so the threshold was not exercised", who)
			}
			continue
		}
		if marked[who] || stopped[who] {
			t.Errorf("the unreached seat %s was judged; a seat the budget left unread is not nudged or stopped", who)
		}
	}
}

// TestOverrunPassBudgetResumes: a pass the budget cuts after 5 of 20 seats leaves the next pass
// to start its reads at the first seat not reached, and a pass that reaches every seat leaves
// the next to start at the first seat. The order is the order the escalation-answer reads are
// made in (readPoolSize 1, so one at a time).
func TestOverrunPassBudgetResumes(t *testing.T) {
	t.Parallel()
	seats := make([]overrunSeat, 20)
	for i := range seats {
		seats[i] = overrunSeat{Rig: "gastown", Polecat: fmt.Sprintf("r%02d", i), Bead: fmt.Sprintf("gt-res%02d", i)}
	}
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(5*time.Minute, seats...)
	var order []string
	step := 6 * time.Second
	f.escalationAnsweredAt = func(seat overrunSeat) (time.Time, error) {
		order = append(order, seat.Bead[len("gt-res"):])
		f.now = f.now.Add(step)
		return time.Time{}, nil
	}
	f.gateRunning = func(overrunSeat) (bool, error) { f.now = f.now.Add(step); return false, nil }
	s := f.seams()
	s.readPoolSize = 1
	pass := func() string {
		order = nil
		runPoolBounded(t, "the pass", 1, 1, func(int) { d.runOverrunGuard(s) })
		return strings.Join(order, ",")
	}
	for i, want := range []string{"00,01,02,03,04", "05,06,07,08,09", "10,11,12,13,14", "15,16,17,18,19", "00,01,02,03,04"} {
		if got := pass(); got != want {
			t.Errorf("pass %d read seats %s, want %s", i+1, got, want)
		}
	}
	// Reads that take no time reach every seat from the cursor (seat 05), and clear it.
	step = 0
	if got, want := pass(), "05,06,07,08,09,10,11,12,13,14,15,16,17,18,19,00,01,02,03,04"; got != want {
		t.Errorf("a pass from the cursor read seats %s, want %s", got, want)
	}
	if got, want := pass(), "00,01,02,03,04,05,06,07,08,09,10,11,12,13,14,15,16,17,18,19"; got != want {
		t.Errorf("the pass after one that reached every seat read seats %s, want %s", got, want)
	}
}

// TestOverrunPassBudgetResumesWithoutTheCursorSeat: the cursor bead can leave the seat list
// between passes (the seat submitted, was parked, or its bead closed). The pass then starts
// its reads at the first seat and replaces the stale cursor with the seat it left unread, so
// the pass after it starts there, not at the cursor that is now back in the list (gt-cvqypo).
// The reads run one at a time (readPoolSize 1) because each advances the shared fake clock.
func TestOverrunPassBudgetResumesWithoutTheCursorSeat(t *testing.T) {
	t.Parallel()
	seats := make([]overrunSeat, 20)
	for i := range seats {
		seats[i] = overrunSeat{Rig: "gastown", Polecat: fmt.Sprintf("c%02d", i), Bead: fmt.Sprintf("gt-curs%02d", i)}
	}
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(5*time.Minute, seats...)
	var order []string
	step := 6 * time.Second
	f.escalationAnsweredAt = func(seat overrunSeat) (time.Time, error) {
		order = append(order, seat.Bead[len("gt-curs"):])
		f.now = f.now.Add(step)
		return time.Time{}, nil
	}
	f.gateRunning = func(overrunSeat) (bool, error) { f.now = f.now.Add(step); return false, nil }
	s := f.seams()
	s.readPoolSize = 1
	pass := func() string {
		order = nil
		runPoolBounded(t, "the pass", 1, 1, func(int) { d.runOverrunGuard(s) })
		return strings.Join(order, ",")
	}
	// The budget cuts the first pass after 5 seats, leaving the cursor on seat 05.
	if got, want := pass(), "00,01,02,03,04"; got != want {
		t.Fatalf("the first pass read seats %s, want %s", got, want)
	}
	// Seat 05's bead is gone. The pass starts at the first seat (index seats[-1] would
	// panic) and its own cursor names seat 06, the seat it did not reach.
	without05 := append(append([]overrunSeat{}, seats[:5]...), seats[6:]...)
	f.seats = without05
	if got, want := pass(), "00,01,02,03,04"; got != want {
		t.Errorf("the pass without its cursor seat read seats %s, want %s", got, want)
	}
	// With seat 05 back, the next pass starts at seat 06, not at the stale cursor seat 05.
	f.seats = seats
	if got, want := pass(), "06,07,08,09,10"; got != want {
		t.Errorf("the pass after the missing cursor seat read seats %s, want %s", got, want)
	}
}
