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

// reviewRecord decodes the fields a round keeps; Text is finding_text, parsed apart so a bad value keeps its round.
type reviewRecord struct {
	Bead     string          `json:"bead"`
	Attempt  int             `json:"attempt"`
	Verdict  string          `json:"verdict"`
	Score    json.RawMessage `json:"score"`
	Findings int             `json:"findings"`
	Text     json.RawMessage `json:"finding_text"`
}

// reviewCounts counts finding severities and classes into keys built from
// reviewCountSuffixes (null, unknown or omitted counterpart is other; a finding
// naming neither field is skipped; a non-array or other value type is not ok).
func reviewCounts(raw json.RawMessage) (map[string]int, bool) {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 {
		return nil, true
	}
	var findings []map[string]json.RawMessage
	if json.Unmarshal(raw, &findings) != nil || findings == nil {
		return nil, false
	}
	var counts map[string]int
	for _, f := range findings {
		if f == nil {
			return nil, false
		}
		if f["severity"] == nil && f["class"] == nil {
			continue
		}
		if counts == nil {
			counts = map[string]int{}
		}
		for _, k := range []struct{ field, prefix string }{{"severity", "sev_"}, {"class", "class_"}} {
			key := k.prefix + "other"
			if rawValue, ok := f[k.field]; ok {
				var value *string
				if json.Unmarshal(rawValue, &value) != nil {
					return nil, false
				}
				if value != nil && slices.Contains(reviewCountSuffixes, k.prefix+*value) {
					key = k.prefix + *value
				}
			}
			counts[key]++
		}
	}
	return counts, true
}

// ReadReviews reads the town's review log as per-bead rounds sorted by attempt.
// A missing log is no reviews. Queue lines, non-object lines, bead-less lines,
// non-number scores and non-verdict verdicts are skipped and reported once; a
// malformed finding_text keeps its round with zero counts and adds one skip.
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
		counts, countsOK := reviewCounts(rec.Text)
		if !countsOK {
			skipped++
		}
		out[rec.Bead] = append(out[rec.Bead], ReviewRound{Attempt: rec.Attempt, Verdict: rec.Verdict, Score: score, Findings: rec.Findings, Counts: counts})
	}
	for _, rounds := range out {
		slices.SortStableFunc(rounds, func(a, b ReviewRound) int { return a.Attempt - b.Attempt })
	}
	if skipped > 0 {
		reportf("metrics: %s: skipped %d unusable lines", land.ReviewsFileName, skipped)
	}
	return out, nil
}
