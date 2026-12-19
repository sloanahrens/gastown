package metrics

import (
	"maps"
	"slices"
	"strconv"
)

// reviewExplainOnly is the read-only list JoinReviews declares.
var reviewExplainOnly = []string{"rev1_verdict", "rev1_score", "rev1_findings", "revn_verdict", "revn_score", "revn_findings", "rev_rounds"}

// JoinReviews appends the lowest and highest attempt's verdict, score, finding count and round count; no rounds leaves seven empty cells; rows are copies.
func JoinReviews(header []string, rows []Row, reviews map[string][]ReviewRound) ([]string, []Row) {
	header = slices.Clone(header)
	for _, column := range reviewExplainOnly {
		if !slices.Contains(header, column) {
			header = append(header, column)
		}
	}
	joined := make([]Row, len(rows))
	for i, row := range rows {
		out := make(Row, len(row)+len(reviewExplainOnly))
		maps.Copy(out, row)
		for _, name := range reviewExplainOnly {
			out[name] = ""
		}
		if rounds := reviews[row["bead"]]; row["bead"] != "" && len(rounds) > 0 {
			first := slices.MinFunc(rounds, func(a, b ReviewRound) int { return a.Attempt - b.Attempt })
			last := slices.MaxFunc(rounds, func(a, b ReviewRound) int { return a.Attempt - b.Attempt })
			out["rev1_verdict"], out["rev1_score"], out["rev1_findings"] = first.Verdict, first.Score, strconv.Itoa(first.Findings)
			out["revn_verdict"], out["revn_score"], out["revn_findings"] = last.Verdict, last.Score, strconv.Itoa(last.Findings)
			out["rev_rounds"] = strconv.Itoa(len(rounds))
		}
		joined[i] = out
	}
	return header, joined
}
