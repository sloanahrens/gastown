package bdgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/doltcred"
)

const (
	// maxPumpGraces bounds how many further grace periods the drain waits for a
	// pump that is not inside a client write before it stops waiting.
	maxPumpGraces = 5
	// MaxStdinBytes caps one call's stdin body: the design's 1 MiB, sized by
	// the largest user, a bead body sent with --body-file=-.
	MaxStdinBytes = 1 << 20

	// DefaultMaxConcurrent caps bd processes running at once: 8, below the about
	// 12 simultaneous new connections the path from the gateway's VM to the host's
	// Dolt admits, since each bd process opens its own (gt-w0iqhu).
	DefaultMaxConcurrent = 8

	// DefaultTimeout bounds a call whose head names no timeout_ms. The design's
	// class maximums (reads 30 s, writes 60 s, list and ready 120 s) are applied
	// by the server that knows the token class (G6) before Exec; this is the
	// shortest of them, so a head that leaves timeout_ms out still cannot run
	// without a bound.
	DefaultTimeout = 30 * time.Second

	// DefaultKillGrace bounds how long Exec waits for bd's process to end after
	// the deadline's kill. A process still running past it is reported as
	// ErrKillFailed and reaped by a goroutine, so a bd that ignores the kill
	// cannot hold Exec and its concurrency slot past the deadline.
	DefaultKillGrace = 2 * time.Second

	// DefaultSlotWait is the wait for a concurrency slot that the options name
	// no SlotWait for. It stays under the 5 second bound of the metrics bd
	// reads (queueBdTimeout, reviewBdTimeout, configRigListTimeout), so a call
	// that finds every slot taken is refused by name before the caller's own
	// timeout cuts it off.
	DefaultSlotWait = 2 * time.Second

	// stderrHeadBytes bounds how much of bd's stderr a call keeps for its log
	// line. The first line is what names bd's failure; the cap lets a line that
	// is one long run of bytes stay bounded.
	stderrHeadBytes = 256
)

// The executor's named refusals. A caller matches these rather than message
// text; the HTTP layer maps them to its statuses (G6).
var (
	ErrUnconfigured        = errors.New("bdgateway: executor is not configured")
	ErrBadRig              = errors.New("bdgateway: rig does not name one workspace")
	ErrCwdOutsideWorkspace = errors.New("bdgateway: cwd is outside the workspace")
	ErrNoWorkspace         = errors.New("bdgateway: the workspace is not present")
	ErrStdinTooLarge       = errors.New("bdgateway: stdin is over the cap")
	ErrEnvNotAllowed       = errors.New("bdgateway: env holds a variable the gateway does not accept")
	ErrTooManyCalls        = errors.New("bdgateway: the concurrency cap is full")
	ErrBadTimeout          = errors.New("bdgateway: timeout_ms is not a duration the gateway can run")
	ErrTimeout             = errors.New("bdgateway: bd did not finish before the timeout")
	ErrKillFailed          = errors.New("bdgateway: bd was still running after the kill")
	ErrSignaled            = errors.New("bdgateway: bd was killed by a signal")
	ErrClientGone          = errors.New("bdgateway: the client is gone")
)

// The refusal codes an error frame carries. An exit frame always follows one.
const (
	CodeTimeout     = "timeout"
	CodeCanceled    = "canceled"
	CodeStartFailed = "bd-start"
	CodeWaitFailed  = "bd-wait"
	CodeSignaled    = "bd-signaled"
)

// The messages an ending that has an internal cause carries to the caller. They
// name the failure and nothing of the cause: a process error can hold a path, an
// errno or a command line. The cause stays in the error Exec returns, which the
// server logs on the operator's side.
const (
	messageStartFailed = "the gateway could not start bd"
	messageWaitFailed  = "the gateway could not read how bd ended"
)

// Options is the executor's fixed configuration. Everything the caller may not
// set, including bd's binary and the computed half of its environment, lives
// here rather than in the request head.
type Options struct {
	// Binary is the bd program to run. Injected so a test runs a stand-in.
	Binary string
	// WorkspaceRoot is the gateway's workspace tree, /ws in the container. It
	// must be an absolute path: a relative one would resolve against the
	// process's own directory, which is not the workspace.
	WorkspaceRoot string
	// Home and Path are the child's HOME and PATH. The caller cannot set them.
	Home string
	Path string
	// DoltHost and DoltPort name the Dolt endpoint the workspace's metadata
	// resolves to; the caller cannot point bd at another database.
	DoltHost string
	DoltPort string
	// TrackerURL and TrackerTokenFile are the gateway's tracker credential,
	// never the caller's. Either may be empty when the town runs no tracker.
	TrackerURL       string
	TrackerTokenFile string
	// TrackerHTTPHost is the plain-http host bd may reach; empty passes none.
	TrackerHTTPHost string
	// DoltCredentialFile is the file bd's Dolt user and password are read
	// from; empty means no credential. It is read on every call, so a rotated
	// credential reaches the next call without a restart.
	DoltCredentialFile string
	// DoltSQLCredentialFile is the file the sql verb's Dolt user and password
	// are read from, a read-only account; empty means sql runs on
	// DoltCredentialFile. It is read on every sql call, as DoltCredentialFile is.
	DoltSQLCredentialFile string
	// RequireDoltSQLCredential refuses a sql call while DoltSQLCredentialFile is
	// empty, so sql never runs on the general credential.
	RequireDoltSQLCredential bool
	// MaxConcurrent caps bd processes running at once; 0 means
	// DefaultMaxConcurrent.
	MaxConcurrent int
	// ChildMemoryLimit is each bd child's GOMEMLIMIT in bytes; 0 sets none.
	ChildMemoryLimit int64
	// DefaultTimeout applies when the head's timeout_ms is 0; 0 means
	// DefaultTimeout.
	DefaultTimeout time.Duration
	// KillGrace bounds the wait for bd's process after the deadline's kill; 0
	// means DefaultKillGrace.
	KillGrace time.Duration
	// SlotWait is how long a call waits for a concurrency slot; 0 means
	// DefaultSlotWait.
	SlotWait time.Duration
	// runner starts one process. Unexported so only this package's tests can
	// put a fake behind it.
	runner processRunner
	// after starts a timer: the channel fires once after d, and the func stops
	// it and returns time.Timer.Stop's result. Unexported so only this package's
	// tests can put a fake behind it; nil means a time.NewTimer wrapper.
	after func(d time.Duration) (<-chan time.Time, func() bool)
}

