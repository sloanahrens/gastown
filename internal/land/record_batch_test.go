package land

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// TestRecordLandedNamesItsBatch: recordLanded writes a Result's BatchBeads to
// the landings file, and the bead's landing note does not render them.
func TestRecordLandedNamesItsBatch(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	batch := []string{"gt-abc", "gt-def"}
	res := Result{Base: f.base, LandedCommit: f.work.Head, BatchBeads: batch}
	if _, err := l.recordLanded(f.git.Open(f.repo), f.work, f.base, res); err != nil {
		t.Fatalf("recordLanded: %v", err)
	}
	lines := f.landingLines()
	if len(lines) != 1 {
		t.Fatalf("landings file holds %d records; want 1", len(lines))
	}
	var rec LandingRecord
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("decoding the landing record: %v", err)
	}
	if !slices.Equal(rec.BatchBeads, batch) {
		t.Errorf("record batch_beads = %v; want %v", rec.BatchBeads, batch)
	}
	if b := f.bead(); strings.Contains(b.Notes, "batch_beads") {
		t.Errorf("the landing note renders batch_beads:\n%s", b.Notes)
	}
}

// TestRecordLandedWithoutBatchOmitsTheKey: a landing with no BatchBeads writes
// no batch_beads key to the landings file.
func TestRecordLandedWithoutBatchOmitsTheKey(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	res := Result{Base: f.base, LandedCommit: f.work.Head}
	if _, err := l.recordLanded(f.git.Open(f.repo), f.work, f.base, res); err != nil {
		t.Fatalf("recordLanded: %v", err)
	}
	lines := f.landingLines()
	if len(lines) != 1 {
		t.Fatalf("landings file holds %d records; want 1", len(lines))
	}
	if strings.Contains(lines[0], "batch_beads") {
		t.Errorf("single landing record names batch_beads: %s", lines[0])
	}
}

// TestRecordLandedFailedWriteIsARecordError: a failed durable write and a
// failed bead write each return a *RecordError carrying the Result, leaving
// the bead ready to land.
func TestRecordLandedFailedWriteIsARecordError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fail func(t *testing.T, f *landFixture, l *Lander)
	}{
		{
			name: "the durable write fails",
			fail: func(t *testing.T, f *landFixture, l *Lander) {
				lf, err := RigLandingsFile(f.town, "gastown")
				if err != nil {
					t.Fatal(err)
				}
				lf.write = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
				l.Landings = lf
			},
		},
		{
			name: "the bead write fails",
			fail: func(_ *testing.T, f *landFixture, l *Lander) {
				l.Beads = updateFails{f.bd}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l := f.lander()
			tc.fail(t, f, l)
			res := Result{Base: f.base, LandedCommit: f.work.Head}
			got, err := l.recordLanded(f.git.Open(f.repo), f.work, f.base, res)
			var recErr *RecordError
			if !errors.As(err, &recErr) {
				t.Fatalf("recordLanded = %v, want *RecordError", err)
			}
			if got.LandedCommit != res.LandedCommit {
				t.Errorf("returned result landed commit = %q; want %q", got.LandedCommit, res.LandedCommit)
			}
			if b := f.bead(); b.Status == "closed" || !beads.HasLabel(b, LabelReadyToLand) {
				t.Errorf("the bead changed after a failed record write: status=%s labels=%v", b.Status, b.Labels)
			}
		})
	}
}
