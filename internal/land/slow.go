package land

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
)

// DefaultSlowAfter is how long a landing's gate or om stage runs before the
// slow-landing alarm fires. Normal landings take 2-5 minutes.
const DefaultSlowAfter = 8 * time.Minute

// slowCaptureBudget bounds the evidence capture, so a wedged ps or lsof never
// outlives the alarm that asked for it.
const slowCaptureBudget = 5 * time.Second

// maxSlowPIDs bounds the pids an escalation names; the evidence file has the rest.
const maxSlowPIDs = 20

// SlowAlarm reports a landing stage that outlives After: one "[land] SLOW"
// line and one escalation per stage (none for a queued ci stage, see Queued),
// with the stage's process tree and open TCP peers saved beside the landing's
// gate logs. It only reports; the stage deadlines kill.
type SlowAlarm struct {
	// After is the stage run time that raises the alarm; 0 turns it off.
	After time.Duration
	// Escalate files the low-severity escalation. It runs in the alarm's own
	// goroutine, which recovers a panic, so a broken alert path never reaches
	// the landing.
	Escalate func(beadID, stage, message string)
	// Queued, when set, takes a ci stage past After whose run is still queued
	// for a runner: it is called with the bead, the runner label and the
	// stage's start, then again each time the delay the run's status gave has
	// passed, until the stage ends. No evidence file or escalation is filed
	// while the run is queued. Nil escalates every slow ci stage.
	Queued func(beadID, runner string, since time.Time)
	// Unqueued, when set, is called once for a stage Queued was called for,
	// when that stage ends or goes on to escalate. It runs outside the stage's
	// lock, so it may make a network call.
	Unqueued func(beadID string)
	// EvidenceDir is the directory a landing's evidence file goes in; nil or
	// "" means no file.
	EvidenceDir func(ctx context.Context, dir string) string
	// Clock times the stage; nil means the real clock.
	Clock clockwork.Clock

	// run answers the evidence commands (ps, lsof); nil means execOutput.
	run diagRunner
}

// slowSnapshot is what the alarm saw of a stage's processes.
type slowSnapshot struct {
	PIDs []int
	// Text is the evidence file's body.
	Text string
}

// slowStage is the queue state of one watched stage. mu orders Queued against
// the watch's end and is held across Queued, so Queued must not make a network
// call.
type slowStage struct {
	mu            sync.Mutex
	ended, queued bool // queued: Queued was called and Unqueued is still owed
}

func (s *SlowAlarm) clock() clockwork.Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return clockwork.NewRealClock()
}

// slowRunReader is the optional CandidateRun read a Candidate may implement.
type slowRunReader interface {
	CandidateRun(ctx context.Context, sha string) (CandidateRun, error)
}

// watch arms the alarm for one stage of one landing; sha is the commit the
// stage gates, "" when it gates none. The returned context must run the stage,
// so the processes it starts are known; the returned func ends the watch and
// never waits on an alarm in flight.
func (s *SlowAlarm) watch(ctx context.Context, l *Lander, w Work, dir, stage, sha string) (context.Context, func()) {
	if s == nil || s.After <= 0 {
		return ctx, func() {}
	}
	pids := &pidTracker{}
	ctx = context.WithValue(ctx, pidTrackerKey{}, pids)
	waits := new(atomic.Pointer[statusWait])
	waits.Store(&statusWait{})
	ctx = context.WithValue(ctx, waitTrackerKey{}, waits)
	clk := s.clock()
	start := clk.Now()
	timer := clk.NewTimer(s.After)
	done := make(chan struct{})
	st := &slowStage{}
	go func() {
		select {
		case <-timer.Chan():
			s.raise(ctx, l, w, dir, stage, sha, start, pids.list(), done, st)
		case <-done:
		case <-ctx.Done():
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			timer.Stop()
			close(done)
			s.unqueue(st, w.BeadID, true)
		})
	}
}

// queue calls Queued unless the watch has ended. mu is held across the call,
// so the end func cannot return while Queued runs.
func (s *SlowAlarm) queue(st *slowStage, beadID, runner string, since time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.ended {
		return false
	}
	st.queued = true
	s.Queued(beadID, runner, since)
	return true
}

// unqueue calls Unqueued once if Queued was called for the stage. With end set
// it also marks the watch over, so no Queued call follows. mu is released
// before Unqueued runs.
func (s *SlowAlarm) unqueue(st *slowStage, beadID string, end bool) {
	st.mu.Lock()
	owed := st.queued
	st.queued, st.ended = false, st.ended || end
	st.mu.Unlock()
	if owed && s.Unqueued != nil {
		s.Unqueued(beadID)
	}
}

