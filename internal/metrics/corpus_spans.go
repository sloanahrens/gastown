package metrics

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/polecat/spans"
)

// buildSpansTable is one row per attempt of each bead whose span log has a plain
// name, sorted by bead then attempt. A bead whose log cannot be summarized fails
// the table with an error naming it; a missing spans directory is an error naming it.
func buildSpansTable(env Env) ([]string, []Row, error) {
	if env.ReadDir == nil {
		return nil, nil, errors.New("spans table: Env.ReadDir is unset")
	}
	dir := spans.DefaultDir(env.Town)
	entries, err := env.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var beads []string
	for _, entry := range entries {
		if bead, ok := strings.CutSuffix(entry.Name, ".jsonl"); ok && plainCell(bead) != "" {
			beads = append(beads, bead)
		}
	}
	slices.Sort(beads)
	store := spans.New(dir, nil)
	rows := []Row{}
	for _, bead := range beads {
		sum, err := store.Summarize(bead)
		if err != nil {
			return nil, nil, fmt.Errorf("spans table: summarize %s: %w", bead, err)
		}
		for i, a := range sum.Attempts {
			rows = append(rows, Row{"bead": bead, "attempt": strconv.Itoa(i + 1), "seat": plainCell(a.Seat),
				"started_at": a.StartedAt.UTC().Format(time.RFC3339), "secs": strconv.FormatFloat(a.Secs, 'f', -1, 64),
				"open": strconv.FormatBool(a.Open), "lower_bound": strconv.FormatBool(a.LowerBound)})
		}
	}
	return []string{"bead", "attempt", "seat", "started_at", "secs", "open", "lower_bound"}, rows, nil
}

// publishCorpusSpans publishes the attempts as spans.csv; a failed build removes the stale file.
func publishCorpusSpans(env Env, dir string) error {
	return publishCorpusBuilt(dir, "spans.csv", func() ([]string, []Row, error) { return buildSpansTable(env) })
}
