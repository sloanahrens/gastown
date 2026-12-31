package land

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// lockedBuffer is Lander.Out for a test whose alarm logs from its own goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// stageCandidate is a Candidate whose run sees the stage's context.
type stageCandidate func(ctx context.Context) CandidateResult

func (c stageCandidate) Run(ctx context.Context, _ Repo, _ string, _ Work, _ string) CandidateResult {
	return c(ctx)
}

func (c stageCandidate) Discard(context.Context, Work, CandidateResult) {}

// stageReviewer is a Reviewer whose run sees the stage's context.
type stageReviewer func(ctx context.Context) (Verdict, error)

func (r stageReviewer) Review(ctx context.Context, _, _, _ string) (Verdict, error) { return r(ctx) }

type slowEscalation struct{ bead, stage, message string }

// cannedPS is the host's process table while the gate's make (4242) runs go
// test (4243) under it, beside a process that is none of the stage's.
const cannedPS = `    1     0     1 Ss    0.0 10-01:02:03 /sbin/launchd
 4242     1  4242 S     0.0       08:00 sh -c make gate-test
 4243  4242  4242 R    97.5       07:59 go test ./...
 5151     1  5151 S     0.1       08:00 om review --base abc
 9000     1  9000 S     0.0       09:00 unrelated
`

const cannedLsof = `COMMAND  PID USER   FD   TYPE DEVICE SIZE/OFF NODE NAME
om      5151 gt    12u  IPv4 0x1234      0t0  TCP 10.0.0.5:50123->104.18.1.1:443 (ESTABLISHED)
`

// slowRig is a landing whose gate and om stages block until the test lets
// them finish, on a clock the test advances.
type slowRig struct {
	f         *landFixture
	clock     *clockwork.FakeClock
	out       *lockedBuffer
	evidence  string
	escalated chan slowEscalation
	gateGo    chan struct{}
	gateUp    chan struct{} // closed once the gate stage has registered its pid
	omUp      chan struct{}
	omGo      chan struct{}
	stopped   chan string

	mu      sync.Mutex
	lsofPID []string // the -p argument of each lsof call
}

func newSlowRig(t *testing.T, after time.Duration) (*slowRig, *Lander) {
	t.Helper()
	r := &slowRig{
		f:         newLandFixture(t),
		clock:     clockwork.NewFakeClockAt(time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)),
		out:       &lockedBuffer{},
		evidence:  filepath.Join(t.TempDir(), "landing-logs"),
		escalated: make(chan slowEscalation, 8),
		gateGo:    make(chan struct{}),
		gateUp:    make(chan struct{}),
		omUp:      make(chan struct{}),
		omGo:      make(chan struct{}),
		stopped:   make(chan string, 2),
	}
	l := r.f.lander()
	l.Out = r.out
	// A stage whose context ends was stopped; the alarm must never do that.
	l.Candidate = stageCandidate(func(ctx context.Context) CandidateResult {
		defer trackPID(ctx, 4242)()
		close(r.gateUp)
		select {
		case <-r.gateGo:
		case <-ctx.Done():
			r.stopped <- "gate"
		}
		return CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}
	})
	l.Reviewer = stageReviewer(func(ctx context.Context) (Verdict, error) {
		defer trackPID(ctx, 5151)()
		close(r.omUp)
		select {
		case <-r.omGo:
		case <-ctx.Done():
			r.stopped <- "om"
		}
		return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
	})
	l.Slow = &SlowAlarm{
		After: after,
		Clock: r.clock,
		Escalate: func(beadID, stage, message string) {
			r.escalated <- slowEscalation{beadID, stage, message}
		},
		EvidenceDir: func(context.Context, string) string { return r.evidence },
		run: func(_ context.Context, name string, args ...string) (string, error) {
			switch name {
			case "ps":
				return cannedPS, nil
			case "lsof":
				r.mu.Lock()
				r.lsofPID = append(r.lsofPID, args[len(args)-1])
				r.mu.Unlock()
				return cannedLsof, nil
			}
			return "", errors.New("unexpected command " + name)
		},
	}
	return r, l
}

// awaitTimer blocks until n stage timers are armed on the fake clock.
func (r *slowRig) awaitTimers(t *testing.T, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.clock.BlockUntilContext(ctx, n); err != nil {
		t.Fatalf("want %d armed alarm timers: %v", n, err)
	}
}