// askQueued asks the Lander's Candidate whether the run for sha is queued for
// a runner as of now, returning slowQueued's answer, the delay until the next
// look and the runner label. An empty sha, a Candidate without CandidateRun or
// a read error is not queued with no runner label.
func (s *SlowAlarm) askQueued(ctx context.Context, l *Lander, sha string, now time.Time) (queued bool, delay time.Duration, runner string) {
	if sha == "" {
		return false, 0, ""
	}
	reader, ok := l.Candidate.(slowRunReader)
	if !ok {
		return false, 0, ""
	}
	run, err := reader.CandidateRun(ctx, sha)
	queued, delay = slowQueued(run, err, s.After, now)
	if err == nil {
		runner = run.Runner
	}
	return queued, delay, runner
}

// awaitLook waits delay on the clock for the next look at a queued stage. It
// reports false, with no look due, when done closes or ctx ends first; a stage
// that ends as the look comes due is not asked about.
func (s *SlowAlarm) awaitLook(ctx context.Context, done <-chan struct{}, delay time.Duration) bool {
	timer := s.clock().NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.Chan():
	case <-done:
	case <-ctx.Done():
	}
	select {
	case <-done:
		return false
	case <-ctx.Done():
		return false
	default:
		return true
	}
}

// raise files the alarm for a stage of w that started at start. sha is the
// commit the stage gates, read only for the queued check on the ci stage. A
// queued ci stage is looked at again after each delay until done closes or ctx
// ends, and files nothing while it is queued. st carries the stage's queue
// state to Unqueued, which an escalation calls before it files.
func (s *SlowAlarm) raise(ctx context.Context, l *Lander, w Work, dir, stage, sha string, start time.Time, roots []int, done <-chan struct{}, st *slowStage) {
	elapsed := s.clock().Since(start).Round(time.Second)
	l.logf("%s: SLOW %s %s", w.BeadID, stage, elapsed)
	defer func() {
		if r := recover(); r != nil {
			l.logf("%s: slow-landing alarm panicked: %v", w.BeadID, r)
		}
	}()
	if stage == StageCI && s.Queued != nil {
		for {
			queued, delay, runner := s.askQueued(ctx, l, sha, s.clock().Now())
			if !queued {
				break
			}
			if !s.queue(st, w.BeadID, runner, start) || !s.awaitLook(ctx, done, delay) {
				return
			}
		}
	}
	// Detached from the landing: the evidence of a stage that just ended is
	// still worth the few seconds, and the budget caps them.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), slowCaptureBudget)
	defer cancel()
	run := s.run
	if run == nil {
		run = execOutput
	}
	snap := snapshotProcesses(cctx, roots, run)
	path, werr := s.writeEvidence(ctx, dir, stage, w, elapsed, snap)
	s.unqueue(st, w.BeadID, false)
	if s.Escalate == nil {
		return
	}
	s.Escalate(w.BeadID, stage, slowMessage(w, stage, elapsed, s.After, snap.PIDs, roots, statusWaitOf(ctx), path, werr))
}

func (s *SlowAlarm) writeEvidence(ctx context.Context, dir, stage string, w Work, elapsed time.Duration, snap slowSnapshot) (string, error) {
	if s.EvidenceDir == nil {
		return "", nil
	}
	evDir := s.EvidenceDir(ctx, dir)
	if evDir == "" {
		return "", nil
	}
	if err := os.MkdirAll(evDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(evDir, "slow-"+stage+".txt")
	body := fmt.Sprintf("landing %s (%s @ %s): %s running %s, alarm after %s\n\n%s", w.BeadID, w.Branch, w.Head, stage, elapsed, s.After, snap.Text)
	return path, os.WriteFile(path, []byte(body), 0o600)
}

func slowMessage(w Work, stage string, elapsed, after time.Duration, tree, roots []int, wait statusWait, evidence string, evidenceErr error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Landing of %s (%s @ %s) is slow: its %s stage has run %s, past alarm_after %s. Nothing was killed; the stage deadlines decide that.",
		w.BeadID, w.Branch, w.Head, stage, elapsed, after)
	if len(tree) == 0 {
		tree = roots
	}
	if len(tree) == 0 {
		switch {
		case wait != (statusWait{}):
			fmt.Fprintf(&b, " No child process is running: waiting on the Forgejo status %s on %s", wait.Context, wait.SHA)
			if wait.Link != "" {
				fmt.Fprintf(&b, " (%s)", wait.Link)
			}
			b.WriteString(".")
		default:
			b.WriteString(" No child process is running (waiting on the container slot or a lint lock).")
		}
	} else {
		shown := tree
		if len(shown) > maxSlowPIDs {
			shown = shown[:maxSlowPIDs]
		}
		fmt.Fprintf(&b, " Child pids: %s", joinInts(shown))
		if extra := len(tree) - len(shown); extra > 0 {
			fmt.Fprintf(&b, " (+%d more)", extra)
		}
		b.WriteString(".")
	}
	switch {
	case evidenceErr != nil:
		fmt.Fprintf(&b, " Evidence file not written: %v.", evidenceErr)
	case evidence != "":
		fmt.Fprintf(&b, " Process tree and TCP peers: %s.", evidence)
	}
	return b.String()
}

func joinInts(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, " ")
}

// statusWait is the Forgejo status a stage waits on: context, short sha, run link.
type statusWait struct{ Context, SHA, Link string }

