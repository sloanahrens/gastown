package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/session"
)

// TestOutboxPollCountsConsecutiveFilingFailures: a seat whose request the
// filing seam refuses on two ticks in a row has a count of two, with its bead
// and the refusal's cause spaced to one line and cut to 300 bytes on a rune
// boundary (gt-ap1bd6).
func TestOutboxPollCountsConsecutiveFilingFailures(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	exec := &fakeOutboxPollExec{reads: map[string]string{
		"sbx-able": outboxPollReadText(ptrText(`{"bead_id":"gt-able","status":"deferred"}`), nil),
	}}
	// The two-byte rune straddles the 300-byte cut, so a cut inside it must back
	// off to 299.
	cause := "x\n" + strings.Repeat("a", 297) + "é" + strings.Repeat("b", 20)
	poll := outboxPollTestPoll(t, town, exec, (&fakeOutboxPollFile{err: errors.New(cause)}).file, io.Discard)
	for tick := 1; tick <= 2; tick++ {
		if err := poll.tick(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
	}
	failed := poll.filed.failures()
	if len(failed) != 1 {
		t.Fatalf("the record holds %d failures, want the one seat: %+v", len(failed), failed)
	}
	got := failed[0]
	if got.Seat != "sbx-able" || got.Bead != "gt-able" || got.Count != 2 {
		t.Errorf("the failure is %+v, want seat sbx-able on bead gt-able with a count of 2", got)
	}
	if want := "x " + strings.Repeat("a", 297); got.Cause != want {
		t.Errorf("the cause is %q, want the newline spaced and the text cut to 300 bytes on a rune boundary %q", got.Cause, want)
	}
}

// TestOutboxPollCountsAFailedBeadLookup: a request whose bead lookup fails is
// counted as unfiled, under the bead the record names and the lookup's cause
// (gt-ap1bd6).
func TestOutboxPollCountsAFailedBeadLookup(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "") // no bead: the intent record answers
	exec := &fakeOutboxPollExec{reads: map[string]string{
		"sbx-able": outboxPollReadText(ptrText(`{"bead_id":"gt-able","status":"deferred"}`), nil),
	}}
	file := &fakeOutboxPollFile{}
	poll := outboxPollTestPoll(t, town, exec, file.file, io.Discard)
	poll.intentRead = func(string, string) (intent.Record, error) {
		return intent.Record{}, errors.New("the intent record is unreadable")
	}
	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	failed := poll.filed.failures()
	if len(failed) != 1 || failed[0].Seat != "sbx-able" || failed[0].Bead != "" || !strings.Contains(failed[0].Cause, "the intent record is unreadable") {
		t.Errorf("the record holds %+v, want seat sbx-able counted with its failed lookup's cause", failed)
	}
	if len(file.requests) != 0 {
		t.Errorf("the tick filed %+v, want nothing for a request whose bead lookup failed", file.requests)
	}
}

// TestOutboxPollClearsASeatThatFilesOrIsGone: a seat's failure entry is cleared
// when its request files on the next tick, and dropped at the end of a tick that
// no longer reads the seat because its record is gone (gt-ap1bd6).
func TestOutboxPollClearsASeatThatFilesOrIsGone(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
	outboxPollSeatRecord(t, town, "sbx-baker", "gt-baker")
	exec := &fakeOutboxPollExec{reads: map[string]string{
		"sbx-able":  outboxPollReadText(ptrText(`{"bead_id":"gt-able","status":"deferred"}`), nil),
		"sbx-baker": outboxPollReadText(ptrText(`{"bead_id":"gt-baker","status":"deferred"}`), nil),
	}}
	calls := 0
	file := func(context.Context, outboxPollRequest) error {
		calls++
		if calls <= 2 { // the first tick refuses both seats
			return errors.New("the store is refusing writes")
		}
		return nil
	}
	poll := outboxPollTestPoll(t, town, exec, file, io.Discard)
	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the first tick: %v", err)
	}
	if failed := poll.filed.failures(); len(failed) != 2 || failed[0].Seat != "sbx-able" || failed[1].Seat != "sbx-baker" {
		t.Fatalf("the record holds %+v after the refused tick, want both seats sorted by name", failed)
	}
	// sbx-baker's seat ends; sbx-able's request files on the next tick.
	if err := os.Remove(filepath.Join(session.SandboxRegistryDir(town), "sbx-baker.json")); err != nil {
		t.Fatalf("removing the ended seat's record: %v", err)
	}
	if err := poll.tick(context.Background()); err != nil {
		t.Fatalf("the second tick: %v", err)
	}
	if failed := poll.filed.failures(); len(failed) != 0 {
		t.Errorf("the record holds %+v, want no entry for the seat that filed or the seat that is gone", failed)
	}
}

// TestOutboxPollReadFailureAddsNoCount: a tick that cannot read or parse a
// seat's outbox records no filing failure, and one an earlier tick counted is
// not raised by it (gt-ap1bd6).
func TestOutboxPollReadFailureAddsNoCount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		next func(exec *fakeOutboxPollExec)
	}{
		{"the exec fails", func(exec *fakeOutboxPollExec) {
			delete(exec.reads, "sbx-able")
			exec.errs = map[string]error{"sbx-able": errors.New("the gateway timed out")}
		}},
		{"the read does not parse", func(exec *fakeOutboxPollExec) {
			exec.reads["sbx-able"] = "not a marker\n"
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			outboxPollSeatRecord(t, town, "sbx-able", "gt-able")
			exec := &fakeOutboxPollExec{reads: map[string]string{
				"sbx-able": outboxPollReadText(ptrText(`{"bead_id":"gt-able","status":"deferred"}`), nil),
			}}
			poll := outboxPollTestPoll(t, town, exec, (&fakeOutboxPollFile{err: errors.New("the store refused")}).file, io.Discard)
			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("the refused tick: %v", err)
			}
			tc.next(exec)
			if err := poll.tick(context.Background()); err != nil {
				t.Fatalf("the unreadable tick: %v", err)
			}
			failed := poll.filed.failures()
			if len(failed) != 1 || failed[0].Count != 1 {
				t.Errorf("the record holds %+v, want the refused tick's one failure and no count for the unreadable one", failed)
			}
		})
	}
}