func (r *slowRig) awaitEscalation(t *testing.T) slowEscalation {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	select {
	case e := <-r.escalated:
		return e
	case <-ctx.Done():
		t.Fatal("no escalation filed")
		return slowEscalation{}
	}
}

// TestLandSlowStageAlarmsOncePerStage: a gate stage and an om stage that each
// run past alarm_after log one SLOW line and file one escalation naming the
// bead, the stage and the stage's pids, with the process tree and TCP peers
// saved beside the landing's logs; neither stage is stopped and the landing
// lands.
func TestLandSlowStageAlarmsOncePerStage(t *testing.T) {
	t.Parallel()
	r, l := newSlowRig(t, 8*time.Minute)
	type landed struct {
		res Result
		err error
	}
	done := make(chan landed, 1)
	go func() {
		res, err := l.Land(context.Background(), r.f.work)
		done <- landed{res, err}
	}()

	// The om stage, still running at 8 minutes: om runs before the gate now.
	r.awaitTimers(t, 1)
	awaitClosed(t, r.omUp)
	r.clock.Advance(8 * time.Minute)
	om := r.awaitEscalation(t)
	if om.stage != "om" || !strings.Contains(om.message, "Child pids: 5151") || !strings.Contains(om.message, "slow-om.txt") {
		t.Errorf("om escalation = %+v", om)
	}
	close(r.omGo)

	// The gate stage gets its own alarm.
	r.awaitTimers(t, 1)
	awaitClosed(t, r.gateUp)
	r.clock.Advance(8 * time.Minute)
	gate := r.awaitEscalation(t)
	if gate.bead != "gt-abc" || gate.stage != StageCI {
		t.Errorf("escalation = %+v, want the CI stage of gt-abc", gate)
	}
	for _, want := range []string{"gt-abc", StageCI + " stage", "8m0s", "Child pids: 4242 4243", "Nothing was killed", filepath.Join(r.evidence, "slow-ci.txt")} {
		if !strings.Contains(gate.message, want) {
			t.Errorf("gate escalation lacks %q:\n%s", want, gate.message)
		}
	}
	body, err := os.ReadFile(filepath.Join(r.evidence, "slow-ci.txt"))
	if err != nil {
		t.Fatalf("gate evidence file: %v", err)
	}
	for _, want := range []string{"4243  4242  4242 R    97.5", "go test ./...", "== open TCP peers", "104.18.1.1:443 (ESTABLISHED)"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("gate evidence lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "unrelated") || strings.Contains(string(body), "om review") {
		t.Errorf("gate evidence lists processes outside the stage:\n%s", body)
	}
	if info, err := os.Stat(filepath.Join(r.evidence, "slow-ci.txt")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("evidence file mode = %v, %v; want 0600", info.Mode(), err)
	}
	close(r.gateGo)

	if got := <-done; got.err != nil {
		t.Fatalf("Land: %v", got.err)
	}
	if n := len(r.escalated); n != 0 {
		t.Errorf("%d escalations beyond one per stage", n)
	}
	select {
	case stage := <-r.stopped:
		t.Errorf("the %s stage was stopped by the alarm", stage)
	default:
	}
	log := r.out.String()
	for _, want := range []string{"[land] gt-abc: SLOW " + StageCI + " 8m0s\n", "[land] gt-abc: SLOW om 8m0s\n"} {
		if strings.Count(log, want) != 1 {
			t.Errorf("log has %d of %q, want 1:\n%s", strings.Count(log, want), want, log)
		}
	}
	if n := strings.Count(log, "SLOW"); n != 2 {
		t.Errorf("log has %d SLOW lines, want 2:\n%s", n, log)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lsofPID) != 2 || r.lsofPID[0] != "5151" || r.lsofPID[1] != "4242,4243" {
		t.Errorf("lsof asked about %v, want [5151 4242,4243]", r.lsofPID)
	}
}

// TestLandFastStagesAddNothing: stages that end before the threshold leave no
// timer armed, so no time passing later logs or files anything.
func TestLandFastStagesAddNothing(t *testing.T) {
	t.Parallel()
	r, l := newSlowRig(t, 8*time.Minute)
	close(r.gateGo)
	close(r.omGo)
	if _, err := l.Land(context.Background(), r.f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	r.awaitTimers(t, 0)
	r.clock.Advance(time.Hour)
	if n := len(r.escalated); n != 0 {
		t.Errorf("%d escalations for a landing that was never slow", n)
	}
	if log := r.out.String(); strings.Contains(log, "SLOW") {
		t.Errorf("log names a slow stage:\n%s", log)
	}
	if _, err := os.Stat(r.evidence); err == nil {
		t.Error("evidence written for a landing that was never slow")
	}
}

// TestLandSlowAlarmOffWithoutAThreshold: no Slow, or After 0, arms no timer.
func TestLandSlowAlarmOffWithoutAThreshold(t *testing.T) {
	t.Parallel()
	for name, slow := range map[string]*SlowAlarm{"nil": nil, "zero": {After: 0}} {
		r, l := newSlowRig(t, 0)
		l.Slow = slow
		if slow != nil {
			slow.Clock = r.clock
		}
		close(r.gateGo)
		close(r.omGo)
		if _, err := l.Land(context.Background(), r.f.work); err != nil {
			t.Fatalf("%s: Land: %v", name, err)
		}
		r.awaitTimers(t, 0)
	}
}

// runCandidate is a Candidate that answers CandidateRun and records each sha asked.
type runCandidate struct {
	run   CandidateRun
	err   error
	asked []string
}

func (c *runCandidate) Run(context.Context, Repo, string, Work, string) CandidateResult {
	return CandidateResult{}
}

func (c *runCandidate) Discard(context.Context, Work, CandidateResult) {}

func (c *runCandidate) CandidateRun(_ context.Context, sha string) (CandidateRun, error) {
	c.asked = append(c.asked, sha)
	return c.run, c.err
}

// TestSlowAlarmAsksTheCandidateRun: a waiting run is queued with its runner
// label, and a read error, an empty sha and a Candidate without CandidateRun
// are not queued; the answer carries slowQueued's delay too.
func TestSlowAlarmAsksTheCandidateRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	slow := &SlowAlarm{After: 8 * time.Minute}
	sha := "0123456789abcdef0123456789abcdef01234567"
	waiting := CandidateRun{Status: "waiting", Runner: "docker-runner"}
	cases := []struct {
		name       string
		cand       Candidate
		sha        string
		wantQueued bool
		wantDelay  time.Duration
		wantRunner string
		wantAsked  bool
	}{
		{"waiting run is queued with its label", &runCandidate{run: waiting}, sha, true, slowQueuePoll, "docker-runner", true},
		{"read error is not queued", &runCandidate{run: waiting, err: errors.New("forgejo unavailable")}, sha, false, 0, "", true},
		{"empty sha is not queued", &runCandidate{run: waiting}, "", false, 0, "", false},
		{"candidate without CandidateRun is not queued", stageCandidate(func(context.Context) CandidateResult { return CandidateResult{} }), sha, false, 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queued, delay, runner := slow.askQueued(context.Background(), &Lander{Candidate: tc.cand}, tc.sha, now)
			if queued != tc.wantQueued || delay != tc.wantDelay || runner != tc.wantRunner {
				t.Errorf("askQueued(%q) = (%t, %s, %q), want (%t, %s, %q)",
					tc.sha, queued, delay, runner, tc.wantQueued, tc.wantDelay, tc.wantRunner)
			}
			if c, ok := tc.cand.(*runCandidate); ok {
				if asked := len(c.asked) > 0; asked != tc.wantAsked {
					t.Errorf("CandidateRun called %d times, want asked=%t", len(c.asked), tc.wantAsked)
				} else if asked && c.asked[0] != tc.sha {
					t.Errorf("CandidateRun asked about %q, want %q", c.asked[0], tc.sha)
				}
			}
		})
	}
}

