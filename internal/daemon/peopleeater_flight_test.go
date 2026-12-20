package daemon

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestPeopleEaterFlight checks Begin admits one tick at a time and Wait reports
// whether the running tick ends within its bound (gt-1s9tey). Each row runs in a
// synctest bubble, so the bound is fake time.
func TestPeopleEaterFlight(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	check := func(t *testing.T, what string, got, want bool) {
		t.Helper()
		if got != want {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
	// holdTick starts a tick that ends when the test closes hold: a goroutine
	// waits on hold and calls End.
	holdTick := func(t *testing.T, f *peopleEaterFlight) chan struct{} {
		check(t, "Begin", f.Begin(), true)
		hold := make(chan struct{})
		go func() {
			select {
			case <-hold:
			case <-t.Context().Done():
			}
			f.End()
		}()
		return hold
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *peopleEaterFlight)
	}{
		{"Begin refuses a second tick until End", func(t *testing.T, f *peopleEaterFlight) {
			check(t, "first Begin", f.Begin(), true)
			check(t, "second Begin while the first runs", f.Begin(), false)
			f.End()
			check(t, "Begin after End", f.Begin(), true)
			f.End()
		}},
		{"Wait returns true when idle and when the tick ends within the bound", func(t *testing.T, f *peopleEaterFlight) {
			check(t, "Wait with no tick", f.Wait(bound), true)
			hold := holdTick(t, f)
			waited := make(chan bool, 1)
			go func() { waited <- f.Wait(bound) }()
			close(hold)
			synctest.Wait()
			select {
			case got := <-waited:
				check(t, "Wait after the tick ended", got, true)
			default:
				t.Fatal("Wait did not return after the tick ended")
			}
		}},
		{"Wait returns false when the tick outlives the bound", func(t *testing.T, f *peopleEaterFlight) {
			hold := holdTick(t, f)
			check(t, "Wait past the bound", f.Wait(bound), false)
			close(hold)
		}},
		{"Begin after a timed-out Wait, then End, then Wait returns true", func(t *testing.T, f *peopleEaterFlight) {
			hold := holdTick(t, f)
			check(t, "Wait past the bound", f.Wait(bound), false)
			close(hold)
			synctest.Wait()
			check(t, "Begin after the timed-out Wait and End", f.Begin(), true)
			f.End()
			check(t, "Wait after the second tick", f.Wait(bound), true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				tc.run(t, &peopleEaterFlight{})
			})
		})
	}
}
