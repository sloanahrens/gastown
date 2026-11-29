package land

import (
	"testing"
	"time"
)

// TestReworkRate: only landings at the given estimate with a measured polecat
// time count, and the share is the ones that took more than one attempt
// (gt-mqitno). A bead landed more than once counts once, by its latest landing
// (gt-pfp6bz). A landing at the estimate with no attempt or a bound time is
// excluded, not counted in n (gt-x2opi9).
func TestReworkRate(t *testing.T) {
	t.Parallel()
	at := func(points int) *int { return &points }
	base := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	attempts := func(n int) []PolecatAttempt {
		out := make([]PolecatAttempt, n)
		for i := range out {
			out[i] = PolecatAttempt{Seat: "rictus", Secs: 60}
		}
		return out
	}
	cases := []struct {
		name     string
		recs     []LandingRecord
		point    int
		share    float64
		n        int
		excluded int
	}{
		{
			name: "three at the estimate, one reworked",
			recs: []LandingRecord{
				{SPEstimate: at(8), PolecatAttempts: attempts(1)},
				{SPEstimate: at(8), PolecatAttempts: attempts(2)},
				{SPEstimate: at(8), PolecatAttempts: attempts(1)},
			},
			point: 8,
			share: 1.0 / 3.0,
			n:     3,
		},
		{
			// The probed duplicate: a bead landed, reopened and landed again has
			// two records. Its latest record (two attempts) is the one judged, so
			// the share is 0.5 over two beads, not 1/3 over three records
			// (gt-pfp6bz).
			name: "a bead landed twice counts once, by its later record",
			recs: []LandingRecord{
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(1), LandedAt: base},
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(2), LandedAt: base.Add(time.Hour)},
				{BeadID: "gt-other", SPEstimate: at(5), PolecatAttempts: attempts(1), LandedAt: base},
			},
			point: 5,
			share: 0.5,
			n:     2,
		},
		{
			name: "a bead whose later record has fewer attempts counts as that record",
			recs: []LandingRecord{
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(2), LandedAt: base},
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(1), LandedAt: base.Add(time.Hour)},
			},
			point: 5,
			share: 0,
			n:     1,
		},
		{
			name: "a bead whose records sit in different bands counts in its latest record's band",
			recs: []LandingRecord{
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(2), LandedAt: base},
				{BeadID: "gt-dup", SPEstimate: at(8), PolecatAttempts: attempts(2), LandedAt: base.Add(time.Hour)},
			},
			point: 5,
			share: 0,
			n:     0,
		},
		{
			name: "the later record in the slice breaks a LandedAt tie",
			recs: []LandingRecord{
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(2)},
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(1)},
			},
			point: 5,
			share: 0,
			n:     1,
		},
		{
			// The dedupe runs before exclusion: the earlier landing with two
			// attempts is replaced, so it is neither counted in n nor excluded,
			// and the latest takeover landing is excluded once (gt-x2opi9).
			name: "a bead whose latest landing has no attempts is excluded once",
			recs: []LandingRecord{
				{BeadID: "gt-dup", SPEstimate: at(5), PolecatAttempts: attempts(2), LandedAt: base},
				{BeadID: "gt-dup", SPEstimate: at(5), LandedAt: base.Add(time.Hour)},
			},
			point:    5,
			share:    0,
			n:        0,
			excluded: 1,
		},
		{
			name: "a record with no bead id identifies no bead and stands alone",
			recs: []LandingRecord{
				{SPEstimate: at(5), PolecatAttempts: attempts(1)},
				{SPEstimate: at(5), PolecatAttempts: attempts(2)},
			},
			point: 5,
			share: 0.5,
			n:     2,
		},
		{
			name: "another estimate is another band",
			recs: []LandingRecord{
				{SPEstimate: at(8), PolecatAttempts: attempts(1)},
				{SPEstimate: at(13), PolecatAttempts: attempts(2)},
			},
			point: 8,
			share: 0,
			n:     1,
		},
		{
			// A takeover at another estimate is in neither n nor excluded: the
			// band it would be excluded from is not the one asked for (gt-x2opi9).
			name:  "a takeover at another estimate is in neither",
			recs:  []LandingRecord{{SPEstimate: at(13)}},
			point: 8,
			share: 0,
			n:     0,
		},
		{
			name:  "no estimate is not in any band",
			recs:  []LandingRecord{{PolecatAttempts: attempts(2)}},
			point: 8,
			share: 0,
			n:     0,
		},
		{
			// A takeover record (no attempts) at the estimate is excluded and not
			// in n: the share is the measured pair's, 0.5 over two, and n is 2.
			// Counting it in n would give n 3; dropping the excluded count would
			// give excluded 0 (gt-x2opi9).
			name: "a takeover at the estimate is excluded, not in the share",
			recs: []LandingRecord{
				{SPEstimate: at(8), PolecatAttempts: attempts(2)},
				{SPEstimate: at(8)},
				{SPEstimate: at(8), PolecatAttempts: attempts(1)},
			},
			point:    8,
			share:    0.5,
			n:        2,
			excluded: 1,
		},
		{
			name:     "no attempts is not a measured landing",
			recs:     []LandingRecord{{SPEstimate: at(8)}},
			point:    8,
			share:    0,
			n:        0,
			excluded: 1,
		},
		{
			name:     "a lower-bound time is not a measured landing",
			recs:     []LandingRecord{{SPEstimate: at(8), PolecatAttempts: attempts(2), PolecatLowerBound: true}},
			point:    8,
			share:    0,
			n:        0,
			excluded: 1,
		},
		{
			name:     "an upper-bound time is not a measured landing",
			recs:     []LandingRecord{{SPEstimate: at(8), PolecatAttempts: attempts(2), PolecatUpperBound: true}},
			point:    8,
			share:    0,
			n:        0,
			excluded: 1,
		},
		{
			name:  "no records is 0 and 0, not NaN",
			recs:  nil,
			point: 8,
			share: 0,
			n:     0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			share, n, excluded := ReworkRate(tc.recs, tc.point)
			if share != tc.share || n != tc.n || excluded != tc.excluded {
				t.Errorf("ReworkRate = %v, %d, %d; want %v, %d, %d", share, n, excluded, tc.share, tc.n, tc.excluded)
			}
		})
	}
}
