package metrics

import (
	"maps"
	"slices"
	"strconv"

	"github.com/steveyegge/gastown/internal/land"
)

var reviewPrefixes = []string{"rev1_", "revn_"}

// reviewCountSuffixes are the severity and class count suffixes, in join order.
var reviewCountSuffixes = []string{"sev_info", "sev_minor", "sev_major", "sev_critical", "class_" + land.FindingClassProcess, "class_" + land.FindingClassMissingTest, "class_" + land.FindingClassComment, "class_" + land.FindingClassBehaviour, "class_" + land.FindingClassTestStyle, "class_" + land.FindingClassDesign}
var reviewBaseColumns = []string{"rev1_verdict", "rev1_score", "rev1_findings", "revn_verdict", "revn_score", "revn_findings", "rev_rounds"}

// reviewExplainOnly is the read-only list JoinReviews declares: reviewBaseColumns, then each reviewPrefixes entry crossed with reviewCountSuffixes.
var reviewExplainOnly = func() []string {
	cols := slices.Clone(reviewBaseColumns)
	for _, prefix := range reviewPrefixes {
		for _, suffix := range reviewCountSuffixes {
			cols = append(cols, prefix+suffix)
		}
	}
	return cols
}()

// JoinReviews appends the first and last attempt's verdict, score, finding and round counts, and each round's severity and class counts when it carries Counts; rows are copies. A row with no rounds, and a round whose log line had no finding_text, carries no count cell rather than an empty string, so rows built before the counts existed keep their exact maps; WriteLandings writes an absent column as an empty cell, so the CSV shows a blank, never a zero, where the counts are unknown.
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
		for _, name := range reviewBaseColumns {
			out[name] = ""
		}
		if rounds := reviews[row["bead"]]; row["bead"] != "" && len(rounds) > 0 {
			first := slices.MinFunc(rounds, func(a, b ReviewRound) int { return a.Attempt - b.Attempt })
			last := slices.MaxFunc(rounds, func(a, b ReviewRound) int { return a.Attempt - b.Attempt })
			out["rev1_verdict"], out["rev1_score"], out["rev1_findings"] = first.Verdict, first.Score, strconv.Itoa(first.Findings)
			out["revn_verdict"], out["revn_score"], out["revn_findings"] = last.Verdict, last.Score, strconv.Itoa(last.Findings)
			out["rev_rounds"] = strconv.Itoa(len(rounds))
			for j, round := range []ReviewRound{first, last} {
				if round.Counts == nil {
					continue
				}
				for _, suffix := range reviewCountSuffixes {
					out[reviewPrefixes[j]+suffix] = strconv.Itoa(round.Counts[suffix])
				}
			}
		}
		joined[i] = out
	}
	return header, joined
}