// Executor runs one allowed bd call inside the gateway's workspace tree. The
// policy, authentication and call log decide whether a call reaches Exec
// (G2-G4); Exec maps the call to the workspace and runs it.
type Executor struct {
	binary             string
	workspaceRoot      string
	home               string
	searchPath         string
	doltHost           string
	doltPort           string
	trackerURL         string
	trackerToken       string
	trackerHTTPHost    string
	doltCredentialFile string
	// doltSQLCredentialFile and requireDoltSQLCredential are the sql verb's
	// credential, as Options names them.
	doltSQLCredentialFile    string
	requireDoltSQLCredential bool
	childMemoryLimit         int64
	defaultTimeout           time.Duration
	killGrace                time.Duration
	slotWait                 time.Duration
	slots                    chan struct{}
	// capRefusals, peakInFlight and windowPeak are atomics rather than a lock:
	// the stats route reads them while calls run, and the refusal path must not
	// take a lock per call the cap turns away. peakInFlight is the peak since
	// start; windowPeak is the peak since TakeWindowStats last read it.
	// childPeakKB, childSumKB, childCalls: the window TakeChildMemStats resets.
	capRefusals  atomic.Uint64
	peakInFlight atomic.Uint64
	windowPeak   atomic.Uint64
	childPeakKB  atomic.Uint64
	childSumKB   atomic.Uint64
	childCalls   atomic.Uint64
	runner       processRunner
	after        func(d time.Duration) (<-chan time.Time, func() bool)
	// windowMu guards closed, so the stats route reads the window last closed
	// with the sequence number that goes with it.
	windowMu sync.Mutex
	closed   closedWindow
}

// New builds an executor. A field bd cannot run without is refused by name
// rather than defaulted, since a default the operator did not set is a
// workspace or a database the caller never asked for.
func New(opts Options) (*Executor, error) {
	root := filepath.Clean(opts.WorkspaceRoot)
	if opts.Binary == "" {
		return nil, fmt.Errorf("%w: no bd binary", ErrUnconfigured)
	}
	if opts.WorkspaceRoot == "" || !filepath.IsAbs(root) {
		return nil, fmt.Errorf("%w: workspace root %q must be an absolute path", ErrUnconfigured, opts.WorkspaceRoot)
	}
	for _, f := range []struct{ name, value string }{
		{"HOME", opts.Home},
		{"PATH", opts.Path},
		{"Dolt host", opts.DoltHost},
		{"Dolt port", opts.DoltPort},
	} {
		if f.value == "" {
			return nil, fmt.Errorf("%w: %s is empty", ErrUnconfigured, f.name)
		}
	}
	if opts.MaxConcurrent < 0 {
		return nil, fmt.Errorf("%w: MaxConcurrent %d is negative", ErrUnconfigured, opts.MaxConcurrent)
	}
	if opts.ChildMemoryLimit < 0 {
		return nil, fmt.Errorf("%w: ChildMemoryLimit %d is negative", ErrUnconfigured, opts.ChildMemoryLimit)
	}
	if opts.DefaultTimeout < 0 {
		return nil, fmt.Errorf("%w: DefaultTimeout %s is negative", ErrUnconfigured, opts.DefaultTimeout)
	}
	if opts.KillGrace < 0 {
		return nil, fmt.Errorf("%w: KillGrace %s is negative", ErrUnconfigured, opts.KillGrace)
	}
	if opts.SlotWait < 0 {
		return nil, fmt.Errorf("%w: SlotWait %s is negative", ErrUnconfigured, opts.SlotWait)
	}
	max := opts.MaxConcurrent
	if max == 0 {
		max = DefaultMaxConcurrent
	}
	limit := opts.DefaultTimeout
	if limit == 0 {
		limit = DefaultTimeout
	}
	grace := opts.KillGrace
	if grace == 0 {
		grace = DefaultKillGrace
	}
	wait := opts.SlotWait
	if wait == 0 {
		wait = DefaultSlotWait
	}
	runner := opts.runner
	if runner == nil {
		runner = realRunner{}
	}
	after := opts.after
	if after == nil {
		after = newTimer
	}
	return &Executor{
		binary:                   opts.Binary,
		workspaceRoot:            root,
		home:                     opts.Home,
		searchPath:               opts.Path,
		doltHost:                 opts.DoltHost,
		doltPort:                 opts.DoltPort,
		trackerURL:               opts.TrackerURL,
		trackerToken:             opts.TrackerTokenFile,
		trackerHTTPHost:          opts.TrackerHTTPHost,
		doltCredentialFile:       opts.DoltCredentialFile,
		doltSQLCredentialFile:    opts.DoltSQLCredentialFile,
		requireDoltSQLCredential: opts.RequireDoltSQLCredential,
		childMemoryLimit:         opts.ChildMemoryLimit,
		defaultTimeout:           limit,
		killGrace:                grace,
		slotWait:                 wait,
		slots:                    make(chan struct{}, max),
		runner:                   runner,
		after:                    after,
	}, nil
}

// newTimer is the default timer seam: a timer that fires once after d, and its
// Stop, which reports whether it stopped a live timer.
func newTimer(d time.Duration) (<-chan time.Time, func() bool) {
	t := time.NewTimer(d)
	return t.C, t.Stop
}

