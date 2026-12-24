package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/session"
)

// outboxPollTestHangGuard bounds how long a test waits for a call that must
// return: it fires only when the code under test hangs, never to pace a wait.
const outboxPollTestHangGuard = 5 * time.Second

// outboxPollTestDaemon builds a daemon whose outbox_poll patrol is in the given
// state: on when enabled is true, and a town that names no key otherwise.
func outboxPollTestDaemon(t *testing.T, enabled bool, logged io.Writer) *Daemon {
	t.Helper()
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}
	if enabled {
		cfg.Patrols.OutboxPoll = &agentconfig.OutboxPollConfig{Enabled: true}
	}
	return &Daemon{
		config:       &Config{TownRoot: t.TempDir()},
		logger:       log.New(logged, "", 0),
		patrolConfig: cfg,
	}
}

// TestNoBeadAccessOutboxPollDefaultsOff pins the key's default: a town that
// does not name outbox_poll, or names it with enabled false, runs no poll, and
// only enabled:true turns it on (gt-0hkj0c).
func TestNoBeadAccessOutboxPollDefaultsOff(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		config *DaemonPatrolConfig
		want   bool
	}{
		{"no config at all", nil, false},
		{"a config with no patrols", &DaemonPatrolConfig{}, false},
		{"a patrols section that names no outbox_poll", &DaemonPatrolConfig{Patrols: &PatrolsConfig{}}, false},
		{"outbox_poll with enabled false", &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			OutboxPoll: &agentconfig.OutboxPollConfig{Enabled: false},
		}}, false},
		{"outbox_poll with enabled true", &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			OutboxPoll: &agentconfig.OutboxPollConfig{Enabled: true},
		}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsPatrolEnabled(tc.config, outboxPollPatrol); got != tc.want {
				t.Errorf("IsPatrolEnabled(outbox_poll) = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollTickerExistsWhenOff: the patrol gets its own ticker
// whether or not the town names outbox_poll, so a reload that switches it on
// runs from the next tick; the cadence it asks for is ten minutes (gt-0hkj0c).
func TestNoBeadAccessOutboxPollTickerExistsWhenOff(t *testing.T) {
	t.Parallel()
	ticks := make(chan time.Time)
	var intervals []time.Duration
	stops := 0
	d := outboxPollTestDaemon(t, false, io.Discard)
	d.newOutboxPollTicker = func(interval time.Duration) (<-chan time.Time, func()) {
		intervals = append(intervals, interval)
		return ticks, func() { stops++ }
	}

	if channel, stop := d.startOutboxPollTicker(); channel == nil || stop == nil {
		t.Error("a town that does not name outbox_poll started no ticker")
	}
	if len(intervals) != 1 || intervals[0] != 10*time.Minute {
		t.Errorf("a town that does not name outbox_poll asked for tickers at %v, want one at the ten-minute default", intervals)
	}

	on := outboxPollTestDaemon(t, true, io.Discard)
	on.newOutboxPollTicker = d.newOutboxPollTicker
	channel, stop := on.startOutboxPollTicker()
	if channel == nil || stop == nil {
		t.Fatal("a town that names outbox_poll started no ticker")
	}
	if len(intervals) != 2 || intervals[1] != 10*time.Minute {
		t.Errorf("the ticker asks for an interval of %v, want the ten-minute default", intervals)
	}
	stop()
	if stops != 1 {
		t.Errorf("the stop func ran %d times, want the ticker stopped once", stops)
	}

	// The production ticker, with no seam: the patrol still gets a channel and
	// a stop func, so Run's defer has a real ticker to stop.
	plain := outboxPollTestDaemon(t, true, io.Discard)
	channel, stop = plain.startOutboxPollTicker()
	if channel == nil || stop == nil {
		t.Fatal("the patrol started no ticker without a ticker seam")
	}
	stop()
}

// TestNoBeadAccessOutboxPollTickCallsTheSeamOnce runs one tick and waits on the
// patrol's own cycle count instead of a timer: the seam runs exactly once
// (gt-0hkj0c).
func TestNoBeadAccessOutboxPollTickCallsTheSeamOnce(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	d := outboxPollTestDaemon(t, true, io.Discard)
	d.outboxPollTick = func(context.Context) error {
		calls.Add(1)
		return nil
	}

	d.startOutboxPollTick()
	d.outboxPollCycles.Wait()

	if got := calls.Load(); got != 1 {
		t.Errorf("the seam ran %d times for one tick, want once", got)
	}
	if d.outboxPollRunning.Load() {
		t.Error("the tick left the single-flight guard held")
	}
}

// TestNoBeadAccessOutboxPollTickBoundsTheSeam: the seam is handed a context
// with a deadline, so a read that hangs ends at outboxPollTickTimeout rather
// than holding the guard for the daemon's life (gt-0hkj0c).
func TestNoBeadAccessOutboxPollTickBoundsTheSeam(t *testing.T) {
	t.Parallel()
	var deadline time.Time
	var hasDeadline bool
	d := outboxPollTestDaemon(t, true, io.Discard)
	d.outboxPollTick = func(ctx context.Context) error {
		deadline, hasDeadline = ctx.Deadline()
		return nil
	}

	d.startOutboxPollTick()
	d.outboxPollCycles.Wait()

	if !hasDeadline {
		t.Fatal("the seam's context carries no deadline, so a hung read never ends")
	}
	if left := time.Until(deadline); left <= 0 || left > outboxPollTickTimeout {
		t.Errorf("the seam's deadline is %v away, want at most %v", left, outboxPollTickTimeout)
	}
}

// TestNoBeadAccessOutboxPollTickSkipsAnInactivePatrol: a town that turned the
// patrol off after its ticker started reads nothing, so no seam runs
// (gt-0hkj0c).
func TestNoBeadAccessOutboxPollTickSkipsAnInactivePatrol(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	d := outboxPollTestDaemon(t, false, io.Discard)
	d.outboxPollTick = func(context.Context) error {
		calls.Add(1)
		return nil
	}

	d.startOutboxPollTick()
	d.outboxPollCycles.Wait()

	if got := calls.Load(); got != 0 {
		t.Errorf("an inactive patrol ran the seam %d times, want none", got)
	}
}

// TestNoBeadAccessOutboxPollRefusesWhileATickRuns: a tick that arrives while
// the previous one still runs is skipped, so two polls never read the same
// seats at once (gt-0hkj0c).
func TestNoBeadAccessOutboxPollRefusesWhileATickRuns(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	var logged bytes.Buffer
	d := outboxPollTestDaemon(t, true, &logged)
	d.outboxPollTick = func(context.Context) error {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		return nil
	}

	d.startOutboxPollTick()
	<-entered
	d.startOutboxPollTick()
	if !strings.Contains(logged.String(), "previous tick still running, skipping") {
		t.Errorf("the overlapping tick's log is %q, want the refusal named", logged.String())
	}
	close(release)
	d.outboxPollCycles.Wait()

	if got := calls.Load(); got != 1 {
		t.Errorf("the seam ran %d times for two overlapping ticks, want once", got)
	}
}

// TestNoBeadAccessOutboxPollTickWithoutASeamCompletes: a daemon with no tick
// seam runs the live poll, and a town with no running seat ends the tick
// quietly and frees the guard (gt-0hkj0c, gt-nvii5d).
func TestNoBeadAccessOutboxPollTickWithoutASeamCompletes(t *testing.T) {
	t.Parallel()
	d := outboxPollTestDaemon(t, true, io.Discard)

	d.startOutboxPollTick()
	d.outboxPollCycles.Wait()

	if d.outboxPollRunning.Load() {
		t.Error("the refused tick left the single-flight guard held")
	}
}

// TestNoBeadAccessOutboxPollLiveTickFilesThroughASeam: the tick the daemon
// starts hands a running seat's request to its own filing seam,
// d.outboxPollFiling, which files one escalation bead through the seat end's
// validation and apply; the tick is not refused for a missing seam, and it
// frees the single-flight guard (gt-dq4ce6).
func TestNoBeadAccessOutboxPollLiveTickFilesThroughASeam(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	d := outboxPollTestDaemon(t, true, &logged)
	d.config.TownRoot = town
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC))
	d.prefixRegistryFn = rigPrefixes("gastown")
	d.openRecoveryBeads = func([]string) beads.Client { return bd }
	d.outboxPollTick = newOutboxPoll(town, exec, d.outboxPollFiling(), d.logger, time.Second).tick

	d.startOutboxPollTick()
	d.outboxPollCycles.Wait()

	escalations, err := beads.ListEscalations(bd)
	if err != nil {
		t.Fatalf("listing the escalations: %v", err)
	}
	if len(escalations) != 1 {
		t.Fatalf("the live tick filed %d escalation beads, want one: %+v", len(escalations), escalations)
	}
	fields := beads.ParseEscalationFields(escalations[0].Description)
	for _, c := range []struct{ what, got, want string }{
		{"title", escalations[0].Title, "HELP: the seat is stuck"},
		{"escalated_by", fields.EscalatedBy, "gastown/polecats/able"},
		{"related_bead", fields.RelatedBead, "gt-able"},
	} {
		if c.got != c.want {
			t.Errorf("the live tick's escalation %s = %q, want %q", c.what, c.got, c.want)
		}
	}
	if strings.Contains(logged.String(), "no filing seam is wired") {
		t.Errorf("the daemon's live poll has no filing seam: %q", logged.String())
	}
	if d.outboxPollRunning.Load() {
		t.Error("the live tick left the single-flight guard held")
	}
}

