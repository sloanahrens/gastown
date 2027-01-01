package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/landings"
)

func writeLandingRecords(t *testing.T, town string, recs []landings.Record) {
	t.Helper()
	path, err := landings.Path(town, "gastown")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, rec := range recs {
		if err := enc.Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestLandingCountWindow: landingCount counts the landings in (since, s.now]:
// a record exactly 24 hours old is outside the window, a record just inside
// counts, and one after the source's current time does not. An unset current
// time reads the clock.
func TestLandingCountWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	base := time.Now().UTC()
	at := func(d time.Duration) landings.Record {
		return landings.Record{Bead: "gt-x", Rig: "gastown", LandedAt: now.Add(d)}
	}
	tests := []struct {
		name        string
		recs        []landings.Record
		sNow, since time.Time
		want        int
	}{
		{"inside the window counts", []landings.Record{at(-23 * time.Hour), at(-time.Hour)}, now, now.Add(-24 * time.Hour), 2},
		{"exactly 24 hours old does not count", []landings.Record{at(-24 * time.Hour)}, now, now.Add(-24 * time.Hour), 0},
		{"just inside 24 hours counts", []landings.Record{at(-24*time.Hour + time.Second)}, now, now.Add(-24 * time.Hour), 1},
		{"after the current time does not count", []landings.Record{at(time.Minute)}, now, now.Add(-24 * time.Hour), 0},
		{"empty landings file counts zero", nil, now, now.Add(-24 * time.Hour), 0},
		{"unset current time reads the clock", []landings.Record{
			{Bead: "gt-x", Rig: "gastown", LandedAt: base.Add(-time.Minute)},
			{Bead: "gt-y", Rig: "gastown", LandedAt: base.Add(time.Hour)},
		}, time.Time{}, base.Add(-24 * time.Hour), 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeLandingRecords(t, town, tc.recs)
			s := &healthSources{d: &Daemon{config: &Config{TownRoot: town}}, now: tc.sNow}
			got, err := s.landingCount("gastown", tc.since)
			if err != nil || got != tc.want {
				t.Fatalf("landingCount = %d, err = %v, want %d", got, err, tc.want)
			}
		})
	}
}