// queuedCandidate is a stage Candidate whose run waits for a runner.
type queuedCandidate struct{ stageCandidate }

func (queuedCandidate) CandidateRun(context.Context, string) (CandidateRun, error) {
	return CandidateRun{Status: "waiting", Runner: "docker-runner"}, nil
}

// queuedCall is one Queued call: the bead, the runner label and the stage's start.
type queuedCall struct {
	bead, runner string
	since        time.Time
}

// TestLandSlowCIWaitingForARunnerIsQueuedNotEscalated: a ci stage past
// alarm_after whose run waits for a runner gives one Queued call with the
// runner label and the stage's start, and no escalation or evidence file; a
// nil Queued escalates the same stage.
func TestLandSlowCIWaitingForARunnerIsQueuedNotEscalated(t *testing.T) {
	t.Parallel()
	for _, set := range []bool{true, false} {
		r, l := newSlowRig(t, 8*time.Minute)
		close(r.omGo)
		l.Candidate = queuedCandidate{l.Candidate.(stageCandidate)}
		queued := make(chan queuedCall, 2)
		if set {
			l.Slow.Queued = func(bead, runner string, since time.Time) { queued <- queuedCall{bead, runner, since} }
		}
		done := make(chan error, 1)
		go func() {
			_, err := l.Land(context.Background(), r.f.work)
			done <- err
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		r.awaitTimers(t, 1)
		awaitClosed(t, r.gateUp)
		start := r.clock.Now()
		r.clock.Advance(8 * time.Minute)
		if set {
			select {
			case c := <-queued:
				if c.bead != "gt-abc" || c.runner != "docker-runner" || !c.since.Equal(start) {
					t.Errorf("Queued(%q, %q, %s), want gt-abc, docker-runner, %s", c.bead, c.runner, c.since, start)
				}
			case <-ctx.Done():
				t.Fatal("Queued never called")
			}
		} else if e := r.awaitEscalation(t); e.stage != StageCI {
			t.Errorf("escalation stage = %q, want %q", e.stage, StageCI)
		}
		close(r.gateGo)
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Land: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("Land never returned")
		}
		if _, err := os.Stat(r.evidence); set && err == nil {
			t.Error("evidence written for a queued run")
		}
		if n := len(r.escalated); set && n != 0 {
			t.Errorf("%d escalations for a queued run", n)
		}
	}
}

