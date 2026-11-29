package squashrehearsal

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// TestSquashRehearseAlongside proves the loop runs beside run, stop stays open while run executes and closes after, alongside waits for the loop, run's error is returned, and a panicking run still closes stop.
func TestSquashRehearseAlongside(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started, stopped, finishLoop, finishRun := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		result, runErr := make(chan error, 1), errors.New("run failed")
		loop := func(stop <-chan struct{}) {
			close(started)
			select {
			case <-stop:
			case <-t.Context().Done():
				return
			}
			close(stopped)
			select {
			case <-finishLoop:
			case <-t.Context().Done():
			}
		}
		run := func(context.Context) error {
			select {
			case <-started:
			case <-t.Context().Done():
			}
			select {
			case <-stopped:
				t.Error("stop closed while run still executes")
			case <-finishRun:
			case <-t.Context().Done():
			}
			return runErr
		}
		go func() { result <- alongside(t.Context(), run, loop) }()
		synctest.Wait()
		close(finishRun)
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("alongside returned before the loop did")
		default:
		}
		// The loop reached finishLoop only after stop closed and run returned.
		close(finishLoop)
		synctest.Wait()
		select {
		case err := <-result:
			if !errors.Is(err, runErr) {
				t.Fatalf("alongside = %v, want run's error", err)
			}
		default:
			t.Fatal("alongside did not return after the loop returned")
		}
		closedOnPanic, panicked := false, false
		func() {
			defer func() { panicked = recover() != nil }()
			alongside(t.Context(), func(context.Context) error { panic("boom") }, func(stop <-chan struct{}) {
				select {
				case <-stop:
					closedOnPanic = true
				case <-t.Context().Done():
				}
			})
		}()
		if !panicked || !closedOnPanic {
			t.Fatalf("panicking run: panicked %v, stop closed %v; want both", panicked, closedOnPanic)
		}
	})
}
