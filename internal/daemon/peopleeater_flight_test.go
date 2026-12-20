package daemon

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestPeopleEaterFlight checks Begin admits one tick at a time and Drained
// bounds the running tick's end (gt-1s9tey), in fake time.
func TestPeopleEaterFlight(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	check := func(t *testing.T, what string, got, want bool) {
		t.Helper()
		if got != want {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
	}
	// holdTick starts a tick that ends when the test closes hold.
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
		{"Drained returns true when idle and when the tick ends within the bound", func(t *testing.T, f *peopleEaterFlight) {
			check(t, "Drained with no tick", f.Drained(bound), true)
			hold := holdTick(t, f)
			waited := make(chan bool, 1)
			go func() { waited <- f.Drained(bound) }()
			close(hold)
			synctest.Wait()
			select {
			case got := <-waited:
				check(t, "Drained after the tick ended", got, true)
			default:
				t.Fatal("Drained did not return after the tick ended")
			}
		}},
		{"Drained returns true when the tick ends partway through the bound", func(t *testing.T, f *peopleEaterFlight) {
			check(t, "Begin", f.Begin(), true)
			go func() {
				time.Sleep(bound / 2) //testpolicy:allow no-sleep — inside the synctest bubble this advances the fake clock only; there is no wall-clock wait
				f.End()
			}()
			check(t, "Drained when the tick ends before the bound", f.Drained(bound), true)
		}},
		{"Drained returns false when the tick outlives the bound", func(t *testing.T, f *peopleEaterFlight) {
			hold := holdTick(t, f)
			check(t, "Drained past the bound", f.Drained(bound), false)
			close(hold)
		}},
		{"Begin after a timed-out Drained, then End, then Drained returns true", func(t *testing.T, f *peopleEaterFlight) {
			hold := holdTick(t, f)
			check(t, "Drained past the bound", f.Drained(bound), false)
			close(hold)
			synctest.Wait()
			check(t, "Begin after the timed-out Drained and End", f.Begin(), true)
			f.End()
			check(t, "Drained after the second tick", f.Drained(bound), true)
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
