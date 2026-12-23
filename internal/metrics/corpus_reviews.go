package metrics

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/land"
)

// buildReviewsTable is the reviews table: one row per om review attempt, in log
// order. A line LoadReviews refuses, and a queue line, is no row. Author and
// author kind are AttributeReviews' answer for the bead's branch, read from the
// store of the review's rig; a bead it cannot attribute has both blank. A log or
// store that cannot be read is an error naming the log.
func buildReviewsTable(env Env) ([]string, []Row, error) {
	path := filepath.Join(env.Town, ".runtime", "landings", land.ReviewsFileName)
	data, err := env.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reviews %s: %w", path, err)
	}
	attributed, err := attributeReviewsByRig(env, LoadReviews(strings.Split(string(data), "\n"), &Dropped{}))
	if err != nil {
		return nil, nil, fmt.Errorf("reviews %s: %w", path, err)
	}
	rows := make([]Row, len(attributed))
	for i, r := range attributed {
		kind := r.AuthorKind
		if kind == AuthorKindUnknown {
			kind = ""
		}
		rows[i] = Row{"bead": r.Bead, "rig": r.Rig, "attempt": strconv.Itoa(r.Attempt),
			"score": strconv.FormatFloat(r.Score, 'f', -1, 64), "verdict": r.Verdict, "at": r.At,
			"author": r.Author, "author_kind": kind}
	}
	return []string{"bead", "rig", "attempt", "score", "verdict", "at", "author", "author_kind"}, rows, nil
}

// attributeReviewsByRig attributes each review against the beads of its own
// rig's store, since a bead id is unique within one store only. The reviews
// come back in the order given.
func attributeReviewsByRig(env Env, reviews []Review) ([]Review, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	byRig := map[string][]int{}
	var rigs []string
	for i, r := range reviews {
		if _, seen := byRig[r.Rig]; !seen {
			rigs = append(rigs, r.Rig)
		}
		byRig[r.Rig] = append(byRig[r.Rig], i)
	}
	out := make([]Review, len(reviews))
	for _, rig := range rigs {
		dir, ok := reviewDir(env.Town, rig)
		if !ok {
			return nil, fmt.Errorf("review names rig %q, not one path element under the town", rig)
		}
		idx := byRig[rig]
		group := make([]Review, 0, len(idx))
		records := make([]land.ReviewRecord, 0, len(idx))
		for _, i := range idx {
			group = append(group, reviews[i])
			records = append(records, land.ReviewRecord{BeadID: reviews[i].Bead, Rig: rig})
		}
		beads, err := storeBeads(ctx, env, dir, records)
		if err != nil {
			return nil, err
		}
		for j, r := range AttributeReviews(group, beads) {
			out[idx[j]] = r
		}
	}
	return out, nil
}

// publishCorpusReviews publishes the reviews table into dir as reviews.csv.
func publishCorpusReviews(env Env, dir string) error {
	return publishCorpusBuilt(dir, "reviews.csv", func() ([]string, []Row, error) { return buildReviewsTable(env) })
}
