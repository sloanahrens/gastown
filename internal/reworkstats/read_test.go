package reworkstats

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
)

// writeReadFile writes body at dir/name for a reader test.
func writeReadFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestReadLandingsMissingDirectoryIsATownThatHasNotLanded: no directory is no
// records and no error, so a new town is not a failed read.
func TestReadLandingsMissingDirectoryIsATownThatHasNotLanded(t *testing.T) {
	t.Parallel()
	recs, bad, err := ReadLandings(filepath.Join(t.TempDir(), "absent"))
	if err != nil || len(recs) != 0 || bad != 0 {
		t.Fatalf("ReadLandings(absent) = %d records, %d bad, %v; want none and no error", len(recs), bad, err)
	}
}

// TestReadLandingsReadsLedgersAndSkipsTheReviewLogAndDirectories: every rig's
// .jsonl ledger counts, the review log in the same directory does not, and a
// line that is not a record is counted, not dropped silently.
func TestReadLandingsReadsLedgersAndSkipsTheReviewLogAndDirectories(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeReadFile(t, dir, "gastown.jsonl", `{"bead":"gt-a","rig":"gastown","landed_at":"2026-11-02T12:00:00Z"}`+"\nnot json\n")
	writeReadFile(t, dir, "om.jsonl", `{"bead":"om-b","rig":"om","landed_at":"2026-11-03T12:00:00Z"}`+"\n")
	writeReadFile(t, dir, land.ReviewsFileName, `{"bead":"gt-zzz","rig":"gastown"}`+"\n")
	writeReadFile(t, dir, "notes.txt", "not a ledger\n")
	if err := os.Mkdir(filepath.Join(dir, "backoff.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}

	recs, bad, err := ReadLandings(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range recs {
		got[r.Bead] = true
	}
	if len(recs) != 2 || !got["gt-a"] || !got["om-b"] {
		t.Fatalf("records = %+v, want gt-a and om-b only", recs)
	}
	if bad != 1 {
		t.Errorf("bad lines = %d, want the one line that is not a record", bad)
	}
}

// TestReadLandingsDoesNotReadTheTownRejectionsLedger: a rejection appended for
// the town is written in a rejections subdirectory of the landings directory,
// which the landing reader skips, so it returns only the one landing in the
// rig's ledger.
func TestReadLandingsDoesNotReadTheTownRejectionsLedger(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	ledger, err := landings.Path(town, "gastown")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(ledger)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeReadFile(t, dir, filepath.Base(ledger), `{"bead":"gt-a","rig":"gastown","landed_at":"2026-11-02T12:00:00Z"}`+"\n")
	err = land.TownRejectionsFile(town).Append(land.RejectionRecord{
		BeadID: "gt-b",
		Rig:    "gastown",
		Kind:   "gate",
		Agent:  "nux",
		Branch: "polecat/nux/gt-b",
		Head:   "h1",
		At:     time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	recs, bad, err := ReadLandings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Bead != "gt-a" || bad != 0 {
		t.Fatalf("ReadLandings = %+v, %d bad, want only the landing gt-a", recs, bad)
	}
}

// TestReadReviewsSkipsQueueAndBlankLinesAndCountsTheUnreadable: a queue line and
// a blank line are not verdicts and not unreadable, and a line that is not JSON
// is counted so a lost verdict is never read as fewer rounds.
func TestReadReviewsSkipsQueueAndBlankLinesAndCountsTheUnreadable(t *testing.T) {
	t.Parallel()
	path := writeReadFile(t, t.TempDir(), land.ReviewsFileName,
		`{"bead":"gt-a","verdict":"approve"}`+"\n"+
			`{"followup_queue":{"n":1}}`+"\n\n"+
			"garbage\n")

	recs, unreadable, err := ReadReviews(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].BeadID != "gt-a" {
		t.Errorf("records = %+v, want the one verdict", recs)
	}
	if unreadable != 1 {
		t.Errorf("unreadable = %d, want only the garbage line", unreadable)
	}
}

// TestReadReviewsCountsAnOverLongLineBetweenVerdicts: a line past the scan bound
// counts as unreadable and the verdicts around it still read.
func TestReadReviewsCountsAnOverLongLineBetweenVerdicts(t *testing.T) {
	t.Parallel()
	long := `{"bead":"gt-long","verdict":"approve","pad":"` + strings.Repeat("x", (1<<20)+1) + `"}`
	path := writeReadFile(t, t.TempDir(), land.ReviewsFileName,
		`{"bead":"gt-a","verdict":"approve"}`+"\n"+long+"\n"+
			`{"bead":"gt-b","verdict":"approve"}`+"\n")
	recs, unreadable, err := ReadReviews(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].BeadID != "gt-a" || recs[1].BeadID != "gt-b" {
		t.Errorf("records = %+v, want the verdicts gt-a and gt-b", recs)
	}
	if unreadable != 1 {
		t.Errorf("unreadable = %d, want the one over-long line", unreadable)
	}
}

// TestReadReviewsMissingLogIsATownNeverReviewed: no file is no records and no
// error.
func TestReadReviewsMissingLogIsATownNeverReviewed(t *testing.T) {
	t.Parallel()
	recs, unreadable, err := ReadReviews(filepath.Join(t.TempDir(), "absent.jsonl"))
	if err != nil || len(recs) != 0 || unreadable != 0 {
		t.Fatalf("ReadReviews(absent) = %d, %d, %v; want none and no error", len(recs), unreadable, err)
	}
}

// TestReadRejections: a missing ledger is no records, a blank line is no
// record, an unreadable line is counted and a ledger that cannot be opened or
// read is an error.
func TestReadRejections(t *testing.T) {
	t.Parallel()
	valid := `{"bead":"gt-a","rig":"gastown","kind":"gate","agent":"sbx-flash","branch":"b","head":"h1"}` + "\n"
	tests := []struct {
		name    string
		path    func(t *testing.T) string
		want    []land.RejectionRecord
		wantBad int
		wantErr string
	}{
		{
			name: "missing ledger is no records",
			path: func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.jsonl") },
		},
		{
			name: "unreadable line is counted and blank line skipped",
			path: func(t *testing.T) string {
				return writeReadFile(t, t.TempDir(), "rejections.jsonl", valid+"\ngarbage\n\n")
			},
			want:    []land.RejectionRecord{{BeadID: "gt-a", Rig: "gastown", Kind: "gate", Agent: "sbx-flash", Branch: "b", Head: "h1"}},
			wantBad: 1,
		},
		{
			name: "an over-long line is counted between two records",
			path: func(t *testing.T) string {
				second := `{"bead":"gt-b","rig":"gastown","kind":"conflict","agent":"sbx-haiku","branch":"b","head":"h2"}` + "\n"
				return writeReadFile(t, t.TempDir(), "rejections.jsonl",
					valid+strings.Repeat("x", (1<<20)+1)+"\n"+second)
			},
			want: []land.RejectionRecord{
				{BeadID: "gt-a", Rig: "gastown", Kind: "gate", Agent: "sbx-flash", Branch: "b", Head: "h1"},
				{BeadID: "gt-b", Rig: "gastown", Kind: "conflict", Agent: "sbx-haiku", Branch: "b", Head: "h2"},
			},
			wantBad: 1,
		},
		{
			name: "a path that cannot be opened is an error",
			path: func(t *testing.T) string {
				return filepath.Join(writeReadFile(t, t.TempDir(), "file", "x"), "rejections.jsonl")
			},
			wantErr: "opening the rejection records",
		},
		{
			name: "a ledger that cannot be read is an error",
			path: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "rejections.jsonl")
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				return path
			},
			wantErr: "reading the rejection records",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recs, bad, err := ReadRejections(tt.path(t))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(recs, tt.want) || bad != tt.wantBad {
				t.Errorf("ReadRejections = %+v, %d unreadable, want %+v, %d", recs, bad, tt.want, tt.wantBad)
			}
		})
	}
}
