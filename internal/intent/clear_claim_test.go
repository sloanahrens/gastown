package intent

import (
	"os"
	"testing"
	"time"
)

var clearClaimAt = time.Date(2026, 11, 30, 9, 30, 0, 0, time.UTC)

// TestClearClaimClears: the matching claim's bead and time go, the rest stays.
func TestClearClaimClears(t *testing.T) {
	t.Parallel()
	town, slungAt := t.TempDir(), clearClaimAt.Add(-time.Hour)
	seed(t, town, func(r *Record) { r.Agent, r.SlungBead, r.SlungAt = "deepseek-flash", "gt-abc", slungAt })
	cleared, err := ClearClaim(town, polecat, " gt-abc ", "gt sling", clearClaimAt)
	rec, rerr := Read(town, polecat)
	if err != nil || rerr != nil || !cleared || rec.SlungBead != "" || !rec.SlungAt.IsZero() ||
		rec.Agent != "deepseek-flash" || rec.Actor != "gt sling" || !rec.UpdatedAt.Equal(clearClaimAt) {
		t.Fatalf("cleared=%v record=%+v errors=%v/%v, want the claim cleared and the other fields kept", cleared, rec, err, rerr)
	}
}

// TestClearClaimSkips: a record that does not hold the open claim is left as it
// is and answers false.
func TestClearClaimSkips(t *testing.T) {
	t.Parallel()
	slungAt := clearClaimAt.Add(-time.Hour)
	for name, set := range map[string]func(*Record){
		"another_bead":  func(r *Record) { r.SlungBead, r.SlungAt = "gt-other", slungAt },
		"finished_turn": func(r *Record) { r.SlungBead, r.SlungAt, r.TurnState = "gt-abc", slungAt, "done" },
		"held":          func(r *Record) { r.SlungBead, r.SlungAt, r.Desired = "gt-abc", slungAt, DesiredPark },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			seed(t, town, set)
			before, berr := os.ReadFile(polecat.Path(town))
			cleared, err := ClearClaim(town, polecat, "gt-abc", "gt sling", clearClaimAt)
			after, aerr := os.ReadFile(polecat.Path(town))
			if berr != nil || err != nil || aerr != nil || cleared || string(after) != string(before) {
				t.Fatalf("%s: cleared=%v record=%s errors=%v/%v/%v, want unchanged and false", name, cleared, after, berr, err, aerr)
			}
		})
	}
	t.Run("absent_record", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		cleared, err := ClearClaim(town, polecat, "gt-abc", "gt sling", clearClaimAt)
		if err != nil || cleared {
			t.Fatalf("absent record: cleared=%v err=%v, want false and no error", cleared, err)
		}
		if _, err := os.Stat(polecat.Path(town)); !os.IsNotExist(err) {
			t.Fatalf("absent record written (stat err %v)", err)
		}
	})
}

// TestClearClaimRefused: a blank bead and an unreadable record are errors.
func TestClearClaimRefused(t *testing.T) {
	t.Parallel()
	t.Run("blank_bead", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		if _, err := ClearClaim(town, polecat, "  ", "gt sling", clearClaimAt); err == nil {
			t.Fatal("blank bead: want an error")
		}
		if _, err := os.Stat(polecat.Path(town)); !os.IsNotExist(err) {
			t.Fatalf("blank bead wrote a record (stat err %v)", err)
		}
	})
	t.Run("unreadable_record", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		seed(t, town, func(*Record) {})
		must(t, os.WriteFile(polecat.Path(town), []byte("{not json"), 0o644))
		if _, err := ClearClaim(town, polecat, "gt-abc", "gt sling", clearClaimAt); err == nil {
			t.Fatal("unreadable record: want an error")
		}
		if after, err := os.ReadFile(polecat.Path(town)); err != nil || string(after) != "{not json" {
			t.Fatalf("unreadable record rewritten: %s (read error %v)", after, err)
		}
	})
}
