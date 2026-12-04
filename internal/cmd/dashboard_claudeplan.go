package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
)

// claudePlanRowScanSpan is how far back one poll reads the town's claude_plan
// rows: one weekly window, the span the meter folds, plus a day, so the reading
// that closed the window before this one is still in the series. A count of
// rows cannot name that span: the status line appends a row on every changed
// reading and holds only an unchanged one to the ten-minute heartbeat, so a
// busy town writes far more rows in a week than a count sized for a quiet one
// holds, and the window's start would fall off the read (gt-u9dsir).
const claudePlanRowScanSpan = 8 * 24 * time.Hour

// claudePlanRowScanLimit caps one poll's row read over that span. It is this
// package's count, never the store's default, which this repo does not define:
// a read that leaves the limit to bd stops at whatever count bd holds and drops
// the window's start without saying so (gt-u9dsir). The cap holds a quiet
// town's ten-minute heartbeat with room to spare and a busy session's changed
// readings with it, and a read that fills it is refused rather than folded,
// because a full cap is the one case where the window's start is not known to
// be in the rows.
const claudePlanRowScanLimit = 20000

// claudePlanSourceRows names the row series in the plan meter's log line.
const claudePlanSourceRows = "the town's claude_plan rows"

// costSamplesRead is the cost samples read the dashboard's beads handle
// answers: beads.Client's ReadCostSamples without the context, since the
// dashboard's pollers carry none.
type costSamplesRead func(kind string, since time.Time, limit int) ([]beads.Sample, error)

// dashboardClaudePlanPath is the town's own Claude plan series: one JSON line
// per reading, under the town's runtime directory. It is the fallback the plan
// meter reads when the rows are absent, unreadable, unusable or older than it.
func dashboardClaudePlanPath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "claude-plan", "samples.jsonl")
}

// dashboardClaudePlanWeeksPath is the town's weekly closeout history: one JSON
// line per closed week, beside dashboardClaudePlanPath. The series may be read
// from the home directory, which the pod mounts read-only, so the closeouts are
// appended here whichever series file answers (gt-rk08p0).
func dashboardClaudePlanWeeksPath(townRoot string) string {
	return filepath.Join(townRoot, ".runtime", "claude-plan", "weeks.jsonl")
}

// newDashboardClaudePlanReader builds the Cost panel's plan meter over the
// series file at path, priced by the flag, with the usage scan's records
// behind it so the plan line can lay what the town's Claude tokens would have
// cost on the API beside the flat plan price (gt-d8sem). The records come
// through the panel's own reader, whose cache the two share, so a month of
// files is decoded once for both panels.
func newDashboardClaudePlanReader(path string, usage *dashUsageReader, planUSDMonth float64) *dashboard.ClaudePlanReader {
	return dashboard.NewClaudePlanReader(path, planUSDMonth).
		WithUsage(usage.monthRecords).
		WithUsageAbsent(usage.absent)
}

// resolveClaudePlanFile names the series file the plan meter reads when no
// claude_plan row answers: the status line's copy under the home directory
// when it exists, else the town's own, so the meter reads the live series
// rather than a stale town copy (gt-q6qd1j). A home lookup that fails, or a
// stat that fails for a reason other than absence, answers with the town's
// copy and the reason goes to whyLog. Callers resolve it on every poll, so a
// home series that appears after the hub started is picked up at the next
// poll. The home lookup and the stat are injected so a test drives each case.
func resolveClaudePlanFile(townRoot string, home func() (string, error), stat func(string) (fs.FileInfo, error), whyLog *dashWhyLog) string {
	town := dashboardClaudePlanPath(townRoot)
	h, err := home()
	if err != nil {
		whyLog.claudePlanSeries(town, fmt.Sprintf("no home directory: %v", err))
		return town
	}
	homePath := filepath.Join(h, ".claude", ".runtime", "claude-plan", "samples.jsonl")
	_, err = stat(homePath)
	switch {
	case err == nil:
		return homePath
	case errors.Is(err, fs.ErrNotExist):
		return town
	default:
		whyLog.claudePlanSeries(town, fmt.Sprintf("cannot stat %s: %v", homePath, err))
		return town
	}
}

