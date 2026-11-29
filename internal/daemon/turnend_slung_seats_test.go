package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
)

// seedIntentRecord files seat's intent record and applies set to it.
func seedIntentRecord(t *testing.T, town string, seat intent.Seat, set func(*intent.Record)) {
	t.Helper()
	if _, err := intent.Update(town, seat, func(r *intent.Record) error { set(r); return nil }); err != nil {
		t.Fatalf("seed %s: %v", seat, err)
	}
}

func mustWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestTurnEndSlungSeatsListed: a submitted, stopped or already-ingested
// polecat with a slung bead is listed without a directory; a no-slug record,
// a non-polecat record, a lock file and another rig are not.
func TestTurnEndSlungSeatsListed(t *testing.T) {
	t.Parallel()
	town, rig := t.TempDir(), "gastown"
	polecat := func(name string) intent.Seat { return intent.Seat{Rig: rig, Role: "polecat", Name: name} }
	seedIntentRecord(t, town, polecat("toast"), func(r *intent.Record) {
		r.SlungBead, r.Desired, r.TurnEndedAt = "gt-toast", intent.DesiredStop, turnEndIngestAt(1)
	})
	seedIntentRecord(t, town, polecat("cheedo"), func(r *intent.Record) { r.SlungBead, r.Desired = "gt-cheedo", intent.DesiredSubmitted })
	seedIntentRecord(t, town, polecat("furiosa"), func(r *intent.Record) {
		r.SlungBead, r.Desired, r.TurnEndedAt = "gt-furiosa", intent.DesiredPark, turnEndIngestAt(2)
	})
	seedIntentRecord(t, town, polecat("nux"), func(r *intent.Record) { r.Desired = intent.DesiredRun })
	seedIntentRecord(t, town, intent.Seat{Rig: rig, Role: "crew", Name: "furiosa"}, func(r *intent.Record) { r.SlungBead = "gt-crew" })
	seedIntentRecord(t, town, intent.Seat{Rig: "other", Role: "polecat", Name: "rictus"}, func(r *intent.Record) { r.SlungBead = "gt-other" })
	mustWrite(t, filepath.Join(constants.TownRuntimePath(town), "agents", rig, "polecat.furiosa.json.lock"), nil)
	got, err := slungPolecats(town, rig)
	if err != nil || strings.Join(got, ",") != "cheedo,furiosa,toast" {
		t.Fatalf("slungPolecats(%q) = %v, %v; want [cheedo furiosa toast], nil", rig, got, err)
	}
}

// TestTurnEndSlungSeatsFailures: an absent directory answers nothing, a rig
// path that is a file is an error, and an unreadable record is named, others listed.
func TestTurnEndSlungSeatsFailures(t *testing.T) {
	t.Parallel()
	if got, err := slungPolecats(t.TempDir(), "gastown"); err != nil || len(got) != 0 {
		t.Fatalf("absent directory: slungPolecats = %v, %v; want no names, nil", got, err)
	}
	town, rig := t.TempDir(), "gastown"
	mustWrite(t, filepath.Join(constants.TownRuntimePath(town), "agents", rig), []byte("not a directory"))
	if got, err := slungPolecats(town, rig); err == nil || got != nil {
		t.Fatalf("rig path as a file: slungPolecats = %v, %v; want nil, error", got, err)
	}
	town, rig = t.TempDir(), "gastown"
	seedIntentRecord(t, town, intent.Seat{Rig: rig, Role: "polecat", Name: "toast"}, func(r *intent.Record) { r.SlungBead = "gt-toast" })
	mustWrite(t, filepath.Join(constants.TownRuntimePath(town), "agents", rig, "polecat.furiosa.json"), []byte("{not json"))
	got, err := slungPolecats(town, rig)
	if err == nil || !strings.Contains(err.Error(), "furiosa") || strings.Join(got, ",") != "toast" {
		t.Fatalf("unreadable record: slungPolecats = %v, %v; want [toast] and an error naming furiosa", got, err)
	}
}