// CapSnapshot is the executor's concurrency-cap counters, which GET /v1/stats
// serves beside the call log's.
type CapSnapshot struct {
	// TooManyCalls is how many calls were refused because every slot was taken.
	TooManyCalls uint64 `json:"too_many_calls"`
	// InFlight is how many calls hold a slot now.
	InFlight uint64 `json:"in_flight"`
	// PeakInFlight is the most calls that held a slot at once since start.
	PeakInFlight uint64 `json:"peak_in_flight"`
	// WindowSeq counts the windows TakeWindowStats has closed; WindowPeak is the
	// peak of the last one. Capacity is the slots the executor admits at once.
	WindowSeq  uint64 `json:"window_seq"`
	WindowPeak uint64 `json:"window_peak"`
	Capacity   uint64 `json:"capacity"`
}

// closedWindow is the window TakeWindowStats closed last.
type closedWindow struct {
	seq  uint64
	peak uint64
}

// CapStats returns a snapshot of the concurrency-cap counters. A zero-value
// executor answers zeros, since it holds no slots to read. It resets nothing.
func (e *Executor) CapStats() CapSnapshot {
	if e == nil || e.slots == nil {
		return CapSnapshot{}
	}
	e.windowMu.Lock()
	defer e.windowMu.Unlock()
	return CapSnapshot{
		TooManyCalls: e.capRefusals.Load(),
		InFlight:     uint64(len(e.slots)),
		PeakInFlight: e.peakInFlight.Load(),
		WindowSeq:    e.closed.seq,
		WindowPeak:   e.closed.peak,
		Capacity:     uint64(cap(e.slots)),
	}
}

// TakeWindowStats returns the concurrency-cap reading for the window since the
// last call and starts a new one. peak is the most calls that held a slot at
// once in that window, inFlight the calls holding one now, capacity the slots
// the executor admits at once, and refused how many calls the cap has turned
// away since start. A call in flight now starts in the next window too, since it
// is still running; a zero-value executor answers zeros, since it holds no slots
// to read. The window it closes is kept for CapStats.
func (e *Executor) TakeWindowStats() (peak, inFlight, capacity, refused uint64) {
	if e == nil || e.slots == nil {
		return 0, 0, 0, 0
	}
	inFlight = uint64(len(e.slots))
	e.windowMu.Lock()
	defer e.windowMu.Unlock()
	peak = e.windowPeak.Swap(inFlight)
	e.closed = closedWindow{seq: e.closed.seq + 1, peak: peak}
	return peak, inFlight, uint64(cap(e.slots)), e.capRefusals.Load()
}

// TakeChildMemStats returns the bd children's peak memory since the last call
// and resets the window: peakKB is the largest MaxRSSKB, sumKB the sum of the
// peaks and calls how many children reported one (a child with no reading
// counts in none of the three); sumKB is not a concurrent total.
func (e *Executor) TakeChildMemStats() (peakKB, sumKB, calls uint64) {
	if e == nil || e.slots == nil {
		return 0, 0, 0
	}
	return e.childPeakKB.Swap(0), e.childSumKB.Swap(0), e.childCalls.Swap(0)
}

// recordInFlight raises the peaks to the number of calls holding a slot now. It
// runs at admission, when len(slots) counts the call just admitted, so a peak is
// the highest number in flight at once rather than the number admitted.
func (e *Executor) recordInFlight() {
	n := uint64(len(e.slots))
	raisePeak(&e.peakInFlight, n)
	raisePeak(&e.windowPeak, n)
}

// raisePeak raises a peak counter to n, and leaves it alone when it already
// holds n or more.
func raisePeak(peak *atomic.Uint64, n uint64) {
	for {
		old := peak.Load()
		if n <= old || peak.CompareAndSwap(old, n) {
			return
		}
	}
}

// acquireSlot takes a concurrency slot for one call. A taken slot records the
// in-flight peak and returns the release that frees it. A free slot is taken at
// once. A full executor waits for one to free, up to slotWait on the timer the
// after seam starts, and a wait that ends unanswered counts one refusal and
// returns ErrTooManyCalls with no release. A context that ends during the wait
// returns ErrClientGone and counts nothing. Every return stops the timer.
func (e *Executor) acquireSlot(ctx context.Context) (release func(), err error) {
	select {
	case e.slots <- struct{}{}:
		return e.slotHeld(), nil
	default:
	}
	expired, stop := e.after(e.slotWait)
	defer stop()
	select {
	case e.slots <- struct{}{}:
		return e.slotHeld(), nil
	case <-expired:
		e.capRefusals.Add(1)
		return nil, ErrTooManyCalls
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %v", ErrClientGone, ctx.Err())
	}
}

// slotHeld records a taken slot in the in-flight peak and returns its release.
func (e *Executor) slotHeld() func() {
	e.recordInFlight()
	return func() { <-e.slots }
}

