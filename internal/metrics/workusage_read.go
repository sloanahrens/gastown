package metrics

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"

	"github.com/steveyegge/gastown/internal/beads"
)

// WorkUsage is a bead's work cost and activity; CostUSD is empty when unpriced.
type WorkUsage struct {
	CostUSD                                                     string
	WallS, ToolCalls, Edits, TestRuns, FailedTestRuns, Sessions int
}
type workActivity struct {
	ToolCalls      int `json:"tool_calls"`
	Edits          int `json:"edits"`
	TestRuns       int `json:"test_runs"`
	FailedTestRuns int `json:"failed_test_runs"`
}
type workUsageRec struct {
	EstCostUSD *float64          `json:"est_cost_usd"`
	WallS      float64           `json:"wall_s"`
	Activity   workActivity      `json:"activity"`
	Sessions   []json.RawMessage `json:"sessions"`
}

// ReadWorkUsage reads each bead's <town>/.runtime/usage/beads/<bead>.work.json
// through env.ReadFile: missing records and non-plain ids are left out, bad JSON is skipped, an
// all-bad read errors with the skipped count, any other read error names the bead.
func ReadWorkUsage(env Env, ids []string) (map[string]WorkUsage, error) {
	out := make(map[string]WorkUsage, len(ids))
	bad, read := 0, 0
	for _, bead := range ids {
		if !beads.IsBeadIDToken(bead) {
			continue
		}
		data, err := env.ReadFile(filepath.Join(env.Town, ".runtime", "usage", "beads", bead+".work.json"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read work usage for %s: %w", bead, err)
		}
		read++
		var rec workUsageRec
		if err := json.Unmarshal(data, &rec); err != nil {
			bad++
			continue
		}
		u := WorkUsage{WallS: int(math.Round(rec.WallS)), ToolCalls: rec.Activity.ToolCalls, Edits: rec.Activity.Edits, TestRuns: rec.Activity.TestRuns, FailedTestRuns: rec.Activity.FailedTestRuns, Sessions: len(rec.Sessions)}
		if rec.EstCostUSD != nil {
			u.CostUSD = strconv.FormatFloat(*rec.EstCostUSD, 'f', 4, 64)
		}
		out[bead] = u
	}
	if read > 0 && bad == read {
		return nil, fmt.Errorf("read work usage: all %d records unreadable", bad)
	}
	return out, nil
}
