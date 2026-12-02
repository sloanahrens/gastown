package intent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var claimedAt = time.Date(2026, 11, 30, 9, 30, 0, 0, time.UTC)

// TestRecordClaimWrites: one call sets the agent, the slung bead and the slung
// time, and clears the previous session's facts the way MarkSlung does.
func TestRecordClaimWrites(t *testing.T) {
	t.Parallel()
	town, ended := t.TempDir(), claimedAt.Add(-time.Hour)
	seed(t, town, func(r *Record) {
		r.Agent, r.Progress, r.SandboxOwed = "old-agent", &Progress{PaneHash: "abc"}, true
		r.SlungBead, r.SlungAt, r.TurnEndedAt = "gt-old", ended, ended
		r.TurnState, r.ExitType, r.CleanupStatus = "done", "COMPLETED", "clean"
		r.WorkBead, r.SubmittedAt = "gt-old", ended
		r.LastWorkBead = "gt-old"
		r.Desired = DesiredSubmitted
	})
	must(t, RecordClaim(town, polecat, " deepseek-flash ", " gt-abc ", "gt sling", claimedAt))
	rec, err := Read(town, polecat)
	must(t, err)
	if rec.Agent != "deepseek-flash" || rec.SlungBead != "gt-abc" || !rec.SlungAt.Equal(claimedAt) ||
		!rec.TurnEndedAt.IsZero() || rec.TurnState != "" || rec.ExitType != "" || rec.CleanupStatus != "" ||
		rec.WorkBead != "" || !rec.SubmittedAt.IsZero() || rec.Progress != nil || rec.SandboxOwed {
		t.Fatalf("record = %+v, want agent deepseek-flash, slung gt-abc at %s, previous session cleared", rec, claimedAt)
	}
	if rec.Desired != DesiredSubmitted || rec.LastWorkBead != "gt-old" || rec.Actor != "gt sling" || !rec.UpdatedAt.Equal(claimedAt) {
		t.Fatalf("record = %+v, want desired and LastWorkBead left as MarkSlung leaves them, actor and UpdatedAt set", rec)
	}
}

// TestRecordClaimBlankBead: a blank bead records the agent with no slung bead,
// so a seat allocated ahead of its work carries no stale claim.
func TestRecordClaimBlankBead(t *testing.T) {
	t.Parallel()
	town, ended := t.TempDir(), claimedAt.Add(-time.Hour)
	seed(t, town, func(r *Record) { r.SlungBead, r.SlungAt = "gt-old", ended })
	must(t, RecordClaim(town, polecat, "deepseek-flash", "  ", "gt sling", claimedAt))
	rec, err := Read(town, polecat)
	must(t, err)
	if rec.Agent != "deepseek-flash" || rec.SlungBead != "" || !rec.SlungAt.IsZero() {
		t.Fatalf("record = %+v, want agent deepseek-flash and no slung bead", rec)
	}
}

// TestRecordClaimHeld: a parked record is left as it is.
func TestRecordClaimHeld(t *testing.T) {
	t.Parallel()
	town, slungAt := t.TempDir(), claimedAt.Add(-time.Hour)
	seed(t, town, func(r *Record) {
		r.Desired, r.Reason = DesiredPark, "operator inspecting"
		r.Agent, r.SlungBead, r.SlungAt = "old-agent", "gt-old", slungAt
	})
	must(t, RecordClaim(town, polecat, "deepseek-flash", "gt-abc", "gt sling", claimedAt))
	rec, err := Read(town, polecat)
	must(t, err)
	if rec.Desired != DesiredPark || rec.Reason != "operator inspecting" ||
		rec.Agent != "old-agent" || rec.SlungBead != "gt-old" || !rec.SlungAt.Equal(slungAt) {
		t.Fatalf("held record was written to: %+v", rec)
	}
}

// TestRecordClaimUnwritable: a record that cannot be written returns an error.
func TestRecordClaimUnwritable(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	// The record path is a directory, so the atomic write cannot replace it.
	must(t, os.MkdirAll(filepath.Join(town, ".runtime", "agents", "gastown"), 0o755))
	must(t, os.Mkdir(polecat.Path(town), 0o755))
	if err := RecordClaim(town, polecat, "deepseek-flash", "gt-abc", "gt sling", claimedAt); err == nil {
		t.Fatal("record path is a directory: want a write error")
	}
}
