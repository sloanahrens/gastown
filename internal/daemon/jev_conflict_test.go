package daemon

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/jev"
	"github.com/steveyegge/gastown/internal/jev/battery"
	jevconflict "github.com/steveyegge/gastown/internal/jev/conflict"
	jevdispatch "github.com/steveyegge/gastown/internal/jev/dispatch"
)

func TestJevConflictPatrolIsOptIn(t *testing.T) {
	t.Parallel()
	if IsPatrolEnabled(nil, "jev_conflict") {
		t.Error("jev_conflict must be off when there is no patrol config")
	}
	if IsPatrolEnabled(&DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, "jev_conflict") {
		t.Error("jev_conflict must be off when daemon.json does not mention it")
	}
	off := &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevConflict: &JevConflictConfig{Enabled: false}}}
	if IsPatrolEnabled(off, "jev_conflict") {
		t.Error("an explicit enabled=false must keep jev_conflict off")
	}
	on := &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevConflict: &JevConflictConfig{Enabled: true}}}
	if !IsPatrolEnabled(on, "jev_conflict") {
		t.Error("an explicit enabled=true must turn jev_conflict on")
	}
	// Turning the dispatch patrol on leaves the conflict patrol off.
	dispatchOnly := &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevDispatch: &JevDispatchConfig{Enabled: true}}}
	if IsPatrolEnabled(dispatchOnly, "jev_conflict") {
		t.Error("enabling jev_dispatch must not enable jev_conflict")
	}
}

// With the patrol off, the trigger runs no pass: it makes no last-run record,
// and it logs nothing.
func TestJevConflictTriggerRunsNothingWhenOff(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	logs := &bytes.Buffer{}
	d := &Daemon{
		config: &Config{TownRoot: town},
		logger: log.New(logs, "", 0),
		clock:  clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)),
	}

	d.triggerJevConflict()

	if d.jevConflictRunning.Load() {
		t.Error("the single-flight guard was taken with the patrol off")
	}
	if _, found, _ := loadPatrolLastRun(town, "jev_conflict"); found {
		t.Error("a last-run record was written with the patrol off")
	}
	if logs.Len() != 0 {
		t.Errorf("the trigger logged with the patrol off: %s", logs)
	}
}

// With the patrol on and due, the trigger runs one pass on its goroutine,
// which asks the pairs and records the completion time when it is done.
func TestJevConflictTriggerRunsDuePass(t *testing.T) {
	t.Parallel()
	r := newConflictRig(t)
	now := r.d.clk().Now()

	r.d.triggerJevConflict()
	waitJevConflictIdle(t, r.d)

	if r.opened != 1 {
		t.Errorf("pass opened %d times, want 1", r.opened)
	}
	if r.asker.calls != 3 {
		t.Errorf("asked %d pairs, want 3", r.asker.calls)
	}
	if !strings.Contains(r.logs.String(), "jev_conflict: asked 3 pairs") {
		t.Errorf("log = %q, want the pass summary", r.logs)
	}
	last, found, err := loadPatrolLastRun(r.town, "jev_conflict")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the trigger ran a pass but wrote no last-run record")
	}
	if !last.Equal(now) {
		t.Errorf("last run = %s, want the clock's %s", last, now)
	}
}

// With the patrol on but a pass recorded inside the interval, the trigger starts
// nothing and logs nothing.
func TestJevConflictTriggerSkipsWhenNotDue(t *testing.T) {
	t.Parallel()
	r := newConflictRig(t)
	if err := savePatrolLastRun(r.town, "jev_conflict", r.d.clk().Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	r.d.triggerJevConflict()

	if r.d.jevConflictRunning.Load() {
		t.Error("the single-flight guard was taken for a pass that is not due")
	}
	if r.opened != 0 {
		t.Errorf("opened %d passes, want none before the interval is up", r.opened)
	}
	if r.asker.calls != 0 {
		t.Errorf("asked %d pairs, want none before the interval is up", r.asker.calls)
	}
	if r.logs.Len() != 0 {
		t.Errorf("the trigger logged with the pass not due: %s", r.logs)
	}
}

// A panic in the pass is recovered under the guard and recorded as patrol:jev_conflict.
// synctest.Wait lets the pass goroutine's defers finish before the record and the flag are read.
func TestPatrolGuard4JevConflictRecoversAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newConflictRig(t)
		r.d.jevConflictOpen = func(string, jevconflict.Settings, io.Writer) (*jevconflict.Pass, error) {
			panic("conflict boom")
		}
		r.d.triggerJevConflict()
		synctest.Wait()
		if r.d.jevConflictRunning.Load() {
			t.Error("jevConflictRunning is still true after the pass panicked")
		}
		if recs := r.d.heartbeatPanics.since(time.Time{}); len(recs) != 1 || recs[0].step != "patrol:jev_conflict" || recs[0].value != "conflict boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:jev_conflict record holding the panic", recs)
		}
	})
}

