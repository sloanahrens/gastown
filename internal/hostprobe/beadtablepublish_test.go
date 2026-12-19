package hostprobe

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestBeadTablePublishIsNilWhenTheFileHasNoKey: a version 3 file written before
// the field decodes with it nil, not a zero reading a caller could take for a
// completed publish.
func TestBeadTablePublishIsNilWhenTheFileHasNoKey(t *testing.T) {
	t.Parallel()
	now := testAt()
	path := writeProbes(t, fmt.Sprintf(`{"v":3,"at":%q,"mem_free_pct":{"value":94}}`, now.Format(time.RFC3339)))
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.BeadTablePublish != nil {
		t.Errorf("BeadTablePublish = %+v, want nil for a file without the key", *got.BeadTablePublish)
	}
}

// TestBeadTablePublishWithoutLastGoodKeepsZeroTimeAndErr: a reading that carries
// an err but no last_good decodes to the zero time with that err, so a failed
// publish is reported rather than read as a publish at the epoch.
func TestBeadTablePublishWithoutLastGoodKeepsZeroTimeAndErr(t *testing.T) {
	t.Parallel()
	now := testAt()
	const field = `{"value":{},"err":"x"}`
	path := writeProbes(t, fmt.Sprintf(`{"v":3,"at":%q,"bead_table_publish":%s}`, now.Format(time.RFC3339), field))
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.BeadTablePublish == nil {
		t.Fatalf("BeadTablePublish = nil, want the reading the file carries")
	}
	if !got.BeadTablePublish.Value.LastGood.IsZero() || got.BeadTablePublish.Err != "x" {
		t.Errorf("BeadTablePublish = %+v, want the zero last_good with the reading's err", *got.BeadTablePublish)
	}
}

// TestBeadTablePublishRoundTrips: a written probe carries its last_good through
// Read unchanged, so a publisher and a reader agree on the field.
func TestBeadTablePublishRoundTrips(t *testing.T) {
	t.Parallel()
	now := testAt()
	want := time.Date(2026, 12, 18, 6, 30, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "probes.json")
	if err := Write(path, Probes{At: now, BeadTablePublish: &Field[BeadTablePublish]{Value: BeadTablePublish{LastGood: want}}}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := Read(path, now, 3*time.Minute)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.BeadTablePublish == nil || got.BeadTablePublish.Err != "" {
		t.Fatalf("BeadTablePublish = %+v, want the reading with an empty err", got.BeadTablePublish)
	}
	if !got.BeadTablePublish.Value.LastGood.Equal(want) {
		t.Errorf("BeadTablePublish.Value.LastGood = %v, want %v", got.BeadTablePublish.Value.LastGood, want)
	}
}