// runLook is one CandidateRun answer.
type runLook struct {
	run CandidateRun
	err error
}

// lookCandidate is a stage Candidate whose CandidateRun answers its looks in
// order, then the last one again.
type lookCandidate struct {
	stageCandidate
	looks []runLook
	next  int
}

func (c *lookCandidate) CandidateRun(context.Context, string) (CandidateRun, error) {
	c.next++
	look := c.looks[min(c.next, len(c.looks))-1]
	return look.run, look.err
}

// TestSlowQueuedRunIsLookedAtAgain: a ci stage past alarm_after whose run is
// queued gets a Queued call at each look, and each look waits the delay the
// one before returned. A run running past After since its Started, or a read
// error on the third look, files the escalation once, with the evidence file.
func TestSlowQueuedRunIsLookedAtAgain(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 10, 1, 9, 8, 0, 0, time.UTC)
	cases := []struct {
		name string
		last runLook
	}{
		{"running past After since its start escalates", runLook{run: CandidateRun{Status: "running", Started: started}}},
		{"a later read error escalates", runLook{err: errors.New("forgejo unavailable")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, l := newSlowRig(t, 8*time.Minute)
			close(r.omGo)
			waiting := CandidateRun{Status: "waiting", Runner: "docker-runner"}
			running := CandidateRun{Status: "running", Started: started}
			l.Candidate = &lookCandidate{
				stageCandidate: l.Candidate.(stageCandidate),
				looks:          []runLook{{run: waiting}, {run: running}, tc.last},
			}
			queued := make(chan queuedCall, 4)
			l.Slow.Queued = func(bead, runner string, since time.Time) { queued <- queuedCall{bead, runner, since} }
			done := make(chan error, 1)
			go func() {
				_, err := l.Land(context.Background(), r.f.work)
				done <- err
			}()
			r.awaitTimers(t, 1)
			awaitClosed(t, r.gateUp)
			r.clock.Advance(8 * time.Minute) // look 1: waiting, Queued, wait 1m
			r.awaitTimers(t, 1)
			r.clock.Advance(time.Minute) // look 2: running 1m, Queued, wait 7m
			r.awaitTimers(t, 1)
			r.clock.Advance(7 * time.Minute) // look 3: running 8m, or a read error
			if e := r.awaitEscalation(t); e.stage != StageCI {
				t.Errorf("escalation stage = %q, want %q", e.stage, StageCI)
			}
			if n := len(queued); n != 2 {
				t.Errorf("Queued called %d times, want 2 (looks 1 and 2)", n)
			}
			if _, err := os.Stat(filepath.Join(r.evidence, "slow-"+StageCI+".txt")); err != nil {
				t.Errorf("evidence file for the escalated stage: %v", err)
			}
			close(r.gateGo)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Land: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("Land never returned")
			}
		})
	}
}

