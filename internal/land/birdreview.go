package land

import (
	"bytes"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/steveyegge/gastown/internal/authorkind"
)

// BirdReview is one crew bird's om approvals and rejected bead ids since an
// instant, newest rejection first.
type BirdReview struct {
	Name      string
	Approvals int
	Rejected  []string
}

// BirdReviews returns each crew bird's om approvals and rejected bead ids at or after since, ordered by name; a record of another author kind or naming no bird is in no row, and a read error returns no rows.
//
// An unreadable line after the last record dated before since is an error with no
// rows; one before that record is outside the window and is ignored.
func BirdReviews(records io.Reader, since time.Time) ([]BirdReview, error) {
	recs, unreadable, err := readBirdReviewLines(records)
	if err != nil {
		return nil, err
	}
	// cut indexes the last record dated before since, or -1 when none is.
	cut := -1
	for i, line := range recs {
		if line.rec.At.Before(since) {
			cut = i
		}
	}
	n := 0
	for _, before := range unreadable {
		if before > cut {
			n++
		}
	}
	if n > 0 {
		return nil, fmt.Errorf("%d review-log line(s) could not be read after the last record before %s", n, since.Format(time.RFC3339))
	}
	byBird := map[string][]omStatsReviewRecord{}
	for _, line := range recs {
		author := line.authorKind
		if author == "" {
			author = authorkind.Kind(line.branch)
		}
		name := crewBirdOf(line.branch)
		if author != authorkind.Crew || name == "" || line.rec.At.Before(since) {
			continue
		}
		byBird[name] = append(byBird[name], line)
	}
	out := make([]BirdReview, 0, len(byBird))
	for name, rows := range byBird {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].rec.At.After(rows[j].rec.At) })
		r := BirdReview{Name: name, Rejected: []string{}}
		for _, line := range rows {
			if line.rec.IsRejection() {
				r.Rejected = append(r.Rejected, line.rec.BeadID)
			} else {
				r.Approvals++
			}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// readBirdReviewLines reads r the way readOmStatsRecords does. For each unreadable
// line it also returns how many records came before it in the log.
func readBirdReviewLines(r io.Reader) ([]omStatsReviewRecord, []int, error) {
	var recs []omStatsReviewRecord
	var unreadable []int
	err := scanLogLines(r, func(line []byte) {
		raw := bytes.TrimSpace(line)
		if len(raw) == 0 {
			return
		}
		if rec, ok := parseOmStatsReviewRecord(raw); ok {
			recs = append(recs, rec)
		} else if !IsQueueLine(raw) {
			unreadable = append(unreadable, len(recs))
		}
	})
	if err != nil {
		return nil, nil, fmt.Errorf("reading review records: %w", err)
	}
	return recs, unreadable, nil
}
