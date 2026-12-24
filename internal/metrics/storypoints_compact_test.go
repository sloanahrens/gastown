package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/storypoints/estlog"
)

// compactStamp names the pre-compact copy of a run at weeklyNow.
const compactStamp = "20261120T060000"

// compactFixture is the fixture town with a ten-line estimate log and its bytes. Three
// superseded lines are older than 14 days: gt-t000's and gt-t001's (their kept lines
// name other text and the current text) and gt-old's, which is not a landed bead.
func compactFixture(t *testing.T) (trainTestFixture, []byte) {
	t.Helper()
	fix := newTrainTestFixture(t, trainTestBeads(90, 1, true))
	writeWeeklyLastRun(t, fix.town, weeklyNow.Add(-8*24*time.Hour))
	cur0 := trainSectionHash(trainTestIssue(fix.beads[0]))
	cur1 := trainSectionHash(trainTestIssue(fix.beads[1]))
	rec := func(bead, hash string, days int) estlog.Record {
		return estlog.Record{BeadID: bead, DescriptionHash: hash, Time: weeklyNow.AddDate(0, 0, -days)}
	}
	fix.appendLog(t,
		rec("gt-t000", cur0, 15), rec("gt-t000", "h-other", 1),
		rec("gt-t001", cur1, 15), rec("gt-t001", cur1, 1),
		rec("gt-old", "h-old", 15), rec("gt-old", "h-new", 1),
		rec("gt-edge", "h-e1", 14), rec("gt-edge", "h-e2", 1),
		rec("gt-young", "h-y1", 13), rec("gt-young", "h-y2", 1),
	)
	before, err := os.ReadFile(estlog.Path(fix.town))
	if err != nil {
		t.Fatalf("read the log before the run: %v", err)
	}
	return fix, before
}

// onlyCompactionRecord decodes the compactions log of town, which must hold one line.
func onlyCompactionRecord(t *testing.T, town string) storyPointsCompaction {
	t.Helper()
	var r storyPointsCompaction
	if err := json.Unmarshal([]byte(readAt(t, filepath.Join(town, ".runtime", "storypoints", "compactions.jsonl"))), &r); err != nil {
		t.Fatalf("the compactions log is not one record: %v", err)
	}
	return r
}

// compactRun runs the weekly step on fix with auto-adopt on and returns its Progress; onNow hooks run on each c.Now reading.
func compactRun(t *testing.T, fix trainTestFixture, onNow ...func(time.Time)) string {
	t.Helper()
	var out, progress strings.Builder
	c := weeklyCommands(t, fix, &out, weeklyNow, weeklyBase(t), trainTestEmbedder{})
	// Each read moves the clock 250 ms on, so the compaction's two reads are 250 ms apart.
	at := weeklyNow
	c.Now = func() time.Time {
		now := at
		at = at.Add(250 * time.Millisecond)
		for _, hook := range onNow {
			hook(now)
		}
		return now
	}
	c.Progress = &progress
	c.StoryPointsAutoAdopt = true
	if err := c.RunStoryPointsWeekly(context.Background()); err != nil {
		t.Fatalf("RunStoryPointsWeekly: %v", err)
	}
	return progress.String()
}

// TestStoryPointsWeeklyCompactDropsOnlyTheRecordsOlderThanFourteenDays: after the
// decision is recorded, superseded records older than 14 days go; the one exactly 14
// days old stays, and the replaced log is kept as the pre-compact copy.
func TestStoryPointsWeeklyCompactDropsOnlyTheRecordsOlderThanFourteenDays(t *testing.T) {
	t.Parallel()
	fix, before := compactFixture(t)
	compactRun(t, fix)
	requireFile(t, storyPointsAdoptionsPath(fix.town))
	if stamp := weeklyLastRun(t, fix.town); stamp != weeklyNow.Format(time.RFC3339) {
		t.Errorf("last run = %q, want the run that decided", stamp)
	}
	records, _, err := estlog.Read(fix.town)
	if err != nil {
		t.Fatalf("estlog.Read: %v", err)
	}
	var kept []string
	for _, r := range records {
		kept = append(kept, r.DescriptionHash)
	}
	cur1 := trainSectionHash(trainTestIssue(fix.beads[1]))
	if want := []string{"h-other", cur1, "h-new", "h-e1", "h-e2", "h-y1", "h-y2"}; !slices.Equal(kept, want) {
		t.Errorf("kept hashes = %q, want %q", kept, want)
	}
	pre := estlog.Path(fix.town) + ".pre-compact-" + compactStamp
	if got, err := os.ReadFile(pre); err != nil || string(got) != string(before) {
		t.Errorf("pre-compact file = %q (%v), want the log as it was before the run", got, err)
	}
}

