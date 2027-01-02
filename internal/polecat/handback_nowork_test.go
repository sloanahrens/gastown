package polecat

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestHandBackNoWorkLabelsNeedsOverseer: a seat that stopped with no commit of its own goes back
// open, unassigned and labeled needs-overseer with a comment that holds it for the overseer.
func TestHandBackNoWorkLabelsNeedsOverseer(t *testing.T) {
	t.Parallel()
	w := &fakeBeadWriter{}
	if err := HandBackNoWork(context.Background(), w, "gt-abc", stoppedSeat, 20*time.Minute+400*time.Millisecond, "The seat's stream was cut."); err != nil {
		t.Fatalf("HandBackNoWork: %v", err)
	}
	if len(w.calls) != 4 {
		t.Fatalf("got %d writes, want 4 (status, assignee, label, comment): %q", len(w.calls), w.calls)
	}
	if want := []string{"status gt-abc open", "assignee gt-abc", "label gt-abc " + NeedsOverseerLabel}; !reflect.DeepEqual(w.calls[:3], want) {
		t.Errorf("first three writes = %q, want %q", w.calls[:3], want)
	}
	comment := w.calls[3]
	wantComment := "comment gt-abc polecat stopped after 20m0s with no commit on its branch. " +
		"Held for the overseer: remove needs-overseer to sling it unchanged, or rewrite or split it first. " +
		"The seat's stream was cut."
	if comment != wantComment {
		t.Errorf("comment write = %q, want %q", comment, wantComment)
	}
}

// TestHandBackNoWorkSkipsAndFails: a closed bead and one assigned to another polecat are left
// alone, and a failing write stops the hand-back wrapped with its step.
func TestHandBackNoWorkSkipsAndFails(t *testing.T) {
	t.Parallel()
	closed := &fakeBeadWriter{status: "closed"}
	if err := HandBackNoWork(context.Background(), closed, "gt-abc", stoppedSeat, time.Minute, ""); !errors.Is(err, ErrHandBackSkipped) || len(closed.calls) != 0 {
		t.Errorf("closed bead: err %v, writes %q, want skipped and none", err, closed.calls)
	}
	other := &fakeBeadWriter{status: "hooked", assignee: "gastown/polecats/capable"}
	if err := HandBackNoWork(context.Background(), other, "gt-abc", stoppedSeat, time.Minute, ""); !errors.Is(err, ErrHandBackSkipped) || len(other.calls) != 0 {
		t.Errorf("bead of another polecat: err %v, writes %q, want skipped and none", err, other.calls)
	}
	for i, tc := range []struct{ op, step string }{
		{"status", "set status"}, {"assignee", "clear assignee"}, {"label", "add label"}, {"comment", "comment"},
	} {
		w := &fakeBeadWriter{failOn: tc.op}
		err := HandBackNoWork(context.Background(), w, "gt-abc", stoppedSeat, time.Minute, "")
		if err == nil || !strings.Contains(err.Error(), tc.step+": "+tc.op+" refused") {
			t.Fatalf("failing %s: err = %v, want it to wrap %q", tc.op, err, tc.step+": "+tc.op+" refused")
		}
		if len(w.calls) != i+1 {
			t.Errorf("failing %s: writes = %q, want exactly %d", tc.op, w.calls, i+1)
		}
	}
}