// Exec runs one bd call: it maps the head to the workspace, builds bd's
// environment, streams stdin up to the cap, frames bd's output and exit status
// on frames, and kills the whole process group when the call times out or the
// client goes away. A refusal before the process starts returns a named error
// and writes no frames; the HTTP layer answers those before the stream begins.
// A start that fails is the one exception: the stream has begun by then, so it
// writes the error frame and the exit frame the design pairs with it.
//
// Once the deadline or a client departure fires, that ending is the call's
// answer whatever status bd later reports, and a bd still running after the
// kill's grace is ErrKillFailed rather than a wait with no bound.
func (e *Executor) Exec(ctx context.Context, req Request, stdin io.Reader, frames io.Writer) error {
	if e == nil || e.slots == nil || frames == nil {
		return ErrUnconfigured
	}
	// cpuMS is this call's CPU reading: the bd child's user plus system time,
	// set once its wait returns. A sink gets the result on every ending,
	// including a refusal that started no child, where it stays nil.
	var cpuMS *int64
	var maxRSSKB *int64
	var stdoutBytes *int64
	if sink, ok := frames.(ExecResultSink); ok {
		defer func() { sink.SetExecResult(ExecResult{CPUMS: cpuMS, MaxRSSKB: maxRSSKB, StdoutBytes: stdoutBytes}) }()
	}
	body, err := readStdin(stdin)
	if err != nil {
		return err
	}
	dir, beadsDir, err := e.workspace(req.Rig, req.Cwd)
	if err != nil {
		return err
	}
	sqlVerb := sqlCall(req.Argv)
	env, err := e.buildEnv(beadsDir, req.Env, sqlVerb)
	if err != nil {
		return err
	}
	limit, err := e.timeout(req.TimeoutMS)
	if err != nil {
		return err
	}
	// A request the client has already ended starts no process: the kill below
	// would be its only effect, and the caller learns the same refusal without
	// the spawn.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrClientGone, err)
	}
	release, err := e.acquireSlot(ctx)
	if err != nil {
		return err
	}
	defer release()

	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	// fw is the one writer of this call's stream: the pumps and the ending frames
	// all go through its lock, so a pump still alive when the call ends can never
	// interleave its frames with the ending's.
	fw := &frameWriter{w: frames}
	// Once Exec returns the call's stream is closed to its pumps: a pump the drain
	// gave up on, or one that outlived the call, writes nothing after the ending
	// frames. The defer runs after the ending is written.
	defer fw.discard.Store(true)
	proc, err := e.runner.Start(e.binary, startArgv(req.Argv, sqlVerb), env, dir)
	if err != nil {
		writeEnding(fw, CodeStartFailed, ExitRefused, messageStartFailed)
		return fmt.Errorf("bdgateway: starting bd: %w", err)
	}
	// A sink that keeps the start of bd's stderr gets it on every ending,
	// including one the gateway caused, so a failed call's log line can name
	// bd's own error. The defer reads the head under its lock, which a pump the
	// drain gave up on may still be writing.
	if sink, ok := frames.(StderrHeadSink); ok {
		defer func() { sink.SetStderrHead(fw.stderr.text()) }()
	}

	// out is the one record of how this call ends. The watcher writes the
	// ending before it kills, so a status bd reports afterwards can never be
	// read as its own answer: the call the gateway ended is that ending.
	out := &callOutcome{}
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-runCtx.Done():
		case <-stopWatch:
			// The wait finished first, but the deadline or a cancel may already
			// have fired while it ran; the record says so before Exec reads it.
			if runCtx.Err() == nil {
				return
			}
		}
		out.setEnding(callEndingOf(ctx, runCtx))
		err := proc.Kill()
		switch {
		case err == nil:
			out.killedBy(nil)
		case errors.Is(err, os.ErrProcessDone):
			// bd had already ended on its own, so no signal of ours reached it.
		default:
			out.killedBy(err)
		}
	}()

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		// Errors here are bd's answer, not the request's failure: a write fails
		// when bd closed stdin or exited before reading the body, and Wait
		// reports the exit; the call's deadline still bounds a close that
		// leaves bd waiting for an EOF it never sees.
		if len(body) > 0 {
			_, _ = proc.Stdin().Write(body)
		}
		_ = proc.Stdin().Close()
	}()

	pumpErrs := make(chan error, 2)
	go func() { pumpErrs <- fw.copy(proc.Stdout(), FrameStdout) }()
	go func() { pumpErrs <- fw.copy(proc.Stderr(), FrameStderr) }()

	// A pump that cannot write is the client gone; cancel so the watcher kills
	// bd and the other pump's read ends rather than the call hanging.
	var writeErr, readErr error
	record := func(err error) {
		switch {
		case err == nil:
		case errors.Is(err, errFrameWrite):
			if writeErr == nil {
				writeErr = err
				cancel()
			}
		default:
			if readErr == nil {
				readErr = err
				cancel()
			}
		}
	}
	// The pumps are waited for, but not past the call's own end: a process that
	// outlived bd's group still holding bd's pipes would keep a read blocked
	// after the kill, so the ends this side owns are closed and the reads end.
	// The errors those closes cause are the close's, not bd's, so they are not
	// read as bd failing.
	pumpsEnded := true
	for pending := 2; pending > 0; {
		select {
		case err := <-pumpErrs:
			pending--
			record(err)
		case <-runCtx.Done():
			_ = proc.Stdin().Close()
			proc.CloseOutputs()
			// Closing bd's ends frees a pump that is reading, but not one that
			// is writing to a client that stopped reading its stream, so the
			// wait for the pumps has the same bound as the wait for bd. A pump
			// still writing after it is the client's: it ends when its write
			// returns (pumpErrs has room for both), the call is recorded as a
			// failed write, and nothing more is written to that client.
			grace := time.NewTimer(e.killGrace)
			// A pump that missed one grace is not yet a stalled client: under load
			// it may only be slow to be scheduled. The client is declared stalled
			// when a pump is still inside a write to it at two graces in a row; a
			// pump that is not writing is waited for again, up to maxPumpGraces.
			inWriteBefore, idleGraces := false, 0
			for pending > 0 {
				select {
				case err := <-pumpErrs:
					pending--
					if !errors.Is(err, os.ErrClosed) {
						record(err)
					}
				case <-grace.C:
					switch {
					case fw.writesInProgress() > 0 && inWriteBefore:
						record(fmt.Errorf("%w: the client stopped reading its stream, %d pump(s) still writing %s after the call ended", errFrameWrite, pending, e.killGrace))
						fw.discard.Store(true) // the lock is held by the blocked write, so stop writing without it
						pumpsEnded = false
						pending = 0
					case fw.writesInProgress() > 0:
						inWriteBefore = true
						grace.Reset(e.killGrace)
					case idleGraces >= maxPumpGraces:
						record(fmt.Errorf("bdgateway: %d stream pump(s) did not end within %d grace periods of the call's end", pending, maxPumpGraces))
						pumpsEnded = false
						// A pump given up on here was not in a write at the last grace, but
						// it may write once it is scheduled. Its writes are dropped; the
						// ending frames are still written.
						fw.closePumps()
						pending = 0
					default:
						inWriteBefore = false
						idleGraces++
						grace.Reset(e.killGrace)
					}
				}
			}
			grace.Stop()
		}
	}
	if pumpsEnded {
		n := fw.stdoutBytes.Load()
		stdoutBytes = &n
	}
	// The stdin write is bounded the same way: closing our end ends it even
	// when the child's reader is a process the group kill missed.
	select {
	case <-stdinDone:
	case <-runCtx.Done():
		_ = proc.Stdin().Close()
		<-stdinDone
	}

	// bd's own end is waited for, but not past the deadline's kill grace: a
	// process that survived the kill would otherwise hold Exec, and the slot it
	// took, for as long as it ran.
	waitCh := make(chan waitResult, 1)
	go func() {
		status, err := proc.Wait()
		w := waitResult{status: status, err: err}
		if cpu, ok := proc.CPUTime(); ok {
			ms := cpu.Milliseconds()
			w.cpuMS = &ms
		}
		if kb, ok := proc.MaxRSSKB(); ok {
			w.maxRSSKB = &kb
			raisePeak(&e.childPeakKB, uint64(kb))
			e.childSumKB.Add(uint64(kb))
			e.childCalls.Add(1)
		}
		waitCh <- w
	}()
	select {
	case w := <-waitCh:
		out.waitedAs(w.status, w.err)
		cpuMS = w.cpuMS
		maxRSSKB = w.maxRSSKB
	case <-runCtx.Done():
		// The call's end fired while the wait was running. Both pumps have
		// ended by here, so what is left to bound is bd's own end.
		grace := time.NewTimer(e.killGrace)
		defer grace.Stop()
		select {
		case w := <-waitCh:
			out.waitedAs(w.status, w.err)
			cpuMS = w.cpuMS
			maxRSSKB = w.maxRSSKB
		case <-grace.C:
			// bd is still running: the wait goroutine reaps it when it ends.
		}
	}
	close(stopWatch)
	<-watchDone

	end, killErr, killed, waited, status, waitErr := out.state()
	if !waited {
		return e.killFailed(fw, proc, end, killErr, killed, limit)
	}
	switch end {
	case deadlineEnding:
		// The deadline ended this call, so its status is not bd's answer: a
		// call killed at its deadline is never a success.
		writeEnding(fw, CodeTimeout, 124, fmt.Sprintf("bd did not finish within %s", limit))
		return withKillErr(fmt.Errorf("%w: %s", ErrTimeout, limit), killErr)
	case canceledEnding:
		switch {
		case readErr != nil:
			// A read the gateway could not make is its failure, even though the
			// cancel it caused is what ended the wait.
			writeEnding(fw, CodeWaitFailed, ExitRefused, messageWaitFailed)
			return withKillErr(fmt.Errorf("bdgateway: reading bd's output: %w", readErr), killErr)
		case ctx.Err() != nil:
			writeEnding(fw, CodeCanceled, 124, "the request ended before bd did")
			return withKillErr(fmt.Errorf("%w: %v", ErrClientGone, ctx.Err()), killErr)
		}
		// The gateway stopped the call because the client's stream could not be
		// written.
		writeEnding(fw, CodeCanceled, 124, "the client's stream could not be written")
		return withKillErr(fmt.Errorf("%w: %v", ErrClientGone, writeErr), killErr)
	}
	switch {
	case waitErr != nil:
		writeEnding(fw, CodeWaitFailed, ExitRefused, messageWaitFailed)
		return withKillErr(fmt.Errorf("bdgateway: waiting for bd: %w", waitErr), killErr)
	case status < 0:
		writeEnding(fw, CodeSignaled, ExitRefused, "bd was killed by a signal")
		return withKillErr(ErrSignaled, killErr)
	}
	// bd exited with a status of its own, which is the answer when no ending
	// fired: the gateway did not stop this call.
	if err := fw.exit(status); err != nil {
		return fmt.Errorf("%w: writing the exit frame: %v", ErrClientGone, err)
	}
	return nil
}