type waitTrackerKey struct{}

// recordStatusWait records wait on the stage ctx belongs to; the zero wait
// clears it. A stage with no tracker (one the slow alarm does not watch)
// records nothing.
func recordStatusWait(ctx context.Context, wait statusWait) {
	if t, ok := ctx.Value(waitTrackerKey{}).(*atomic.Pointer[statusWait]); ok {
		t.Store(&wait)
	}
}

// statusWaitOf returns the status wait recorded on ctx's stage, zero when none.
func statusWaitOf(ctx context.Context) statusWait {
	t, _ := ctx.Value(waitTrackerKey{}).(*atomic.Pointer[statusWait])
	if t == nil {
		return statusWait{}
	}
	return *t.Load()
}

// pidTracker holds the pids of the processes a stage is running now.
type pidTracker struct {
	mu   sync.Mutex
	pids map[int]struct{}
}

type pidTrackerKey struct{}

// trackPID records pid on the stage ctx belongs to, if the alarm watches it,
// and returns the func that forgets it.
func trackPID(ctx context.Context, pid int) func() {
	t, _ := ctx.Value(pidTrackerKey{}).(*pidTracker)
	if t == nil {
		return func() {}
	}
	t.mu.Lock()
	if t.pids == nil {
		t.pids = map[int]struct{}{}
	}
	t.pids[pid] = struct{}{}
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		delete(t.pids, pid)
		t.mu.Unlock()
	}
}

func (t *pidTracker) list() []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]int, 0, len(t.pids))
	for p := range t.pids {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// procRow is one line of ps output.
type procRow struct {
	pid, ppid, pgid int
	line            string
}

// snapshotProcesses captures the process tree under roots (pid, state, cpu,
// command) and the TCP connections those processes hold. Each external command
// is bounded by ctx; a failure is written into the text, never returned, so
// the alarm still goes out.
func snapshotProcesses(ctx context.Context, roots []int, run diagRunner) slowSnapshot {
	var text strings.Builder
	var pids []int
	text.WriteString("== process tree (pid ppid pgid stat %cpu elapsed command)\n")
	if len(roots) == 0 {
		text.WriteString("no child process was running\n")
		return slowSnapshot{Text: text.String()}
	}
	out, err := run(ctx, "ps", "-axo", "pid=,ppid=,pgid=,stat=,pcpu=,etime=,command=")
	if err != nil {
		fmt.Fprintf(&text, "ps failed: %v\n", err)
	} else {
		for _, r := range descendants(parsePS(out), roots) {
			pids = append(pids, r.pid)
			text.WriteString(r.line + "\n")
		}
		if len(pids) == 0 {
			text.WriteString("the stage's processes had exited by the time of the capture\n")
		}
	}
	text.WriteString("\n== open TCP peers (lsof -nP -a -iTCP -p <pids>)\n")
	if len(pids) == 0 {
		text.WriteString("no live process to inspect\n")
		return slowSnapshot{PIDs: pids, Text: text.String()}
	}
	lsof, err := run(ctx, "lsof", "-nP", "-a", "-iTCP", "-p", joinCSV(pids))
	var exit *exec.ExitError
	switch {
	case err == nil || strings.TrimSpace(lsof) != "":
		text.WriteString(lsof)
	case errors.As(err, &exit):
		// lsof exits 1 when nothing matches.
		text.WriteString("none\n")
	default:
		fmt.Fprintf(&text, "lsof failed: %v\n", err)
	}
	return slowSnapshot{PIDs: pids, Text: text.String()}
}

func joinCSV(ns []int) string {
	return strings.ReplaceAll(joinInts(ns), " ", ",")
}

// diagRunner runs an evidence command and returns its stdout; tests answer it
// with canned output.
type diagRunner func(ctx context.Context, name string, args ...string) (string, error)

// execOutput runs name and returns its stdout. ctx's deadline kills it.
func execOutput(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed diagnostic commands
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return out.String(), err
}

// parsePS reads `ps -axo pid=,ppid=,pgid=,...` output.
func parsePS(out string) []procRow {
	var rows []procRow
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 7 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		pgid, e3 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		rows = append(rows, procRow{pid: pid, ppid: ppid, pgid: pgid, line: strings.TrimSpace(line)})
	}
	return rows
}

// descendants returns the rows of roots and everything under them, in pid
// order. A row also counts when it shares a root's process group: the gate
// starts each step in its own group, which a child that reparents stays in.
func descendants(rows []procRow, roots []int) []procRow {
	in := map[int]bool{}
	groups := map[int]bool{}
	for _, r := range roots {
		in[r] = true
		groups[r] = true
	}
	for changed := true; changed; {
		changed = false
		for _, r := range rows {
			if in[r.pid] {
				continue
			}
			if in[r.ppid] || groups[r.pgid] {
				in[r.pid] = true
				changed = true
			}
		}
	}
	var out []procRow
	for _, r := range rows {
		if in[r.pid] {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b procRow) int { return a.pid - b.pid })
	return out
}