// TestStoryPointsWeeklyCompactPrintsItsCounts: the line names the bytes and lines
// before and after, the pre-compact file, and the dropped records whose bead's
// current text the kept record does not name: one, gt-t000's. The run's record holds
// the same counts, the injected clock's milliseconds and a heap peak.
func TestStoryPointsWeeklyCompactPrintsItsCounts(t *testing.T) {
	t.Parallel()
	fix, before := compactFixture(t)
	progress := compactRun(t, fix)
	after, err := os.ReadFile(estlog.Path(fix.town))
	if err != nil {
		t.Fatalf("read the log after the run: %v", err)
	}
	rec := onlyCompactionRecord(t, fix.town)
	if !rec.At.Equal(weeklyNow) || rec.Milliseconds != 250 || rec.BytesBefore != len(before) || rec.BytesAfter != len(after) ||
		rec.LinesBefore != 10 || rec.LinesAfter != 7 || rec.Dropped != 3 || rec.HeapPeak == 0 || rec.Error != "" {
		t.Errorf("compaction record = %+v, want the run's counts, 250 ms and a heap peak", rec)
	}
	name := filepath.Base(estlog.Path(fix.town)) + ".pre-compact-" + compactStamp
	want := fmt.Sprintf("story points weekly: estimate log compacted: bytes %d -> %d, lines 10 -> 7, dropped 3, took 250 ms, heap peak %d, pre-compact file %s, dropped with the current text 1\n",
		len(before), len(after), rec.HeapPeak, name)
	if !strings.Contains(progress, want) {
		t.Errorf("progress = %q, want the compaction line %q", progress, want)
	}
}

// TestStoryPointsWeeklyCompactPrintsAFailureAndSucceeds: a refused compaction prints
// its failure, leaves the log as it was, and the run still records and succeeds.
func TestStoryPointsWeeklyCompactPrintsAFailureAndSucceeds(t *testing.T) {
	t.Parallel()
	fix, before := compactFixture(t)
	// A file at the pre-compact name refuses the hard link that keeps the old log.
	writeAt(t, estlog.Path(fix.town)+".pre-compact-"+compactStamp, "")
	progress := compactRun(t, fix)
	if !strings.Contains(progress, "story points weekly: estimate log not compacted: ") {
		t.Errorf("progress = %q, want the compaction failure printed", progress)
	}
	if got, err := os.ReadFile(estlog.Path(fix.town)); err != nil || string(got) != string(before) {
		t.Errorf("log after the refused compaction = %q (%v), want it as it was", got, err)
	}
	if stamp := weeklyLastRun(t, fix.town); stamp != weeklyNow.Format(time.RFC3339) {
		t.Errorf("last run = %q, want the run that decided", stamp)
	}
	rec := onlyCompactionRecord(t, fix.town)
	if !rec.At.Equal(weeklyNow) || rec.Milliseconds != 250 || !strings.Contains(rec.Error, "keeping") || !strings.Contains(progress, rec.Error) {
		t.Errorf("compaction record = %+v, want the failed run's time, 250 ms and the error progress %q prints", rec, progress)
	}
}

// TestStoryPointsWeeklyCompactPrintsAnAppendFailureAndSucceeds: a compactions log that
// cannot be appended to is printed, and the compaction and the run still succeed.
func TestStoryPointsWeeklyCompactPrintsAnAppendFailureAndSucceeds(t *testing.T) {
	t.Parallel()
	fix, _ := compactFixture(t)
	if err := os.MkdirAll(filepath.Join(fix.town, ".runtime", "storypoints", "compactions.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if progress := compactRun(t, fix); !strings.Contains(progress, "story points weekly: compaction record not written: ") ||
		!strings.Contains(progress, "estimate log compacted") {
		t.Errorf("progress = %q, want the append failure printed beside the compaction", progress)
	}
}

// TestStoryPointsWeeklyCompactPrintsAnUnreadableLogAndSucceeds: a 2 MiB line appended
// after the compaction is past the reader's token ceiling, leaving the count unknown.
func TestStoryPointsWeeklyCompactPrintsAnUnreadableLogAndSucceeds(t *testing.T) {
	t.Parallel()
	fix, before := compactFixture(t)
	progress := compactRun(t, fix, func(time.Time) {
		if _, err := os.Stat(estlog.Path(fix.town) + ".pre-compact-" + compactStamp); err != nil {
			return
		}
		f, err := os.OpenFile(estlog.Path(fix.town), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("open the estimate log: %v", err)
		}
		_, werr := f.Write(append([]byte(strings.Repeat("x", 2<<20)), '\n'))
		if cerr := f.Close(); werr != nil || cerr != nil {
			t.Fatalf("append the 2 MiB line: write %v, close %v", werr, cerr)
		}
	})
	if !strings.Contains(progress, "the current-text count is not known: ") || !strings.Contains(progress, "token too long") {
		t.Errorf("progress = %q, want the current-text count unknown and the token error", progress)
	}
	after := readAt(t, estlog.Path(fix.town))
	rec := onlyCompactionRecord(t, fix.town)
	if !rec.At.Equal(weeklyNow) || rec.Milliseconds != 250 || rec.BytesBefore != len(before) || rec.BytesAfter != len(after)-(2<<20+1) ||
		rec.LinesBefore != 10 || rec.LinesAfter != 7 || rec.Dropped != 3 || rec.Error != "" || rec.HeapPeak == 0 {
		t.Errorf("compaction record = %+v, want the run's counts, 250 ms, a heap peak and no error", rec)
	}
}

// TestAppendJSONLineReturnsTheEncodingErrorAndCreatesNoFile: JSON cannot encode the value, so no file is opened.
func TestAppendJSONLineReturnsTheEncodingErrorAndCreatesNoFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "c.jsonl")
	if err := appendJSONLine(path, make(chan int)); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("appendJSONLine error = %v, want an encoding error naming the unsupported type", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat %s after a failed encoding = %v, want no file created", path, err)
	}
}
