package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
)

// writeBackoffFile seeds one rig's snapshot in a town root.
func writeBackoffFile(t *testing.T, townRoot, rig string, st landings.BackoffState) {
	t.Helper()
	path, err := landings.BackoffPath(townRoot, rig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A landing that is failing in backoff is a Landings row carrying the stage,
// the run of failures, the next retry and the error, so the operator reads it
// where they read the landings (gt-fn9e6.44).
func TestBackoffRowsCarryTheFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	rows := backoffRows("gastown", landings.BackoffState{
		Rig: "gastown", At: now,
		Beads: []landings.BackoffRecord{{
			Bead: "gt-abc", Stage: "push", Failures: 3,
			NextTry: now.Add(4 * time.Minute), Error: "the pre-push hook refused land/gt-abc",
		}},
	})
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
	got := rows[0]
	if got.Outcome != "backoff" || got.Bead != "gt-abc" || got.Rig != "gastown" {
		t.Fatalf("row %+v, want a backoff row for gt-abc on gastown", got)
	}
	if got.Stage != "push" || got.Failures != 3 || got.Detail != "the pre-push hook refused land/gt-abc" {
		t.Fatalf("row %+v; want the stage, the count and the error", got)
	}
	if got.NextTry == nil || !got.NextTry.Equal(now.Add(4*time.Minute)) {
		t.Fatalf("row %+v; want the next retry", got)
	}
}

// The pane puts a failing landing above the day's finished rows, like the
// landings running now: it is not one of the day's results either. A rig whose
// snapshot is empty contributes nothing, and the rows are titled like the ones
// they join.
func TestWithBackoffRowsPutsThemOnTop(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	finished := []dashboard.LandingRow{{At: now, Bead: "gt-done", Outcome: "landed"}}

	if got := withBackoffRows(finished, nil, nil, nil); len(got) != 1 || got[0].Bead != "gt-done" {
		t.Fatalf("rows = %+v; want the finished rows alone with nothing failing", got)
	}

	backoff := []dashboard.LandingRow{{At: now, Bead: "gt-abc", Rig: "gastown", Outcome: "backoff"}}
	got := withBackoffRows(finished, backoff, func(rig, bead string) string { return rig + "/" + bead }, nil)
	if len(got) != 2 || got[0].Bead != "gt-abc" || got[1].Bead != "gt-done" {
		t.Fatalf("rows = %+v; want the failing landing above the finished one", got)
	}
	if got[0].Title != "gastown/gt-abc" {
		t.Errorf("title %q, want the bead named like the rows below it", got[0].Title)
	}
}

// A landing the worker keeps retrying names the polecat or crew member its
// submitted branch names, like a rejected row: a landing in backoff is one that
// was submitted and is not clearing, and the bead's current holder is not who
// submitted it. A bead with no submission record keeps the dash (gt-gclus).
func TestWithBackoffRowsNamesTheSubmitter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	backoff := []dashboard.LandingRow{
		{At: now, Bead: "gt-polecat", Rig: "gastown", Outcome: "backoff"},
		{At: now, Bead: "gt-crew", Rig: "gastown", Outcome: "backoff"},
		{At: now, Bead: "gt-quiet", Rig: "gastown", Outcome: "backoff"},
	}
	who := landingNames{}.withSubmissions([]land.SubmissionRecord{
		{Rig: "gastown", Bead: "gt-polecat", Branch: "polecat/agate/gt-polecat+1", SeenAt: now.Add(-time.Hour)},
		{Rig: "gastown", Bead: "gt-crew", Branch: "crew/heron/gt-crew", SeenAt: now.Add(-time.Hour)},
	}).who

	got := withBackoffRows(nil, backoff, nil, who)
	for bead, want := range map[string]string{"gt-polecat": "agate", "gt-crew": "heron", "gt-quiet": ""} {
		found := false
		for _, r := range got {
			if r.Bead == bead {
				found = true
				if r.Polecat != want {
					t.Errorf("%s By = %q, want %q", bead, r.Polecat, want)
				}
			}
		}
		if !found {
			t.Fatalf("%s is not a row", bead)
		}
	}

	// With no lookup the rows keep the dash, and the join still puts them on
	// top.
	for _, r := range withBackoffRows(nil, backoff, nil, nil) {
		if r.Polecat != "" {
			t.Errorf("%s By = %q with no lookup, want a dash", r.Bead, r.Polecat)
		}
	}
}

// A row that already names its submitter keeps it: the lookup fills the By of a
// row that carries none and never replaces one the row has (gt-gclus).
func TestWithBackoffRowsKeepsASubmitterTheRowCarries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	backoff := []dashboard.LandingRow{
		{At: now, Bead: "gt-known", Rig: "gastown", Outcome: "backoff", Polecat: "heron"},
		{At: now, Bead: "gt-looked-up", Rig: "gastown", Outcome: "backoff"},
	}
	who := landingNames{}.withSubmissions([]land.SubmissionRecord{
		{Rig: "gastown", Bead: "gt-known", Branch: "polecat/agate/gt-known+1", SeenAt: now.Add(-time.Hour)},
		{Rig: "gastown", Bead: "gt-looked-up", Branch: "polecat/agate/gt-looked-up+1", SeenAt: now.Add(-time.Hour)},
	}).who

	got := withBackoffRows(nil, backoff, nil, who)
	byBead := map[string]string{}
	for _, r := range got {
		byBead[r.Bead] = r.Polecat
	}
	if byBead["gt-known"] != "heron" {
		t.Errorf("gt-known By = %q, want heron, the name the row already carries", byBead["gt-known"])
	}
	if byBead["gt-looked-up"] != "agate" {
		t.Errorf("gt-looked-up By = %q, want agate from the submission log", byBead["gt-looked-up"])
	}
}

