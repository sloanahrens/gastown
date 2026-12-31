package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/supervisor"
)

// workBeadStore is the work-bead store a seat read goes to, by bead id. A bead
// it does not hold is an open bead with no labels and no notes.
type workBeadStore map[string]*beads.Issue

func (b workBeadStore) open([]string, time.Duration) workBeadReader { return b }

func (b workBeadStore) Show(id string) (*beads.Issue, error) {
	if issue, ok := b[id]; ok {
		return issue, nil
	}
	return &beads.Issue{ID: id}, nil
}

func (b workBeadStore) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, nil }

// unreadableBeads is a work-bead store that cannot be read; the error names the
// bead, so a test can tell which read a tick kept.
type unreadableBeads struct{}

func (unreadableBeads) open([]string, time.Duration) workBeadReader { return unreadableBeads{} }

func (unreadableBeads) Show(id string) (*beads.Issue, error) {
	return nil, errors.New("bd show: " + id + " unavailable")
}

func (unreadableBeads) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, nil }

// emptyErrBeads is a work-bead store whose reads fail with an error that has no
// text, so the tick has no message to keep.
type emptyErrBeads struct{}

func (emptyErrBeads) open([]string, time.Duration) workBeadReader { return emptyErrBeads{} }

func (emptyErrBeads) Show(string) (*beads.Issue, error) { return nil, errors.New("") }

func (emptyErrBeads) List(beads.ListOptions) ([]*beads.Issue, error) { return nil, nil }

// readyNote is the READY TO LAND block gt done writes when it submits a bead
// for landing at submitted.
func readyNote(submitted string) string {
	return "READY TO LAND\n" +
		"Branch: polecat/capable/gt-aaa11+abc123\n" +
		"Head: b4336e1b89ea1d7fca33a726377c463282601686\n" +
		"Target: main\n" +
		"Worker: capable\n" +
		"Submitted: " + submitted + "\n"
}

func TestOverrunGuardEnabled(t *testing.T) {
	t.Parallel()
	if IsPatrolEnabled(nil, "overrun_guard") {
		t.Error("expected overrun_guard disabled for nil config")
	}
	if IsPatrolEnabled(&DaemonPatrolConfig{}, "overrun_guard") {
		t.Error("expected overrun_guard disabled with no patrols")
	}
	absent := &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}
	if IsPatrolEnabled(absent, "overrun_guard") {
		t.Error("expected overrun_guard disabled when the key is absent")
	}
	off := &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{}}}
	if IsPatrolEnabled(off, "overrun_guard") {
		t.Error("expected overrun_guard disabled when enabled is false")
	}
	on := &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: true}}}
	if !IsPatrolEnabled(on, "overrun_guard") {
		t.Error("expected overrun_guard enabled")
	}
}

func TestOverrunGuardInterval(t *testing.T) {
	t.Parallel()
	with := func(c OverrunGuardConfig) *DaemonPatrolConfig {
		return &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &c}}
	}
	tests := []struct {
		name     string
		cfg      *DaemonPatrolConfig
		interval time.Duration
		nudge    time.Duration
		stop     time.Duration
	}{
		{"nil config", nil, time.Minute, 12 * time.Minute, 20 * time.Minute},
		{"nil patrols", &DaemonPatrolConfig{}, time.Minute, 12 * time.Minute, 20 * time.Minute},
		{"empty strings", with(OverrunGuardConfig{}), time.Minute, 12 * time.Minute, 20 * time.Minute},
		{"invalid strings", with(OverrunGuardConfig{IntervalStr: "soon", NudgeAfter: "x", StopAfter: "y"}), time.Minute, 12 * time.Minute, 20 * time.Minute},
		{"zero", with(OverrunGuardConfig{IntervalStr: "0s", NudgeAfter: "0s", StopAfter: "0s"}), time.Minute, 12 * time.Minute, 20 * time.Minute},
		{"negative", with(OverrunGuardConfig{IntervalStr: "-1m", NudgeAfter: "-1m", StopAfter: "-1m"}), time.Minute, 12 * time.Minute, 20 * time.Minute},
		{"configured", with(OverrunGuardConfig{IntervalStr: "30s", NudgeAfter: "5m", StopAfter: "9m"}), 30 * time.Second, 5 * time.Minute, 9 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := overrunGuardInterval(tt.cfg); got != tt.interval {
				t.Errorf("interval = %v, want %v", got, tt.interval)
			}
			nudge, stop := overrunGuardThresholds(tt.cfg)
			if nudge != tt.nudge || stop != tt.stop {
				t.Errorf("thresholds = %v, %v; want %v, %v", nudge, stop, tt.nudge, tt.stop)
			}
		})
	}
}

// overrunFake holds the fake seams and the calls they received.
type overrunFake struct {
	now   time.Time
	seats []overrunSeat
	slung map[string]time.Time // by bead
	stops []string             // seats whose session was stopped

	// calls is the ordered log of the stop's side effects, "<step> <rig>/<polecat>";
	// failOn makes the named step return its error each time it runs.
	calls  []string
	failOn map[string]error

	// resetWorktree, when set, is the stop's worktree reset, logged as
	// "reset-worktree". nil leaves the seam unset, so the call lists of the
	// stops that do not test the reset stay as they were.
	resetWorktree func(seat overrunSeat) error
	// removeSandbox, when set, is the stop's sandbox removal, logged as
	// "sandbox". nil leaves the seam unset, so the call lists of the stops that
	// do not test it stay as they were.
	removeSandbox func(seat overrunSeat) error
	// handedBack lists the beads handBack received, with the branch it was given.
	handedBack []string
	// pushed lists the bead and branch each push received; agentBeadsReset the
	// bead each agent-bead reset was for; endRuns the bead whose run the stop
	// ended (with the time each end was stamped), endRunErr what that record
	// answers when it is set.
	pushed          []string
	agentBeadsReset []string
	endRuns         []string
	endRunAts       []time.Time
	endRunErr       error
	// stillOursErr, when set, is what the re-check before the run's end answers
	// an error; notOurs says the bead is no longer the stopped seat's.
	notOurs      bool
	stillOursErr error
	// beadHeld says the release's bead re-read finds the bead still hooked to
	// its seat; beadReadErr, when set, is what the read answers instead. The
	// fake is built held, so only the tests about the re-read set them.
	beadHeld    bool
	beadReadErr error
	// handBackNotes lists the note each handBack call carried, in the same order.
	handBackNotes []string
	// spanEnd, when set, is the stop's span close; spanEnds records the
	// "<bead> <at>" each successful close was given, in call order.
	spanEnd  func(seat overrunSeat, at time.Time) error
	spanEnds []string
	// usageWrites lists the seats the stop's usage write was called with;
	// usageErr, when set, is what it returns.
	usageWrites []overrunSeat
	usageErr    error

	// submitted is what the submittedNow re-check answers from the start;
	// readyAfterStop makes it answer true once the session has been stopped,
	// the bead gaining gt:ready-to-land between the listing and the hand-back.
	submitted, readyAfterStop bool

	// gateRunning answers whether the seat is inside its own gate. nil leaves
	// the gate seam unset: no exemption, every seat's time counts.
	gateRunning func(seat overrunSeat) (bool, error)
	// escalationWaiting answers whether the seat waits on an escalation it
	// raised. nil leaves the seam unset: no exemption.
	escalationWaiting func(seat overrunSeat) (bool, error)
	// escalationAnsweredAt answers when the seat's ESCALATED stop was answered.
	// nil leaves the seam unset: the clock stays where the stop left it.
	escalationAnsweredAt func(seat overrunSeat) (time.Time, error)

	// lapsed and lapsedErr are what the resumed-stop re-check answers.
	lapsed    string
	lapsedErr error
}

// step logs one stop step and returns the error injected for it.
func (f *overrunFake) step(name string, seat overrunSeat) error {
	f.calls = append(f.calls, name+" "+seat.Rig+"/"+seat.Polecat)
	return f.failOn[name]
}

func (f *overrunFake) seams() overrunSeams {
	s := f.baseSeams()
	s.writeUsage = func(seat overrunSeat) error {
		f.usageWrites = append(f.usageWrites, seat)
		return f.usageErr
	}
	if f.resetWorktree != nil {
		s.resetWorktree = func(seat overrunSeat) error {
			f.calls = append(f.calls, "reset-worktree "+seat.Rig+"/"+seat.Polecat)
			return f.resetWorktree(seat)
		}
	}
	if f.removeSandbox != nil {
		s.removeSandbox = func(seat overrunSeat) error {
			f.calls = append(f.calls, "sandbox "+seat.Rig+"/"+seat.Polecat)
			return f.removeSandbox(seat)
		}
	}
	if f.spanEnd != nil {
		s.spanEnd = func(seat overrunSeat, at time.Time) error {
			f.calls = append(f.calls, "span-end "+seat.Rig+"/"+seat.Polecat)
			if err := f.spanEnd(seat, at); err != nil {
				return err
			}
			f.spanEnds = append(f.spanEnds, seat.Bead+" "+at.Format(time.RFC3339))
			return nil
		}
	}
	return s
}

func (f *overrunFake) baseSeams() overrunSeams {
	return overrunSeams{
		now:          func() time.Time { return f.now },
		workingSeats: func() ([]overrunSeat, error) { return f.seats, nil },
		slungAt: func(seat overrunSeat) (time.Time, bool) {
			t, ok := f.slung[seat.Bead]
			return t, ok
		},
		submittedNow: func(overrunSeat) bool {
			return f.submitted || (f.readyAfterStop && len(f.stops) > 0)
		},
		gateRunning:          f.gateRunning,
		escalationWaiting:    f.escalationWaiting,
		escalationAnsweredAt: f.escalationAnsweredAt,
		pause:                func(seat overrunSeat) error { return f.step("pause", seat) },
		clearPause:           func(seat overrunSeat) error { return f.step("clear-pause", seat) },
		stopSession: func(seat overrunSeat) error {
			if err := f.step("stop", seat); err != nil {
				return err
			}
			f.stops = append(f.stops, seat.Rig+"/"+seat.Polecat)
			return nil
		},
		checkpoint: func(seat overrunSeat) error { return f.step("checkpoint", seat) },
		push: func(seat overrunSeat) error {
			if err := f.step("push", seat); err != nil {
				return err
			}
			f.pushed = append(f.pushed, seat.Bead+" "+seat.Branch)
			return nil
		},
		stillOurs: func(overrunSeat) (bool, error) {
			if f.stillOursErr != nil {
				return false, f.stillOursErr
			}
			return !f.notOurs, nil
		},
		beadStillHeld: func(overrunSeat) (bool, error) {
			if f.beadReadErr != nil {
				return false, f.beadReadErr
			}
			return f.beadHeld, nil
		},
		endRun: func(seat overrunSeat, at time.Time) error {
			if f.endRunErr != nil {
				return f.endRunErr
			}
			f.endRuns = append(f.endRuns, seat.Bead)
			f.endRunAts = append(f.endRunAts, at)
			return nil
		},
		resetAgentBead: func(seat overrunSeat) error {
			if err := f.step("reset-agent-bead", seat); err != nil {
				return err
			}
			f.agentBeadsReset = append(f.agentBeadsReset, seat.Bead)
			return nil
		},
		recordCleanup: func(seat overrunSeat) error { return f.step("record-cleanup", seat) },
		retire:        func(seat overrunSeat) error { return f.step("retire", seat) },
		stopLapsed: func(seat overrunSeat, _ bool) (string, error) {
			f.calls = append(f.calls, "recheck "+seat.Rig+"/"+seat.Polecat)
			return f.lapsed, f.lapsedErr
		},
		handBack: func(seat overrunSeat, elapsed time.Duration, note string) error {
			if err := f.step("hand-back", seat); err != nil {
				return err
			}
			f.handedBack = append(f.handedBack, seat.Bead+" "+seat.Branch+" "+elapsed.String())
			f.handBackNotes = append(f.handBackNotes, note)
			return nil
		},
	}
}

