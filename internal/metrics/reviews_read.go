package metrics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/steveyegge/gastown/internal/land"
)

// ReviewRound is one review attempt's verdict, score, finding count and severity and class counts.
type ReviewRound struct {
	Attempt  int
	Verdict  string
	Score    string
	Findings int
	Counts   map[string]int
}

// reviewRecord decodes the fields a round keeps, never the log's finding text.
type reviewRecord struct {
	Bead        string          `json:"bead"`
	Attempt     int             `json:"attempt"`
	Verdict     string          `json:"verdict"`
	Score       json.RawMessage `json:"score"`
	Findings    int             `json:"findings"`
	FindingText []reviewFinding `json:"finding_text"`
}

// reviewFinding decodes only the two fields Counts keeps, never finding text.
type reviewFinding struct {
	Severity string `json:"severity"`
	Class    string `json:"class"`
}

// reviewCountSuffixes are the severity and class count columns JoinReviews emits.
var reviewCountSuffixes = []string{"sev_info", "sev_minor", "sev_major", "sev_critical", "class_process", "class_missing_test", "class_comment", "class_" + land.FindingClassBehaviour, "class_test_style", "class_design"}

// reviewCounts counts each finding's severity and class by key; an unknown
// value counts as other.
func reviewCounts(findings []reviewFinding) map[string]int {
	counts := map[string]int{}
	for _, f := range findings {
		sev, class := "sev_"+f.Severity, "class_"+f.Class
		if !slices.Contains(reviewCountSuffixes, sev) {
			sev = "sev_other"
		}
		if !slices.Contains(reviewCountSuffixes, class) {
			class = "class_other"
		}
		counts[sev]++
		counts[class]++
	}
	return counts
}

// ReadReviews reads the town's review log as per-bead rounds sorted by attempt.
// A missing log is no reviews. Queue lines, non-object lines, bead-less lines,
// non-number scores and non-verdict verdicts are skipped and reported once.
func ReadReviews(env Env, reportf func(string, ...any)) (map[string][]ReviewRound, error) {
	path := filepath.Join(env.Town, ".runtime", "landings", land.ReviewsFileName)
	data, err := env.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string][]ReviewRound{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	out, skipped := map[string][]ReviewRound{}, 0
	for _, raw := range bytes.Split(data, []byte("\n")) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var rec reviewRecord
		bad := land.IsQueueLine(raw) || json.Unmarshal(raw, &rec) != nil || rec.Bead == ""
		score := string(rec.Score)
		if bad || (rec.Verdict != "" && rec.Verdict != land.VerdictApprove && rec.Verdict != land.VerdictRequestChanges) ||
			score == "" || (score[0] != '-' && (score[0] < '0' || score[0] > '9')) {
			skipped++
			continue
		}
		out[rec.Bead] = append(out[rec.Bead], ReviewRound{Attempt: rec.Attempt, Verdict: rec.Verdict, Score: score, Findings: rec.Findings, Counts: reviewCounts(rec.FindingText)})
	}
	for _, rounds := range out {
		slices.SortStableFunc(rounds, func(a, b ReviewRound) int { return a.Attempt - b.Attempt })
	}
	if skipped > 0 {
		reportf("metrics: %s: skipped %d unusable lines", land.ReviewsFileName, skipped)
	}
	return out, nil
}