// waitResult is what one Wait reported, handed from its goroutine to Exec.
type waitResult struct {
	status int
	err    error
	// cpuMS is the CPU time the child used, in milliseconds, read after Wait
	// returned; nil when the process state had no reading.
	cpuMS    *int64
	maxRSSKB *int64 // the child's peak resident memory in kilobytes, read after Wait; nil with no reading
}

// ExecResult is what Exec reports about the bd child one call started.
type ExecResult struct {
	// CPUMS is the CPU time bd's child used, user plus system in milliseconds,
	// read from its process state after Wait; nil when the call started no
	// child or its wait ended with no reading.
	CPUMS    *int64
	MaxRSSKB *int64 // bd's child's peak resident memory in kilobytes, read after Wait; nil with no child or reading
	// StdoutBytes is bd's framed stdout bytes, read once both pumps ended; nil when no child started or a pump outlived the call.
	StdoutBytes *int64
}

// ExecResultSink is a frames writer that keeps the executor's result for the
// call, so the call log can tell a slow call from a starved one (gt-w7alwy).
// A runner that is not an Executor never calls SetExecResult, so its call
// records no result.
type ExecResultSink interface {
	// SetExecResult takes the call's result, once, when the call ends.
	SetExecResult(ExecResult)
}

// callEnding is how the gateway ended a call before bd did.
type callEnding int

const (
	noEnding callEnding = iota
	deadlineEnding
	canceledEnding
)

// callEndingOf names the ending a fired runCtx stands for. The call's own limit
// running out is the timeout; any other end is a cancel: the caller's context
// ending (its own deadline included, which is not this call's limit), or a pump
// that could not write.
func callEndingOf(caller, run context.Context) callEnding {
	if caller.Err() == nil && errors.Is(run.Err(), context.DeadlineExceeded) {
		return deadlineEnding
	}
	return canceledEnding
}

// callOutcome is one call's single record of how it ended. The ending is
// written before the kill, so the status bd reports afterwards cannot replace
// it, and Exec decides its error and frames from this record in one place.
type callOutcome struct {
	mu      sync.Mutex
	end     callEnding
	killed  bool
	killErr error
	waited  bool
	status  int
	waitErr error
}

func (o *callOutcome) setEnding(end callEnding) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.end = end
}

func (o *callOutcome) killedBy(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.killed = true
	o.killErr = err
}

