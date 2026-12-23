//go:build !windows

package land

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// signalFIFO returns a FIFO the fake om writes one byte to once it has printed,
// the channel that closes on that byte, and stop. The test holds the FIFO open
// read-write, so no open waits for a peer; stop closes that and joins the reader
// (gt-6n3amo).
func signalFIFO(t *testing.T) (path string, printed chan struct{}, stop func()) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "printed.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	hold, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		_ = hold.Close()
		t.Fatal(err)
	}
	printed = make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = reader.Close() }()
		var b [1]byte
		if n, _ := reader.Read(b[:]); n == 1 {
			close(printed)
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			_ = hold.Close()
			select {
			case <-done:
			case <-time.After(10 * time.Second): //testpolicy:allow no-sleep — a hang guard only: closing the hold ends the reader's read, so this fires only when the reader never returns
				t.Error("the FIFO reader goroutine did not exit")
			}
		})
	}
	t.Cleanup(stop)
	return path, printed, stop
}

// timeoutOnSignal ends the attempt when printed closes, as a timeout does; the
// duration is not read, so no wall clock bounds it (gt-6n3amo).
func timeoutOnSignal(printed <-chan struct{}) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	return func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		go func() {
			select {
			case <-printed:
				cancel()
			case <-ctx.Done():
			}
		}()
		return signalCtx{Context: ctx, printed: printed}, cancel
	}
}

// signalCtx reports DeadlineExceeded once printed closes, as a real timeout does.
type signalCtx struct {
	context.Context
	printed <-chan struct{}
}

func (c signalCtx) Err() error {
	select {
	case <-c.printed:
		return context.DeadlineExceeded
	default:
		return c.Context.Err()
	}
}

// TestOMTimeoutTailNamesLastOutput pins that a timed-out om's error carries the
// last lines it printed, so an escalation names where the hung review stopped
// instead of only that it did (gt-6n3amo). The attempt ends on the fake's signal,
// not the wall clock (gt-e4nr6l).
func TestOMTimeoutTailNamesLastOutput(t *testing.T) {
	t.Parallel()
	const lastOutput = "om: reading the diff"
	signal, printed, stop := signalFIFO(t)
	f := newFakeOM(t, fakeOMSpec{help: helpBoth, hang: true, chatter: lastOutput, signal: signal, verdict: `{"score":0.9,"verdict":"approve","findings":[]}`})
	f.reviewer.attemptCtx = timeoutOnSignal(printed)
	v, err := f.reviewer.ReviewBead(context.Background(), contractInput(t, f))
	stop()
	if !errors.Is(err, ErrOMTimeout) {
		t.Fatalf("error = %v, want it to wrap ErrOMTimeout", err)
	}
	if errors.Is(err, ErrOMExecution) {
		t.Fatalf("error = %v; a timeout is not an execution error", err)
	}
	if err == nil || !strings.Contains(err.Error(), lastOutput) {
		t.Fatalf("error = %v, want it to name om's last output %q", err, lastOutput)
	}
	assertNoApproval(t, v)
}

// TestOMContractTimeout pins that an om that outlives the reviewer's Timeout
// is stopped and reported as ErrOMTimeout, with no verdict. The attempt ends on
// the fake's signal, not the wall clock (gt-e4nr6l).
func TestOMContractTimeout(t *testing.T) {
	t.Parallel()
	signal, printed, stop := signalFIFO(t)
	f := newFakeOM(t, fakeOMSpec{help: helpBoth, hang: true, signal: signal, verdict: `{"score":0.9,"verdict":"approve","findings":[]}`})
	f.reviewer.attemptCtx = timeoutOnSignal(printed)
	v, err := f.reviewer.ReviewBead(context.Background(), contractInput(t, f))
	stop()
	if !errors.Is(err, ErrOMTimeout) {
		t.Fatalf("error = %v, want it to wrap ErrOMTimeout", err)
	}
	if errors.Is(err, ErrOMExecution) {
		t.Fatalf("error = %v; a timeout is not an execution error", err)
	}
	assertNoApproval(t, v)
}

// TestOMTimeoutTailSilent pins that a timed-out om that printed nothing says so
// in the error, rather than trailing off after the timeout duration (gt-6n3amo).
// The attempt ends on the fake's signal, not the wall clock (gt-e4nr6l).
func TestOMTimeoutTailSilent(t *testing.T) {
	t.Parallel()
	signal, printed, stop := signalFIFO(t)
	f := newFakeOM(t, fakeOMSpec{help: helpBoth, hang: true, signal: signal, verdict: `{"score":0.9,"verdict":"approve","findings":[]}`})
	f.reviewer.attemptCtx = timeoutOnSignal(printed)
	v, err := f.reviewer.ReviewBead(context.Background(), contractInput(t, f))
	stop()
	if !errors.Is(err, ErrOMTimeout) {
		t.Fatalf("error = %v, want it to wrap ErrOMTimeout", err)
	}
	if errors.Is(err, ErrOMExecution) {
		t.Fatalf("error = %v; a timeout is not an execution error", err)
	}
	if err == nil || !strings.Contains(err.Error(), "om printed nothing") {
		t.Fatalf("error = %v, want it to say om printed nothing", err)
	}
	assertNoApproval(t, v)
}

// TestOMTimeoutNeverSignaledReturnsOnTheAnswerPath pins that an om which exits
// without ever signalling answers through the answer path, not as a timeout,
// and that stop closes the test's descriptor and the reader's done arrives, so a
// fake that dies before it signals leaves no goroutine stuck in open or read
// (gt-e4nr6l).
func TestOMTimeoutNeverSignaledReturnsOnTheAnswerPath(t *testing.T) {
	t.Parallel()
	signal, printed, stop := signalFIFO(t)
	f := newFakeOM(t, fakeOMSpec{help: helpBoth, silent: true, exit: 2, signal: signal, noSignal: true})
	f.reviewer.attemptCtx = timeoutOnSignal(printed)
	v, err := f.reviewer.ReviewBead(context.Background(), contractInput(t, f))
	stop()
	if !errors.Is(err, ErrOMExecution) {
		t.Fatalf("error = %v, want it to wrap ErrOMExecution", err)
	}
	if errors.Is(err, ErrOMTimeout) {
		t.Fatalf("error = %v; an om that exits without signalling is not a timeout", err)
	}
	assertNoApproval(t, v)
}
