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

func TestSlungSeatRecordWritesBead(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 11, 29, 13, 31, 0, 0, time.UTC)
	recordSlungBead(town, slungSeat, "gt-abc", now, func(f string, a ...any) { t.Errorf("unexpected warning: %s", fmt.Sprintf(f, a...)) })
	rec, err := intent.Read(town, slungSeat)
	if err != nil || rec.SlungBead != "gt-abc" || !rec.SlungAt.Equal(now) || rec.Actor != "gt sling" {
		t.Fatalf("record = %+v, err %v, want the bead, its time and gt sling", rec, err)
	}
}

func TestSlungSeatRecordNoBead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 13, 31, 0, 0, time.UTC)
	for _, bead := range []string{"", "  \t\n"} {
		town := t.TempDir()
		recordSlungBead(town, slungSeat, bead, now, func(f string, a ...any) { t.Errorf("unexpected warning: %s", fmt.Sprintf(f, a...)) })
		if _, err := os.Stat(slungSeat.Path(town)); !os.IsNotExist(err) {
			t.Fatalf("bead %q wrote a record (stat err %v)", bead, err)
		}
	}
}

func TestSlungSeatRecordWriteFails(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 11, 29, 13, 31, 0, 0, time.UTC)
	if err := os.MkdirAll(slungSeat.Path(town), 0o755); err != nil {
		t.Fatal(err)
	}
	var said []string
	recordSlungBead(town, slungSeat, "gt-abc", now, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
	if len(said) != 1 || !strings.Contains(said[0], slungSeat.String()) {
		t.Fatalf("warnings = %v, want one naming the seat %s", said, slungSeat)
	}
}