func (o *callOutcome) waitedAs(status int, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.waited, o.status, o.waitErr = true, status, err
}

func (o *callOutcome) state() (end callEnding, killErr error, killed, waited bool, status int, waitErr error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.end, o.killErr, o.killed, o.waited, o.status, o.waitErr
}

// killFailed ends a call whose bd outlived the kill grace. The call returns at
// once with its named ending and ErrKillFailed, and the wait goroutine reaps bd
// when it ends, so a process that ignores the kill holds neither Exec nor the
// slot it took.
func (e *Executor) killFailed(fw *frameWriter, proc Process, end callEnding, killErr error, killed bool, limit time.Duration) error {
	named := fmt.Errorf("%w: %s", ErrTimeout, limit)
	code := CodeTimeout
	message := fmt.Sprintf("bd did not finish within %s and did not end after the kill", limit)
	if end == canceledEnding {
		named = fmt.Errorf("%w: the request ended before bd did", ErrClientGone)
		code = CodeCanceled
		message = "the request ended before bd did, and bd did not end after the kill"
	}
	failed := fmt.Errorf("%w: process %d did not end within %s of the kill", ErrKillFailed, proc.Pid(), e.killGrace)
	if !killed {
		failed = fmt.Errorf("%w: process %d never reported its end and the kill did not reach it", ErrKillFailed, proc.Pid())
	}
	if killErr != nil {
		failed = errors.Join(failed, fmt.Errorf("bdgateway: killing bd's process group: %w", killErr))
	}
	writeEnding(fw, code, 124, message)
	return errors.Join(named, failed)
}

// readStdin buffers the request body, one byte over the cap so a body past the
// cap is told apart from one exactly at it. Buffering is what lets the over-cap
// refusal happen before the process starts; 1 MiB is not worth streaming.
func readStdin(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(r, MaxStdinBytes+1))
	if err != nil {
		return nil, fmt.Errorf("bdgateway: reading stdin: %w", err)
	}
	if len(body) > MaxStdinBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrStdinTooLarge, MaxStdinBytes)
	}
	return body, nil
}

// timeout turns the head's timeout_ms into the limit this call runs under. A
// negative value and one whose milliseconds do not fit a Duration are refused,
// so an overflow cannot become a negative (unbounded) deadline.
func (e *Executor) timeout(ms int) (time.Duration, error) {
	if ms == 0 {
		return e.defaultTimeout, nil
	}
	if ms < 0 || int64(ms) > math.MaxInt64/int64(time.Millisecond) {
		return 0, fmt.Errorf("%w: %d", ErrBadTimeout, ms)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// workspace maps rig and cwd to the directory bd runs in and the BEADS_DIR it
// reads. An empty rig is the town's own workspace (.beads at the root); an
// empty cwd is the root. A rig is a local relative path of one or more
// non-empty elements: the daemon sends "om/mayor/rig" for the om rig's
// redirect target. Anything that is not such a path is refused before it
// reaches a filesystem call.
//
// The lexical checks are not enough on their own: a symbolic link inside the
// tree would carry bd, or the metadata it reads, out of the workspace even
// though every element is local. The gateway writes the workspace itself, so a
// link below its root is never its own, and each existing element below the
// root is refused if it is one.
//
// The workspace tree holds only the files the gateway wrote and the markers bd
// writes (bdRuntimeFileNames), so the caller's directory is created on first
// use: bd starts in the directory the caller named, not in the root. A
// read-only workspace volume therefore refuses every call from a directory it
// does not already hold.
func (e *Executor) workspace(rig, cwd string) (dir, beadsDir string, err error) {
	root := e.workspaceRoot
	beadsDir = filepath.Join(root, ".beads")
	if rig != "" {
		elements := strings.Split(rig, string(filepath.Separator))
		if rig == "." || !filepath.IsLocal(rig) {
			return "", "", fmt.Errorf("%w: %q is not a local relative path", ErrBadRig, rig)
		}
		for _, element := range elements {
			if element == "" {
				return "", "", fmt.Errorf("%w: %q has an empty path element", ErrBadRig, rig)
			}
		}
		beadsDir = filepath.Join(root, rig, ".beads")
		if len(elements) > 1 {
			// A multi-element rig's own directories are checked here, so a link
			// among them is named as a bad rig. Any other failure of this walk
			// is the beads walk below's to report: it checks the same elements
			// and calls them a workspace that is not present, which is what a
			// single-element rig has always answered.
			if err := noSymlinkBelow(root, filepath.Join(root, rig)); errors.Is(err, errSymlinkElement) {
				return "", "", fmt.Errorf("%w: %v", ErrBadRig, err)
			}
		}
	}
	dir = root
	if cwd != "" {
		// IsLocal refuses an absolute path and any ".." that leaves the
		// subtree, so the joined path stays inside the workspace.
		if !filepath.IsLocal(cwd) {
			return "", "", fmt.Errorf("%w: %q", ErrCwdOutsideWorkspace, cwd)
		}
		dir = filepath.Join(root, cwd)
	}
	if err := noSymlinkBelow(root, beadsDir); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNoWorkspace, err)
	}
	if err := noSymlinkBelow(root, dir); err != nil {
		// A link is the caller's path leaving the workspace; any other failure
		// is the workspace not holding the directory the caller named.
		if errors.Is(err, errSymlinkElement) {
			return "", "", fmt.Errorf("%w: %v", ErrCwdOutsideWorkspace, err)
		}
		return "", "", fmt.Errorf("%w: %v", ErrNoWorkspace, err)
	}
	fi, err := os.Stat(beadsDir)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNoWorkspace, err)
	}
	if !fi.IsDir() {
		return "", "", fmt.Errorf("%w: %s is not a directory", ErrNoWorkspace, beadsDir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("%w: creating the caller's directory %s: %v", ErrNoWorkspace, dir, err)
	}
	return dir, beadsDir, nil
}

// errSymlinkElement marks a path refused because an element below the
// workspace root is a symbolic link.
var errSymlinkElement = errors.New("bdgateway: a symbolic link below the workspace root")