// TestNoBeadAccessOutboxPollNoFilingSeamAlarmsOnce: the nil-seam refusal now
// reaches only a poll built without a filing seam, and the daemon logs it once
// rather than on every tick that poll runs (gt-dq4ce6).
func TestNoBeadAccessOutboxPollNoFilingSeamAlarmsOnce(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	d := outboxPollTestDaemon(t, true, &logged)
	d.outboxPollTick = newOutboxPoll(t.TempDir(), &fakeOutboxPollExec{}, nil, d.logger, time.Second).tick

	d.triggerOutboxPoll()
	d.triggerOutboxPoll()

	if got := strings.Count(logged.String(), errOutboxPollNoFilingSeam.Error()); got != 1 {
		t.Errorf("the nil-seam refusal is logged %d times over two ticks, want once: %q", got, logged.String())
	}
	if !strings.Contains(logged.String(), "the patrol says this once") {
		t.Errorf("the alarm's log is %q, want it named as the once-only alarm", logged.String())
	}
}

// TestNoBeadAccessOutboxPollLogsASeamError: a seam that fails is logged rather
// than read as a quiet tick, and the guard is released (gt-0hkj0c).
func TestNoBeadAccessOutboxPollLogsASeamError(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	d := outboxPollTestDaemon(t, true, &logged)
	d.outboxPollTick = func(context.Context) error {
		return errors.New("the gateway refused the read")
	}

	d.startOutboxPollTick()
	d.outboxPollCycles.Wait()

	if !strings.Contains(logged.String(), "outbox_poll: the gateway refused the read") {
		t.Errorf("the tick's log is %q, want the seam's error named", logged.String())
	}
	if d.outboxPollRunning.Load() {
		t.Error("the failed tick left the single-flight guard held")
	}
}

// TestNoBeadAccessOutboxPollStopLeavesALateTick: Run's stop waits its bound and
// leaves a tick still running, logging that it did, rather than hanging on a
// read that outlasted the daemon (gt-0hkj0c).
func TestNoBeadAccessOutboxPollStopLeavesALateTick(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var logged bytes.Buffer
	d := outboxPollTestDaemon(t, true, &logged)
	d.outboxPollJoinWait = time.Millisecond
	d.outboxPollTick = func(context.Context) error {
		entered <- struct{}{}
		<-release
		return nil
	}

	d.startOutboxPollTick()
	<-entered
	stopped := make(chan struct{})
	go func() {
		d.stopOutboxPollPatrol(nil)
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(outboxPollTestHangGuard): //testpolicy:allow no-sleep — a hang guard only: the stop's return is the event the test waits for, and a stop that never returns fails here rather than hanging the test
		close(release)
		t.Fatal("the stop waited past its bound for a running tick")
	}
	close(release)
	d.outboxPollCycles.Wait()

	if !strings.Contains(logged.String(), "still running") {
		t.Errorf("the stop's log is %q, want the late tick named", logged.String())
	}
}

// fakeOutboxPollExec is the read seam a test fills: it answers each seat's read
// and records the calls it was handed, so a test can see which seats a tick
// read and what it asked them for.
type fakeOutboxPollExec struct {
	reads     map[string]string
	errs      map[string]error
	calls     []string
	argvs     [][]string
	deadlines []time.Time
}

func (f *fakeOutboxPollExec) Exec(ctx context.Context, name string, env map[string]string, argv []string, stdin []byte) ([]byte, []byte, error) {
	f.calls = append(f.calls, name)
	f.argvs = append(f.argvs, append([]string(nil), argv...))
	deadline, _ := ctx.Deadline()
	f.deadlines = append(f.deadlines, deadline)
	if len(env) != 0 || len(stdin) != 0 {
		return nil, nil, errors.New("the read handed the exec env or stdin")
	}
	if err := f.errs[name]; err != nil {
		return nil, nil, err
	}
	return []byte(f.reads[name]), nil, nil
}

// fakeOutboxPollFile is the filing seam a test fills: it records each request
// a tick handed it.
type fakeOutboxPollFile struct {
	requests []outboxPollRequest
	err      error
}

func (f *fakeOutboxPollFile) file(_ context.Context, req outboxPollRequest) error {
	f.requests = append(f.requests, req)
	return f.err
}

// outboxPollTestPoll returns a poll over town that reads through exec and
// files through file, logging into logged.
func outboxPollTestPoll(t *testing.T, town string, exec outboxPollExec, file outboxPollFileFunc, logged io.Writer) *outboxPoll {
	t.Helper()
	return newOutboxPoll(town, exec, file, log.New(logged, "", 0), time.Second)
}

// outboxPollTestFiling returns the daemon's own filing seam, d.outboxPollFiling,
// over a fake town bead store: the production wiring of the seat end's
// validation and escalation path, with the bd calls answered by the fake rather
// than a live town. A change to the daemon's wiring turns the tests that use it
// red, which a hand-built patrolScanHost would not.
func outboxPollTestFiling(t *testing.T, town string, bd *beadsfake.Fake, logged io.Writer) outboxPollFileFunc {
	t.Helper()
	return outboxPollTestFilingClient(t, town, bd, logged)
}

// outboxPollTestFilingClient is the same seam over bd, so a test can hand it a
// store that fails a read.
func outboxPollTestFilingClient(t *testing.T, town string, bd beads.Client, logged io.Writer) outboxPollFileFunc {
	t.Helper()
	d := &Daemon{
		config:           &Config{TownRoot: town},
		logger:           log.New(logged, "", 0),
		clock:            clockwork.NewFakeClockAt(time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)),
		prefixRegistryFn: rigPrefixes("gastown"),
		openRecoveryBeads: func([]string) beads.Client {
			return bd
		},
	}
	return d.outboxPollFiling()
}

// readErrClient refuses its bead reads, as a store that cannot be reached does.
type readErrClient struct {
	beads.Client
	err error
}

func (c *readErrClient) Show(string) (*beads.Issue, error) { return nil, c.err }

// outboxPollSeatRecord writes the sandbox record of one running seat: rig
// gastown, the polecat the seat is named after, and the bead it was given.
func outboxPollSeatRecord(t *testing.T, townRoot, seat, bead string) {
	t.Helper()
	rec := session.SandboxRecord{
		Session:  seat,
		Rig:      "gastown",
		Polecat:  strings.TrimPrefix(seat, "sbx-"),
		Profile:  "polecat-default",
		WorkBead: bead,
	}
	if err := session.WriteSandboxRecord(townRoot, rec); err != nil {
		t.Fatalf("writing the record of %s: %v", seat, err)
	}
}

// outboxPollRawRecord writes a registry record a test builds by hand, for the
// records the record writer refuses to make.
func outboxPollRawRecord(t *testing.T, townRoot, fileName, body string) {
	t.Helper()
	dir := session.SandboxRegistryDir(townRoot)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating the sandbox registry: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName+".json"), []byte(body), 0o644); err != nil {
		t.Fatalf("writing the record of %s: %v", fileName, err)
	}
}

// outboxPollReadText is the text outboxPollReadArgv prints for one seat's
// outbox: a marker per file, each present file's bytes straight after its
// marker, and the end marker. It formats the markers from the same constants
// the read script embeds, so the test cannot agree with the parser on a shape
// the sandbox is never asked for. A nil file is one the seat did not write.
func outboxPollReadText(result, notes *string) string {
	var b strings.Builder
	for _, f := range []struct {
		name    string
		content *string
	}{{outbox.ResultFile, result}, {outbox.NotesFile, notes}} {
		if f.content == nil {
			fmt.Fprintf(&b, outboxPollAbsentFormat, f.name)
			continue
		}
		fmt.Fprintf(&b, outboxPollPresentFormat, f.name, strconv.Itoa(len(*f.content)))
		b.WriteString(*f.content)
	}
	b.WriteString(outboxPollEndMarker + "\n")
	return b.String()
}

// TestNoBeadAccessOutboxPollReadArgvBoundsEachFile: the command the sandbox is
// asked to run caps the bytes it prints for each file, so a seat that writes a
// huge outbox cannot make the exec buffer it (gt-nvii5d).
func TestNoBeadAccessOutboxPollReadArgvBoundsEachFile(t *testing.T) {
	t.Parallel()
	argv := outboxPollReadArgv()
	if len(argv) != 3 || argv[0] != "sh" || argv[1] != "-c" {
		t.Fatalf("the read argv is %v, want sh -c <script>", argv)
	}
	if want := "head -c " + strconv.Itoa(outboxPollFileCap+1); !strings.Contains(argv[2], want) {
		t.Errorf("the read script is %q, want it to print at most %s bytes of each file", argv[2], want)
	}
}