// claudePlanRowSamples reads the town's claude_plan rows since the start of
// the span the meter folds, as the plan series. A row missing one of its four
// readings is not a reading and is skipped, never folded as a week at 0%, so a
// partial row another writer left cannot pull the meter down (gt-j3ya0x). The
// skipped count comes back beside the samples so the caller can name the rows
// it could not use; without it a fallback over unusable rows reads the same as
// a town with no rows (gt-u9dsir). A read that fills the scan cap is refused,
// never folded: the rows that fell off it are the window's start. A failed read
// is the caller's error, never an empty series.
func claudePlanRowSamples(read costSamplesRead, now time.Time) ([]dashboard.ClaudePlanSample, int, error) {
	rows, err := read(beads.SampleKindClaudePlan, now.Add(-claudePlanRowScanSpan), claudePlanRowScanLimit)
	if err != nil {
		return nil, 0, err
	}
	if len(rows) == claudePlanRowScanLimit {
		return nil, 0, fmt.Errorf("the read filled its cap of %d rows, so the window's start is not known to be in the series", claudePlanRowScanLimit)
	}
	unusable := 0
	samples := make([]dashboard.ClaudePlanSample, 0, len(rows))
	for _, row := range rows {
		p, err := claudePlanOfSample(row)
		if err != nil {
			unusable++
			continue
		}
		samples = append(samples, dashboard.ClaudePlanSample{
			T:                p.At.Unix(),
			FiveHour:         p.FiveHourPct,
			SevenDay:         p.SevenDayPct,
			FiveHourResetsAt: p.FiveHourResetsAt.Unix(),
			SevenDayResetsAt: p.SevenDayResetsAt.Unix(),
		})
	}
	return samples, unusable, nil
}

// newDashboardClaudePlanRead is the plan meter's read for the hub, choosing the
// series on every poll: the claude_plan rows answer while their newest usable
// reading is at least as new as the series file's newest sample, so a row left
// behind cannot hold a meter the live file has moved past (gt-26om4h). A failed
// rows read or file-time read is logged and the fallback answers; unusable rows
// are named beside whichever source answered (gt-hutsr6, gt-u9dsir).
func newDashboardClaudePlanRead(townRoot string, rows costSamplesRead, home func() (string, error), stat func(string) (fs.FileInfo, error), whyLog *dashWhyLog, usage *dashUsageReader, planUSDMonth float64, renewalDay int, now func() time.Time) func() *dashboard.ClaudePlan {
	return func() *dashboard.ClaudePlan {
		at := now()
		file := resolveClaudePlanFile(townRoot, home, stat, whyLog)
		weeks := dashboardClaudePlanWeeksPath(townRoot)
		// The reader makes the history's directory only when the rows answer, so a
		// town whose runtime directory does not exist yet would fail its closeout
		// here. A failed mkdir is logged and surfaces as the reader's state_error
		// when the append then fails.
		if err := os.MkdirAll(filepath.Dir(weeks), 0o755); err != nil {
			whyLog.claudePlanSeries(file, fmt.Sprintf("weekly history directory: %v", err))
		}
		read := newDashboardClaudePlanReader(file, usage, planUSDMonth).WithRenewalDay(renewalDay).
			WithHistoryPath(weeks)
		samples, unusable, err := claudePlanRowSamples(rows, at)
		why := ""
		if unusable > 0 {
			why = fmt.Sprintf("unusable claude_plan rows: %d", unusable)
		}
		switch {
		case err != nil:
			whyLog.claudePlanSeries(file, fmt.Sprintf("reading the claude_plan rows: %v", err))
		case len(samples) > 0:
			// The rows read lists newest first, so samples[0] is the newest usable row.
			fileNewest, ferr := dashboard.NewestClaudePlanSampleAt(file)
			prefix := ""
			if why != "" {
				prefix = why + "; "
			}
			switch {
			case ferr != nil:
				whyLog.claudePlanSeries(claudePlanSourceRows, prefix+fmt.Sprintf("reading the series file's newest sample: %v", ferr))
				read = read.WithSamples(samples)
			case samples[0].T < fileNewest:
				whyLog.claudePlanSeries(file, prefix+"the newest claude_plan row is older than the series file's newest sample")
			default:
				whyLog.claudePlanSeries(claudePlanSourceRows, why)
				read = read.WithSamples(samples)
			}
		default:
			whyLog.claudePlanSeries(file, why)
		}
		return read.Read(at)
	}
}