// noSymlinkBelow refuses path when an element of it below root is a symbolic
// link. Elements past the first that does not exist are not checked: only
// MkdirAll creates them, and it makes real directories.
func noSymlinkBelow(root, path string) error {
	at := root
	for _, el := range strings.Split(strings.TrimPrefix(path, root), string(filepath.Separator)) {
		if el == "" || el == "." {
			continue
		}
		at = filepath.Join(at, el)
		fi, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", errSymlinkElement, at)
		}
		if !fi.IsDir() {
			// A file where the path must pass through a directory: nothing
			// below it exists to be a link, and the caller's stat or mkdir
			// names the failure.
			return nil
		}
	}
	return nil
}

// errDoltSQLRequired refuses a sql call when RequireDoltSQLCredential is set and
// no sql credential file is configured.
var errDoltSQLRequired = errors.New("the Dolt sql credential is required and not configured")

// sqlCall reports whether argv runs bd's sql verb. The executor holds no Policy,
// so it reads the verb with the embedded policy the gateway ships, through the
// policy's own scanArgs and verbName: the executor and the policy name a call's
// verb the same way. An argv the scan cannot place, or a policy that fails to
// load, counts as sql: the sql credential is the narrower one, so a doubtful
// call never reaches the general credential by that doubt.
func sqlCall(argv []string) bool { return isSQLCall(DefaultPolicy, argv) }

// readonlyFlag is bd's strict read-only root flag. A writable open of bd's store
// runs schema migrations and post-command maintenance that a SELECT-only Dolt
// account refuses; the flag opens the store read-only and turns both off.
const readonlyFlag = "--readonly"

// startArgv is the argv bd starts with. A sql call gets readonlyFlag as its
// first word, ahead of any root flag the caller sent; every other call gets argv
// as sent. The flag goes into a fresh slice, so the request's argv is never
// changed.
func startArgv(argv []string, sqlVerb bool) []string {
	if !sqlVerb {
		return argv
	}
	return append([]string{readonlyFlag}, argv...)
}

// isSQLCall is sqlCall with the policy load injected, as isReadCall is: only the
// failed-load answer needs the seam, since the embedded file always parses.
func isSQLCall(load func() (*Policy, error), argv []string) bool {
	p, err := load()
	if err != nil {
		return true
	}
	scan, err := p.scanArgs(argv)
	if err != nil {
		return true
	}
	return p.verbName(scan.words) == sqlVerb
}

// buildEnv is bd's environment: the computed values first, then the caller's
// allowlisted ones, sorted so one call's environment is the same every run. The
// allowlist is callerEnv (env.go), the one list the gateway screens with, so
// the executor and the policy cannot drift apart; everything else bd needs is
// computed here, so a caller cannot aim bd at another database, another home or
// another token. A key outside the list is refused rather than dropped, so the
// caller learns it sent something the gateway does not take; BD_ALLOW_NEW_DATABASE
// is refused by the same rule, since init is not served.
//
// GT_TOWN_ROOT names the workspace root, where the push carries the town's
// formulas a cook needs (gt-x49njj).
//
// The Dolt credential file is read on every call, so a rotated credential
// reaches the next call without a restart, and its values reach bd through the
// environment alone, never argv. A file that cannot be read refuses the call
// before bd starts: a credential the gateway cannot read must not fall back to
// an unauthenticated bd.
//
// A sql call (sqlVerb) reads the sql credential file instead when one is set,
// and never the general one, so the general credential's values are absent from
// its environment. With none set, RequireDoltSQLCredential refuses the call;
// without the requirement it runs on the general credential.
func (e *Executor) buildEnv(beadsDir string, fromCaller map[string]string, sqlVerb bool) ([]string, error) {
	env := []string{
		"HOME=" + e.home,
		"PATH=" + e.searchPath,
		"BEADS_DIR=" + beadsDir,
		"BEADS_DOLT_SERVER_HOST=" + e.doltHost,
		"BEADS_DOLT_SERVER_PORT=" + e.doltPort,
		"TRACKER_URL=" + e.trackerURL,
		"TRACKER_TOKEN_FILE=" + e.trackerToken,
	}
	if e.workspaceRoot != "" {
		env = append(env, "GT_TOWN_ROOT="+e.workspaceRoot)
	}
	if e.trackerHTTPHost != "" {
		env = append(env, "TRACKER_ALLOW_HTTP_HOST="+e.trackerHTTPHost)
	}
	// GOMEMLIMIT is set only when the option is positive; callerEnv omits it, so a request cannot set it.
	if e.childMemoryLimit > 0 {
		env = append(env, fmt.Sprintf("GOMEMLIMIT=%d", e.childMemoryLimit))
	}
	useSQL := sqlVerb && e.doltSQLCredentialFile != ""
	if sqlVerb && !useSQL && e.requireDoltSQLCredential {
		return nil, errDoltSQLRequired
	}
	file := e.doltCredentialFile
	if useSQL {
		file = e.doltSQLCredentialFile
	}
	cred, err := doltcred.Read(file)
	if err != nil {
		if useSQL {
			return nil, fmt.Errorf("the Dolt sql credential file: %w", err)
		}
		return nil, fmt.Errorf("the Dolt credential file: %w", err)
	}
	if cred.User != "" {
		env = append(env, "BEADS_DOLT_SERVER_USER="+cred.User)
	}
	if password := cred.Password.Reveal(); password != "" {
		env = append(env, "BEADS_DOLT_PASSWORD="+password)
	}
	keys := make([]string, 0, len(fromCaller))
	for k := range fromCaller {
		if !callerEnv[k] {
			return nil, fmt.Errorf("%w: %q", ErrEnvNotAllowed, k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := fromCaller[k]
		if strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("%w: %q holds a NUL byte", ErrEnvNotAllowed, k)
		}
		env = append(env, k+"="+v)
	}
	return env, nil
}

// errFrameWrite marks a pump that could not write a frame, which is the
// client's stream broken rather than bd's.
var errFrameWrite = errors.New("bdgateway: writing a frame")

// errRead marks a pump that could not read bd's output.
var errRead = errors.New("bdgateway: reading bd's output")

// StderrHeadSink is a frames writer that keeps the start of bd's stderr for
// the call's log line. Both transports' sinks implement it; a runner that is
// not an Executor never calls SetStderrHead, and its call logs no stderr text.
type StderrHeadSink interface {
	// SetStderrHead takes the start of bd's stderr, at most stderrHeadBytes and
	// never ending inside a rune, and may be called once when the call ends.
	SetStderrHead(head string)
}

// stderrHead is the start of bd's stderr one call keeps. Its mutex makes the
// head readable while a pump the drain abandoned still writes to it.
type stderrHead struct {
	mu   sync.Mutex
	buf  []byte
	full bool
}

// note appends p to the head until stderrHeadBytes are kept, cutting on a rune
// boundary so the kept bytes never end with part of a rune.
func (h *stderrHead) note(p []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.full {
		return
	}
	room := stderrHeadBytes - len(h.buf)
	if len(p) >= room {
		h.buf = append(h.buf, p[:room]...)
		h.buf = trimIncompleteRune(h.buf)
		h.full = true
		return
	}
	h.buf = append(h.buf, p...)
}

// trimIncompleteRune drops a final rune that b holds only part of, so a cut
// through a rune does not leave the rune's first bytes at the end.
func trimIncompleteRune(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && len(b)-i <= utf8.UTFMax; i-- {
		if !utf8.RuneStart(b[i]) {
			continue
		}
		if r, size := utf8.DecodeRune(b[i:]); r == utf8.RuneError && size == 1 {
			return b[:i]
		}
		return b
	}
	return b
}

// text returns the bytes kept so far.
func (h *stderrHead) text() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.buf)
}