// TestNoBeadAccessOutboxPollTickHandsEachSeatOutboxOnce: one tick reads every
// running seat's outbox exactly once through the in-sandbox exec, and hands
// the seat identity and the two files' bytes to the filing seam (gt-nvii5d).
func TestNoBeadAccessOutboxPollTickHandsEachSeatOutboxOnce(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	outboxPollSeatRecord(t, town, "sbx-baker", "gt-baker")
	result := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: the acceptance names a file outside the worktree"}}`
	notes := "I stopped at the second criterion.\n"
	exec := &fakeOutboxPollExec{reads: map[string]string{
		"sbx-able":  outboxPollReadText(&result, &notes),
		"sbx-baker": outboxPollReadText(nil, nil),
	}}
	file := &fakeOutboxPollFile{}
	poll := outboxPollTestPoll(t, town, exec, file.file, io.Discard)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if want := []string{"sbx-able", "sbx-baker"}; !slices.Equal(exec.calls, want) {
		t.Errorf("the tick read seats %v, want each running seat once: %v", exec.calls, want)
	}
	if want := outboxPollReadArgv(); !slices.Equal(exec.argvs[0], want) {
		t.Errorf("the read ran %v, want the outbox read %v", exec.argvs[0], want)
	}
	if len(file.requests) != 1 {
		t.Fatalf("the tick filed %d requests, want the one seat that wrote a result.json", len(file.requests))
	}
	req := file.requests[0]
	if req.Seat != "sbx-able" || req.Rig != "gastown" || req.Polecat != "able" || req.Bead != "gt-able" {
		t.Errorf("the request names %+v, want seat sbx-able of gastown/able on bead gt-able", req)
	}
	if string(req.Result) != result {
		t.Errorf("the request's result is %q, want the bytes the seat wrote %q", req.Result, result)
	}
	if string(req.Notes) != notes {
		t.Errorf("the request's notes are %q, want the bytes the seat wrote %q", req.Notes, notes)
	}
}

