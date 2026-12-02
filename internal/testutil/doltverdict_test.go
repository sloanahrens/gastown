package testutil

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// TestDoltVerdictKeepsTheFirst pins the one-verdict rule: the first non-nil
// error is kept and reported as kept, while a nil error and any later error
// change nothing.
func TestDoltVerdictKeepsTheFirst(t *testing.T) {
	t.Parallel()
	var v doltVerdict
	first := errors.New("dolt server stopped")
	second := errors.New("dolt server unreachable")

	if v.record(nil) {
		t.Error("record(nil) reported kept, want not kept")
	}
	if got := v.current(); got != nil {
		t.Fatalf("current() after record(nil) = %v, want nil", got)
	}
	if !v.record(first) {
		t.Error("record(first) reported not kept, want kept")
	}
	if v.record(second) {
		t.Error("record(second) reported kept, want not kept")
	}
	if v.record(nil) {
		t.Error("record(nil) after a kept error reported kept, want not kept")
	}
	if got := v.current(); got != first {
		t.Errorf("current() = %v, want the first error %v", got, first)
	}
}

// TestDoltVerdictConcurrentRecordKeepsOne races recorders against one verdict:
// exactly one of them is kept, and current returns that one.
func TestDoltVerdictConcurrentRecordKeepsOne(t *testing.T) {
	t.Parallel()
	const recorders = 64
	var v doltVerdict
	errs := make([]error, recorders)
	kept := make(chan bool, recorders)
	for i := range recorders {
		errs[i] = fmt.Errorf("probe %d failed", i)
		go func() {
			kept <- v.record(errs[i])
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
		t.Fatalf("%d recorders were kept, want exactly 1", keptCount)
	}
	if got := v.current(); !slices.Contains(errs, got) {
		t.Errorf("current() = %v, want one of the recorded errors", got)
	}
}
