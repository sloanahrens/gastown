package metrics

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/steveyegge/gastown/internal/land"
)

// ReviewRound is one review attempt's verdict, score and finding count.
type ReviewRound struct {
	Attempt  int
	Verdict  string
	Score    string
	Findings int
	Counts   map[string]int
}

// reviewLine reads only the fields a round keeps, never the log's finding text.
type reviewLine struct {
	Bead     string          `json:"bead"`
	Attempt  int             `json:"attempt"`
	Verdict  string          `json:"verdict"`
	Score    json.RawMessage `json:"score"`
	Findings int             `json:"findings"`
}

// ReadReviews reads the town's review log as per-bead rounds sorted by attempt; a missing log is no reviews, and queue, bad and bead-less lines are skipped and reported once.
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
		var line reviewLine
		if land.IsQueueLine(raw) || json.Unmarshal(raw, &line) != nil || line.Bead == "" {
			skipped++
			continue
		}
		out[line.Bead] = append(out[line.Bead], ReviewRound{Attempt: line.Attempt, Verdict: line.Verdict, Score: string(line.Score), Findings: line.Findings})
	}
	for _, rounds := range out {
		slices.SortStableFunc(rounds, func(a, b ReviewRound) int { return cmp.Compare(a.Attempt, b.Attempt) })
	}
	if skipped > 0 {
		reportf("metrics: %s: skipped %d unusable lines", land.ReviewsFileName, skipped)
	}
	return out, nil
}