// TestNoBeadAccessOutboxPollUnreadableOutboxIsLoggedAndSkipped: a read that
// fails or does not parse is logged with its seat named and skipped, and the
// other seats' outboxes are still handed to the filing seam (gt-nvii5d).
func TestNoBeadAccessOutboxPollUnreadableOutboxIsLoggedAndSkipped(t *testing.T) {
	t.Parallel()
	good := outboxPollReadText(ptrText(`{"bead_id":"gt-baker","status":"done"}`), nil)
	tests := []struct {
		name string
		read *fakeOutboxPollExec
	}{
		{
			name: "the exec fails",
			read: &fakeOutboxPollExec{errs: map[string]error{"sbx-able": errors.New("openshell sandbox exec: i/o timeout")}},
		},
		{
			name: "the read is cut short",
			read: &fakeOutboxPollExec{reads: map[string]string{"sbx-able": "@@ result.json present 40 @@\n{\"bead_id\":\"gt-able\""}},
		},
		{
			name: "the read holds a line that is not a marker",
			read: &fakeOutboxPollExec{reads: map[string]string{"sbx-able": "{\"bead_id\":\"gt-able\"}\n@@ end @@\n"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			outboxPollSeatRecord(t, town, "sbx-baker", "gt-baker")
			if tc.read.reads == nil {
				tc.read.reads = map[string]string{}
			}
			if tc.read.errs == nil {
				tc.read.errs = map[string]error{}
			}
			tc.read.reads["sbx-baker"] = good
			var logged bytes.Buffer
			file := &fakeOutboxPollFile{}
			poll := outboxPollTestPoll(t, town, tc.read, file.file, &logged)

			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if len(file.requests) != 1 || file.requests[0].Seat != "sbx-baker" {
				t.Errorf("the tick filed %+v, want only the readable seat's request", file.requests)
			}
			if !strings.Contains(logged.String(), "seat sbx-able: its outbox is not read") {
				t.Errorf("the tick's log is %q, want the unreadable seat named", logged.String())
			}
		})
	}
}

// TestNoBeadAccessOutboxPollUnreadableSeatsAreLoggedOnceEach: each seat whose
// outbox cannot be read gets exactly one log line naming it, and neither stops
// the tick: a readable seat after them is still read and filed, and the tick
// returns nil (gt-2bdvj4).
func TestNoBeadAccessOutboxPollUnreadableSeatsAreLoggedOnceEach(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	outboxPollSeatRecord(t, town, "sbx-baker", "gt-baker")
	outboxPollSeatRecord(t, town, "sbx-cook", "gt-cook")
	result := `{"bead_id":"gt-cook","status":"done"}`
	exec := &fakeOutboxPollExec{
		reads: map[string]string{"sbx-cook": outboxPollReadText(&result, nil)},
		errs: map[string]error{
			"sbx-able":  errors.New("openshell sandbox exec: i/o timeout"),
			"sbx-baker": errors.New("openshell sandbox exec: the gateway refused the read"),
		},
	}
	var logged bytes.Buffer
	file := &fakeOutboxPollFile{}
	poll := outboxPollTestPoll(t, town, exec, file.file, &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v, want the tick to survive each unreadable seat", err)
	}
	for _, seat := range []string{"sbx-able", "sbx-baker"} {
		if got := strings.Count(logged.String(), "seat "+seat+": its outbox is not read"); got != 1 {
			t.Errorf("the tick logged seat %s's unreadable outbox %d times, want once: %q", seat, got, logged.String())
		}
	}
	if strings.Contains(logged.String(), "seat sbx-cook:") {
		t.Errorf("the tick's log is %q, want no line about the readable seat", logged.String())
	}
	if len(file.requests) != 1 || file.requests[0].Seat != "sbx-cook" {
		t.Errorf("the tick filed %+v, want the readable seat after the failures still filed", file.requests)
	}
}

// TestNoBeadAccessOutboxPollSeatWithoutOutboxIsNotFiled: a running seat that
// has written no result.json has no request to file, so the tick files
// nothing and logs nothing; one that wrote notes first is logged, since the
// poll has nothing to do with them (gt-nvii5d).
func TestNoBeadAccessOutboxPollSeatWithoutOutboxIsNotFiled(t *testing.T) {
	t.Parallel()
	notes := "I am still on the first criterion.\n"
	tests := []struct {
		name    string
		read    map[string]string
		wantLog string
	}{
		{name: "the seat wrote no outbox", read: map[string]string{"sbx-able": outboxPollReadText(nil, nil)}},
		{
			name:    "the seat wrote notes and no result",
			read:    map[string]string{"sbx-able": outboxPollReadText(nil, &notes)},
			wantLog: "its outbox holds notes.md but no result.json, so nothing is filed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			var logged bytes.Buffer
			file := &fakeOutboxPollFile{}
			poll := outboxPollTestPoll(t, town, &fakeOutboxPollExec{reads: tc.read}, file.file, &logged)

			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if len(file.requests) != 0 {
				t.Errorf("the tick filed %+v, want nothing for a seat with no result.json", file.requests)
			}
			if got := strings.Contains(logged.String(), "sbx-able"); got != (tc.wantLog != "") {
				t.Errorf("the tick's log is %q, want the seat named only when it wrote notes", logged.String())
			}
			if tc.wantLog != "" && !strings.Contains(logged.String(), tc.wantLog) {
				t.Errorf("the tick's log is %q, want it to say %q", logged.String(), tc.wantLog)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollSkipsSeatItCannotFileFor: a record whose session
// is not a name an exec may address, or whose rig or polecat is not a path
// segment, is logged and skipped, and the exec is never handed the seat
// (gt-nvii5d). A record that names no bead is read: its bead comes from its
// intent record (gt-s8n6ck).
func TestNoBeadAccessOutboxPollSkipsSeatItCannotFileFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
	}{
		{name: "a record that names no seat", body: `{"rig":"gastown","polecat":"able","work_bead":"gt-able"}`},
		{name: "a record whose seat is not its file's name", body: `{"session":"sbx-other","rig":"gastown","polecat":"able","work_bead":"gt-able"}`},
		{name: "a seat name that is not a sandbox name", body: `{"session":"sbx able","rig":"gastown","polecat":"able","work_bead":"gt-able"}`},
		{name: "a polecat that is not a path segment", body: `{"session":"sbx-able","rig":"gastown","polecat":"../able","work_bead":"gt-able"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollRawRecord(t, town, "sbx-able", tc.body)
			var logged bytes.Buffer
			exec := &fakeOutboxPollExec{}
			file := &fakeOutboxPollFile{}
			poll := outboxPollTestPoll(t, town, exec, file.file, &logged)

			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if len(exec.calls) != 0 {
				t.Errorf("the tick ran execs for %v, want no exec for a seat it cannot file for", exec.calls)
			}
			if len(file.requests) != 0 {
				t.Errorf("the tick filed %+v, want nothing for a seat it cannot file for", file.requests)
			}
			if !strings.Contains(logged.String(), "seat sbx-able: its outbox is not read") {
				t.Errorf("the tick's log is %q, want the seat and its refused read named", logged.String())
			}
		})
	}
}

// TestNoBeadAccessOutboxPollFilesUnderTheSlungBead: a sandbox record that
// names no bead is still read, and its request is filed under the bead its
// intent record says the sling started it on, keyed by the record's rig and
// polecat; a lookup that fails files nothing and logs the seat and the reason
// (gt-s8n6ck).
func TestNoBeadAccessOutboxPollFilesUnderTheSlungBead(t *testing.T) {
	t.Parallel()
	result := `{"bead_id":"gt-slung","status":"deferred"}`
	for _, tc := range []struct {
		name    string
		readErr error
	}{
		{name: "the slung bead"},
		{name: "a failed lookup", readErr: errors.New("the intent record directory is unreadable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "")
			seedIntentRecord(t, town, intent.Seat{Rig: "gastown", Role: "polecat", Name: "able"}, func(r *intent.Record) { r.SlungBead = "gt-slung" })
			exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
			file := &fakeOutboxPollFile{}
			var logged bytes.Buffer
			poll := outboxPollTestPoll(t, town, exec, file.file, &logged)
			if tc.readErr != nil {
				poll.intentRead = func(string, string) (intent.Record, error) { return intent.Record{}, tc.readErr }
			}
			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if tc.readErr == nil {
				if len(file.requests) != 1 || file.requests[0].Bead != "gt-slung" {
					t.Fatalf("the tick filed %+v, want one request under the slung bead gt-slung", file.requests)
				}
				return
			}
			if len(file.requests) != 0 {
				t.Errorf("the tick filed %+v, want nothing for a seat whose bead cannot be named", file.requests)
			}
			if log := logged.String(); !strings.Contains(log, "sbx-able") || !strings.Contains(log, tc.readErr.Error()) {
				t.Errorf("the tick's log is %q, want the seat and the reason named", log)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollRefusesTheWholeTick: a poll with no town root, no
// exec seam, no filing seam, or a registry it cannot list is the tick's error,
// never the empty answer of a town with no seat (gt-nvii5d).
func TestNoBeadAccessOutboxPollRefusesTheWholeTick(t *testing.T) {
	t.Parallel()
	file := &fakeOutboxPollFile{}
	tests := []struct {
		name string
		poll func(town string) *outboxPoll
		want string
	}{
		{
			name: "no town root",
			poll: func(string) *outboxPoll {
				return newOutboxPoll("", &fakeOutboxPollExec{}, file.file, log.New(io.Discard, "", 0), time.Second)
			},
			want: "no town root",
		},
		{
			name: "no exec seam",
			poll: func(town string) *outboxPoll {
				return newOutboxPoll(town, nil, file.file, log.New(io.Discard, "", 0), time.Second)
			},
			want: "no exec seam",
		},
		{
			name: "no filing seam",
			poll: func(town string) *outboxPoll {
				return newOutboxPoll(town, &fakeOutboxPollExec{}, nil, log.New(io.Discard, "", 0), time.Second)
			},
			want: "no filing seam is wired",
		},
		{
			name: "no record of what the poll filed",
			poll: func(town string) *outboxPoll {
				return &outboxPoll{
					townRoot: town,
					exec:     &fakeOutboxPollExec{},
					file:     file.file,
					logger:   log.New(io.Discard, "", 0),
					timeout:  time.Second,
				}
			},
			want: "no record of the requests the poll filed",
		},
		{
			name: "a registry that cannot be listed",
			poll: func(town string) *outboxPoll {
				if err := os.MkdirAll(filepath.Dir(session.SandboxRegistryDir(town)), 0o755); err != nil {
					t.Fatalf("creating the runtime directory: %v", err)
				}
				if err := os.WriteFile(session.SandboxRegistryDir(town), []byte("not a directory\n"), 0o644); err != nil {
					t.Fatalf("writing over the registry directory: %v", err)
				}
				return newOutboxPoll(town, &fakeOutboxPollExec{}, file.file, log.New(io.Discard, "", 0), time.Second)
			},
			want: "listing the sandbox records",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.poll(t.TempDir()).tick(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the tick's error is %v, want it to name %q", err, tc.want)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollStopsWhenItsContextIsDone: a tick whose bound has
// passed reads no seat, so a daemon shutting down spends no gateway call on
// the poll (gt-nvii5d).
func TestNoBeadAccessOutboxPollStopsWhenItsContextIsDone(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(nil, nil)}}
	poll := outboxPollTestPoll(t, town, exec, (&fakeOutboxPollFile{}).file, io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := poll.tick(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("the tick's error is %v, want the tick's own cancellation", err)
	}
	if len(exec.calls) != 0 {
		t.Errorf("the tick ran execs for %v after its context was done", exec.calls)
	}
}

// TestNoBeadAccessOutboxPollBoundsEachSeatRead: each seat's read runs under the
// per-seat bound, shorter than the tick's, so one wedged gateway call costs its
// own seat and not the tick (gt-nvii5d).
func TestNoBeadAccessOutboxPollBoundsEachSeatRead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(nil, nil)}}
	poll := newOutboxPoll(town, exec, (&fakeOutboxPollFile{}).file, log.New(io.Discard, "", 0), outboxPollSeatTimeout)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(exec.deadlines) != 1 || exec.deadlines[0].IsZero() {
		t.Fatalf("the seat's read carried deadlines %v, want one under the per-seat bound", exec.deadlines)
	}
	if left := time.Until(exec.deadlines[0]); left <= 0 || left > outboxPollSeatTimeout {
		t.Errorf("the seat's read is bounded by %v, want at most %v", left, outboxPollSeatTimeout)
	}
	if outboxPollSeatTimeout >= outboxPollTickTimeout {
		t.Errorf("the per-seat bound %v leaves the tick's %v no room", outboxPollSeatTimeout, outboxPollTickTimeout)
	}
}

// TestNoBeadAccessOutboxPollFilingFailureIsLoggedAndOtherSeatsStillFile: a
// filing seam that refuses one seat's request is logged with the seat named,
// and the other seats' requests are still filed (gt-nvii5d).
func TestNoBeadAccessOutboxPollFilingFailureIsLoggedAndOtherSeatsStillFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	outboxPollSeatRecord(t, town, "sbx-baker", "gt-baker")
	exec := &fakeOutboxPollExec{reads: map[string]string{
		"sbx-able":  outboxPollReadText(ptrText(`{"bead_id":"gt-able","status":"deferred"}`), nil),
		"sbx-baker": outboxPollReadText(ptrText(`{"bead_id":"gt-baker","status":"deferred"}`), nil),
	}}
	var logged bytes.Buffer
	file := &fakeOutboxPollFile{err: errors.New("the store refused the escalation")}
	poll := outboxPollTestPoll(t, town, exec, file.file, &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(file.requests) != 2 {
		t.Errorf("the tick filed %d requests, want both seats' requests tried", len(file.requests))
	}
	if !strings.Contains(logged.String(), "seat sbx-able: its outbox is not filed: the store refused the escalation") {
		t.Errorf("the tick's log is %q, want the refused filing named", logged.String())
	}
}

// TestNoBeadAccessOutboxPollFilesTheEscalationItReads: a request in one running
// seat's outbox creates one escalation bead on one tick, raised as the seat and
// about its bead, through the same validation and apply the seat end uses
// (gt-dq4ce6).
func TestNoBeadAccessOutboxPollFilesTheEscalationItReads(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the acceptance list names a missing file\n\nSeverity: high"}}`
	notes := "I stopped at the second criterion.\n"
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, &notes)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	escalations, err := beads.ListEscalations(bd)
	if err != nil {
		t.Fatalf("listing the escalations: %v", err)
	}
	if len(escalations) != 1 {
		t.Fatalf("the tick filed %d escalation beads, want one: %+v", len(escalations), escalations)
	}
	got := escalations[0]
	if got.Title != "HELP: the acceptance list names a missing file" {
		t.Errorf("escalation title = %q, want the request's first line", got.Title)
	}
	fields := beads.ParseEscalationFields(got.Description)
	for _, c := range []struct{ what, got, want string }{
		{"severity", fields.Severity, "high"},
		{"escalated_by", fields.EscalatedBy, "gastown/polecats/able"},
		{"related_bead", fields.RelatedBead, "gt-able"},
		{"source", fields.Source, seatEscalationSource},
		{"escalated_at", fields.EscalatedAt, "2026-11-19T09:00:00Z"},
	} {
		if c.got != c.want {
			t.Errorf("escalation %s = %q, want %q", c.what, c.got, c.want)
		}
	}
	if !strings.Contains(fields.Reason, "HELP: the acceptance list names a missing file") {
		t.Errorf("escalation reason = %q, want the seat's request as its detail", fields.Reason)
	}
	if logged.Len() != 0 {
		t.Errorf("the tick logged %q, want the escalation filed with nothing wrong", logged.String())
	}
	// The seat still runs: its notes and ticks are the seat end's to write, so
	// the poll writing them here would write them twice.
	if issue, err := bd.Show("gt-able"); err == nil {
		t.Errorf("the poll wrote the seat's bead mid-run: %#v", issue)
	}
}

// TestNoBeadAccessOutboxPollRecordsTheRaisedEscalation: a filed escalation's key
// is recorded as raised for the seat end (gt-f9wbc8). A request with no
// escalation, or one the validator refuses, records no key. A raised-key write
// the seat end cannot make is logged once, and the escalation is still filed once.
func TestNoBeadAccessOutboxPollRecordsTheRaisedEscalation(t *testing.T) {
	t.Parallel()
	key := notify.FingerprintLabel(seatEscalationKey("gt-able", "HELP: x\n\nSeverity: high"))
	escalated := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: x\n\nSeverity: high"}}`
	tests := []struct {
		name, result, wantLog   string
		breakRecord, wantRaised bool
		wantFiled, wantLogs     int
	}{
		{name: "a filed escalation records its key", result: escalated, wantFiled: 1, wantRaised: true},
		{name: "no escalation records no key", result: `{"bead_id":"gt-able","status":"deferred"}`},
		// The refused request is not recorded as filed, so each of the two ticks retries and logs it.
		{name: "a refused request records no key", result: `{"bead_id":"gt-other","status":"deferred","escalation":{"text":"HELP: x\n\nSeverity: high"}}`, wantLog: "bead_id is not the bead the seat was given", wantLogs: 2},
		{name: "a raised-key write that fails is logged", result: escalated, breakRecord: true, wantFiled: 1, wantLog: "could not be recorded as raised", wantLogs: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&tc.result, nil)}}
			bd := beadsfake.New()
			var logged bytes.Buffer
			d := outboxPollTestDaemon(t, true, &logged)
			d.config.TownRoot, d.prefixRegistryFn = town, rigPrefixes("gastown")
			d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC))
			d.openRecoveryBeads = func([]string) beads.Client { return bd }
			if tc.breakRecord {
				// A dangling symlink for the record directory: no record is read, none is written.
				dir := filepath.Dir(outboxPollFiledPath(town))
				if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
					t.Fatalf("creating the record directory's parent: %v", err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), dir); err != nil {
					t.Fatalf("symlinking the record directory: %v", err)
				}
			}
			// Each tick closes what it filed, so only the poll's own record stops the second tick filing it again.
			for tick := 1; tick <= 2; tick++ {
				poll := d.liveOutboxPoll()
				poll.exec = exec
				if err := poll.tick(context.Background()); err != nil {
					t.Fatalf("tick %d: %v", tick, err)
				}
				open, err := beads.ListEscalations(bd)
				if err != nil {
					t.Fatalf("listing the open escalations: %v", err)
				}
				for _, esc := range open {
					if err := bd.Close(esc.ID); err != nil {
						t.Fatalf("closing %s: %v", esc.ID, err)
					}
				}
			}
			if got := outboxPollEscalations(t, bd); len(got) != tc.wantFiled {
				t.Errorf("the ticks filed %d escalation beads, want %d", len(got), tc.wantFiled)
			}
			raised, err := newOutboxPollFiled(outboxPollFiledPath(town)).hasRaised(key)
			if err != nil {
				t.Fatalf("reading the raised keys: %v", err)
			}
			if raised != tc.wantRaised {
				t.Errorf("the key is raised %v, want %v", raised, tc.wantRaised)
			}
			got := logged.String()
			switch {
			case tc.wantLog == "" && got != "":
				t.Errorf("the ticks logged %q, want nothing", got)
			case tc.wantLog != "" && strings.Count(got, tc.wantLog) != tc.wantLogs:
				t.Errorf("the ticks logged %q, want it to name %q %d times", got, tc.wantLog, tc.wantLogs)
			}
		})
	}
}

