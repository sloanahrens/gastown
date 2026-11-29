package cmd

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/intent"
)

var slungSeat = intent.Seat{Rig: "gastown", Role: "polecat", Name: "furiosa"}

// TestSlungSeatRecordWritesBead: the bead lands on the seat's record.
func TestSlungSeatRecordWritesBead(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 11, 29, 13, 31, 0, 0, time.UTC)
	recordSlungBead(town, slungSeat, "gt-abc", now, func(f string, a ...any) { t.Errorf(f, a...) })
	rec, err := intent.Read(town, slungSeat)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	if rec.SlungBead != "gt-abc" || !rec.SlungAt.Equal(now) || rec.Actor != "gt sling" {
		t.Fatalf("record = %+v, want the bead, its time and gt sling", rec)
	}
}

// TestSlungSeatRecordNoBead: an empty bead writes nothing and warns nothing.
func TestSlungSeatRecordNoBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	recordSlungBead(town, slungSeat, "", time.Date(2026, 11, 29, 13, 31, 0, 0, time.UTC), func(f string, a ...any) { t.Errorf(f, a...) })
	if _, err := os.Stat(slungSeat.Path(town)); !os.IsNotExist(err) {
		t.Fatalf("an empty bead wrote a record (stat err %v)", err)
	}
}

// TestSlungSeatRecordWriteFails: a failed write warns with the seat and error.
func TestSlungSeatRecordWriteFails(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 11, 29, 13, 31, 0, 0, time.UTC)
	if err := os.MkdirAll(slungSeat.Path(town), 0o755); err != nil {
		t.Fatal(err)
	}
	var said []string
	recordSlungBead(town, slungSeat, "gt-abc", now, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
	msg := strings.Join(said, " | ")
	if !strings.Contains(msg, slungSeat.String()) || !strings.Contains(msg, "reading intent record") {
		t.Fatalf("warnings = %v, want one naming the seat and the error", said)
	}
}
