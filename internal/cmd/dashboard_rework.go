package cmd

import (
	"sort"
	"time"

	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
)

// The Cost panel's om rework reader: the landing worker's review log, folded by
// AggregateRework into the table the page draws. It reads the log the worker
// writes (<townRoot>/.runtime/landings/reviews.jsonl) and nothing else - the
// daemon's own log is not a source the dashboard may parse, which is why the
// worker writes this file at all (gt-mctxx).

// dashReworkReader reads the review log. A log that does not exist yet is a
// week with no reviews, since the landing worker creates it with its first
// verdict; one that cannot be read is an unavailable table.
type dashReworkReader struct {
	file *land.ReviewsFile
	// stages hands back the daemon log's landing stages at or after a time,
	// which is where a review's om duration is: the verdict line carries none,
	// and the daemon log is no source the dashboard may parse itself, so the om
	// reader that already scans it does the reading. Nil leaves every review
	// without a duration, which the table draws as no om time at all. An error
	// is a daemon log that could not be read, which the table says apart from
	// reviews the log has no line for.
	stages func(since time.Time) ([]omStage, error)
}

func newDashReworkReader(townRoot string) *dashReworkReader {
	return &dashReworkReader{file: land.TownReviewsFile(townRoot)}
}

// withStages gives the reader the stage lines of the om reader that scans the
// daemon log.
func (r *dashReworkReader) withStages(stages func(since time.Time) ([]omStage, error)) *dashReworkReader {
	r.stages = stages
	return r
}

// read loads both windows' worth of the log, times the reviews it holds and
// folds them.
func (r *dashReworkReader) read(now time.Time) *dashboard.Rework {
	since := now.Add(-dashboard.ReworkReach)
	recs, err := r.file.Since(since)
	if err != nil {
		return &dashboard.Rework{Unavailable: true}
	}
	reviews := make([]dashboard.ReworkReview, 0, len(recs))
	for _, rec := range recs {
		reviews = append(reviews, dashboard.ReworkReview{
			Bead: rec.BeadID, Rig: rec.Rig, Attempt: rec.Attempt, Score: rec.Score,
			Verdict: rec.Verdict, Rejected: rec.Rejected, Findings: rec.Findings, Bar: rec.Bar, At: rec.At,
		})
	}
	omUnavailable := false
	if r.stages != nil {
		// The lines are read from omStageJoinMin before since, the same reach
		// the join has always had, so the read covers every line a review in
		// the window can take.
		stages, err := r.stages(since.Add(-omStageJoinMin))
		if err != nil {
			omUnavailable = true
		} else {
			withReviewOM(reviews, stages)
		}
	}
	out := dashboard.AggregateRework(reviews, now)
	out.OMUnavailable = omUnavailable
	return &out
}

// withReviewOM fills each review's om duration in from the stages lines. The
// landing worker writes a verdict and then logs the line that times it, so a
// review takes the earliest unspent line for its bead that follows its verdict,
// within omStageJoinMin and before the bead's next verdict (see
// verdictStageIndex). A bead's reviews are timed in time order and each line is
// spent once, so a review whose own line is missing keeps no duration rather
// than taking a line that belongs to the next review and counting it twice. A
// review left with no line, or with one that named no om stage (the review did
// not run), keeps no duration and is left out of its bead's sum.
func withReviewOM(reviews []dashboard.ReworkReview, stages []omStage) {
	byBead := map[string][]int{}
	for i := range reviews {
		byBead[reviews[i].Bead] = append(byBead[reviews[i].Bead], i)
	}
	for bead, idxs := range byBead {
		sort.Slice(idxs, func(a, b int) bool { return reviews[idxs[a]].At.Before(reviews[idxs[b]].At) })
		var mine []omStage
		for _, st := range stages {
			if st.Bead == bead {
				mine = append(mine, st)
			}
		}
		sort.Slice(mine, func(i, j int) bool { return mine[i].At.Before(mine[j].At) })
		spent := make([]bool, len(mine))
		for k, i := range idxs {
			var next time.Time
			if k+1 < len(idxs) {
				next = reviews[idxs[k+1]].At
			}
			j := verdictStageIndex(mine, spent, reviews[i].At, next)
			if j < 0 {
				continue
			}
			// A line that named no om stage is still this review's: spending it
			// keeps it off the review after it, which has a line of its own.
			spent[j] = true
			if mine[j].OM == nil {
				continue
			}
			d := *mine[j].OM
			reviews[i].OM = &d
		}
	}
}

// verdictStageIndex is the index in mine of the stages line that follows a
// verdict at `at`, or -1 when none fits. mine is one bead's stages lines sorted
// by time, and spent is parallel to it. The landing worker appends the verdict
// before it logs the line, so the line is the earliest unspent one in the
// verdict's own second or later, no more than omStageJoinMin after the verdict,
// and before the next verdict's second when next is set. The log stamps whole
// seconds, so both times are cut to the second first. It marks nothing spent.
func verdictStageIndex(mine []omStage, spent []bool, at, next time.Time) int {
	from := at.Truncate(time.Second)
	for i, st := range mine {
		if spent[i] || st.At.Before(from) || st.At.After(at.Add(omStageJoinMin)) {
			continue
		}
		if !next.IsZero() && !st.At.Before(next.Truncate(time.Second)) {
			continue
		}
		return i
	}
	return -1
}
