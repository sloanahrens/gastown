package metrics

import (
	"context"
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

// compactRun runs the weekly step on fix with auto-adopt on and returns its Progress.
func compactRun(t *testing.T, fix trainTestFixture) string {
	t.Helper()
	var out, progress strings.Builder
	c := weeklyCommands(t, fix, &out, weeklyNow, weeklyBase(t), trainTestEmbedder{})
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
// current text the kept record does not name: one, gt-t000's.
func TestStoryPointsWeeklyCompactPrintsItsCounts(t *testing.T) {
	t.Parallel()
	fix, before := compactFixture(t)
	progress := compactRun(t, fix)
	after, err := os.ReadFile(estlog.Path(fix.town))
	if err != nil {
		t.Fatalf("read the log after the run: %v", err)
	}
	name := filepath.Base(estlog.Path(fix.town)) + ".pre-compact-" + compactStamp
	want := fmt.Sprintf("story points weekly: estimate log compacted: bytes %d -> %d, lines 10 -> 7, dropped 3, pre-compact file %s, dropped with the current text 1\n",
		len(before), len(after), name)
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
}