var overrunSlung = time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

func newOverrunFake(elapsed time.Duration, seats ...overrunSeat) *overrunFake {
	f := &overrunFake{now: overrunSlung.Add(elapsed), slung: map[string]time.Time{}, beadHeld: true}
	for _, s := range seats {
		f.slung[s.Bead] = overrunSlung
	}
	f.seats = seats
	return f
}

// TestOverrunFakeUsageSeam pins the fake's usage write: it records the seat it
// is called with and returns the fake's usageErr.
func TestOverrunFakeUsageSeam(t *testing.T) {
	t.Parallel()
	seat := overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11", Branch: "polecat/capable/gt-aaa11+abc123"}
	tests := []struct {
		name     string
		usageErr error
	}{
		{name: "returns the fake's error", usageErr: errors.New("usage write refused")},
		{name: "no error set returns nil"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newOverrunFake(time.Minute, seat)
			f.usageErr = tt.usageErr
			if err := f.seams().writeUsage(seat); err != tt.usageErr {
				t.Errorf("writeUsage error = %v, want %v", err, tt.usageErr)
			}
			if want := []overrunSeat{seat}; !slices.Equal(f.usageWrites, want) {
				t.Errorf("usageWrites = %v, want %v", f.usageWrites, want)
			}
		})
	}
}

func newOverrunDaemon(t *testing.T, dryRun bool) (*Daemon, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: true, DryRun: dryRun}}}
	return &Daemon{
		config:       &Config{TownRoot: t.TempDir()},
		patrolConfig: cfg,
		logger:       log.New(&buf, "", 0),
	}, &buf
}

// overrunMarks returns the "<rig>/<polecat>" of each saved mark in log, in
// order, nil when there is none. It reads the line the guard logs when a mark
// is written; the dry-run and unsaved-state lines are not marks.
func overrunMarks(log string) []string {
	const prefix = "overrun_guard: marked "
	var marks []string
	for _, line := range strings.Split(log, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		who, _, _ := strings.Cut(strings.TrimPrefix(line, prefix), " ")
		marks = append(marks, who)
	}
	return marks
}

func TestOverrunMarksReadsOnlySavedMarks(t *testing.T) {
	t.Parallel()
	log := strings.Join([]string{
		"overrun_guard: marked gastown/a on gt-a after 12m0s; no message sent",
		"overrun_guard: dry run: would mark gastown/b on gt-b",
		"overrun_guard: WARNING: gastown/c marked on gt-c but state not saved (x) — it may be marked again",
	}, "\n")
	if got, want := overrunMarks(log), []string{"gastown/a"}; !slices.Equal(got, want) {
		t.Errorf("overrunMarks = %v, want %v", got, want)
	}
	if got := overrunMarks("overrun_guard: pass: 0 seats in 0s"); got != nil {
		t.Errorf("overrunMarks with no mark = %v, want nil", got)
	}
}

func TestOverrunSeamsHaveNoNudgeHook(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(overrunSeams{})
	for i := 0; i < typ.NumField(); i++ {
		if typ.Field(i).Name == "nudged" {
			t.Fatal("overrunSeams has a nudged field, want none")
		}
	}
}

func TestRunOverrunGuard_DryRunLogsOnly(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, true)
	f := newOverrunFake(21*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 0 || len(f.stops) != 0 {
		t.Errorf("dry run called nudge %v / stop %v, want neither", overrunMarks(buf.String()), f.stops)
	}
	if n := strings.Count(buf.String(), "would stop gastown/capable on gt-aaa11"); n != 1 {
		t.Errorf("log has %d 'would stop' lines, want 1:\n%s", n, buf.String())
	}
	if st, err := readOverrunState(d.config.TownRoot, "gt-aaa11"); err != nil || !st.NudgedAt.IsZero() {
		t.Errorf("dry run wrote state %+v (err %v), want none", st, err)
	}
}

func TestRunOverrunGuard_DryRunNudgeWritesNothing(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, true)
	f := newOverrunFake(13*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 0 {
		t.Errorf("dry run marked %v", overrunMarks(buf.String()))
	}
	if !strings.Contains(buf.String(), "would mark gastown/capable on gt-aaa11") {
		t.Errorf("log lacks the would-mark line:\n%s", buf.String())
	}
	if st, _ := readOverrunState(d.config.TownRoot, "gt-aaa11"); !st.NudgedAt.IsZero() {
		t.Errorf("dry run persisted NudgedAt %v", st.NudgedAt)
	}
}

func TestRunOverrunGuard_SkipsSubmittedAndParked(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(30*time.Minute,
		overrunSeat{Rig: "gastown", Polecat: "a", Bead: "gt-sub11", Submitted: true},
		overrunSeat{Rig: "gastown", Polecat: "b", Bead: "gt-par11", Parked: true},
		overrunSeat{Rig: "gastown", Polecat: "c", Bead: ""},
	)

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 0 || len(f.stops) != 0 {
		t.Errorf("skipped seats were acted on: nudges %v, stops %v", overrunMarks(buf.String()), f.stops)
	}
}

