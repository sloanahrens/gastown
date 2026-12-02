package daemon

import (
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
)

// slungRecordAnswer answers slungAt for a seat whose log names no sling, with
// rec as its intent-record read and its agent bead dated at updated (nil: none).
func slungRecordAnswer(t *testing.T, rec intent.Record, recErr error, updated *time.Time) (time.Time, bool) {
	t.Helper()
	town := t.TempDir()
	seat := overrunSeat{Rig: "gastown", Polecat: "nux", Bead: "gt-abc12"}
	id := beads.PolecatBeadIDWithPrefix(beads.GetPrefixForRig(town, seat.Rig), seat.Rig, seat.Polecat)
	var issue *beads.Issue
	if updated != nil {
		issue = &beads.Issue{ID: id, UpdatedAt: updated.Format(time.RFC3339)}
	}
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0), openWorkBeads: workBeadStore{id: issue}.open}
	r := &overrunSlungReader{d: d, readRecord: func(overrunSeat) (intent.Record, error) { return rec, recErr }}
	return r.slungAt(seat)
}

// A recorded sling time with no dispatch event answers that time (gt-22fvid).
func TestOverrunSlungRecordRecord(t *testing.T) {
	t.Parallel()
	slung := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	got, ok := slungRecordAnswer(t, intent.Record{SlungAt: slung}, nil, nil)
	if !ok || !got.Equal(slung) {
		t.Fatalf("slungAt = %v, %v; want the record's sling time %v", got, ok, slung)
	}
}

// A silent record keeps the agent bead's update time (gt-22fvid).
func TestOverrunSlungRecordSilent(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	got, ok := slungRecordAnswer(t, intent.Record{}, nil, &updated)
	if !ok || !got.Equal(updated) {
		t.Fatalf("slungAt = %v, %v; want the agent bead's update time %v", got, ok, updated)
	}
}

// An unreadable record answers no time, never the agent bead's (gt-22fvid).
func TestOverrunSlungRecordUnreadable(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	got, ok := slungRecordAnswer(t, intent.Record{}, errors.New("record is unreadable"), &updated)
	if ok {
		t.Fatalf("slungAt = %v, true; want no time for an unreadable record", got)
	}
}
