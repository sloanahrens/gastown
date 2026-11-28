package hostprobe

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestDesktopPruneIsNilWhenTheFileHasNoKey: a version 3 file written before the
// field decodes with it nil, not a zero reading a caller could take for a
// completed cleanup.
func TestDesktopPruneIsNilWhenTheFileHasNoKey(t *testing.T) {
	t.Parallel()
	now := testAt()
	path := writeProbes(t, fmt.Sprintf(`{"v":3,"at":%q,"mem_free_pct":{"value":94}}`, now.Format(time.RFC3339)))
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.DesktopPrune != nil {
		t.Errorf("DesktopPrune = %+v, want nil for a file without the key", *got.DesktopPrune)
	}
}

// TestDesktopPruneWithoutLastGoodKeepsZeroTimeAndErr: a reading that carries an
// err but no last_good decodes to the zero time with that err, so a failed
// cleanup is reported rather than read as a cleanup at the epoch.
func TestDesktopPruneWithoutLastGoodKeepsZeroTimeAndErr(t *testing.T) {
	t.Parallel()
	now := testAt()
	const field = `{"value":{},"err":"docker system prune: exit status 1"}`
	path := writeProbes(t, fmt.Sprintf(`{"v":3,"at":%q,"desktop_prune":%s}`, now.Format(time.RFC3339), field))
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.DesktopPrune == nil {
		t.Fatalf("DesktopPrune = nil, want the reading the file carries")
	}
	if !got.DesktopPrune.Value.LastGood.IsZero() || got.DesktopPrune.Err != "docker system prune: exit status 1" {
		t.Errorf("DesktopPrune = %+v, want the zero last_good with the reading's err", *got.DesktopPrune)
	}
}

// TestDesktopPruneRoundTrips: a written probe carries its last_good through
// Read unchanged, so a publisher and a reader agree on the field.
func TestDesktopPruneRoundTrips(t *testing.T) {
	t.Parallel()
	now := testAt()
	want := time.Date(2026, 11, 26, 17, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "probes.json")
	if err := Write(path, Probes{At: now, DesktopPrune: &Field[DesktopPrune]{Value: DesktopPrune{LastGood: want}}}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.DesktopPrune == nil || got.DesktopPrune.Err != "" {
		t.Fatalf("DesktopPrune = %+v, want the reading with an empty err", got.DesktopPrune)
	}
	if !got.DesktopPrune.Value.LastGood.Equal(want) {
		t.Errorf("DesktopPrune.Value.LastGood = %v, want %v", got.DesktopPrune.Value.LastGood, want)
	}
}