// waitJevConflictIdle waits for the trigger's pass goroutine to finish. The
// deferred clear of the single-flight guard runs on both paths: after the run
// is recorded when the pass returns, and after the guard records the panic when
// the pass panics, so the flag is clear once either happens.
func waitJevConflictIdle(t *testing.T, d *Daemon) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for d.jevConflictRunning.Load() {
		if ctx.Err() != nil {
			t.Fatal("jev_conflict pass did not finish")
		}
		runtime.Gosched()
	}
}

// An enabled patrol with no price refuses to run and says why.
func TestJevConflictRunNeedsAPrice(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(logs, "", 0),
		patrolConfig: &DaemonPatrolConfig{
			Patrols: &PatrolsConfig{JevConflict: &JevConflictConfig{Enabled: true}},
		},
	}

	d.runJevConflict()

	if !strings.Contains(logs.String(), "jev_conflict: error:") ||
		!strings.Contains(logs.String(), "usd_per_billion_tokens") {
		t.Errorf("log = %q, want the missing price named", logs)
	}
}

// conflictCountingAsker answers every pair the same way and counts the calls.
type conflictCountingAsker struct{ calls int }

func (c *conflictCountingAsker) Ask(_ context.Context, _ any, _ map[string]jev.Question) (*jev.Answers, error) {
	c.calls++
	return &jev.Answers{
		Model: "jev-test-1",
		Noul:  map[string]float64{"same_files": 0.6, "same_function": 0.1},
		Score: map[string]jev.ScoreAnswer{"risk": {Score: 1, Confidence: 0.5}},
	}, nil
}

// inFlightBeads are three beads on seats at 10:00, 10:20 and 10:40, the last
// one closed at 10:50, so the pass pairs them three ways.
func inFlightBeads() []*beads.Issue {
	return []*beads.Issue{
		{ID: "gt-a", Title: "Bead a", Status: "in_progress", Description: "attached_at: 2026-10-21T10:00:00Z\n\n## Goal\n\nGoal a.\n"},
		{ID: "gt-b", Title: "Bead b", Status: "in_progress", Description: "attached_at: 2026-10-21T10:20:00Z\n\n## Goal\n\nGoal b.\n"},
		{ID: "gt-c", Title: "Bead c", Status: "closed", ClosedAt: "2026-10-21T10:50:00Z",
			Description: "attached_at: 2026-10-21T10:40:00Z\n\n## Goal\n\nGoal c.\n"},
	}
}

// conflictRig is an enabled daemon over a temp town whose conflict passes open
// through a fake, so no pass reaches Jev or the rig's beads.
type conflictRig struct {
	d      *Daemon
	town   string
	logs   *bytes.Buffer
	asker  *conflictCountingAsker
	pass   *jevconflict.Pass
	opened int
}

