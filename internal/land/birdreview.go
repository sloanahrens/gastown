package land

import (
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
func BirdReviews(records io.Reader, since time.Time) ([]BirdReview, error) {
	lines, _, err := readOmStatsRecords(records)
	if err != nil {
		return nil, err
	}
	byBird := map[string][]omStatsReviewRecord{}
	for _, line := range lines {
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
