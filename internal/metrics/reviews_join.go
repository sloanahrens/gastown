package metrics

import (
	"maps"
	"slices"
	"strconv"

	"github.com/steveyegge/gastown/internal/land"
)

// reviewExplainOnly is the read-only list JoinReviews declares.
var reviewExplainOnly = []string{"rev1_verdict", "rev1_score", "rev1_findings", "revn_verdict", "revn_score", "revn_findings", "rev_rounds", "rev1_sev_info", "rev1_sev_minor", "rev1_sev_major", "rev1_sev_critical", "rev1_class_process", "rev1_class_missing_test", "rev1_class_comment", "rev1_class_" + land.FindingClassBehaviour, "rev1_class_test_style", "rev1_class_design", "revn_sev_info", "revn_sev_minor", "revn_sev_major", "revn_sev_critical", "revn_class_process", "revn_class_missing_test", "revn_class_comment", "revn_class_" + land.FindingClassBehaviour, "revn_class_test_style", "revn_class_design"}

// reviewCountCells writes one round's severity and class counts under prefix;
// a count the map lacks is zero.
func reviewCountCells(out Row, prefix string, counts map[string]int) {
	for _, suffix := range reviewCountSuffixes {
		out[prefix+suffix] = strconv.Itoa(counts[suffix])
	}
}

// JoinReviews appends the first and last attempt's verdict, score, finding and round counts and its severity and class counts; no rounds leaves every review cell empty; rows are copies.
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
			reviewCountCells(out, "rev1_", first.Counts)
			reviewCountCells(out, "revn_", last.Counts)
		}
		joined[i] = out
	}
	return header, joined
}