func newConflictRig(t *testing.T) *conflictRig {
	t.Helper()
	town := t.TempDir()
	r := &conflictRig{
		town:  town,
		logs:  &bytes.Buffer{},
		asker: &conflictCountingAsker{},
	}
	r.d = &Daemon{
		config: &Config{TownRoot: town},
		logger: log.New(r.logs, "", 0),
		clock:  clockwork.NewFakeClockAt(time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{JevConflict: &JevConflictConfig{
			Enabled: true, MaxUSDPerDay: 2.5, USDPerBillionTokens: 3,
		}}},
	}
	r.pass = &jevconflict.Pass{
		Asker:      r.asker,
		Lister:     stubPlaced{all: inFlightBeads()},
		LogPath:    jevconflict.LogPath(town),
		CursorPath: jevconflict.CursorPath(town),
		PairsPath:  jevconflict.PairsPath(town),
		Allows:     func() (bool, error) { return true, nil },
		Now:        func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) },
	}
	r.d.jevConflictOpen = func(string, jevconflict.Settings, io.Writer) (*jevconflict.Pass, error) {
		r.opened++
		return r.pass, nil
	}
	if err := battery.WriteCursor(r.pass.CursorPath, battery.Cursor{Time: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	return r
}

// The trigger's pass asks one pair per placement pairing and logs a line for
// each, and a second pass over the same placements asks nothing.
func TestJevConflictRunLogsEachPairOnce(t *testing.T) {
	t.Parallel()
	r := newConflictRig(t)

	r.d.runJevConflict()

	if r.asker.calls != 3 {
		t.Errorf("asked %d pairs, want 3", r.asker.calls)
	}
	raw, err := os.ReadFile(r.pass.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n"); n != 3 {
		t.Errorf("conflict log has %d lines, want 3", n)
	}
	if !strings.Contains(r.logs.String(), "jev_conflict: asked 3 pairs, 0 failed, 0 given up") {
		t.Errorf("log = %q, want the pass summary", r.logs)
	}

	// The cursor is rewound, so the same placements come round again. Every pair
	// is already done.
	if err := battery.WriteCursor(r.pass.CursorPath, battery.Cursor{Time: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	r.d.runJevConflict()
	if r.asker.calls != 3 {
		t.Errorf("a second pass asked %d pairs in total, want still 3", r.asker.calls)
	}
}

// The dispatch pass reads the same placements and writes the same log, whether
// or not the conflict patrol runs over them. The conflict pass writes only its
// own files.
func TestJevConflictLeavesDispatchUnchanged(t *testing.T) {
	t.Parallel()
	off := runDispatchOver(t, false)
	on := runDispatchOver(t, true)

	if !reflect.DeepEqual(off.summary, on.summary) {
		t.Errorf("dispatch summary with the conflict patrol on = %+v, off = %+v", on.summary, off.summary)
	}
	if !bytes.Equal(off.log, on.log) {
		t.Errorf("dispatch log with the conflict patrol on differs:\non:  %s\noff: %s", on.log, off.log)
	}
	if off.summary.Asked != 3 {
		t.Errorf("dispatch asked %d beads, want the three placements", off.summary.Asked)
	}
}

// dispatchRun is what one dispatch pass left behind.
type dispatchRun struct {
	summary jevdispatch.Summary
	log     []byte
}

// runDispatchOver runs one dispatch pass over the in-flight beads in a fresh
// town. With conflictOn it also runs one conflict pass over the same beads
// first, so the two share the placements and nothing else.
func runDispatchOver(t *testing.T, conflictOn bool) dispatchRun {
	t.Helper()
	town := t.TempDir()
	lister := stubPlaced{all: inFlightBeads()}
	cursor := battery.Cursor{Time: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)}
	now := func() time.Time { return time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC) }

	dispatch := &jevdispatch.Pass{
		Asker:      &dispatchCountingAsker{},
		Lister:     lister,
		LogPath:    jevdispatch.LogPath(town),
		CursorPath: jevdispatch.CursorPath(town),
		RetryPath:  jevdispatch.RetryPath(town),
		Allows:     func() (bool, error) { return true, nil },
		Now:        now,
	}
	if err := battery.WriteCursor(dispatch.CursorPath, cursor); err != nil {
		t.Fatal(err)
	}

	if conflictOn {
		conflict := &jevconflict.Pass{
			Asker:      &conflictCountingAsker{},
			Lister:     lister,
			LogPath:    jevconflict.LogPath(town),
			CursorPath: jevconflict.CursorPath(town),
			PairsPath:  jevconflict.PairsPath(town),
			Allows:     func() (bool, error) { return true, nil },
			Now:        now,
		}
		if err := battery.WriteCursor(conflict.CursorPath, cursor); err != nil {
			t.Fatal(err)
		}
		if _, err := conflict.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	sum, err := dispatch.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dispatch.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	return dispatchRun{summary: sum, log: raw}
}