// TestOutboxPollRecordsEscalationStop: an escalation above LOW records its seat's
// stop, and one whose severity string the seat-end helper does not know is above
// LOW too, filed as the helper's default of medium; a LOW escalation, a result
// with none, and a refused stop record none. A NO CHANGE NEEDED escalation on an
// om-followup bead records no stop, and one whose bead cannot be read records it
// and logs the read (gt-8a9g4q, gt-yrohw3). A refused stop is logged and the
// escalation is filed once.
func TestOutboxPollRecordsEscalationStop(t *testing.T) {
	t.Parallel()
	raise := func(severity string) string {
		return fmt.Sprintf(`{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: x\n\nSeverity: %s"}}`, severity)
	}
	noChange := func(severity string) string {
		return fmt.Sprintf(`{"bead_id":"gt-able","status":"deferred","escalation":{"text":"NO CHANGE NEEDED this bead: the fix is on main\n\nSeverity: %s"}}`, severity)
	}
	tests := []struct {
		name         string
		result       string
		corrupt      bool   // the seat's intent record is not a record
		followup     bool   // gt-able is an om-followup bead
		unlabeled    bool   // gt-able exists, without the om-followup label
		readFails    bool   // the poll's read of gt-able fails
		ticks        int    // ticks the poll runs over the same outbox
		wantStop     bool   // the record reads stuck after the ticks
		wantFiled    int    // escalation beads the ticks file in all
		wantSeverity string // the filed escalation's severity, if set
		wantLog      string // a line the ticks log, if set
		wantLogs     int    // the number of lines that name wantLog
	}{
		{name: "a MEDIUM escalation records the stop", result: raise("medium"), ticks: 1, wantStop: true, wantFiled: 1},
		{name: "a HIGH escalation records the stop", result: raise("high"), ticks: 1, wantStop: true, wantFiled: 1},
		// The seat end files an unrecognized severity as its default of medium
		// (seatEscalationSeverity), so a seat that escalated at one is stopped too.
		{name: "a severity the helper does not know is medium and records the stop", result: raise("bogus"), ticks: 1, wantStop: true, wantFiled: 1},
		{name: "a LOW escalation records no stop", result: raise("low"), ticks: 1, wantStop: false, wantFiled: 1},
		{name: "a NO CHANGE NEEDED follow-up records no stop", result: noChange("medium"), followup: true, ticks: 1, wantStop: false, wantFiled: 1, wantSeverity: "medium"},
		{name: "a NO CHANGE NEEDED bead without the label records the stop", result: noChange("medium"), unlabeled: true, ticks: 1, wantStop: true, wantFiled: 1},
		{name: "a failed bead read logs and records the stop", result: noChange("medium"), readFails: true, ticks: 1, wantStop: true, wantFiled: 1, wantLog: "its bead gt-able cannot be read, so the stop of its escalation is recorded", wantLogs: 1},
		{name: "a result with no escalation records no stop", result: `{"bead_id":"gt-able","status":"deferred"}`, ticks: 1, wantStop: false, wantFiled: 0},
		{name: "a refused stop is logged and the escalation is filed once", result: raise("high"), corrupt: true, ticks: 2, wantStop: false, wantFiled: 1, wantLog: "the escalation is filed, but the seat's stop is not recorded: read the intent record", wantLogs: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "able"}
			if tc.corrupt {
				writeJSONFile(t, seat.Path(town), "not a record")
			} else {
				// A turn end applies only to a seat slung before it ended (turnEndApplies),
				// so the seed carries the sling time, an hour before the poll's fake clock.
				seedIntentRecord(t, town, seat, func(r *intent.Record) {
					r.SlungBead = "gt-able"
					r.SlungAt = time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)
				})
			}
			exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&tc.result, nil)}}
			bd := beadsfake.New()
			if tc.followup || tc.unlabeled {
				if _, err := bd.Create(beads.CreateOptions{ID: "gt-able", Title: "a follow-up bead"}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.followup {
				if err := bd.Update("gt-able", beads.UpdateOptions{AddLabels: []string{land.FollowUpLabel}}); err != nil {
					t.Fatal(err)
				}
			}
			var client beads.Client = bd
			if tc.readFails {
				client = &readErrClient{Client: bd, err: errors.New("dolt unavailable")}
			}
			var logged bytes.Buffer
			poll := outboxPollTestPoll(t, town, exec, outboxPollTestFilingClient(t, town, client, &logged), &logged)
			for i := 0; i < tc.ticks; i++ {
				if err := poll.tick(context.Background()); err != nil {
					t.Fatalf("tick %d: %v", i+1, err)
				}
			}
			got := outboxPollEscalations(t, bd)
			if len(got) != tc.wantFiled {
				t.Errorf("the tick filed %d escalation beads, want %d", len(got), tc.wantFiled)
			}
			if tc.wantSeverity != "" {
				if fields := beads.ParseEscalationFields(got[0].Description); fields.Severity != tc.wantSeverity {
					t.Errorf("the escalation severity is %q, want %q", fields.Severity, tc.wantSeverity)
				}
			}
			if tc.wantLog == "" {
				if got := logged.String(); got != "" {
					t.Errorf("the ticks logged %q, want nothing", got)
				}
			} else if n := strings.Count(logged.String(), tc.wantLog); n != tc.wantLogs {
				t.Errorf("the ticks logged %q %d times, want %d: a refused stop is logged once, the request is not run again", tc.wantLog, n, tc.wantLogs)
			}
			if tc.corrupt {
				return
			}
			rec, err := intent.Read(town, seat)
			if err != nil {
				t.Fatalf("read back the seat's record: %v", err)
			}
			if stuck := rec.TurnState == string(beads.AgentStateStuck); stuck != tc.wantStop {
				t.Errorf("the seat's turn state is %q, want stuck %v", rec.TurnState, tc.wantStop)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollRefusesAnInvalidRequest: a request whose outbox the
// validator, or Apply's own guards, refuse creates no escalation and is logged
// with the seat named (gt-dq4ce6).
func TestNoBeadAccessOutboxPollRefusesAnInvalidRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		result string
		want   string
	}{
		{
			name:   "an outbox for another bead",
			result: `{"bead_id":"gt-other","status":"deferred","escalation":{"text":"HELP: x"}}`,
			want:   "bead_id is not the bead the seat was given",
		},
		{
			name:   "an outbox with a field the decoder does not know",
			result: `{"bead_id":"gt-able","status":"deferred","urgency":"high"}`,
			want:   "unknown field",
		},
		{
			name:   "an escalation of only whitespace",
			result: `{"bead_id":"gt-able","status":"deferred","escalation":{"text":" \n\t"}}`,
			want:   "escalation text is empty",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&tc.result, nil)}}
			bd := beadsfake.New()
			var logged bytes.Buffer
			poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)

			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			escalations, err := beads.ListEscalations(bd)
			if err != nil {
				t.Fatalf("listing the escalations: %v", err)
			}
			if len(escalations) != 0 {
				t.Errorf("an invalid request filed %d escalation beads, want none: %+v", len(escalations), escalations)
			}
			for _, want := range []string{"seat sbx-able: its outbox is not filed", tc.want} {
				if !strings.Contains(logged.String(), want) {
					t.Errorf("the tick's log is %q, want it to name %q", logged.String(), want)
				}
			}
		})
	}
}