// A bead carrying a scheduled: label gets the ordinary overrun rule like any
// other bead: a seat on it is stopped once it passes the ordinary stop time.
func TestRunOverrunGuard_ScheduledLabelGetsOrdinaryRule(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	tm := newFakeTmux(newFixedClock())
	d.tmux = tm
	d.openWorkBeads = workBeadStore{
		"gt-sch01": {ID: "gt-sch01", Labels: []string{"scheduled:deep-review"}},
	}.open

	seatFor := supervisor.SeatFor("gastown", string(constants.RolePolecat), "furiosa")
	if _, err := intent.Update(d.config.TownRoot, supervisor.IntentSeat(seatFor), func(r *intent.Record) error {
		r.WorkBead = "gt-sch01"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	created := testEpoch.Add(-time.Hour)
	tm.addSession(session.PolecatSessionName(d.prefixRegistry().PrefixForRig("gastown"), "furiosa"), "node", created)
	seat, ok := d.overrunSeatFor(t.TempDir(), "gastown", "furiosa")
	if !ok {
		t.Fatal("scheduled-label seat was dropped")
	}
	f := newOverrunFake(21*time.Minute, seat)

	d.runOverrunGuard(f.seams())

	if want := []string{"gastown/furiosa"}; !slices.Equal(f.stops, want) {
		t.Errorf("stops = %v, want %v: a scheduled: label must get the ordinary stop", f.stops, want)
	}
}

// A state file saved before the scheduled stop was deleted still loads: the
// removed scheduled field is ignored by the JSON decode.
func TestReadOverrunState_IgnoresRemovedScheduledField(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := filepath.Join(town, ".runtime", "overrun-guard")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gt-old01.json"),
		[]byte(`{"bead":"gt-old01","scheduled":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readOverrunState(town, "gt-old01"); err != nil {
		t.Fatalf("readOverrunState with a removed field: %v", err)
	}
}

// A pending stop an earlier build saved as a scheduled stop is retired, not
// resumed: its record gets an end, no seam runs, and a second pass finds
// nothing to do.
func TestResumeOverrunStops_RetiresPendingScheduledStop(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	dir := filepath.Join(d.config.TownRoot, ".runtime", "overrun-guard")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `{"bead":"gt-sch02","rig":"gastown","polecat":"furiosa","branch":"polecat/furiosa/gt-sch02+abc123","scheduled":true,"stop_began_at":"2026-10-13T11:50:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "gt-sch02.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newOverrunFake(21 * time.Minute)
	noSeamCalls := func(when string) {
		t.Helper()
		if n := len(f.calls) + len(f.stops) + len(f.pushed) + len(f.handedBack) + len(f.endRuns) + len(f.agentBeadsReset) + len(f.usageWrites) + len(overrunMarks(buf.String())); n != 0 {
			t.Errorf("%s: %d seam calls, want none (calls %v, stops %v, handedBack %v)", when, n, f.calls, f.stops, f.handedBack)
		}
	}

	if touched := d.resumeOverrunStops(f.seams()); !touched["gt-sch02"] {
		t.Errorf("touched = %v, want gt-sch02 so the same tick does not start it again", touched)
	}
	noSeamCalls("first pass")
	st, err := readOverrunState(d.config.TownRoot, "gt-sch02")
	if err != nil {
		t.Fatal(err)
	}
	if !st.StoppedAt.Equal(f.now) {
		t.Errorf("StoppedAt = %v, want the pass clock %v", st.StoppedAt, f.now)
	}
	logged := buf.String()
	for _, want := range []string{"gt-sch02", "gastown/furiosa", "gt agent resume"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log = %q, want it to name %q", logged, want)
		}
	}

	if touched := d.resumeOverrunStops(f.seams()); len(touched) != 0 {
		t.Errorf("second pass touched %v, want nothing", touched)
	}
	noSeamCalls("second pass")
	if buf.String() != logged {
		t.Errorf("second pass logged %q, want nothing", strings.TrimPrefix(buf.String(), logged))
	}
}

func TestRunOverrunGuard_NudgesOncePerBead(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(13*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())
	f.now = f.now.Add(time.Minute)
	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 1 {
		t.Fatalf("nudges = %v, want exactly one across two ticks", overrunMarks(buf.String()))
	}
	if len(f.stops) != 0 {
		t.Errorf("stopped at 14 minutes: %v", f.stops)
	}
	st, err := readOverrunState(d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if want := overrunSlung.Add(13 * time.Minute); !st.NudgedAt.Equal(want) {
		t.Errorf("NudgedAt = %v, want %v", st.NudgedAt, want)
	}

	// A restart is a new Daemon over the same town: the state file still
	// suppresses the nudge.
	d2, buf2 := newOverrunDaemon(t, false)
	d2.config.TownRoot = d.config.TownRoot
	d2.runOverrunGuard(f.seams())
	if got := overrunMarks(buf2.String()); len(got) != 0 {
		t.Errorf("marks after restart = %v, want none: the state file still suppresses the nudged mark", got)
	}
}

// The nudge threshold marks the seat and sends it nothing: the message was
// queued and never delivered to a working seat, timed out on a busy one, and
// only the stop acts. The production seams are the real ones — the notifier the
// daemon would deliver through records no call — with only the seat list, its
// clock and the reads that would leave the test faked (gt-fe0gj8).
func TestOverrunGuardNoNudgeSendsNothing(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	tm := newFakeTmux(clockwork.NewFakeClockAt(overrunSlung))
	rec := notifyfake.New()
	d.tmux = tm
	d.notifier = rec
	sessionName := session.PolecatSessionName(d.prefixRegistry().PrefixForRig("gastown"), "capable")
	tm.addSession(sessionName, "", tm.clock.Now())
	tm.SetIdle(sessionName, true)

	f := newOverrunFake(13*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})
	s := d.overrunProdSeams()
	s.now = func() time.Time { return f.now }
	s.workingSeats = func() ([]overrunSeat, error) { return f.seats, nil }
	s.slungAt = f.baseSeams().slungAt
	s.gateRunning = func(overrunSeat) (bool, error) { return false, nil }
	s.escalationWaiting = func(overrunSeat) (bool, error) { return false, nil }
	s.escalationAnsweredAt = func(overrunSeat) (time.Time, error) { return time.Time{}, nil }
	d.runOverrunGuard(s)

	if calls := rec.Nudges(); len(calls) != 0 {
		t.Errorf("nudges = %+v, want none: the threshold sends no message", calls)
	}
	st, err := readOverrunState(d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if want := overrunSlung.Add(13 * time.Minute); !st.NudgedAt.Equal(want) {
		t.Errorf("NudgedAt = %v, want %v", st.NudgedAt, want)
	}
}

// A state file written when the guard retried failed nudges still reads: the
// retired keys are ignored, and the guard marks the seat from it (gt-fe0gj8).
func TestOverrunGuardNoNudgeRetiredKeysRead(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(13*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})
	path, err := overrunStatePath(d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	retired := `{"bead":"gt-aaa11","nudge_failures":3,"nudge_failed_at":"2026-10-13T11:55:00Z"}`
	if err := os.WriteFile(path, []byte(retired), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOverrunState(d.config.TownRoot, "gt-aaa11"); err != nil {
		t.Fatalf("readOverrunState with retired keys = %v, want nil", err)
	}

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 1 {
		t.Errorf("marks = %v, want the seat marked from a state with retired keys", overrunMarks(buf.String()))
	}
}

func TestRunOverrunGuard_NoActionBeforeNudgeThreshold(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(11*time.Minute+59*time.Second, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 0 || len(f.stops) != 0 {
		t.Errorf("acted before 12 minutes: nudges %v, stops %v", overrunMarks(buf.String()), f.stops)
	}
}

func TestRunOverrunGuard_StopAtThreshold(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(f.stops) != 1 || len(overrunMarks(buf.String())) != 0 {
		t.Errorf("stops %v, nudges %v; want one stop and no nudge", f.stops, overrunMarks(buf.String()))
	}
}

// The skip that keeps a stopped run from being stopped twice is dated by the
// run end the stop recorded on the bead — the time the dispatch clock reads —
// not by StoppedAt, which the stop writes after the hand-back. A re-sling that
// lands between the two is the new run's and is policed (gt-lfszo).
func TestRunOverrunGuard_StoppedRunSkipIsDatedByTheRecordedRunEnd(t *testing.T) {
	t.Parallel()
	runEnd := overrunSlung.Add(10 * time.Minute)
	stoppedAt := runEnd.Add(5 * time.Minute)
	for _, tt := range []struct {
		name      string
		slung     time.Time
		wantStops int
	}{
		{"a dispatch before the recorded end is the ended run's", runEnd.Add(-time.Minute), 0},
		{"a dispatch at the recorded end is the new run's", runEnd, 1},
		{"a dispatch after the end but before StoppedAt is the new run's", runEnd.Add(2 * time.Minute), 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, _ := newOverrunDaemon(t, false)
			st := overrunState{Bead: "gt-aaa11", RunEndedAt: runEnd, StoppedAt: stoppedAt}
			if err := writeOverrunState(d.config.TownRoot, st); err != nil {
				t.Fatal(err)
			}
			f := newOverrunFake(0, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})
			f.now = runEnd.Add(25 * time.Minute)
			f.slung["gt-aaa11"] = tt.slung

			d.runOverrunGuard(f.seams())

			if len(f.stops) != tt.wantStops {
				t.Errorf("stops = %v, want %d", f.stops, tt.wantStops)
			}
		})
	}
}

// A stop that recorded no run end — abandoned when the seat was taken back —
// keeps its sling from a second stop: StoppedAt is then the only record of it
// (gt-lfszo).
func TestRunOverrunGuard_StoppedRunWithoutARecordedEndKeepsItsSling(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	st := overrunState{Bead: "gt-aaa11", StoppedAt: overrunSlung.Add(time.Minute)}
	if err := writeOverrunState(d.config.TownRoot, st); err != nil {
		t.Fatal(err)
	}
	f := newOverrunFake(22*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(f.stops) != 0 || len(f.calls) != 0 {
		t.Errorf("stopped a run that recorded no end again: stops %v, calls %v", f.stops, f.calls)
	}
}

func TestRunOverrunGuard_ReslingStartsNewClock(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(13*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})
	d.runOverrunGuard(f.seams())
	if len(overrunMarks(buf.String())) != 1 {
		t.Fatalf("first nudge: %v", overrunMarks(buf.String()))
	}

	// Rework: the bead is slung again at +30m; 13 minutes later it earns a
	// second nudge because the first belonged to the earlier sling.
	resling := overrunSlung.Add(30 * time.Minute)
	f.slung["gt-aaa11"] = resling
	f.now = resling.Add(13 * time.Minute)
	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 2 {
		t.Errorf("nudges = %v, want a second one for the new sling", overrunMarks(buf.String()))
	}
	if len(f.stops) != 0 {
		t.Errorf("stopped on the old clock: %v", f.stops)
	}
}

// A seat restarted hours after it died gets a fresh clock: the dead stretch was
// not time a session was alive on the bead, so the new session is not stopped
// seconds after it starts. The adopted restart is saved with the bead's state,
// because the supervisor's restart stamps last only its budget window
// (gt-y9lkx).
func TestRunOverrunGuard_RestartStartsAFreshClock(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	// Slung at 12:00, dead until the supervised restart at 14:00.
	restart := overrunSlung.Add(2 * time.Hour)
	seat := overrunSeat{Rig: "gastown", Polecat: "goose", Bead: "gt-aaa11", RestartedAt: restart}
	f := newOverrunFake(0, seat)
	f.now = restart.Add(6 * time.Second)

	d.runOverrunGuard(f.seams())
	if len(f.stops) != 0 || len(overrunMarks(buf.String())) != 0 {
		t.Fatalf("a restarted seat was acted on 6s in: stops %v, nudges %v", f.stops, overrunMarks(buf.String()))
	}
	st, err := readOverrunState(d.config.TownRoot, "gt-aaa11")
	if err != nil {
		t.Fatal(err)
	}
	if !st.RestartedAt.Equal(restart) {
		t.Fatalf("RestartedAt = %v, want the restart %v saved", st.RestartedAt, restart)
	}

	// A later tick reads no restart stamp: the adopted restart carries the clock.
	seat.RestartedAt = time.Time{}
	f.seats = []overrunSeat{seat}
	f.now = restart.Add(12 * time.Minute)
	d.runOverrunGuard(f.seams())
	if len(overrunMarks(buf.String())) != 1 || len(f.stops) != 0 {
		t.Fatalf("12m after the restart: nudges %v, stops %v; want the nudge on the new clock", overrunMarks(buf.String()), f.stops)
	}

	f.now = restart.Add(20 * time.Minute)
	d.runOverrunGuard(f.seams())
	if len(f.stops) != 1 {
		t.Errorf("stops = %v, want the stop 20m after the restart", f.stops)
	}
}

// A seat that never died is stopped on its sling clock, as before: the restart
// field it does not have moves nothing (gt-y9lkx).
func TestRunOverrunGuard_SeatThatNeverDiedKeepsItsSlingClock(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	f := newOverrunFake(20*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(f.stops) != 1 {
		t.Errorf("stops = %v, want the stop 20m after the sling", f.stops)
	}
}

// A restart stamped before the sling restarted the seat for whatever it held
// then; it is not a restart of this dispatch, so the clock stays the sling's
// (gt-y9lkx).
func TestRunOverrunGuard_RestartBeforeTheSlingDoesNotMoveTheClock(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	seat := overrunSeat{
		Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11",
		RestartedAt: overrunSlung.Add(-30 * time.Minute),
	}
	f := newOverrunFake(20*time.Minute, seat)

	d.runOverrunGuard(f.seams())

	if len(f.stops) != 1 {
		t.Errorf("stops = %v, want the stop 20m after the sling", f.stops)
	}
}

// A rework slung after a restart starts its own clock: the restart adopted for
// the earlier sling is not this run's, or every rework on a seat that was ever
// restarted would be judged only minutes old (gt-y9lkx).
func TestRunOverrunGuard_ReworkAfterARestartStartsOver(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	restart := overrunSlung.Add(2 * time.Hour)
	seat := overrunSeat{Rig: "gastown", Polecat: "goose", Bead: "gt-aaa11", RestartedAt: restart}
	f := newOverrunFake(0, seat)
	f.now = restart.Add(time.Minute)
	d.runOverrunGuard(f.seams())

	resling := restart.Add(30 * time.Minute)
	f.slung["gt-aaa11"] = resling
	f.now = resling.Add(13 * time.Minute)
	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 1 || len(f.stops) != 0 {
		t.Errorf("nudges %v, stops %v; want one nudge 13m into the rework", overrunMarks(buf.String()), f.stops)
	}
}

// A seat that keeps dying and coming back does not get a fresh clock on every
// restart: the first overrunMaxRestartClocks restarts each start the clock, and
// after that it stays where the last of them left it, so the seat is stopped on
// its next tick. The dashboard reads the same clock (gt-y9lkx).
func TestRunOverrunGuard_RestartsStartTheClockOnlyUpToTheCap(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	seat := overrunSeat{Rig: "gastown", Polecat: "goose", Bead: "gt-aaa11"}
	f := newOverrunFake(0, seat)
	// Each restart comes two hours after the one before, so the supervisor's
	// hourly restart budget never freezes the seat.
	restarts := make([]time.Time, overrunMaxRestartClocks+1)
	for i := range restarts {
		restarts[i] = overrunSlung.Add(time.Duration(i+1) * 2 * time.Hour)
	}
	for i, restart := range restarts[:overrunMaxRestartClocks] {
		seat.RestartedAt = restart
		f.seats = []overrunSeat{seat}
		f.now = restart.Add(time.Minute)
		d.runOverrunGuard(f.seams())
		if len(f.stops) != 0 {
			t.Fatalf("restart %d: stopped 1m after it: %v", i+1, f.stops)
		}
	}

	last := restarts[overrunMaxRestartClocks-1]
	if got := OverrunRestartClock(d.config.TownRoot, seat.Bead, overrunSlung); !got.Equal(last) {
		t.Fatalf("clock = %v, want the last allowed restart %v", got, last)
	}

	seat.RestartedAt = restarts[overrunMaxRestartClocks]
	f.seats = []overrunSeat{seat}
	f.now = seat.RestartedAt.Add(time.Minute)
	d.runOverrunGuard(f.seams())
	if len(f.stops) != 1 {
		t.Errorf("stops = %v, want the seat stopped on the clock the cap left it", f.stops)
	}
	if got := OverrunRestartClock(d.config.TownRoot, seat.Bead, overrunSlung); !got.Equal(last) {
		t.Errorf("clock after the capped restart = %v, want it still %v", got, last)
	}
}

// Gate time a seat spent before its restart is not charged to the clock the
// restart starts. The clock counts the restarted session's own time, and gate
// time after the restart is excluded as it is for any run (gt-y9lkx).
func TestRunOverrunGuard_GateTimeBeforeARestartIsNotCarried(t *testing.T) {
	t.Parallel()
	d, _ := newOverrunDaemon(t, false)
	seat := overrunSeat{Rig: "gastown", Polecat: "goose", Bead: "gt-aaa11"}
	f := newOverrunFake(0, seat)
	inGate := false
	f.gateRunning = func(overrunSeat) (bool, error) { return inGate, nil }
	tick := func(at time.Time) {
		f.now = at
		d.runOverrunGuard(f.seams())
	}

	// Ten minutes inside its gate before the session dies.
	inGate = true
	for m := 5; m <= 15; m++ {
		tick(overrunSlung.Add(time.Duration(m) * time.Minute))
	}
	inGate = false
	tick(overrunSlung.Add(16 * time.Minute))

	// Restarted two hours later, then nine minutes inside its gate: 21 minutes
	// of its own time by the 30th minute, past the 20 minute stop.
	restart := overrunSlung.Add(2 * time.Hour)
	seat.RestartedAt = restart
	f.seats = []overrunSeat{seat}
	tick(restart.Add(time.Minute))
	inGate = true
	for m := 2; m <= 11; m++ {
		tick(restart.Add(time.Duration(m) * time.Minute))
	}
	if len(f.stops) != 0 {
		t.Fatalf("stopped inside its gate, 2m of its own time: %v", f.stops)
	}

	inGate = false
	tick(restart.Add(30 * time.Minute))
	if len(f.stops) != 1 {
		t.Errorf("stops = %v, want the stop at 21m of the restarted session's own time", f.stops)
	}
}

// A seat whose gate state was never read successfully has nothing to carry: the
// first failed read counts all of its time, as it did before the carry existed.
// Only an in-gate answer that a successful read saw is ever carried (gt-9ju7cf).
func TestTickEffGateReadFailureWithoutState(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(0, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-nostate1"})
	// Every gate read fails, so the seat never has an answer to carry.
	f.gateRunning = scriptedGateReads()

	stoppedAt := tickUntilStop(d, f, 60)
	if want := overrunSlung.Add(20 * time.Minute); !stoppedAt.Equal(want) {
		t.Errorf("stopped at %v, want %v: a never-read seat counts all of its time at the first failed read",
			stoppedAt.Sub(overrunSlung), want.Sub(overrunSlung))
	}
	if strings.Contains(buf.String(), "carrying its last gate answer") {
		t.Errorf("a seat never read in its gate carried an answer:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "(failure 1 in a row), counting all of its time") {
		t.Errorf("log does not say the first failed read counts all of its time:\n%s", buf.String())
	}
}

// The guard judges the bead's clock, not the seat's: a bead handed on by a
// seat to a second seat is nudged or stopped on the dispatch it first went out
// on, even though that seat has held it only a few minutes. A done event ends
// that run, so a bead dispatched again after it is judged from the new dispatch
// (gt-tzbtf). The fixture stamps a seat actor because a sling by a seat is a
// handoff; a sling by a hand actor starts a new run (gt-m14shr).
func TestRunOverrunGuard_JudgesTheBeadsDispatchClock(t *testing.T) {
	t.Parallel()
	line := func(ts, typ, bead, target string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"gastown/polecats/capable","payload":{"bead":%q,"target":%q}}`, ts, typ, bead, target)
	}
	for _, tt := range []struct {
		name string
		// submittedAt is what the bead's last READY TO LAND block says: the end
		// of the run that submission was made in. The seat read hands it over
		// with the bead, so the tick reads no store (overrunSeatFor).
		submittedAt time.Time
		events      []string
		now         time.Time
		nudges      []string
		stops       []string
	}{
		{
			// The bead was slung to capable at 12:00 and re-slung to rictus at
			// 12:10; at 12:13 rictus is 3 minutes into its own sling but the
			// bead has run 13 minutes, so the nudge is due.
			name: "a second seat keeps the bead's clock",
			events: []string{
				line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
				line("2026-10-13T12:10:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),
			},
			now:    time.Date(2026, 10, 13, 12, 13, 0, 0, time.UTC),
			nudges: []string{"gastown/rictus"},
		},
		{
			// Same bounce at the stop threshold: the guard stops the seat
			// holding the bead, on the bead's clock.
			name: "the stop runs on the bead's clock",
			events: []string{
				line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
				line("2026-10-13T12:10:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),
			},
			now:   time.Date(2026, 10, 13, 12, 21, 0, 0, time.UTC),
			stops: []string{"gastown/rictus"},
		},
		{
			// The bead was submitted at 12:05, so the run that began at 12:00 is
			// over: the dispatch at 12:50 is three minutes old at 12:53 and the
			// guard acts on nothing.
			name: "a dispatch after a done event starts over",
			events: []string{
				line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
				line("2026-10-13T12:05:00Z", events.TypeDone, "gt-aaa11", "gastown/polecats/capable"),
				line("2026-10-13T12:50:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),
			},
			now: time.Date(2026, 10, 13, 12, 53, 0, 0, time.UTC),
		},
		{
			// The bead was submitted at 12:05 and rejected; the rework went out at
			// 12:50 and is three minutes old at 12:53. The first dispatch at 12:00
			// is not the clock: the guard acts on nothing.
			name:        "a re-sling after a rejected submission starts over",
			submittedAt: time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC),
			events: []string{
				line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
				line("2026-10-13T12:50:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),
			},
			now: time.Date(2026, 10, 13, 12, 53, 0, 0, time.UTC),
		},
		{
			// The same rework runs on its own clock to the stop threshold: 20
			// minutes after the 12:50 re-sling, at 13:12, the guard stops the seat
			// holding it.
			name:        "the rework stops on its own clock",
			submittedAt: time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC),
			events: []string{
				line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
				line("2026-10-13T12:50:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),
			},
			now:   time.Date(2026, 10, 13, 13, 12, 0, 0, time.UTC),
			stops: []string{"gastown/rictus"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, buf := newOverrunDaemon(t, false)
			body := strings.Join(tt.events, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(d.config.TownRoot, events.EventsFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			f := newOverrunFake(0, overrunSeat{Rig: "gastown", Polecat: "rictus", Bead: "gt-aaa11", SubmittedAt: tt.submittedAt})
			f.now = tt.now
			seams := f.seams()
			seams.slungAt = (&overrunSlungReader{d: d}).slungAt

			d.runOverrunGuard(seams)

			if !slices.Equal(overrunMarks(buf.String()), tt.nudges) {
				t.Errorf("nudges = %v, want %v", overrunMarks(buf.String()), tt.nudges)
			}
			if !slices.Equal(f.stops, tt.stops) {
				t.Errorf("stops = %v, want %v", f.stops, tt.stops)
			}
		})
	}
}

// A hand sling starts a new run clock (gt-m14shr): the overseer hand-slung
// gt-8r17fp with actor "unknown" three hours after the dispatcher's sling, and
// the guard stopped the seat 35s later on the earlier run's clock. The guard
// must date the run from the hand sling and leave the seat alone, then police
// that new clock like any other.
func TestRunOverrunGuard_AHandSlingStartsANewRunClock(t *testing.T) {
	t.Parallel()
	line := func(ts, typ, actor string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":%q,"payload":{"bead":"gt-aaa11","target":"gastown/polecats/rictus"}}`,
			ts, typ, actor)
	}
	for _, tt := range []struct {
		name   string
		now    time.Time
		nudges []string
		stops  []string
	}{
		{
			// Three hours after the dispatcher's sling but three minutes after
			// the hand sling: the run is the hand sling's, so the guard acts on
			// nothing. On the clock of the run the hand sling ended, the seat
			// is far past the stop threshold here.
			name: "the hand sling's own run is not overdue",
			now:  time.Date(2026, 10, 13, 12, 3, 0, 0, time.UTC),
		},
		{
			// The same clock past its stop threshold still stops the seat, so
			// the hand sling starts a run and does not exempt it.
			name:  "the hand sling's run is still policed",
			now:   time.Date(2026, 10, 13, 12, 21, 0, 0, time.UTC),
			stops: []string{"gastown/rictus"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, buf := newOverrunDaemon(t, false)
			body := strings.Join([]string{
				line("2026-10-13T09:00:00Z", events.TypeSling, events.SpecDispatchActor),
				line("2026-10-13T12:00:00Z", events.TypeSling, "unknown"),
			}, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(d.config.TownRoot, events.EventsFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			f := newOverrunFake(0, overrunSeat{Rig: "gastown", Polecat: "rictus", Bead: "gt-aaa11"})
			f.now = tt.now
			seams := f.seams()
			seams.slungAt = (&overrunSlungReader{d: d}).slungAt

			d.runOverrunGuard(seams)

			if !slices.Equal(overrunMarks(buf.String()), tt.nudges) {
				t.Errorf("nudges = %v, want %v", overrunMarks(buf.String()), tt.nudges)
			}
			if !slices.Equal(f.stops, tt.stops) {
				t.Errorf("stops = %v, want %v", f.stops, tt.stops)
			}
		})
	}
}

// A seat is dated by a sling that names it, not by another seat's sling
// (gt-ydc5c4): gt-v90ftl went to rictus at 22:24:47 and the dispatcher had
// already hooked it onto furiosa before her sling was written. Furiosa's spawns
// at 22:36:39 and 00:26:05 are not a dispatch to her, so the log dates no run of
// hers and at 00:26:50 the guard stops nothing. On the same log with the target
// check removed the first spawn after rictus's sling reads as her clock and she
// is stopped 1h50m into a run she was never dispatched on. A sling naming no
// seat cannot show the bead moved, so it keeps the clock it always had.
func TestRunOverrunGuard_AnotherSeatsSlingIsNotTheSeatsClock(t *testing.T) {
	t.Parallel()
	// target is the payload of the 22:24:47 sling; "" writes a sling that names
	// no seat, which cannot show the bead moved and keeps the clock it always had.
	line := func(target string) string {
		payload := `{"bead":"gt-v90ftl"}`
		if target != "" {
			payload = fmt.Sprintf(`{"bead":"gt-v90ftl","target":%q}`, target)
		}
		return fmt.Sprintf(`{"ts":"2026-11-21T22:24:47Z","source":"gt","type":"sling","actor":%q,"payload":%s,"visibility":"both"}`,
			events.SpecDispatchActor, payload)
	}
	spawn := func(ts string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"spawn","actor":"gt","payload":{"rig":"gastown","polecat":"furiosa"},"visibility":"both"}`, ts)
	}
	for _, tt := range []struct {
		name   string
		target string
		// want is the clock slungAt answers; ok false means it answers none.
		want  time.Time
		ok    bool
		stops []string
	}{
		{
			name:   "another seat's sling dates no clock",
			target: "gastown/polecats/rictus",
		},
		{
			// No seat named: the log cannot show the bead moved, so the clock is
			// the seat's first spawn after it, as before.
			name:  "a sling naming no seat keeps the clock",
			want:  time.Date(2026, 11, 21, 22, 36, 39, 0, time.UTC),
			ok:    true,
			stops: []string{"gastown/furiosa"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, buf := newOverrunDaemon(t, false)
			body := strings.Join([]string{
				line(tt.target),
				spawn("2026-11-21T22:36:39Z"),
				spawn("2026-11-22T00:26:05Z"),
			}, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(d.config.TownRoot, events.EventsFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			seat := overrunSeat{Rig: "gastown", Polecat: "furiosa", Bead: "gt-v90ftl"}
			f := newOverrunFake(0, seat)
			f.now = time.Date(2026, 11, 22, 0, 26, 50, 0, time.UTC)
			seams := f.seams()
			seams.slungAt = (&overrunSlungReader{d: d}).slungAt

			got, ok := seams.slungAt(seat)
			if ok != tt.ok {
				t.Fatalf("slungAt = %v (%t), want ok %t", got, ok, tt.ok)
			}
			if ok && !got.Equal(tt.want) {
				t.Errorf("slungAt = %v, want %v", got, tt.want)
			}

			d.runOverrunGuard(seams)

			if !slices.Equal(f.stops, tt.stops) {
				t.Errorf("stops = %v, want %v", f.stops, tt.stops)
			}
			if len(overrunMarks(buf.String())) != 0 {
				t.Errorf("nudges = %v, want none: the log dates no nudge for this seat", overrunMarks(buf.String()))
			}
		})
	}
}

// Part 1's target check must leave the clock's other rules where they were
// (gt-vset3k). On a log shaped like the one gt-v90ftl went out on, a sling
// that names the seat dates the run from that sling, not a spawn written while
// the seat held another bead; a repeat sling to the seat that already holds
// the bead keeps the run's original clock; a sling naming no seat cannot show
// the bead moved and keeps the clock it always had; and a crew sling to the
// same seat starts a new run.
func TestRunOverrunGuard_TheClockKeepsItsRulesOverARealLog(t *testing.T) {
	t.Parallel()
	sling := func(ts, actor, target string) string {
		payload := `{"bead":"gt-v90ftl"}`
		if target != "" {
			payload = fmt.Sprintf(`{"bead":"gt-v90ftl","target":%q}`, target)
		}
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"sling","actor":%q,"payload":%s,"visibility":"both"}`, ts, actor, payload)
	}
	spawn := func(ts string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"spawn","actor":"gt","payload":{"rig":"gastown","polecat":"furiosa"},"visibility":"both"}`, ts)
	}
	for _, tt := range []struct {
		name          string
		log           []string
		want          time.Time // the clock slungAt answers
		now           time.Time // when the guard judges it
		nudges, stops []string
	}{
		{
			name: "the sling to the seat dates the run",
			log: []string{
				sling("2026-11-21T22:24:47Z", events.SpecDispatchActor, "gastown/polecats/rictus"),
				spawn("2026-11-21T22:36:39Z"), spawn("2026-11-22T00:26:05Z"),
				sling("2026-11-22T00:26:40Z", events.SpecDispatchActor, "gastown/polecats/furiosa"),
			},
			want:   time.Date(2026, 11, 22, 0, 26, 40, 0, time.UTC),
			now:    time.Date(2026, 11, 22, 0, 40, 0, 0, time.UTC),
			nudges: []string{"gastown/furiosa"},
		},
		{
			name: "a repeat sling to the same seat keeps the run",
			log: []string{
				sling("2026-11-21T22:24:47Z", events.SpecDispatchActor, "gastown/polecats/furiosa"),
				spawn("2026-11-21T22:36:39Z"),
				sling("2026-11-22T00:26:40Z", events.SpecDispatchActor, "gastown/polecats/furiosa"),
			},
			// The run still starts at its first sling, so its first spawn dates
			// it; a restart on the repeat tick would date it 00:26:40 and only mark.
			want:  time.Date(2026, 11, 21, 22, 36, 39, 0, time.UTC),
			now:   time.Date(2026, 11, 22, 0, 40, 0, 0, time.UTC),
			stops: []string{"gastown/furiosa"},
		},
		{
			name: "a sling naming no seat keeps the clock",
			log: []string{
				sling("2026-11-21T22:24:47Z", events.SpecDispatchActor, ""),
				spawn("2026-11-21T22:36:39Z"), spawn("2026-11-22T00:26:05Z"),
			},
			want:  time.Date(2026, 11, 21, 22, 36, 39, 0, time.UTC),
			now:   time.Date(2026, 11, 22, 0, 26, 50, 0, time.UTC),
			stops: []string{"gastown/furiosa"},
		},
		{
			name: "a crew sling to the same seat starts a new run",
			log: []string{
				sling("2026-11-21T22:24:47Z", events.SpecDispatchActor, "gastown/polecats/furiosa"),
				spawn("2026-11-21T22:36:39Z"),
				sling("2026-11-22T00:26:40Z", "town/crew/overseer", "gastown/polecats/furiosa"),
			},
			// The hand sling starts a new run at its own time; keeping the old
			// clock would stop the seat.
			want:   time.Date(2026, 11, 22, 0, 26, 40, 0, time.UTC),
			now:    time.Date(2026, 11, 22, 0, 40, 0, 0, time.UTC),
			nudges: []string{"gastown/furiosa"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, buf := newOverrunDaemon(t, false)
			body := strings.Join(tt.log, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(d.config.TownRoot, events.EventsFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			seat := overrunSeat{Rig: "gastown", Polecat: "furiosa", Bead: "gt-v90ftl"}
			f := newOverrunFake(0, seat)
			f.now = tt.now
			seams := f.seams()
			seams.slungAt = (&overrunSlungReader{d: d}).slungAt

			if got, ok := seams.slungAt(seat); !ok || !got.Equal(tt.want) {
				t.Errorf("slungAt = %v (%t), want %v", got, ok, tt.want)
			}

			d.runOverrunGuard(seams)

			if !slices.Equal(overrunMarks(buf.String()), tt.nudges) {
				t.Errorf("nudges = %v, want %v", overrunMarks(buf.String()), tt.nudges)
			}
			if !slices.Equal(f.stops, tt.stops) {
				t.Errorf("stops = %v, want %v", f.stops, tt.stops)
			}
		})
	}
}

func TestRunOverrunGuard_UndatedSeatIsLeftAlone(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	f := newOverrunFake(45*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})
	delete(f.slung, "gt-aaa11")

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 0 || len(f.stops) != 0 {
		t.Errorf("acted on an undated seat: nudges %v, stops %v", overrunMarks(buf.String()), f.stops)
	}
}

func TestRunOverrunGuard_DisabledDoesNothing(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	d.patrolConfig = nil
	f := newOverrunFake(45*time.Minute, overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"})

	d.runOverrunGuard(f.seams())

	if len(overrunMarks(buf.String())) != 0 || len(f.stops) != 0 {
		t.Errorf("disabled guard acted: nudges %v, stops %v", overrunMarks(buf.String()), f.stops)
	}
}

// The guard's clock is the bead's, not the seat's: a bead handed on by a seat
// to a second seat is still dated from its first dispatch, and a done event
// ends that run, so a bead dispatched again after it starts over (gt-tzbtf).
// The fixture stamps a seat actor because a sling by a seat is a handoff; a
// sling by a hand actor starts a new run (gt-m14shr).
func TestOverrunSlungReader_DatesTheBeadsFirstDispatch(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	line := func(ts, typ, bead, target string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"gastown/polecats/capable","payload":{"bead":%q,"target":%q},"visibility":"both"}`,
			ts, typ, bead, target)
	}
	body := strings.Join([]string{
		`{"ts":"2026-10-13T09:00:00Z","source":"gt","type":"done","actor":"x","payload":{"bead":"gt-aaa11"}}`,
		line("2026-10-13T10:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
		line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
		line("2026-10-13T12:30:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),  // another seat
		line("2026-10-13T12:40:00Z", events.TypeSling, "gt-bbb22", "gastown/polecats/capable"), // another bead
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}

	// The other seat asks for the same bead's clock as the seat that was slung.
	// capable was slung gt-bbb22 at 12:40 and never gt-aaa11 back, so it has no
	// clock for gt-aaa11 (gt-0rkq7c).
	if got, ok := (&overrunSlungReader{d: d}).slungAt(overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11"}); ok {
		t.Errorf("capable: slungAt = %v, want no clock: slung gt-bbb22 at 12:40 and never gt-aaa11 back", got)
	}
	got, ok := (&overrunSlungReader{d: d}).slungAt(overrunSeat{Rig: "gastown", Polecat: "rictus", Bead: "gt-aaa11"})
	if !ok {
		t.Fatal("rictus: slungAt: not found")
	}
	if want := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("rictus: slungAt = %v, want the bead's first dispatch %v", got, want)
	}

	// A dispatch after the run's done event starts the clock over.
	body = strings.Join([]string{
		line("2026-10-13T10:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/capable"),
		line("2026-10-13T11:00:00Z", events.TypeDone, "gt-aaa11", "gastown/polecats/capable"),
		line("2026-10-13T12:00:00Z", events.TypeSling, "gt-aaa11", "gastown/polecats/rictus"),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &overrunSlungReader{d: d}
	got, ok = r.slungAt(overrunSeat{Rig: "gastown", Polecat: "rictus", Bead: "gt-aaa11"})
	if !ok {
		t.Fatal("slungAt: not found")
	}
	if want := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("slungAt = %v, want the dispatch after the done event, %v", got, want)
	}
}

// A seat that ends without a run-end event (a size refusal, a deferral) keeps
// the bead's run, so a later spawn of the same seat is timed from the spawn,
// not from the dispatch before it (gt-fv0ezj, dv-s0959). A spawn within the
// session grace after the sling is the sling's own startup, and only the first
// spawn beyond it counts, so a later respawn does not move the clock again.
func TestOverrunSlungReader_ASeatSpawnedAfterTheDispatchIsTimedFromTheSpawn(t *testing.T) {
	t.Parallel()
	at := func(hms string) string { return "2026-11-21T" + hms + "Z" }
	sling := func(ts string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"sling","actor":%q,"payload":{"bead":"dv-s0959","target":"devops/polecats/anchor"},"visibility":"both"}`, ts, events.SpecDispatchActor)
	}
	spawn := func(ts, polecat string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"spawn","actor":"gt","payload":{"rig":"devops","polecat":%q},"visibility":"both"}`, ts, polecat)
	}
	for _, tt := range []struct {
		name   string
		events []string
		want   string
	}{
		{"the live case: the seat spawned again 26 minutes later", []string{spawn(at("07:07:56"), "anchor"), sling(at("07:08:18")), spawn(at("07:33:57"), "anchor"), sling(at("07:34:24"))}, "07:33:57"},
		{"a spawn 22 s before the sling is the normal startup", []string{spawn(at("07:07:56"), "anchor"), sling(at("07:08:18"))}, "07:08:18"},
		{"a later spawn of another seat is not this seat's", []string{sling(at("07:08:18")), spawn(at("07:38:18"), "other")}, "07:08:18"},
		{"a spawn 4 minutes after the sling is inside the grace", []string{sling(at("07:08:18")), spawn(at("07:12:18"), "anchor")}, "07:08:18"},
		{"a seat respawned again mid-run keeps the first respawn's clock", []string{sling(at("07:08:18")), spawn(at("07:33:57"), "anchor"), spawn(at("07:50:00"), "anchor")}, "07:33:57"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(strings.Join(tt.events, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}
			got, ok := (&overrunSlungReader{d: d}).slungAt(overrunSeat{Rig: "devops", Polecat: "anchor", Bead: "dv-s0959"})
			if !ok {
				t.Fatal("slungAt: not found")
			}
			if want, _ := time.Parse(time.RFC3339, at(tt.want)); !got.Equal(want) {
				t.Errorf("slungAt = %v, want %v", got, want)
			}
		})
	}
}

// A seat slung another bead between two slings of this bead was interrupted on
// this bead: its run is dated from the sling that brought this bead back, not
// from the first spawn of the run it spent on the other bead (gt-39mv11).
func TestOverrunSlungReader_AnotherBeadOnTheSeatStartsANewRun(t *testing.T) {
	t.Parallel()
	at := func(hms string) string { return "2026-11-21T" + hms + "Z" }
	sling := func(ts, bead string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"sling","actor":%q,"payload":{"bead":%q,"target":"devops/polecats/anchor"},"visibility":"both"}`, ts, events.SpecDispatchActor, bead)
	}
	spawn := func(ts string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"spawn","actor":"gt","payload":{"rig":"devops","polecat":"anchor"},"visibility":"both"}`, ts)
	}
	town := t.TempDir()
	body := strings.Join([]string{
		sling(at("07:08:18"), "dv-aaaa11"),
		spawn(at("07:33:57")),
		sling(at("07:40:00"), "dv-bbbb22"),
		sling(at("07:50:00"), "dv-aaaa11"),
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}
	r := &overrunSlungReader{d: d}
	seat := overrunSeat{Rig: "devops", Polecat: "anchor", Bead: "dv-aaaa11"}
	want, _ := time.Parse(time.RFC3339, at("07:50:00"))
	if got, ok := r.slungAt(seat); !ok || !got.Equal(want) {
		t.Errorf("slungAt = %v, %v; want the sling that brought the bead back, %v", got, ok, want)
	}
	if got, ok := r.dispatchAt(seat); !ok || !got.Equal(want) {
		t.Errorf("dispatchAt = %v, %v; want the sling that brought the bead back, %v", got, ok, want)
	}
}

// A seat slung another bead since, and never this bead back, has no clock (gt-0rkq7c).
func TestOverrunSlungReader_AnotherBeadSinceThenIsNoClock(t *testing.T) {
	t.Parallel()
	sling := func(ts, bead, target string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":"sling","actor":%q,"payload":{"bead":%q,"target":%q},"visibility":"both"}`, ts, events.SpecDispatchActor, bead, target)
	}
	const bosun, anchor = "devops/polecats/bosun", "devops/polecats/anchor"
	spawn := `{"ts":"2026-12-06T23:26:00Z","source":"gt","type":"spawn","actor":"gt","payload":{"rig":"devops","polecat":"bosun"},"visibility":"both"}`
	first := sling("2026-12-06T23:18:00Z", "dv-ywoy2", bosun)
	other := sling("2026-12-06T23:40:00Z", "dv-kkkk33", bosun)
	seat := overrunSeat{Rig: "devops", Polecat: "bosun", Bead: "dv-ywoy2"}
	clock := func(at time.Time, ok bool) string {
		if !ok {
			return ""
		}
		return at.UTC().Format(time.RFC3339)
	}
	for _, tt := range []struct {
		name            string
		events          []string
		slung, dispatch string // the clocks slungAt and dispatchAt answer; "" for none
	}{
		{"another bead since, never this one back: no clock", []string{first, spawn, other}, "", ""},
		{"this bead slung back after another: dated from that sling", []string{first, spawn, other, sling("2026-12-07T02:42:00Z", "dv-ywoy2", bosun)}, "2026-12-07T02:42:00Z", "2026-12-07T02:42:00Z"},
		{"another bead slung to another seat: the first spawn, as before", []string{first, spawn, sling("2026-12-06T23:40:00Z", "dv-kkkk33", anchor)}, "2026-12-06T23:26:00Z", "2026-12-06T23:18:00Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(strings.Join(tt.events, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}
			r := &overrunSlungReader{d: d}
			slung, ok := r.slungAt(seat)
			dispatch, dispatchOK := r.dispatchAt(seat)
			if got := clock(slung, ok); got != tt.slung {
				t.Errorf("slungAt = %q, want %q", got, tt.slung)
			}
			if got := clock(dispatch, dispatchOK); got != tt.dispatch {
				t.Errorf("dispatchAt = %q, want %q", got, tt.dispatch)
			}
		})
	}
}

// A submission for landing ends the run it was made in, so the bead's clock is
// the first sling since the submission, not the dispatch the run began with
// (gt-chd44). A bead that was never submitted keeps the first dispatch it was
// handed, a seat's own re-sling being a handoff (gt-m14shr).
func TestOverrunSlungReader_ASubmissionEndsTheRun(t *testing.T) {
	t.Parallel()
	line := func(ts, typ string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"gastown/polecats/capable","payload":{"bead":"gt-aaa11","target":"gastown/polecats/capable"},"visibility":"both"}`,
			ts, typ)
	}
	t10 := time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC)
	t12 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name        string
		events      []string
		submittedAt time.Time
		want        time.Time
		ok          bool
	}{
		{
			name: "a re-sling after the submission starts the clock over",
			events: []string{
				line("2026-10-13T10:00:00Z", events.TypeSling),
				line("2026-10-13T12:00:00Z", events.TypeSling),
			},
			submittedAt: time.Date(2026, 10, 13, 10, 30, 0, 0, time.UTC),
			want:        t12,
			ok:          true,
		},
		{
			name:        "a submitted bead with no re-sling yet is dated from its submission",
			events:      []string{line("2026-10-13T10:00:00Z", events.TypeSling)},
			submittedAt: time.Date(2026, 10, 13, 10, 30, 0, 0, time.UTC),
			want:        time.Date(2026, 10, 13, 10, 30, 0, 0, time.UTC),
			ok:          true,
		},
		{
			name: "a bead never submitted keeps its first dispatch",
			events: []string{
				line("2026-10-13T10:00:00Z", events.TypeSling),
				line("2026-10-13T10:20:00Z", events.TypeSling),
			},
			want: t10,
			ok:   true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			body := strings.Join(tt.events, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}

			r := &overrunSlungReader{d: d}
			// The fixture's slings all name capable, so the seat asking is
			// capable: asking for another seat is the read gt-ydc5c4 refuses.
			got, ok := r.slungAt(overrunSeat{Rig: "gastown", Polecat: "capable", Bead: "gt-aaa11", SubmittedAt: tt.submittedAt})
			if ok != tt.ok {
				t.Fatalf("slungAt found = %t, want %t (got %v)", ok, tt.ok, got)
			}
			if ok && !got.Equal(tt.want) {
				t.Errorf("slungAt = %v, want %v", got, tt.want)
			}
		})
	}
}

// A seat that exits ESCALATED ends its run without submitting anything, and a
// sandbox seat's done event dies with its town (gt-1m9gr). The bead's own
// ESCALATED RUN END block is the end that reaches the host, so the next seat's
// clock starts at its own sling; without it the seat inherits the escalated
// run's clock and is stopped at once (gt-ntvac).
func TestOverrunSlungReader_AnEscalatedEndStartsAFreshClock(t *testing.T) {
	t.Parallel()
	line := func(ts, typ, target string) string {
		return fmt.Sprintf(`{"ts":%q,"source":"gt","type":%q,"actor":"x","payload":{"bead":"gt-aaa11","target":%q},"visibility":"both"}`,
			ts, typ, target)
	}
	slungAgain := time.Date(2026, 11, 2, 8, 48, 0, 0, time.UTC)
	escalated := time.Date(2026, 11, 2, 1, 34, 0, 0, time.UTC)
	for _, tt := range []struct {
		name         string
		events       []string
		escalatedEnd time.Time
		submittedAt  time.Time
		want         time.Time
	}{
		{
			name: "the escalation ends the run the sling began",
			events: []string{
				line("2026-11-01T23:11:00Z", events.TypeSling, "gastown/polecats/dementus"),
				line("2026-11-02T08:48:00Z", events.TypeSling, "gastown/polecats/furiosa"),
			},
			escalatedEnd: escalated,
			want:         slungAgain,
		},
		{
			// A submission at 01:00 and an escalation at 01:34: only the later
			// end drops the 01:15 sling, so the max of the two is what dates
			// the run.
			name: "the later of a submission and an escalation ends the run",
			events: []string{
				line("2026-11-01T23:11:00Z", events.TypeSling, "gastown/polecats/dementus"),
				line("2026-11-02T01:15:00Z", events.TypeSling, "gastown/polecats/nux"),
				line("2026-11-02T08:48:00Z", events.TypeSling, "gastown/polecats/furiosa"),
			},
			submittedAt:  time.Date(2026, 11, 2, 1, 0, 0, 0, time.UTC),
			escalatedEnd: escalated,
			want:         slungAgain,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			body := strings.Join(tt.events, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(town, events.EventsFile), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}

			r := &overrunSlungReader{d: d}
			got, ok := r.slungAt(overrunSeat{
				Rig: "gastown", Polecat: "furiosa", Bead: "gt-aaa11",
				EscalatedEnd: tt.escalatedEnd, SubmittedAt: tt.submittedAt,
			})
			if !ok {
				t.Fatal("slungAt: not found")
			}
			if !got.Equal(tt.want) {
				t.Errorf("slungAt = %v, want %v", got, tt.want)
			}
		})
	}
}

// The seat's bead read answers the escalation end too, from the block gt done
// writes on an ESCALATED exit (gt-ntvac). The clock is dated from it by the
// same read that answers the submission, so a re-slung bead is judged on its
// own run.
func TestOverrunSeatFor_ReadsTheEscalatedRunEnd(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	tm := newFakeTmux(newFixedClock())
	d.tmux = tm
	ended := time.Date(2026, 11, 2, 1, 34, 0, 0, time.UTC)
	d.openWorkBeads = workBeadStore{
		"gt-aaa11": {ID: "gt-aaa11", Notes: land.FormatEscalatedEndNote("gastown/polecats/dementus", ended)},
	}.open

	seatFor := supervisor.SeatFor("gastown", string(constants.RolePolecat), "furiosa")
	if _, err := intent.Update(d.config.TownRoot, supervisor.IntentSeat(seatFor), func(r *intent.Record) error {
		r.WorkBead = "gt-aaa11"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 11, 2, 1, 20, 0, 0, time.UTC)
	tm.addSession(session.PolecatSessionName(d.prefixRegistry().PrefixForRig("gastown"), "furiosa"), "node", created)

	seat, ok := d.overrunSeatFor(t.TempDir(), "gastown", "furiosa")
	if !ok {
		t.Fatalf("a readable seat was dropped:\n%s", buf.String())
	}
	if !seat.EscalatedEnd.Equal(ended) {
		t.Errorf("EscalatedEnd = %v, want the ESCALATED RUN END block's time %v", seat.EscalatedEnd, ended)
	}
	if !seat.SessionStart.Equal(created) {
		t.Errorf("SessionStart = %v, want the tmux session creation time %v", seat.SessionStart, created)
	}
}

// The seat's start is the tmux session creation time, which is what lets the
// guard forgive a run whose fresh session started long after its bead was
// slung (gt-i6recg). A creation time tmux cannot answer leaves the start zero
// and keeps the seat: an unreadable stamp must not hide a polecat whose run
// may be over.
func TestOverrunSeatFor_ReadsTheSessionCreationTime(t *testing.T) {
	t.Parallel()
	created := testEpoch.Add(-20 * time.Minute)
	for _, tt := range []struct {
		name       string
		createdErr error
		wantStart  time.Time
	}{
		{
			name:      "the session creation time dates the seat's start",
			wantStart: created,
		},
		{
			name:       "an unreadable creation time leaves the start zero and keeps the seat",
			createdErr: errNoSessionDate,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, buf := newOverrunDaemon(t, false)
			tm := newFakeTmux(newFixedClock())
			tm.createdErr = tt.createdErr
			d.tmux = tm
			d.openWorkBeads = workBeadStore{"gt-aaa11": {ID: "gt-aaa11"}}.open

			seatFor := supervisor.SeatFor("gastown", string(constants.RolePolecat), "furiosa")
			if _, err := intent.Update(d.config.TownRoot, supervisor.IntentSeat(seatFor), func(r *intent.Record) error {
				r.WorkBead = "gt-aaa11"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			tm.addSession(session.PolecatSessionName(d.prefixRegistry().PrefixForRig("gastown"), "furiosa"), "node", created)

			seat, ok := d.overrunSeatFor(t.TempDir(), "gastown", "furiosa")
			if !ok {
				t.Fatalf("a readable seat was dropped:\n%s", buf.String())
			}
			if !seat.SessionStart.Equal(tt.wantStart) {
				t.Errorf("SessionStart = %v, want %v", seat.SessionStart, tt.wantStart)
			}
		})
	}
}

// A seat's bead read answers the whole bead, submission end included, so the
// guard's clock costs no second read (gt-chd44). A bead this tick cannot read
// is judged on the read just kept, marked stale and logged: the kept read still
// answers the submission that dates the run, where acting on the log alone
// could date a rework from the dispatch its submission ended (gt-80rmki).
func TestOverrunSeatFor_ReadsTheSubmissionAndJudgesAnUnreadableBeadOnTheKeptRead(t *testing.T) {
	t.Parallel()
	d, buf := newOverrunDaemon(t, false)
	tm := newFakeTmux(newFixedClock())
	d.tmux = tm
	d.openWorkBeads = workBeadStore{
		"gt-aaa11": {ID: "gt-aaa11", Notes: readyNote("2026-10-13T12:05:00Z")},
	}.open

	seatFor := supervisor.SeatFor("gastown", string(constants.RolePolecat), "capable")
	restarts := []time.Time{
		time.Date(2026, 10, 13, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 13, 12, 10, 0, 0, time.UTC),
	}
	if _, err := intent.Update(d.config.TownRoot, supervisor.IntentSeat(seatFor), func(r *intent.Record) error {
		r.WorkBead = "gt-aaa11"
		r.Restarts = restarts
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tm.addSession(session.PolecatSessionName(d.prefixRegistry().PrefixForRig("gastown"), "capable"), "node", time.Now())

	seat, ok := d.overrunSeatFor(t.TempDir(), "gastown", "capable")
	if !ok {
		t.Fatalf("a readable seat was dropped:\n%s", buf.String())
	}
	if want := time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC); !seat.SubmittedAt.Equal(want) {
		t.Errorf("SubmittedAt = %v, want the READY TO LAND block's time %v", seat.SubmittedAt, want)
	}
	if want := restarts[1]; !seat.RestartedAt.Equal(want) {
		t.Errorf("RestartedAt = %v, want the newest restart stamp %v", seat.RestartedAt, want)
	}

	d.openWorkBeads = unreadableBeads{}.open
	stale, ok := d.overrunSeatFor(t.TempDir(), "gastown", "capable")
	if !ok || !stale.Stale {
		t.Fatalf("seat = %+v, ok = %v; want the seat judged on the read just kept", stale, ok)
	}
	if want := time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC); !stale.SubmittedAt.Equal(want) {
		t.Errorf("SubmittedAt = %v, want the kept read's %v", stale.SubmittedAt, want)
	}
	if !strings.Contains(buf.String(), "cannot read bead gt-aaa11") {
		t.Errorf("no alarm for the unreadable bead:\n%s", buf.String())
	}
}

// addBlindTestSeat gives the daemon a second live polecat holding bead, with
// its record and session, so the guard's listing finds it.
func addBlindTestSeat(t *testing.T, d *Daemon, name, bead string) {
	t.Helper()
	seatFor := supervisor.SeatFor("gastown", string(constants.RolePolecat), name)
	if _, err := intent.Update(d.config.TownRoot, supervisor.IntentSeat(seatFor), func(r *intent.Record) error {
		r.WorkBead = bead
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tm, ok := d.tmux.(*fakeTmux)
	if !ok {
		t.Fatalf("daemon tmux is %T, want the fake", d.tmux)
	}
	tm.addSession(session.PolecatSessionName(d.prefixRegistry().PrefixForRig("gastown"), name), "node", testEpoch)
}

// readableBlindBeads is the store a tick reads when both seats' beads answer.
func readableBlindBeads() workBeadStore {
	return workBeadStore{"gt-aaa11": {ID: "gt-aaa11"}, "gt-bbb22": {ID: "gt-bbb22"}}
}

// blindTick runs the guard's tick and returns the seats it judged.
func blindTick(t *testing.T, d *Daemon) []overrunSeat {
	t.Helper()
	seats, err := d.overrunTickSeats()
	if err != nil {
		t.Fatalf("overrunTickSeats: %v", err)
	}
	return seats
}

// checkBlind asserts the last tick's stored count and first read error.
func checkBlind(t *testing.T, d *Daemon, wantSeats int, wantErr string) {
	t.Helper()
	if got := d.overrunBlindSeats(); got != wantSeats {
		t.Errorf("blind seats = %d, want %d", got, wantSeats)
	}
	if got := d.overrunBlindError(); got != wantErr {
		t.Errorf("blind error = %q, want %q", got, wantErr)
	}
}

// TestOverrunGuardBlindCount: each guard tick counts the seats it dropped
// because their bead could not be read and no usable kept read stood in, keeps
// the first such error in walk order, and does not count a seat judged on its
// kept read; a tick that drops none resets the count and the text, and another
// caller of overrunWorkingSeats (the overseer report) leaves both alone
// (gt-tqv1dk, gt-32qsly). Nothing reads them yet: their alarm is the next bead
// of the split, gt-0vl1d4.
func TestOverrunGuardBlindCount(t *testing.T) {
	t.Parallel()
	d, buf, clk := newOverrunSeatDaemon(t)
	addBlindTestSeat(t, d, "furiosa", "gt-bbb22")
	writeRigsJSON(t, d.config.TownRoot, []string{"gastown"})
	for _, name := range []string{"capable", "furiosa"} {
		if err := os.MkdirAll(filepath.Join(d.config.TownRoot, "gastown", "polecats", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("two unreadable beads keep the first error text", func(t *testing.T) {
		d.openWorkBeads = unreadableBeads{}.open
		if seats := blindTick(t, d); len(seats) != 0 {
			t.Fatalf("judged %d seats with no readable bead and no kept read:\n%s", len(seats), buf.String())
		}
		// capable sorts before furiosa, so its read error is the tick's first.
		checkBlind(t, d, 2, "bd show: gt-aaa11 unavailable")
	})

	t.Run("a seat judged on its kept read is not counted", func(t *testing.T) {
		d.openWorkBeads = workBeadStore{"gt-aaa11": {ID: "gt-aaa11"}}.open
		if _, ok := d.overrunSeatFor(t.TempDir(), "gastown", "capable"); !ok {
			t.Fatalf("the readable seat was dropped:\n%s", buf.String())
		}
		d.openWorkBeads = unreadableBeads{}.open
		seats := blindTick(t, d)
		if len(seats) != 1 || seats[0].Polecat != "capable" || !seats[0].Stale {
			t.Fatalf("seats = %+v, want capable alone, judged on its kept read:\n%s", seats, buf.String())
		}
		checkBlind(t, d, 1, "bd show: gt-bbb22 unavailable")
	})

	t.Run("another caller of overrunWorkingSeats leaves the tick's count alone", func(t *testing.T) {
		d.openWorkBeads = unreadableBeads{}.open
		blindTick(t, d)
		before, errText := d.overrunBlindSeats(), d.overrunBlindError()
		if before == 0 {
			t.Fatalf("the blind tick counted nothing:\n%s", buf.String())
		}

		// The beads read again, and the overseer's walk must not store its own
		// count or text over the guard's.
		d.openWorkBeads = readableBlindBeads().open
		d.overrunWorkingSeats()
		if got := d.overrunBlindSeats(); got != before {
			t.Errorf("blind seats after another caller's walk = %d, want the guard's %d left intact:\n%s", got, before, buf.String())
		}
		if got := d.overrunBlindError(); got != errText {
			t.Errorf("blind error after another caller's walk = %q, want the guard's %q left intact", got, errText)
		}
	})

	t.Run("a clean tick resets the count and the text", func(t *testing.T) {
		// Earlier rows left kept reads young enough to judge; age them out so
		// this row's blind count is its own.
		clk.Advance(overrunKeptReadMaxAge + time.Minute)
		d.openWorkBeads = unreadableBeads{}.open
		blindTick(t, d)
		if d.overrunBlindSeats() == 0 {
			t.Fatalf("no seat was blind before the clean tick:\n%s", buf.String())
		}

		d.openWorkBeads = readableBlindBeads().open
		if seats := blindTick(t, d); len(seats) != 2 {
			t.Fatalf("judged %d seats where every bead reads, want 2:\n%s", len(seats), buf.String())
		}
		checkBlind(t, d, 0, "")
	})

	t.Run("a read error with no text still counts the seats", func(t *testing.T) {
		clk.Advance(overrunKeptReadMaxAge + time.Minute)
		d.openWorkBeads = emptyErrBeads{}.open
		blindTick(t, d)
		checkBlind(t, d, 2, "bead read failed with no error text")
	})
}

// TestOverrunGuardBlindStreak: the streak counts guard ticks in a row that each
// dropped a seat for an unreadable bead, so it reads 3 after three such ticks;
// a tick that drops no seat reads 0, and another caller of overrunWorkingSeats
// leaves it alone (gt-35d8ae).
func TestOverrunGuardBlindStreak(t *testing.T) {
	t.Parallel()
	d, buf, _ := newOverrunSeatDaemon(t)
	writeRigsJSON(t, d.config.TownRoot, []string{"gastown"})
	if err := os.MkdirAll(filepath.Join(d.config.TownRoot, "gastown", "polecats", "capable"), 0o755); err != nil {
		t.Fatal(err)
	}
	d.openWorkBeads = unreadableBeads{}.open

	for want := 1; want <= 3; want++ {
		blindTick(t, d)
		if got := d.overrunBlindStreak(); got != want {
			t.Fatalf("after blind tick %d: streak = %d, want %d:\n%s", want, got, want, buf.String())
		}
	}

	// The walk sees the same unreadable bead and drops the seat, but it is not
	// the guard's tick, so the streak stays where the last tick left it.
	d.overrunWorkingSeats()
	if got := d.overrunBlindStreak(); got != 3 {
		t.Errorf("streak after overrunWorkingSeats = %d, want the guard's 3 left intact:\n%s", got, buf.String())
	}

	d.openWorkBeads = workBeadStore{"gt-aaa11": {ID: "gt-aaa11"}}.open
	if seats := blindTick(t, d); len(seats) != 1 {
		t.Fatalf("judged %d seats where the bead reads, want 1:\n%s", len(seats), buf.String())
	}
	if got := d.overrunBlindStreak(); got != 0 {
		t.Errorf("streak after a tick that drops no seat = %d, want 0:\n%s", got, buf.String())
	}
}

// TestPatrolGuard3OverrunGuardPanicSurvives: a panicking cycle on the pass
// goroutine ends the pass, not the daemon: the flag clears and the panic is
// recorded as patrol:overrun_guard. The go statement is the one triggerOverrunGuard
// makes, with a cycle that panics in place of runOverrunGuard (gt-p3x107).
func TestPatrolGuard3OverrunGuardPanicSurvives(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := passDaemon(t)
		d.overrunGuardRunning.Store(true)

		go d.runOverrunGuardPass(func() { panic("overrun boom") })
		synctest.Wait()

		if d.overrunGuardRunning.Load() {
			t.Error("overrunGuardRunning is still true after the pass ended")
		}
		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:overrun_guard" || recs[0].value != "overrun boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:overrun_guard record for the cycle panic", recs)
		}
	})
}

// TestTickWhileOffT2: with a patrol switched off, its tick does nothing; with it
// on, the same tick does its work. Each row drives the trigger the Run select
// case calls.
func TestTickWhileOffT2(t *testing.T) {
	t.Parallel()
	for _, off := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			d := passDaemon(t)
			d.disabledPatrols = map[string]bool{"overrun_guard": off}
			d.triggerOverrunGuard()
			synctest.Wait()
			if ran := !d.overrunGuardRun.last().IsZero(); ran == off {
				t.Errorf("overrun_guard off=%v: pass ran = %v", off, ran)
			}
		})
		synctest.Test(t, func(t *testing.T) {
			d, fp, _ := infraDaemon(t, infraTargets(t), &fakeProber{versions: map[string]error{}})
			d.disabledPatrols = map[string]bool{"landing_infra": off}
			d.triggerLandingInfraProbe()
			synctest.Wait()
			if probed := len(fp.bases) > 0; probed == off {
				t.Errorf("landing_infra off=%v: tick probed = %v", off, probed)
			}
		})
		d, rec := staleGCTestDaemon(t, t.TempDir())
		f := withGCFakes(t, d)
		f.sizes = map[string]gcMeasure{"gt": {633 * mib, 300 * mib}}
		recordRun(t, d, "gt", 12, 300*mib)
		d.patrolConfig, d.disabledPatrols = gcModeConfig(), map[string]bool{"scheduled_maintenance": off}
		d.runScheduledMaintenance()
		if alerted := len(rec.Escalations()) > 0; alerted != !off || len(f.gcCalls) != 0 {
			t.Errorf("scheduled_maintenance off=%v: stale-gc alert raised = %v, gc calls = %v", off, alerted, f.gcCalls)
		}
	}
}

// TestTickWhileOffConfigT2Maintenance: scheduled_maintenance switched off through
// patrols.scheduled_maintenance.enabled, the path a reload and the operator's
// config take, raises no stale-gc alert and runs no gc; switched on, the same
// tick raises the alert and still runs no gc. TestTickWhileOffT2 covers the
// container-off seam, not this path.
func TestTickWhileOffConfigT2Maintenance(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		state := map[bool]string{false: "off", true: "on"}[enabled]
		t.Run("scheduled_maintenance "+state, func(t *testing.T) {
			t.Parallel()
			d, rec := staleGCTestDaemon(t, t.TempDir())
			f := withGCFakes(t, d)
			f.sizes = map[string]gcMeasure{"gt": {633 * mib, 300 * mib}}
			recordRun(t, d, "gt", 12, 300*mib)
			cfg := gcModeConfig()
			cfg.Patrols.ScheduledMaintenance.Enabled = enabled
			d.patrolConfig = cfg
			d.runScheduledMaintenance()
			if alerted := len(rec.Escalations()) > 0; alerted != enabled || len(f.gcCalls) != 0 {
				t.Errorf("scheduled_maintenance enabled=%v through the config: stale-gc alert raised = %v, gc calls = %v", enabled, alerted, f.gcCalls)
			}
		})
	}
}

// TestTickWhileOffConfigT2: a patrol switched off through its patrol config
// (patrols.<name>.enabled), the path a reload and the operator's config take,
// has a tick that does nothing; switched on, the same tick does its work.
// TestTickWhileOffT2 covers the container-off seam, not this path.
func TestTickWhileOffConfigT2(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		state := map[bool]string{false: "off", true: "on"}[enabled]
		t.Run("overrun_guard "+state, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d := passDaemon(t)
				d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{OverrunGuard: &OverrunGuardConfig{Enabled: enabled}}}
				d.triggerOverrunGuard()
				synctest.Wait()
				if ran := !d.overrunGuardRun.last().IsZero(); ran != enabled {
					t.Errorf("overrun_guard enabled=%v through the config: pass ran = %v", enabled, ran)
				}
			})
		})
		t.Run("landing_infra "+state, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				d, fp, _ := infraDaemon(t, infraTargets(t), &fakeProber{versions: map[string]error{}})
				d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingInfra: &LandingInfraConfig{Enabled: &enabled}}}
				d.triggerLandingInfraProbe()
				synctest.Wait()
				if probed := len(fp.bases) > 0; probed != enabled {
					t.Errorf("landing_infra enabled=%v through the config: tick probed = %v", enabled, probed)
				}
			})
		})
	}
}
