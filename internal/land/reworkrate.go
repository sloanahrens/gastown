package land

// ReworkRate reports the share of landed beads estimated at points that took
// more than one polecat attempt, and how many beads qualified (gt-mqitno).
//
// A bead can land more than once — a reopen lands it again — so the records are
// reduced to one per bead first: the one with the latest LandedAt, the later
// record in recs breaking a tie (gt-pfp6bz). Only that record is judged, so a
// bead's latest landing decides both its band and its attempts. A record with no
// bead id identifies no bead and stands alone. A record qualifies when its
// SPEstimate is points, it carries at least one attempt, and its polecat time is
// not flagged as a lower or upper bound. No qualifying record gives a share of 0
// and n of 0, never NaN.
func ReworkRate(recs []LandingRecord, points int) (share float64, n int) {
	latest := make([]LandingRecord, 0, len(recs))
	slot := make(map[string]int, len(recs))
	for _, rec := range recs {
		if rec.BeadID == "" {
			latest = append(latest, rec)
			continue
		}
		i, seen := slot[rec.BeadID]
		if !seen {
			slot[rec.BeadID] = len(latest)
			latest = append(latest, rec)
			continue
		}
		if !rec.LandedAt.Before(latest[i].LandedAt) {
			latest[i] = rec
		}
	}
	reworked := 0
	for _, rec := range latest {
		if rec.SPEstimate == nil || *rec.SPEstimate != points {
			continue
		}
		if len(rec.PolecatAttempts) == 0 || rec.PolecatLowerBound || rec.PolecatUpperBound {
			continue
		}
		n++
		if len(rec.PolecatAttempts) > 1 {
			reworked++
		}
	}
	if n == 0 {
		return 0, 0
	}
	return float64(reworked) / float64(n), n
}