// TestNoBeadAccessOutboxPollFilesARequestOnceAcrossTicks: one request in a
// running seat's outbox creates one escalation across three ticks. The
// escalation is closed between the ticks, so the seat end's fingerprint — which
// leaves an open escalation alone by itself — cannot be what stops the second
// and the third tick; the poll's own memory of the request's content hash is.
// The seat is still read on every tick (gt-0ghqvp).
func TestNoBeadAccessOutboxPollFilesARequestOnceAcrossTicks(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the first tick: %v", err)
	}
	open, err := beads.ListEscalations(bd)
	if err != nil {
		t.Fatalf("listing the escalations: %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("the first tick filed %d escalation beads, want one: %+v", len(open), open)
	}
	if err := bd.Close(open[0].ID); err != nil {
		t.Fatalf("closing the first tick's escalation: %v", err)
	}

	for tick := 2; tick <= 3; tick++ {
		if err := poll.tick(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		if open, err := beads.ListEscalations(bd); err != nil {
			t.Fatalf("listing the escalations after tick %d: %v", tick, err)
		} else if len(open) != 0 {
			t.Errorf("tick %d refiled a request the first tick filed: %+v", tick, open)
		}
	}
	if got := outboxPollEscalations(t, bd); len(got) != 1 {
		t.Errorf("three ticks over one request created %d escalation beads, want one: %+v", len(got), got)
	}
	if want := []string{"sbx-able", "sbx-able", "sbx-able"}; !slices.Equal(exec.calls, want) {
		t.Errorf("the ticks read seats %v, want every tick to read the running seat", exec.calls)
	}
	if _, err := os.Stat(outboxPollFiledPath(town)); err != nil {
		t.Errorf("the poll kept no record of what it filed: %v", err)
	}
	if strings.Contains(logged.String(), "is not filed") {
		t.Errorf("a tick refused a request: %q", logged.String())
	}
}

// TestNoBeadAccessOutboxPollRestartedPollDoesNotRefile: a poll built after
// another one filed a request — the daemon restarted — reads what the first
// left under the town's .runtime and does not file that request again, even
// though the escalation the first filed is closed (gt-0ghqvp).
func TestNoBeadAccessOutboxPollRestartedPollDoesNotRefile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer

	first := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)
	if err := first.tick(context.Background()); err != nil {
		t.Fatalf("the first poll's tick: %v", err)
	}
	open, err := beads.ListEscalations(bd)
	if err != nil {
		t.Fatalf("listing the escalations: %v", err)
	}
	if len(open) != 1 {
		t.Fatalf("the first poll filed %d escalation beads, want one: %+v", len(open), open)
	}
	if err := bd.Close(open[0].ID); err != nil {
		t.Fatalf("closing the first poll's escalation: %v", err)
	}

	// The restarted daemon: a new poll with no memory of the first, over the
	// same town and the same fake sandbox.
	restarted := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)
	if err := restarted.tick(context.Background()); err != nil {
		t.Fatalf("the restarted poll's tick: %v", err)
	}
	if got := outboxPollEscalations(t, bd); len(got) != 1 {
		t.Errorf("a restarted poll refiled the request, creating %d escalation beads in all, want one: %+v", len(got), got)
	}
	if open, err := beads.ListEscalations(bd); err != nil {
		t.Fatalf("listing the open escalations: %v", err)
	} else if len(open) != 0 {
		t.Errorf("the restarted poll raised %d escalations, want none: %+v", len(open), open)
	}
}

// TestNoBeadAccessOutboxPollFailedRecordDoesNotRefileAcrossTicks: the daemon
// builds a new poll for every tick, so a request whose record cannot be written
// must still count as filed for the daemon's life, not for one tick's poll.
// Three ticks over a record directory that cannot be created, with the overseer
// closing the escalation between ticks, file it once; a restarted daemon, whose
// record file was never written, files the request again (gt-93p10b). The
// failed record's log line is asserted by
// TestNoBeadAccessOutboxPollFailedRecordLogLine (gt-lkh1yo).
func TestNoBeadAccessOutboxPollFailedRecordDoesNotRefileAcrossTicks(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	d := outboxPollTestDaemon(t, true, io.Discard)
	d.config.TownRoot = town
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC))
	d.prefixRegistryFn = rigPrefixes("gastown")
	d.openRecoveryBeads = func([]string) beads.Client { return bd }

	// The record directory is a dangling symlink, so the read finds no record
	// and the write cannot be made under any uid: a 0500 directory does not
	// stop root.
	dir := filepath.Dir(outboxPollFiledPath(town))
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatalf("creating the record directory's parent: %v", err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "no-such-record-directory"), dir); err != nil {
		t.Fatalf("replacing the record directory with a dangling symlink: %v", err)
	}

	for tick := 1; tick <= 3; tick++ {
		poll := d.liveOutboxPoll()
		poll.exec = exec
		if err := poll.tick(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		open, err := beads.ListEscalations(bd)
		if err != nil {
			t.Fatalf("listing the open escalations after tick %d: %v", tick, err)
		}
		for _, esc := range open {
			if err := bd.Close(esc.ID); err != nil {
				t.Fatalf("closing the escalation after tick %d: %v", tick, err)
			}
		}
	}
	if got := outboxPollEscalations(t, bd); len(got) != 1 {
		t.Errorf("three ticks over a record directory that cannot be created filed %d escalation beads, want one: %+v", len(got), got)
	}
	// A restart is a new daemon with a fresh record, and the file was never
	// written: it files the request again, which is the loss the log line names.
	restarted := outboxPollTestDaemon(t, true, io.Discard)
	restarted.config.TownRoot, restarted.clock = town, d.clock
	restarted.prefixRegistryFn = rigPrefixes("gastown")
	restarted.openRecoveryBeads = func([]string) beads.Client { return bd }
	poll := restarted.liveOutboxPoll()
	poll.exec = exec
	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the restarted daemon's tick: %v", err)
	}
	if got := outboxPollEscalations(t, bd); len(got) != 2 {
		t.Errorf("after a restart the request was filed %d times in all, want two: %+v", len(got), got)
	}
}

// TestNoBeadAccessOutboxPollFailedRecordLogLine: a record write that fails is
// not a request the daemon gave up on, and the log line says so. The record
// directory is a dangling symlink, so the read finds no record and the write
// cannot be made under any uid — a 0500 directory does not stop root
// (gt-lkh1yo).
func TestNoBeadAccessOutboxPollFailedRecordLogLine(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	recordDir := filepath.Dir(outboxPollFiledPath(town))
	if err := os.MkdirAll(filepath.Dir(recordDir), 0o700); err != nil {
		t.Fatalf("creating the poll's runtime directory: %v", err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "no-such-record-directory"), recordDir); err != nil {
		t.Fatalf("replacing the poll's record directory with a dangling symlink: %v", err)
	}
	filed := &fakeOutboxPollFile{}
	var logged bytes.Buffer
	poll := outboxPollTestPoll(t, town, exec, filed.file, &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the tick over a record that cannot be written: %v", err)
	}
	if len(filed.requests) != 1 {
		t.Fatalf("the tick filed %d requests, want the one it read: %+v", len(filed.requests), filed.requests)
	}
	if want := "its request is filed and counts as filed for the daemon's life"; !strings.Contains(logged.String(), want) {
		t.Errorf("the failed record write was logged as %q, want it to carry %q", logged.String(), want)
	}
}

