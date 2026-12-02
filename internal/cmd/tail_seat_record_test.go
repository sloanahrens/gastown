package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// tailSeatTown is a town with one rig, one polecat and no agent beads.
func tailSeatTown(t *testing.T) string {
	t.Helper()
	town := t.TempDir()
	rigs := `{"version":1,"rigs":{"gastown":{"git_url":"x","added_at":"2026-01-01T00:00:00Z","beads":{"repo":"","prefix":"gt"}}}}`
	if err := os.MkdirAll(filepath.Join(town, "gastown", "polecats", "ember"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "mayor", "rigs.json"), []byte(rigs), 0o600); err != nil {
		t.Fatal(err)
	}
	return town
}

// TestTailSeatRecordCounted: a seat recorded only in its intent record is counted, with that work bead.
func TestTailSeatRecordCounted(t *testing.T) {
	t.Parallel()
	town := tailSeatTown(t)
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}
	if _, err := intent.Update(town, seat, func(r *intent.Record) error { r.WorkBead = "gt-intent-bead"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	used, _, pairs, err := tailSeatPicture(town)
	if err != nil || used != 1 || len(pairs) != 1 || pairs[0] != "gastown/ember:gt-intent-bead" {
		t.Fatalf("tailSeatPicture() = used %d, pairs %v, %v; want 1 and [gastown/ember:gt-intent-bead]", used, pairs, err)
	}
}

// TestAgentBeadRetireTailRecords: the seat picture is built from the intent
// records alone — the town has no agent beads — and the summary line still
// reports the seats it found.
func TestAgentBeadRetireTailRecords(t *testing.T) {
	t.Parallel()
	town := tailSeatTown(t)
	seat := intent.Seat{Rig: "gastown", Role: "polecat", Name: "ember"}
	if _, err := intent.Update(town, seat, func(r *intent.Record) error { r.WorkBead = "gt-retire-work"; return nil }); err != nil {
		t.Fatalf("writing the intent record: %v", err)
	}
	used, cap, pairs, err := tailSeatPicture(town)
	if err != nil {
		t.Fatalf("tailSeatPicture() error = %v", err)
	}
	f := tailSummaryFields{HasSeats: true, SeatsUsed: used, SeatsCap: cap, Seats: pairs}
	line := f.line()
	if !strings.Contains(line, "seats 1") || !strings.Contains(line, "gastown/ember:gt-retire-work") {
		t.Fatalf("summary line = %q; want seats 1 naming gastown/ember:gt-retire-work", line)
	}
}

// TestAgentBeadRetireTailSilentRecord: a silent intent record names no hook, so
// its seat is not counted and not paired; beside a seat whose record names a
// hook, the silent seat neither hides nor adds a pair.
func TestAgentBeadRetireTailSilentRecord(t *testing.T) {
	t.Parallel()
	town := tailSeatTown(t)
	silent := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, nil }
	used, _, pairs, err := tailSeatPictureReading(town, silent)
	if err != nil || used != 0 || len(pairs) != 0 {
		t.Fatalf("one silent seat: tailSeatPictureReading() = used %d, pairs %v, %v; want 0 and none", used, pairs, err)
	}

	// The same rig gains a second seat whose record names a hook.
	if err := os.MkdirAll(filepath.Join(town, "gastown", "polecats", "flint"), 0o700); err != nil {
		t.Fatal(err)
	}
	hooked := func(_, _, name string, _ *beads.AgentFields) (*beads.AgentFields, error) {
		if name == "flint" {
			return &beads.AgentFields{HookBead: "gt-retire-work"}, nil
		}
		return nil, nil
	}
	used, _, pairs, err = tailSeatPictureReading(town, hooked)
	if err != nil || used != 1 || len(pairs) != 1 || pairs[0] != "gastown/flint:gt-retire-work" {
		t.Fatalf("a silent seat beside a hooked one: tailSeatPictureReading() = used %d, pairs %v, %v; want 1 and [gastown/flint:gt-retire-work]", used, pairs, err)
	}
}

// TestTailSeatRecordUnreadable: a seat read that fails, as an unreadable record
// does, is tailSeatPicture's error naming the seat, never a dropped seat.
func TestTailSeatRecordUnreadable(t *testing.T) {
	t.Parallel()
	readErr := errors.New("intent record unreadable")
	unreadable := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, readErr }
	_, _, _, err := tailSeatPictureReading(tailSeatTown(t), unreadable)
	if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "gastown/polecats/ember") {
		t.Fatalf("tailSeatPictureReading() error = %v, want %v naming gastown/polecats/ember", err, readErr)
	}
}

// TestAgentBeadRetireTailSeatsRecord pins that a seat whose record answers is
// counted and named from the injected seat read alone: the agent-bead listing is
// empty, so the hook cannot come from it.
func TestAgentBeadRetireTailSeatsRecord(t *testing.T) {
	t.Parallel()
	record := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) {
		return &beads.AgentFields{AgentState: "working", HookBead: "gt-retire-work"}, nil
	}
	used, _, pairs, err := tailSeatPictureReading(tailSeatTown(t), record)
	if err != nil || used != 1 || len(pairs) != 1 || pairs[0] != "gastown/ember:gt-retire-work" {
		t.Fatalf("tailSeatPictureReading() = used %d, pairs %v, %v; want 1 and [gastown/ember:gt-retire-work]", used, pairs, err)
	}
}

// TestAgentBeadRetireTailSeatsSilentAndError pins the two edges of the seat
// read: a seat whose record answers nothing holds no work, and a read that
// fails is an error naming the seat.
func TestAgentBeadRetireTailSeatsSilentAndError(t *testing.T) {
	t.Parallel()
	t.Run("a silent record holds nothing", func(t *testing.T) {
		t.Parallel()
		silent := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, nil }
		used, _, pairs, err := tailSeatPictureReading(tailSeatTown(t), silent)
		if err != nil || used != 0 || len(pairs) != 0 {
			t.Fatalf("tailSeatPictureReading() = used %d, pairs %v, %v; want 0 and none", used, pairs, err)
		}
	})
	t.Run("a failing read names the seat", func(t *testing.T) {
		t.Parallel()
		readErr := errors.New("intent record unreadable")
		failing := func(string, string, string, *beads.AgentFields) (*beads.AgentFields, error) { return nil, readErr }
		_, _, _, err := tailSeatPictureReading(tailSeatTown(t), failing)
		if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "gastown/polecats/ember") {
			t.Fatalf("tailSeatPictureReading() error = %v, want %v naming gastown/polecats/ember", err, readErr)
		}
	})
}
