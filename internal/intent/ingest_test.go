package intent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var ingestSlung = time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC)

func TestIngestTurnEndWrites(t *testing.T) {
	t.Parallel()
	ended, note := ingestSlung.Add(time.Hour), TurnEnd{TurnState: "done", ExitType: "COMPLETED", CleanupStatus: "clean", WorkBead: "gt-work"}
	for _, held := range []bool{false, true} {
		town := t.TempDir()
		seed(t, town, func(r *Record) { r.SlungAt, r.WorkBead, r.Frozen = ingestSlung, "gt-landing", held })
		must(t, IngestTurnEnd(town, polecat, note, ended, "bead note", ended))
		rec, err := Read(town, polecat)
		must(t, err)
		if rec.TurnState != "done" || rec.ExitType != "COMPLETED" || rec.CleanupStatus != "clean" || rec.LastWorkBead != "gt-work" ||
			!rec.TurnEndedAt.Equal(ended) || rec.WorkBead != "gt-landing" || rec.Held() != held {
			t.Fatalf("held=%v record = %+v, want the four facts, TurnEndedAt %s, WorkBead kept, Held()=%v", held, rec, ended, held)
		}
	}
}

func TestIngestTurnEndCleanupOnly(t *testing.T) {
	t.Parallel()
	ended, town := ingestSlung.Add(time.Hour), t.TempDir()
	seed(t, town, func(r *Record) {
		r.SlungAt, r.TurnState, r.ExitType, r.CleanupStatus = ingestSlung, "done", "COMPLETED", "clean"
		r.LastWorkBead, r.WorkBead, r.Actor, r.UpdatedAt = "gt-work", "gt-landing", "gt done", ingestSlung
	})
	must(t, IngestTurnEnd(town, polecat, TurnEnd{CleanupStatus: "has_uncommitted"}, ended, "bead note", ended))
	after, err := Read(town, polecat)
	must(t, err)
	if after.CleanupStatus != "has_uncommitted" || !after.TurnEndedAt.Equal(ended) {
		t.Fatalf("record = %+v, want the cleanup status and TurnEndedAt written", after)
	}
	if after.TurnState != "done" || after.ExitType != "COMPLETED" || after.LastWorkBead != "gt-work" || after.WorkBead != "gt-landing" ||
		after.Actor != "gt done" || !after.UpdatedAt.Equal(ingestSlung) || !after.SlungAt.Equal(ingestSlung) {
		t.Fatalf("record = %+v, want every other fact left alone", after)
	}
}

func TestIngestTurnEndIgnored(t *testing.T) {
	t.Parallel()
	note, later := TurnEnd{TurnState: "done", ExitType: "COMPLETED", CleanupStatus: "clean", WorkBead: "gt-work"}, ingestSlung.Add(2*time.Hour)
	for _, c := range []struct {
		name, record string
		ended        time.Time
	}{
		{"no_slung_at", `{"version": 0, "desired": "run", "future_key": true}`, later},
		{"ended_before_slung", `{"slung_at":"2026-11-29T13:00:00Z"}`, ingestSlung.Add(-time.Second)},
		{"ended_equal_to_turn_ended_at", `{"slung_at":"2026-11-29T13:00:00Z","turn_ended_at":"2026-11-29T15:00:00Z"}`, later},
		{"ended_before_turn_ended_at", `{"slung_at":"2026-11-29T13:00:00Z","turn_ended_at":"2026-11-29T16:00:00Z"}`, later},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Each record is non-canonical JSON, so equal bytes prove no write.
			town := t.TempDir()
			seed(t, town, func(*Record) {}) // creates the record's directory
			must(t, os.WriteFile(polecat.Path(town), []byte(c.record), 0o644))
			must(t, IngestTurnEnd(town, polecat, note, c.ended, "bead note", later))
			after, err := os.ReadFile(polecat.Path(town))
			must(t, err)
			if string(after) != c.record {
				t.Fatalf("ignored note rewrote the record: %s", after)
			}
		})
	}
}

func TestIngestTurnEndUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seed(t, town, func(*Record) {}) // creates the record's directory
	must(t, os.WriteFile(polecat.Path(town), []byte("{not json"), 0o644))
	if err := IngestTurnEnd(town, polecat, TurnEnd{CleanupStatus: "clean"}, ingestSlung.Add(time.Hour), "bead note", ingestSlung); err == nil {
		t.Fatal("IngestTurnEnd on an unreadable record = nil, want an error")
	}
	if after, err := os.ReadFile(polecat.Path(town)); err != nil || string(after) != "{not json" {
		t.Fatalf("unreadable record was rewritten: %s (read error %v)", after, err)
	}
}

func TestIngestTurnEndLocked(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	lockPath := polecat.lockPath(town)
	must(t, os.MkdirAll(filepath.Dir(lockPath), 0o755))
	// A self-pointing link makes the open fail for every uid on Linux and macOS
	// alike; a directory fails it only on Linux.
	must(t, os.Symlink(lockPath, lockPath))
	if err := IngestTurnEnd(town, polecat, TurnEnd{CleanupStatus: "clean"}, ingestSlung, "bead note", ingestSlung); err == nil {
		t.Fatal("IngestTurnEnd without the record lock = nil, want an error")
	}
}
