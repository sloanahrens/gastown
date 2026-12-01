package intent

import (
	"os"
	"testing"
	"time"
)

var resumedAt = time.Date(2026, 11, 29, 14, 0, 0, 0, time.UTC)

// TestMarkResumedClears: no turn facts remain and every other field stays.
func TestMarkResumedClears(t *testing.T) {
	t.Parallel()
	town, ended := t.TempDir(), resumedAt.Add(-time.Minute)
	seed(t, town, func(r *Record) {
		r.SlungBead, r.SlungAt = "gt-abc", resumedAt.Add(-time.Hour)
		r.TurnState, r.ExitType, r.CleanupStatus, r.TurnEndedAt = "done", "COMPLETED", "clean", ended
		r.WorkBead, r.LastWorkBead, r.SubmittedAt, r.Agent = "gt-abc", "gt-abc", ended, "deepseek-flash"
	})
	must(t, MarkResumed(town, polecat, "gt sling", resumedAt))
	rec, err := Read(town, polecat)
	must(t, err)
	if !rec.SlungAt.Equal(resumedAt) || !rec.TurnEndedAt.IsZero() || rec.TurnState != "" || rec.ExitType != "" || rec.SlungBead != "gt-abc" || rec.CleanupStatus != "clean" || rec.LastWorkBead != "gt-abc" || rec.WorkBead != "gt-abc" || !rec.SubmittedAt.Equal(ended) || rec.Agent != "deepseek-flash" || rec.Actor != "gt sling" || !rec.UpdatedAt.Equal(resumedAt) {
		t.Fatalf("record = %+v, want SlungAt %s, no turn facts, every other field unchanged", rec, resumedAt)
	}
}

// TestMarkResumedSkips: a held, unslung, turnless or absent record is not written.
func TestMarkResumedSkips(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, record string }{
		{"held_record", `{"desired":"park","slung_bead":"gt-abc","turn_ended_at":"2026-11-29T13:59:00Z"}`},
		{"no_slung_bead", `{"turn_state":"done","turn_ended_at":"2026-11-29T13:59:00Z"}`},
		{"no_ended_turn", `{"slung_bead":"gt-abc","slung_at":"2026-11-29T13:00:00Z"}`},
		{"absent_record", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			town := t.TempDir()
			if c.record == "" { // absent: seed would write the record
				must(t, MarkResumed(town, polecat, "gt sling", resumedAt))
				if _, err := os.Stat(polecat.Path(town)); !os.IsNotExist(err) {
					t.Fatalf("absent record was written (stat err %v)", err)
				}
				return
			}
			seed(t, town, func(*Record) {}) // makes the record's directory
			must(t, os.WriteFile(polecat.Path(town), []byte(c.record), 0o644))
			must(t, MarkResumed(town, polecat, "gt sling", resumedAt))
			if after, err := os.ReadFile(polecat.Path(town)); err != nil || string(after) != c.record {
				t.Fatalf("skipped record rewritten: %s (read error %v)", after, err)
			}
		})
	}
}

// TestMarkResumedOldNote: a note that ended before the resume is refused.
func TestMarkResumedOldNote(t *testing.T) {
	t.Parallel()
	town, ended := t.TempDir(), resumedAt.Add(-time.Minute)
	seed(t, town, func(r *Record) { r.SlungBead, r.SlungAt, r.TurnState = "gt-abc", resumedAt.Add(-time.Hour), "done" })
	must(t, MarkResumed(town, polecat, "gt sling", resumedAt))
	note := TurnEnd{TurnState: "stuck", ExitType: "ESCALATED", CleanupStatus: "clean", WorkBead: "gt-abc"}
	must(t, IngestTurnEnd(town, polecat, note, ended, "bead note", resumedAt.Add(time.Minute)))
	rec, err := Read(town, polecat)
	must(t, err)
	if rec.TurnState != "" || rec.ExitType != "" || !rec.TurnEndedAt.IsZero() {
		t.Fatalf("record = %+v, want the stale note ignored", rec)
	}
}

// TestMarkResumedUnreadable: an unparseable record errors and is left as it was.
func TestMarkResumedUnreadable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	seed(t, town, func(*Record) {}) // makes the record's directory
	must(t, os.WriteFile(polecat.Path(town), []byte("{not json"), 0o644))
	err := MarkResumed(town, polecat, "gt sling", resumedAt)
	after, readErr := os.ReadFile(polecat.Path(town))
	if err == nil || readErr != nil || string(after) != "{not json" {
		t.Fatalf("MarkResumed(err %v) on an unreadable record; file now %s (read error %v)", err, after, readErr)
	}
}