// frameWriter serializes the stdout and stderr pumps onto one frame stream.
type frameWriter struct {
	mu sync.Mutex
	w  io.Writer
	// stderr is the stderr pump's head, kept for the call's log line.
	stderr      stderrHead
	stdoutBytes atomic.Int64
	// writing counts the writes in progress or waiting for the lock. A pump that
	// is only slow to be scheduled is not in a write; one blocked on a client that
	// stopped reading is, and that is what the drain after a call's end tells
	// apart (writesInProgress).
	writing atomic.Int32
	// discard, once set, makes every write a no-op that does not touch the lock:
	// the client stopped reading and a pump blocked in a write holds the lock.
	discard atomic.Bool
	// pumpsClosed, once set, makes the pumps' writes no-ops that do not touch the
	// lock: the drain gave up on a pump that was not in a write, and its later write
	// must not hold the lock the ending frames wait for (closePumps).
	pumpsClosed atomic.Bool
	// holds counts how many times a write took the lock; an ending is one hold.
	holds atomic.Int32
	// onWrite is a test seam, nil in production: sendAll calls it once a write is
	// counted, before the lock, and it must not block.
	onWrite func()
}

// writesInProgress is how many writes to the client have begun and not ended.
func (f *frameWriter) writesInProgress() int { return int(f.writing.Load()) }

// closePumps drops every later pump write without touching the lock. A pump already
// inside write when this is set is not interrupted: the window between its check
// in write and its lock is one scheduling gap, and that write still takes the lock.
func (f *frameWriter) closePumps() { f.pumpsClosed.Store(true) }

// write is the pump path: copy is its only caller. Once the pumps are closed it
// returns nil before it counts the write or takes the lock.
func (f *frameWriter) write(kind FrameKind, payload []byte) error {
	if f.pumpsClosed.Load() {
		return nil
	}
	return f.send(Frame{Kind: kind, Payload: payload})
}

// send is the one place a frame reaches the client: it counts the write, honors
// discard without touching the lock, and writes under the lock.
func (f *frameWriter) send(fr Frame) error {
	return f.sendAll(fr)
}

// sendAll writes frames in order under one hold of the lock, so nothing else
// writes between them.
func (f *frameWriter) sendAll(frames ...Frame) error {
	if f.discard.Load() {
		return nil
	}
	f.writing.Add(1)
	defer f.writing.Add(-1)
	if f.onWrite != nil {
		f.onWrite()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds.Add(1)
	for _, fr := range frames {
		if err := WriteFrame(f.w, fr); err != nil {
			return err
		}
		if fr.Kind == FrameStdout {
			f.stdoutBytes.Add(int64(len(fr.Payload)))
		}
	}
	return nil
}

// copy frames r until it ends. A read or write failure stops the copy, so the
// caller can kill the process rather than let a broken stream hold it.
func (f *frameWriter) copy(r io.Reader, kind FrameKind) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if kind == FrameStderr {
				f.stderr.note(buf[:n])
			}
			if werr := f.write(kind, buf[:n]); werr != nil {
				return fmt.Errorf("%w: %v", errFrameWrite, werr)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			// Both are wrapped so a caller can tell a read this package's own
			// close ended (os.ErrClosed) from one bd's output caused.
			return fmt.Errorf("%w: %w", errRead, err)
		}
	}
}

func (f *frameWriter) exit(status int) error {
	return f.send(ExitFrame(status))
}

// withKillErr adds a failed kill to the refusal that ended a call, so a call
// that could not stop bd's group is not reported as one that could.
func withKillErr(err, killErr error) error {
	if killErr == nil {
		return err
	}
	return errors.Join(err, fmt.Errorf("bdgateway: killing bd's process group: %w", killErr))
}

// writeEnding writes the frame that explains a call the gateway ended, then
// the exit frame the design pairs with it. A failed write is the client being
// gone, which the caller already learns from the returned error.
func writeEnding(fw *frameWriter, code string, status int, message string) {
	payload, err := json.Marshal(ErrorPayload{Code: code, Message: message})
	if err != nil {
		return
	}
	// One lock hold writes both frames, so a pump that is alive but not stalled
	// can never put a frame between the error frame and its exit frame.
	_ = fw.sendAll(Frame{Kind: FrameError, Payload: payload}, ExitFrame(status))
}