// TestSlowUnqueuedWhenAQueuedStageLeaves: a queued ci stage gets one Unqueued
// when it ends and one when it escalates after queuing; a stage never queued
// gets none.
func TestSlowUnqueuedWhenAQueuedStageLeaves(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 10, 1, 9, 8, 0, 0, time.UTC)
	waiting := runLook{run: CandidateRun{Status: "waiting", Runner: "docker-runner"}}
	running := runLook{run: CandidateRun{Status: "running", Started: started}}
	cases := []struct {
		name      string
		looks     []runLook // nil: the stage is never queued
		steps     []time.Duration
		escalates bool
		want      int
	}{
		{"queued stage that ends", []runLook{waiting}, []time.Duration{8 * time.Minute}, false, 1},
		{"queued stage that escalates", []runLook{waiting, running}, []time.Duration{8 * time.Minute, time.Minute, 7 * time.Minute}, true, 1},
		{"stage never queued", nil, []time.Duration{8 * time.Minute}, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, l := newSlowRig(t, 8*time.Minute)
			close(r.omGo)
			if tc.looks != nil {
				l.Candidate = &lookCandidate{stageCandidate: l.Candidate.(stageCandidate), looks: tc.looks}
			}
			unqueued := make(chan string, 4)
			l.Slow.Queued = func(string, string, time.Time) {}
			l.Slow.Unqueued = func(bead string) { unqueued <- bead }
			var landErr error
			landed := make(chan struct{})
			go func() {
				defer close(landed)
				_, landErr = l.Land(context.Background(), r.f.work)
			}()
			for _, d := range tc.steps {
				r.awaitTimers(t, 1)
				awaitClosed(t, r.gateUp)
				r.clock.Advance(d)
			}
			if tc.escalates {
				r.awaitEscalation(t)
			} else {
				// A look re-arms the timer only after its Queued call returns.
				r.awaitTimers(t, 1)
			}
			close(r.gateGo)
			awaitClosed(t, landed)
			if landErr != nil {
				t.Fatalf("Land: %v", landErr)
			}
			if n := len(unqueued); n != tc.want {
				t.Errorf("Unqueued called %d times, want %d", n, tc.want)
			}
		})
	}
}

// TestSlowQueuedAfterEndIsNotCalled: once a watch has ended, a look already on
// its way does not call Queued.
func TestSlowQueuedAfterEndIsNotCalled(t *testing.T) {
	t.Parallel()
	slow := &SlowAlarm{Queued: func(string, string, time.Time) { t.Error("Queued called after the watch ended") }}
	st := &slowStage{}
	slow.unqueue(st, "gt-abc", true)
	if slow.queue(st, "gt-abc", "docker-runner", time.Time{}) {
		t.Error("queue reported a call after the watch ended")
	}
}

// TestSlowEscalationSaysWhenNothingRuns: with no child process the message
// names the recorded Forgejo wait, or keeps the container slot text when none is
// recorded; child processes are unchanged.
func TestSlowEscalationSaysWhenNothingRuns(t *testing.T) {
	t.Parallel()
	const link = "https://forgejo.example/gastown/gastown/actions/runs/91"
	cases := []struct {
		name, want, wantNotIn string
		tree                  []int
		wait                  statusWait
	}{
		{"no wait", "No child process is running (waiting on the container slot or a lint lock).", "Forgejo", nil, statusWait{}},
		{"wait with a link", "No child process is running: waiting on the Forgejo status ci / gate (push) on 1dbd3303 (" + link + ").", "", nil, statusWait{Context: "ci / gate (push)", SHA: "1dbd3303", Link: link}},
		{"wait without a link", "No child process is running: waiting on the Forgejo status ci / gate (push) on 1dbd3303.", link, nil, statusWait{Context: "ci / gate (push)", SHA: "1dbd3303"}},
		{"child processes", "Child pids: 4242", "No child process is running", []int{4242}, statusWait{Context: "ci / gate (push)", SHA: "1dbd3303", Link: link}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := slowMessage(Work{BeadID: "gt-abc", Branch: "b", Head: "h"}, "gate", 9*time.Minute, 8*time.Minute, tc.tree, nil, tc.wait, "", nil)
			if !strings.Contains(msg, tc.want) || (tc.wantNotIn != "" && strings.Contains(msg, tc.wantNotIn)) {
				t.Errorf("message = %q, want %q and not %q", msg, tc.want, tc.wantNotIn)
			}
		})
	}
}

