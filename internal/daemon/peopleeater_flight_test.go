package daemon

import (
	"testing"
	"time"
)

// TestPeopleEaterFlight checks Begin admits one tick at a time and Wait reports
// whether the running cycles end before its bound.
func TestPeopleEaterFlight(t *testing.T) {
	t.Parallel()
	const bound = 10 * time.Millisecond // a few ms: the held tick outlasts it
	// holdTick starts a tick held open until the test closes hold, which calls End.
	holdTick := func(t *testing.T, f *peopleEaterFlight) chan struct{} {
		if !f.Begin() {
			t.Fatal("Begin = false, want true")
		}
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
		run  func(t *testing.T, f *peopleEaterFlight, wait func(time.Duration) bool)
	}{
		{"Begin refuses a second tick until End", func(t *testing.T, f *peopleEaterFlight, _ func(time.Duration) bool) {
			first, second := f.Begin(), f.Begin()
			f.End()
			again := f.Begin()
			f.End()
			if !first || second || !again {
				t.Fatalf("Begin calls = %v, %v, %v; want true, false, true around End", first, second, again)
			}
		}},
		{"Wait returns true idle and after End", func(t *testing.T, f *peopleEaterFlight, wait func(time.Duration) bool) {
			idle := wait(signalWait)
			hold := holdTick(t, f)
			waited := make(chan bool, 1)
			go func() { waited <- wait(signalWait) }()
			close(hold)
			if after := within(t, signalWait, "Wait after End", waited); !idle || !after {
				t.Fatalf("Wait idle = %v, after End = %v; want true, true", idle, after)
			}
		}},
		{"Wait returns false when the tick outlives the bound", func(t *testing.T, f *peopleEaterFlight, wait func(time.Duration) bool) {
			hold := holdTick(t, f)
			expired := wait(bound)
			close(hold)
			if !expired {
				t.Fatal("Wait with the tick still running past the bound = true, want false")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &peopleEaterFlight{}
			tc.run(t, f, f.Wait)
		})
	}
}