// TestNoBeadAccessOutboxPollUnreadableRecordIsRetriedNextTick: the record the
// daemon keeps for its life must not keep a read failure for its life too. A
// record file that cannot be read refuses the tick it is read in and is left
// where the next tick reads it; once the file is fixed the next tick reads it
// and files (gt-93p10b).
func TestNoBeadAccessOutboxPollUnreadableRecordIsRetriedNextTick(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred",` +
		`"escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	d := outboxPollTestDaemon(t, true, &logged)
	d.config.TownRoot = town
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC))
	d.prefixRegistryFn = rigPrefixes("gastown")
	d.openRecoveryBeads = func([]string) beads.Client { return bd }

	if err := os.MkdirAll(outboxPollFiledPath(town), 0o700); err != nil {
		t.Fatalf("making a directory where the record file belongs: %v", err)
	}
	first := d.liveOutboxPoll()
	first.exec = exec
	if err := first.tick(context.Background()); err == nil {
		t.Fatal("the tick over a record it cannot read succeeded, want a refusal")
	}
	if err := os.Remove(outboxPollFiledPath(town)); err != nil {
		t.Fatalf("removing the directory where the record file belongs: %v", err)
	}
	outboxPollWriteFiled(t, town, `{"filed":[]}`)
	second := d.liveOutboxPoll()
	second.exec = exec
	if err := second.tick(context.Background()); err != nil {
		t.Fatalf("the tick after the record was fixed: %v", err)
	}
	if got := outboxPollEscalations(t, bd); len(got) != 1 {
		t.Errorf("the tick after the record was fixed filed %d escalation beads, want one: %+v", len(got), got)
	}
}

// TestNoBeadAccessOutboxPollSetsAsideAnUnparsableRecord: a filed record that
// does not parse is set aside, logged by both paths, and the seats are read
// with an empty record; the rebuilt record stops the second tick filing the
// same request again (gt-djco51).
func TestNoBeadAccessOutboxPollSetsAsideAnUnparsableRecord(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: the seat is stuck\n\nSeverity: high"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)
	filedPath := outboxPollFiledPath(town)
	outboxPollWriteFiled(t, town, "not the file's shape\n")

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the tick over an unparsable record: %v", err)
	}
	if body, err := os.ReadFile(filedPath + ".unparsed"); err != nil || string(body) != "not the file's shape\n" {
		t.Fatalf("the file set aside = %q, %v; want the record's bytes", body, err)
	}
	for _, want := range []string{"in " + filedPath, "as " + filedPath + ".unparsed", "raised once more"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log line %q does not carry %q", logged.String(), want)
		}
	}
	open, err := beads.ListEscalations(bd)
	if err != nil || len(open) != 1 {
		t.Fatalf("the first tick filed %d escalation beads, %v; want one", len(open), err)
	}
	if err := bd.Close(open[0].ID); err != nil {
		t.Fatalf("closing the first tick's escalation: %v", err)
	}
	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the second tick: %v", err)
	}
	if got := outboxPollEscalations(t, bd); len(got) != 1 {
		t.Errorf("two ticks over the request filed %d escalation beads, want one: %+v", len(got), got)
	}
}

// TestNoBeadAccessOutboxPollUnparsableRecordRenameFails: a set-aside the tick
// cannot make is its error and no seat is read; the next tick reads the same
// record rather than filing on one it could not set aside (gt-djco51). The
// rename fails because a non-empty directory sits where the set-aside belongs.
func TestNoBeadAccessOutboxPollUnparsableRecordRenameFails(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: x"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)
	outboxPollWriteFiled(t, town, "not the file's shape\n")
	if err := os.MkdirAll(filepath.Join(outboxPollFiledPath(town)+".unparsed", "blocker"), 0o700); err != nil {
		t.Fatalf("blocking the set-aside path: %v", err)
	}

	err := poll.tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "setting aside") {
		t.Fatalf("the tick's error = %v, want the failed set-aside", err)
	}
	if len(exec.calls) != 0 {
		t.Errorf("the tick read seats %v, want none when the set-aside fails", exec.calls)
	}
	if got := outboxPollEscalations(t, bd); len(got) != 0 {
		t.Errorf("the tick filed %d escalation beads, want none: %+v", len(got), got)
	}
}

// TestNoBeadAccessOutboxPollRefusesToReadSeatsItCannotRemember: a record of
// what the poll filed that cannot be read is the tick's error and no seat is
// read: a poll that forgot what it filed would file every request again, which
// is the duplicate it exists to prevent (gt-0ghqvp). A record that does not
// parse is set aside instead (gt-djco51).
func TestNoBeadAccessOutboxPollRefusesToReadSeatsItCannotRemember(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write func(t *testing.T, town string)
		want  string
	}{
		{
			name: "the file cannot be read",
			write: func(t *testing.T, town string) {
				t.Helper()
				if err := os.MkdirAll(outboxPollFiledPath(town), 0o700); err != nil {
					t.Fatalf("making a directory where the file belongs: %v", err)
				}
			},
			want: "reading the requests the poll has filed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			tc.write(t, town)
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			result := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: x"}}`
			exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
			bd := beadsfake.New()
			var logged bytes.Buffer
			poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)

			err := poll.tick(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the tick's error is %v, want it to name %q", err, tc.want)
			}
			if len(exec.calls) != 0 {
				t.Errorf("the tick read seats %v, want no seat read when what it filed cannot be read", exec.calls)
			}
			if got := outboxPollEscalations(t, bd); len(got) != 0 {
				t.Errorf("the tick filed %d escalation beads it cannot remember, want none: %+v", len(got), got)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollFilesAgainARequestItCouldNotFile: a request the
// filing seam refuses is not recorded as filed, so the next tick hands it to
// the seam again; the request it does file is handed over once (gt-0ghqvp).
func TestNoBeadAccessOutboxPollFilesAgainARequestItCouldNotFile(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	result := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: x"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&result, nil)}}
	var logged bytes.Buffer
	calls := 0
	file := func(context.Context, outboxPollRequest) error {
		calls++
		if calls == 1 {
			return errors.New("the store is refusing writes")
		}
		return nil
	}
	poll := outboxPollTestPoll(t, town, exec, file, &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the first tick: %v", err)
	}
	if !strings.Contains(logged.String(), "its outbox is not filed: the store is refusing writes") {
		t.Errorf("the first tick's log is %q, want the refused filing named", logged.String())
	}
	for tick := 2; tick <= 3; tick++ {
		if err := poll.tick(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
	}
	if calls != 2 {
		t.Errorf("the seam was handed the request %d times over three ticks, want the refused filing and one retry", calls)
	}
}

// TestNoBeadAccessOutboxPollFilesAChangedRequestAgain: a seat that writes a
// different outbox has written a new request, which the poll files although it
// filed the earlier one; the new content is then left alone like the first
// (gt-0ghqvp).
func TestNoBeadAccessOutboxPollFilesAChangedRequestAgain(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	first := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: the seat is stuck"}}`
	second := `{"bead_id":"gt-able","status":"deferred","escalation":{"text":"HELP: the seat needs a decision on the second criterion"}}`
	exec := &fakeOutboxPollExec{reads: map[string]string{"sbx-able": outboxPollReadText(&first, nil)}}
	bd := beadsfake.New()
	var logged bytes.Buffer
	poll := outboxPollTestPoll(t, town, exec, outboxPollTestFiling(t, town, bd, &logged), &logged)

	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the first tick: %v", err)
	}
	exec.reads["sbx-able"] = outboxPollReadText(&second, nil)
	for tick := 2; tick <= 3; tick++ {
		if err := poll.tick(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
	}
	open, err := beads.ListEscalations(bd)
	if err != nil {
		t.Fatalf("listing the escalations: %v", err)
	}
	var titles []string
	for _, escalation := range open {
		titles = append(titles, escalation.Title)
	}
	slices.Sort(titles)
	want := []string{"HELP: the seat is stuck", "HELP: the seat needs a decision on the second criterion"}
	if !slices.Equal(titles, want) {
		t.Errorf("the tick's escalations are %v, want the first request and the changed one once each: %v", titles, want)
	}
}

// TestNoBeadAccessOutboxPollFiledRecordRefusesAFileItCannotRead: both reads of
// the record — the look-up a tick does before filing, and the write after it —
// refuse a file that does not parse instead of starting over with an empty set,
// which would file every request again (gt-0ghqvp).
func TestNoBeadAccessOutboxPollFiledRecordRefusesAFileItCannotRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		drive func(f *outboxPollFiled) error
	}{
		{
			name: "the look-up before filing",
			drive: func(f *outboxPollFiled) error {
				_, err := f.has("a-hash")
				return err
			},
		},
		{
			name: "the write after filing",
			drive: func(f *outboxPollFiled) error {
				return f.record("a-hash")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollWriteFiled(t, town, "not the file's shape\n")
			err := tc.drive(newOutboxPollFiled(outboxPollFiledPath(town)))
			if err == nil || !strings.Contains(err.Error(), "do not parse") {
				t.Errorf("the record's error is %v, want it to refuse the file it cannot read", err)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollFiledRecordReportsAWriteItCannotMake: a record
// whose file's directory has been replaced by a file, and one whose file has
// been replaced by a directory, return the failed write rather than reading it
// as a record (gt-0ghqvp).
func TestNoBeadAccessOutboxPollFiledRecordReportsAWriteItCannotMake(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		breakIt func(t *testing.T, path string)
		want    string
	}{
		{
			name: "the directory it writes into is a file",
			breakIt: func(t *testing.T, path string) {
				t.Helper()
				if err := os.RemoveAll(filepath.Dir(path)); err != nil {
					t.Fatalf("removing the poll's runtime directory: %v", err)
				}
				if err := os.WriteFile(filepath.Dir(path), []byte("not a directory\n"), 0o600); err != nil {
					t.Fatalf("writing a file over the poll's runtime directory: %v", err)
				}
			},
			want: "creating",
		},
		{
			name: "the file it writes is a directory",
			breakIt: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatalf("making a directory where the file belongs: %v", err)
				}
			},
			want: "writing the poll's filed requests",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			path := outboxPollFiledPath(town)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatalf("creating the poll's runtime directory: %v", err)
			}
			filed := newOutboxPollFiled(path)
			if err := filed.load(); err != nil {
				t.Fatalf("reading a record that does not exist yet: %v", err)
			}
			tc.breakIt(t, path)
			if err := filed.record("a-hash"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the record's error is %v, want it to name %q", err, tc.want)
			}
		})
	}
}

// outboxPollEscalations returns every escalation bead the fake holds, open or
// closed, so a test can count the ones ever created: closing an escalation
// between ticks is what shows a poll filing a request it already filed.
func outboxPollEscalations(t *testing.T, bd *beadsfake.Fake) []*beads.Issue {
	t.Helper()
	all, err := beads.ListAllEscalationsAcrossRigs(bd)
	if err != nil {
		t.Fatalf("listing every escalation: %v", err)
	}
	return all
}

// outboxPollWriteFiled writes body where the poll records the requests it has
// filed.
func outboxPollWriteFiled(t *testing.T, town, body string) {
	t.Helper()
	path := outboxPollFiledPath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("creating the poll's runtime directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing the poll's filed requests: %v", err)
	}
}