// The pane reads every rig's snapshot, and a rig with nothing failing adds no
// row (gt-fn9e6.44).
func TestDashBackoffReadsEveryRigsSnapshot(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeTestRigsConfig(t, town, "gastown", "quiet")
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	writeBackoffFile(t, town, "gastown", landings.BackoffState{
		Rig: "gastown", At: now,
		Beads: []landings.BackoffRecord{{Bead: "gt-abc", Stage: "ci", Failures: 2, NextTry: now.Add(time.Minute), Error: "no verdict"}},
	})
	writeBackoffFile(t, town, "quiet", landings.BackoffState{Rig: "quiet", At: now})

	rows := newDashBackoff(town).get()
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want only the rig with a failing landing", rows)
	}
	if rows[0].Bead != "gt-abc" || rows[0].Rig != "gastown" || rows[0].Stage != "ci" {
		t.Fatalf("row = %+v, want gt-abc failing at ci on gastown", rows[0])
	}
}

// countReads wraps b's reader and counts the calls, so a test sees a re-read
// without looking at the stamps get keeps.
func countReads(b *dashBackoff) *int {
	n := new(int)
	real := b.read
	b.read = func(path string) (landings.BackoffState, error) { *n = *n + 1; return real(path) }
	return n
}

// A backoff file the pane cannot read is named and read again, so its rows
// return once the file does; a file that reads is not read again and a missing
// one is not a failure (gt-3nprb1).
func TestDashboardBackoffNamesAnUnreadableFile(t *testing.T) {
	t.Parallel()
	t.Run("an unreadable file is named, re-read and dropped when repaired", func(t *testing.T) {
		t.Parallel()
		town := townWithRigs(t, "gastown")
		path, err := landings.BackoffPath(town, "gastown")
		if err != nil {
			t.Fatal(err)
		}
		// A directory at the file's path reads as EISDIR.
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		b := newDashBackoff(town)
		reads := countReads(b)
		b.get()
		b.get()
		if *reads != 2 {
			t.Fatalf("read %d times over two gets, want 2: a failed file is read again", *reads)
		}
		if got := b.unread(); !reflect.DeepEqual(got, []string{"gastown backoff file"}) {
			t.Fatalf("unread = %q, want the unreadable file named", got)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		writeBackoffFile(t, town, "gastown", landings.BackoffState{
			Rig: "gastown", Beads: []landings.BackoffRecord{{Bead: "gt-abc"}},
		})
		rows := b.get()
		if got := b.unread(); len(got) != 0 || len(rows) != 1 || rows[0].Bead != "gt-abc" {
			t.Fatalf("after the repair: unread = %q, rows = %+v; want the name gone and the bead's row", got, rows)
		}
		b.get()
		if *reads != 3 {
			t.Fatalf("read %d times over four gets, want 3: a good file's stamp holds", *reads)
		}
	})

	t.Run("a missing file is not named", func(t *testing.T) {
		t.Parallel()
		b := newDashBackoff(townWithRigs(t, "gastown"))
		b.get()
		if got := b.unread(); len(got) != 0 {
			t.Fatalf("unread = %q for a rig with no backoff file, want none", got)
		}
	})

	t.Run("markBackoffUnread appends the names", func(t *testing.T) {
		t.Parallel()
		tr := &dashboard.Trend{Unread: []string{"daemon log"}}
		markBackoffUnread(tr, []string{"gastown backoff file"})
		if want := []string{"daemon log", "gastown backoff file"}; !reflect.DeepEqual(tr.Unread, want) {
			t.Fatalf("Unread = %q, want %q", tr.Unread, want)
		}
	})
}

// The Trend closure names a rig whose backoff file it could not read, and
// names none when every file reads (gt-3nprb1). The hub is built through the
// constructor the dashboard uses, with a fake reader.
func TestDashboardTrendNamesAnUnreadableBackoffFile(t *testing.T) {
	t.Parallel()
	trendOf := func(t *testing.T, read backoffReader) *dashboard.Trend {
		t.Helper()
		town := townWithRigs(t, "gastown")
		// A readable daemon log keeps "daemon log" out of Unread.
		if err := os.MkdirAll(filepath.Join(town, "daemon"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(town, "daemon", "daemon.log"), []byte("\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var trend func() *dashboard.Trend
		_, closeSources, err := newDashboardHub(town, time.Now(), time.UTC, "", nil, 0, 0, "", io.Discard,
			dashboardHubSeam{backoffRead: read, observeTrend: func(f func() *dashboard.Trend) { trend = f }})
		if err != nil {
			t.Fatalf("building the hub: %v", err)
		}
		defer closeSources()
		return trend()
	}

	t.Run("an unreadable file is named", func(t *testing.T) {
		t.Parallel()
		tr := trendOf(t, func(string) (landings.BackoffState, error) {
			return landings.BackoffState{}, errors.New("backoff file unreadable")
		})
		if want := []string{"gastown backoff file"}; !reflect.DeepEqual(tr.Unread, want) {
			t.Fatalf("trend Unread = %q, want %q", tr.Unread, want)
		}
	})
	t.Run("a file that reads names nothing", func(t *testing.T) {
		t.Parallel()
		tr := trendOf(t, func(string) (landings.BackoffState, error) {
			return landings.BackoffState{}, nil
		})
		if len(tr.Unread) != 0 {
			t.Fatalf("trend Unread = %q, want none", tr.Unread)
		}
	})
}