// TestCandidateWaitRecordsTheStatusForTheSlowAlarm: the candidate gate records
// on the stage context the Forgejo status it waits on, with the status's run
// link, and clears it once the status reaches a verdict.
func TestCandidateWaitRecordsTheStatusForTheSlowAlarm(t *testing.T) {
	t.Parallel()
	const contextName, link, sha = "ci / gate (push)", "https://forgejo.example/gastown/gastown/actions/runs/91", "0123456789abcdef0123456789abcdef01234567"
	clk := clockwork.NewFakeClockAt(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	stageCtx, end := (&SlowAlarm{After: 8 * time.Minute, Clock: clk}).watch(context.Background(), &Lander{}, Work{BeadID: "gt-abc"}, "", StageCI, sha)
	defer end()
	gate := &CandidateGate{Client: &fakeForgejo{statuses: []forgejo.CommitStatus{
		{Status: forgejo.StatePending, Context: contextName, TargetURL: link},
		{Status: forgejo.StateSuccess, Context: contextName},
	}},
		Owner: "gastown", RepoName: "gastown", Workflow: "gate", PollInterval: time.Second, CallTimeout: time.Second,
		windowContext: func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			return context.WithCancel(parent)
		}}
	gate.waitTimer = func(d time.Duration) <-chan time.Time { return clk.After(d) }
	done := make(chan CandidateResult, 1)
	go func() {
		done <- gate.wait(stageCtx, GateWorkflow{Name: "ci", Job: "gate"}, CandidateResult{Branch: "land/gt-abc", SHA: sha})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := clk.BlockUntilContext(ctx, 2); err != nil {
		t.Fatalf("poll never armed: %v", err)
	}
	if got, want := statusWaitOf(stageCtx), (statusWait{Context: contextName, SHA: shortSHA(sha), Link: link}); got != want {
		t.Errorf("recorded wait while pending = %+v, want %+v", got, want)
	}
	clk.Advance(time.Second)
	select {
	case res := <-done:
		if res.State != CandidatePassed {
			t.Fatalf("state = %v, err = %v; want passed", res.State, res.Err)
		}
	case <-ctx.Done():
		t.Fatal("the candidate wait never returned")
	}
	if got := statusWaitOf(stageCtx); got != (statusWait{}) {
		t.Errorf("recorded wait after the verdict = %+v, want none", got)
	}
}

// TestSnapshotProcessesWhenToolsFail: an evidence command that fails is
// written into the evidence and never stops the alarm; lsof's exit 1 with no
// output means no TCP peers.
func TestSnapshotProcessesWhenToolsFail(t *testing.T) {
	t.Parallel()
	psFails := func(_ context.Context, name string, _ ...string) (string, error) {
		return "", errors.New(name + " is not installed")
	}
	snap := snapshotProcesses(context.Background(), []int{4242}, psFails)
	if !strings.Contains(snap.Text, "ps failed: ps is not installed") || len(snap.PIDs) != 0 {
		t.Errorf("snapshot = %+v", snap)
	}

	noPeers := func(_ context.Context, name string, _ ...string) (string, error) {
		if name == "ps" {
			return cannedPS, nil
		}
		return "", &exec.ExitError{}
	}
	snap = snapshotProcesses(context.Background(), []int{4242}, noPeers)
	if !strings.Contains(snap.Text, "== open TCP peers (lsof -nP -a -iTCP -p <pids>)\nnone\n") || len(snap.PIDs) != 2 {
		t.Errorf("snapshot = %+v", snap)
	}

	lsofFails := func(_ context.Context, name string, _ ...string) (string, error) {
		if name == "ps" {
			return cannedPS, nil
		}
		return "", errors.New("lsof is not installed")
	}
	snap = snapshotProcesses(context.Background(), []int{4242}, lsofFails)
	if !strings.Contains(snap.Text, "lsof failed: lsof is not installed") {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestParsePSAndDescendants(t *testing.T) {
	t.Parallel()
	ps := `    1     0     1 Ss    0.0 10-01:02:03 /sbin/launchd
  100     1   100 Ss    0.1       08:00 sh -c make gate-test
  101   100   100 S     0.0       07:59 make gate-test
  102   101   100 R    98.2       07:58 go test ./...
  103   102   103 S     0.0       07:57 pkg.test -test.run X
  104     1   100 S     0.0       07:50 reparented-child
  200     1   200 S     0.0       07:00 unrelated
`
	var got []int
	for _, r := range descendants(parsePS(ps), []int{100}) {
		got = append(got, r.pid)
	}
	if want := []int{100, 101, 102, 103, 104}; !equalInts(got, want) {
		t.Errorf("descendants of 100 = %v, want %v", got, want)
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// awaitClosed blocks until ch is closed.
func awaitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatal("stage never started")
	}
}
