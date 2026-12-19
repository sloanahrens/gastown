package metrics

import (
	"maps"
	"slices"
	"strconv"

	"github.com/steveyegge/gastown/internal/land"
)

var reviewPrefixes = []string{"rev1_", "revn_"}

var reviewCountSuffixes = []string{"sev_info", "sev_minor", "sev_major", "sev_critical", "class_process", "class_missing_test", "class_comment", "class_" + land.FindingClassBehaviour, "class_test_style", "class_design"}

var reviewBaseColumns = []string{"rev1_verdict", "rev1_score", "rev1_findings", "revn_verdict", "revn_score", "revn_findings", "rev_rounds"}

// reviewExplainOnly is the read-only list JoinReviews declares, built from reviewBaseColumns and each reviewPrefixes by reviewCountSuffixes pair.
var reviewExplainOnly = func() []string {
	cols := slices.Clone(reviewBaseColumns)
	for _, prefix := range reviewPrefixes {
		for _, suffix := range reviewCountSuffixes {
			cols = append(cols, prefix+suffix)
		}
	}
	return cols
}()

// JoinReviews appends the first and last attempt's verdict, score, finding and round counts and its severity and class counts; no rounds leaves every review cell empty; a round with no Counts map gets no count cells; rows are copies.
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
