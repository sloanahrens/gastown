package reworkstats

import (
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landings"
)

// noneAgent is the row for landings with no agent: a crew landing has no seat.
const noneAgent = "(none)"

// SeatRow is one agent's landing figures and om verdicts.
type SeatRow struct {
	Agent                string   `json:"agent"`
	Landings             int      `json:"landings"`
	Reviewed             int      `json:"reviewed"`
	OneRound             int      `json:"one_round"`
	Timed                int      `json:"timed"`
	MedianPolecatMinutes *float64 `json:"median_polecat_minutes"`
	Verdicts             int      `json:"verdicts"`
	Rejected             int      `json:"rejected"`
}

// SeatStats sums landing records by agent, sorted by name, empty Agent as
// "(none)": Reviewed counts OMRounds > 0, OneRound one-round ones, Timed positive
// times with no bound flag; MedianPolecatMinutes is their median, nil when none.
// Verdicts and Rejected count om reviews by their own Agent, a rejected approval
// included and an agent with verdicts and no landing keeps a row.
func SeatStats(recs []landings.Record, reviews []land.ReviewRecord) []SeatRow {
	type tally struct {
		landings, reviewed, oneRound, verdicts, rejected int
		minutes                                          []float64
	}
	byAgent := map[string]*tally{}
	for _, rec := range recs {
		agent := rec.Agent
		if agent == "" {
			agent = noneAgent
		}
		t := byAgent[agent]
		if t == nil {
			t = &tally{}
			byAgent[agent] = t
		}
		t.landings++
		if rec.OMRounds > 0 {
			t.reviewed++
			if rec.OMRounds == 1 {
				t.oneRound++
			}
		}
		if rec.PolecatSecs > 0 && !rec.PolecatLowerBound && !rec.PolecatUpperBound {
			t.minutes = append(t.minutes, rec.PolecatSecs/60)
		}
	}
	for _, r := range reviews {
		if r.Agent == "" {
			continue
		}
		t := byAgent[r.Agent]
		if t == nil {
			t = &tally{}
			byAgent[r.Agent] = t
		}
		t.verdicts++
		if r.IsRejection() {
			t.rejected++
		}
	}
	rows := make([]SeatRow, 0, len(byAgent))
	for agent, t := range byAgent {
		row := SeatRow{Agent: agent, Landings: t.landings, Reviewed: t.reviewed, OneRound: t.oneRound, Timed: len(t.minutes), Verdicts: t.verdicts, Rejected: t.rejected}
		if len(t.minutes) > 0 {
			m := median(t.minutes)
			row.MedianPolecatMinutes = &m
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b SeatRow) int { return strings.Compare(a.Agent, b.Agent) })
	return rows
}
