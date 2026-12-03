package testutil

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// TestDoltVerdictKeepsTheFirst pins the one-verdict rule: the first non-nil
// error is kept, while a nil error and any later error change nothing.
func TestDoltVerdictKeepsTheFirst(t *testing.T) {
	t.Parallel()
	var v doltVerdict
	first := errors.New("dolt server stopped")
	second := errors.New("dolt server unreachable")

	v.record(nil)
	if got := v.current(); got != nil {
		t.Fatalf("current() after record(nil) = %v, want nil", got)
	}
	v.record(first)
	v.record(second)
	v.record(nil)
	if got := v.current(); got != first {
		t.Errorf("current() = %v, want the first error %v", got, first)
	}
}

// TestDoltVerdictConcurrentRecordKeepsOne races recorders against one verdict:
// exactly one of them observes its own error as current, and current returns
// one of the errors they carried.
func TestDoltVerdictConcurrentRecordKeepsOne(t *testing.T) {
	t.Parallel()
	const recorders = 64
	var v doltVerdict
	errs := make([]error, recorders)
	kept := make(chan bool, recorders)
	for i := range recorders {
		errs[i] = fmt.Errorf("probe %d failed", i)
		go func() {
			v.record(errs[i])
			// The kept error is permanent, so only the recorder that set it
			// still sees its own error current once record returns.
			kept <- v.current() == errs[i]
		}()
	}

	var keptCount int
	for i := 0; i < recorders; i++ {
		select {
		case ok := <-kept:
			if ok {
				keptCount++
			}
		case <-t.Context().Done():
			t.Fatalf("%d of %d recorders finished before the test context ended", i, recorders)
		}
	}
	if keptCount != 1 {
		t.Fatalf("%d recorders observed their own error kept, want exactly 1", keptCount)
	}
	if got := v.current(); !slices.Contains(errs, got) {
		t.Errorf("current() = %v, want one of the recorded errors", got)
	}
}