// TestNoBeadAccessOutboxPollParseRefusals: a read the sandbox chooses is held
// to the outbox's shape, and every way it fails that shape is an error rather
// than a shorter outbox (gt-nvii5d). Every row here is one refusal branch in
// parseOutboxPollRead or parseOutboxPollMarker.
func TestNoBeadAccessOutboxPollParseRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "a read over the byte bound", text: strings.Repeat("x", outboxPollReadMax+1), want: "more than the"},
		{name: "an empty read", text: "", want: "ends inside a marker line"},
		{name: "a read that stops after a marker", text: "@@ result.json present 0 @@\n", want: "ends inside a marker line"},
		{name: "a line that is not a marker", text: "junk\n@@ end @@\n", want: "not a marker"},
		{name: "a marker that names no outbox file", text: "@@ other.txt present 0 @@\n@@ end @@\n", want: "names no outbox file"},
		{name: "a marker line with no field after the file", text: "@@ result.json @@\n@@ end @@\n", want: "not in the outbox's shape"},
		{name: "a marker that does not end in @@", text: "@@ result.json present 0\n@@ end @@\n", want: "does not end in"},
		{name: "a file reported twice", text: "@@ result.json absent @@\n@@ result.json absent @@\n@@ end @@\n", want: "reports result.json twice"},
		{name: "a marker that is neither present nor absent", text: "@@ result.json maybe @@\n@@ end @@\n", want: "neither present nor absent"},
		{name: "an absent marker that carries a count", text: "@@ result.json absent 3 @@\n@@ end @@\n", want: "not in the outbox's shape"},
		{name: "a present marker with no count", text: "@@ result.json present @@\n@@ end @@\n", want: "names no byte count"},
		{name: "a byte count that is not a number", text: "@@ result.json present x @@\n@@ end @@\n", want: "names no byte count"},
		{name: "a negative byte count", text: "@@ result.json present -1 @@\n@@ end @@\n", want: "names no byte count"},
		{name: "a file over the cap", text: fmt.Sprintf("@@ result.json present %d @@\n", outboxPollFileCap+1), want: "more than the"},
		{name: "content shorter than its count", text: "@@ result.json present 40 @@\n{\"bead_id\":\"gt-able\"}", want: "and the read holds"},
		{name: "one file and not the other", text: "@@ result.json absent @@\n@@ end @@\n", want: "one outbox file and not the other"},
		{name: "bytes after the end marker", text: "@@ end @@\nextra\n", want: "after its end marker"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseOutboxPollRead([]byte(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the read's error is %v, want it to name %q", err, tc.want)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollParseKeepsTheSeatsBytes: the framing is the byte
// count the shell prints, so a notes.md that holds marker text is the seat's
// notes and not the end of the read, and the bytes reach the request exactly
// as the seat wrote them (gt-nvii5d).
func TestNoBeadAccessOutboxPollParseKeepsTheSeatsBytes(t *testing.T) {
	t.Parallel()
	result := `{"bead_id":"gt-able","status":"deferred"}`
	notes := "@@ end @@\n@@ result.json present 0 @@\n@@ notes.md absent @@\n"
	read, err := parseOutboxPollRead([]byte(outboxPollReadText(&result, &notes)))
	if err != nil {
		t.Fatalf("the read's text: %v", err)
	}
	if !read.resultOK || string(read.result) != result {
		t.Errorf("the read's result is %q (present %v), want the seat's bytes %q", read.result, read.resultOK, result)
	}
	if !read.notesOK || string(read.notes) != notes {
		t.Errorf("the read's notes are %q (present %v), want the seat's bytes %q", read.notes, read.notesOK, notes)
	}

	empty := ""
	read, err = parseOutboxPollRead([]byte(outboxPollReadText(&empty, nil)))
	if err != nil {
		t.Fatalf("the read of an empty result.json: %v", err)
	}
	if !read.resultOK || len(read.result) != 0 {
		t.Errorf("the read of an empty result.json is %q (present %v), want a present empty file", read.result, read.resultOK)
	}
	if read.notesOK {
		t.Error("the read reports notes.md the seat did not write")
	}
}

// TestNoBeadAccessOutboxPollFiledRecordRaisedKeys: a raised key is had after the
// record is read back from its file, and a record(hash) written after it keeps
// the key, so the seat end can ask whether the poll already raised a request
// (gt-f9wbc8).
func TestNoBeadAccessOutboxPollFiledRecordRaisedKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		drive func(f *outboxPollFiled) error
	}{
		{
			name:  "a raised key is had after a reload",
			drive: func(f *outboxPollFiled) error { return f.recordRaised("a-key") },
		},
		{
			name: "a record(hash) after recordRaised keeps the key",
			drive: func(f *outboxPollFiled) error {
				if err := f.recordRaised("a-key"); err != nil {
					return err
				}
				return f.record("a-hash")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if err := tc.drive(newOutboxPollFiled(outboxPollFiledPath(town))); err != nil {
				t.Fatalf("writing the record: %v", err)
			}
			raised, err := newOutboxPollFiled(outboxPollFiledPath(town)).hasRaised("a-key")
			if err != nil || !raised {
				t.Errorf("hasRaised after a reload is %v, %v, want the raised key had", raised, err)
			}
		})
	}
}

// TestNoBeadAccessOutboxPollFiledRecordLegacyFileHasNoRaisedKeys: a file written
// before raised keys existed, with only "filed", loads with its hashes and no
// raised key (gt-f9wbc8).
func TestNoBeadAccessOutboxPollFiledRecordLegacyFileHasNoRaisedKeys(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollWriteFiled(t, town, "{\"filed\":[\"a-hash\"]}\n")
	filed := newOutboxPollFiled(outboxPollFiledPath(town))
	if hashed, err := filed.has("a-hash"); err != nil || !hashed {
		t.Errorf("has on a legacy file is %v, %v, want its hash had", hashed, err)
	}
	if raised, err := filed.hasRaised("a-key"); err != nil || raised {
		t.Errorf("hasRaised on a legacy file is %v, %v, want no raised key", raised, err)
	}
}

// TestNoBeadAccessOutboxPollFiledRecordRefusesARaisedKeyOfAFileItCannotRead: the
// raised look-up and the raised write refuse a file that does not parse, as the
// hash look-up and write do, rather than answering false (gt-f9wbc8).
func TestNoBeadAccessOutboxPollFiledRecordRefusesARaisedKeyOfAFileItCannotRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		drive func(f *outboxPollFiled) error
	}{
		{
			name: "the raised look-up",
			drive: func(f *outboxPollFiled) error {
				_, err := f.hasRaised("a-key")
				return err
			},
		},
		{
			name:  "the raised write",
			drive: func(f *outboxPollFiled) error { return f.recordRaised("a-key") },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollWriteFiled(t, town, "not the file's shape\n")
			err := tc.drive(newOutboxPollFiled(outboxPollFiledPath(town)))
			if err == nil || !strings.Contains(err.Error(), "do not parse") {
				t.Errorf("the record's error is %v, want it to refuse the file it cannot read", err)
			}
		})
	}
}

// TestTriggerOutboxPollRecordsTheLastRun: a tick that returns nil records the
// patrol's last run at the daemon clock's time; a tick error, a tick with no
// filing seam, and an inactive patrol record nothing (gt-7doav2).
func TestTriggerOutboxPollRecordsTheLastRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 17, 26, 0, 0, time.UTC)
	tests := []struct {
		name    string
		enabled bool
		tickErr error
		want    bool
	}{
		{"a tick that returns nil records the run", true, nil, true},
		{"a tick error records nothing", true, errors.New("the outbox is unreadable"), false},
		{"the no-filing-seam error records nothing", true, errOutboxPollNoFilingSeam, false},
		{"an inactive patrol records nothing", false, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := outboxPollTestDaemon(t, tc.enabled, io.Discard)
			d.clock = clockwork.NewFakeClockAt(at)
			d.outboxPollTick = func(context.Context) error { return tc.tickErr }

			d.triggerOutboxPoll()

			runs, err := ReadPatrolLastRuns(d.config.TownRoot)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			got, ok := runs[outboxPollPatrol]
			if ok != tc.want {
				t.Fatalf("outbox_poll has a last run = %v, want %v (record %+v)", ok, tc.want, runs)
			}
			if ok && !got.Equal(at) {
				t.Errorf("outbox_poll recorded its run at %v, want the clock's time %v", got, at)
			}
		})
	}
}

// A panic in the tick ends the pass, not the daemon: it is recorded under
// patrol:outbox_poll and the running flag resets (gt-5s29no). synctest.Wait
// lets the goroutine's defers finish.
func TestPatrolGuardOutboxPoll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := outboxPollTestDaemon(t, true, io.Discard)
		d.outboxPollTick = func(context.Context) error { panic("tick boom") }

		d.startOutboxPollTick()
		synctest.Wait()

		if d.outboxPollRunning.Load() {
			t.Error("outboxPollRunning is still true after the pass ended")
		}
		recs := d.heartbeatPanics.since(d.clk().Now().Add(-time.Hour))
		if len(recs) != 1 || recs[0].step != "patrol:outbox_poll" || recs[0].value != "tick boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:outbox_poll record for the tick panic", recs)
		}
	})
}

// ptrText returns a pointer to text, for a read's file contents.
func ptrText(text string) *string { return &text }

// TestTickWhileOffT5OutboxPoll: a tick reads only while the patrol is on (gt-vpsiq0).
func TestTickWhileOffT5OutboxPoll(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		d := outboxPollTestDaemon(t, enabled, io.Discard)
		var calls atomic.Int32
		d.outboxPollTick = func(context.Context) error {
			calls.Add(1)
			return nil
		}
		d.triggerOutboxPoll()
		if ran := calls.Load() > 0; ran != enabled {
			t.Errorf("enabled=%t: the tick reached the seam = %t, want %t", enabled, ran, enabled)
		}
	}
}
