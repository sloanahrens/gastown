package intent

import (
	"os"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func seed(t *testing.T, town string, fn func(*Record)) {
	t.Helper()
	_, err := Update(town, polecat, func(r *Record) error { fn(r); return nil })
	must(t, err)
}

// TestSlungBeadRecorded: the sling records the bead and zeroes TurnEndedAt.
func TestSlungBeadRecorded(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 11, 29, 13, 4, 18, 0, time.UTC)
	seed(t, town, func(r *Record) { r.WorkBead, r.TurnEndedAt = "gt-landing", now.Add(-time.Hour) })
	must(t, RecordSlungBead(town, polecat, "gt-abc", "gt sling", now))
	rec, err := Read(town, polecat)
	must(t, err)
	if rec.SlungBead != "gt-abc" || !rec.SlungAt.Equal(now) || !rec.TurnEndedAt.IsZero() || rec.WorkBead != "gt-landing" {
		t.Fatalf("record = %+v, want slung gt-abc at %s, no turn end, WorkBead kept", rec, now)
	}
}

// TestSlungBeadRefused: blank, held and unreadable record rows.
func TestSlungBeadRefused(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 13, 4, 18, 0, time.UTC)
	t.Run("blank_bead", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		if err := RecordSlungBead(town, polecat, "  ", "gt sling", now); err == nil {
			t.Fatal("blank bead: want an error")
		}
		if _, err := os.Stat(polecat.Path(town)); !os.IsNotExist(err) {
			t.Fatalf("blank bead wrote a record (stat err %v)", err)
		}
	})
	t.Run("held_record", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		seed(t, town, func(r *Record) { r.Desired, r.Reason = DesiredPark, "operator inspecting" })
		must(t, RecordSlungBead(town, polecat, "gt-abc", "gt sling", now))
		rec, err := Read(town, polecat)
		must(t, err)
		if rec.Desired != DesiredPark || rec.Reason != "operator inspecting" || rec.SlungBead != "" || !rec.SlungAt.IsZero() {
			t.Fatalf("a held record was written to: %+v", rec)
		}
	})
	t.Run("unreadable_record", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		must(t, os.MkdirAll(polecat.Path(town), 0o755))
		if err := RecordSlungBead(town, polecat, "gt-abc", "gt sling", now); err == nil {
			t.Fatal("unreadable record: want an error")
		}
	})
}

// TestSlungBeadClearedByMarkSlung: a new session clears the slung bead and turn end.
func TestSlungBeadClearedByMarkSlung(t *testing.T) {
	t.Parallel()
	town, now := t.TempDir(), time.Date(2026, 11, 29, 13, 4, 18, 0, time.UTC)
	seed(t, town, func(r *Record) {
		r.SlungBead, r.SlungAt, r.TurnEndedAt = "gt-abc", now.Add(-time.Hour), now.Add(-time.Minute)
	})
	must(t, MarkSlung(town, polecat, "deepseek-flash", "gt sling", now))
	rec, err := Read(town, polecat)
	must(t, err)
	if rec.SlungBead != "" || !rec.SlungAt.IsZero() || !rec.TurnEndedAt.IsZero() {
		t.Fatalf("record after MarkSlung = %+v, want slung bead and turn end zero", rec)
	}
}
