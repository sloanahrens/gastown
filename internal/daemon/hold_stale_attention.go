package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
)

// holdStaleHeldLabel is the hold label beside the overseer-only and
// needs-overseer spellings. It is spelled "held": `bd list --label held --all`
// run from the gastown rig on 2026-11-13 returns the beads that carry it.
const holdStaleHeldLabel = "held"

// holdStaleLabels are the labels that hold a bead for the overseer, in the
// order the summary lists them. gt:needs-overseer and needs-overseer are both
// read: the readers hold each spelling beside the other (internal/dispatch/dispatch_hold.go).
var holdStaleLabels = []string{
	dispatch.OverseerOnlyLabel,
	"needs-overseer",
	dispatch.NeedsOverseerLabel,
	holdStaleHeldLabel,
}

// holdStaleReleaseLogLabel marks an append-only release log, which keeps its
// hold label by design (dv-2d7z, dv-f6pe); the alert would otherwise raise it
// every day. It is not a hold label: a bead wearing it is skipped, not judged.
const holdStaleReleaseLogLabel = "release-log"

const (
	// holdStaleDepsClosedAfter is the age past which a hold whose dependencies
	// are all closed is raised at medium severity. Age is the bead's created
	// time: the time its hold label was added is not on the issue.
	holdStaleDepsClosedAfter = 24 * time.Hour
	// holdStaleAnyDepsAfter is the age past which a hold is raised at high
	// severity whatever its dependencies, so a blocked hold cannot sit forever.
	holdStaleAnyDepsAfter = 72 * time.Hour
)

// collectHoldStale raises one item per bead that wears a hold label and has
// been held past a window, measured from the bead's created time: the time its
// label was added is not on the issue. A bead held over one day with every
// blocking dependency closed is raised medium; a bead held over three days is
// raised high whatever its dependencies. The key is the bead, so one bead
// raises one item however many ticks it stays held, and the item clears when
// the labels go or the bead closes.
//
// Dependencies are read with one bd show per candidate older than one day, so
// the reads are bounded to the holds that could raise an item. A failed label
// list fails the collection, so the previous tick's items are kept
// (collectAttention). A bead that cannot be judged (an unparseable created
// time, a failed show, or a show that returns nothing) is skipped with one
// log line naming it, and the other beads' items are still raised. A bead
// labeled release-log is skipped. Every other bead goes through judgeHold: the
// deferral check first, so a defer_until date after now skips it before its age
// or dependencies are read; then the two rules. One whose defer_until does not
// parse is skipped as unjudgeable.
func (s *attentionSources) collectHoldStale(ctx context.Context) ([]attention.Item, error) {
	var out []attention.Item
	seen := map[string]bool{}
	for _, rig := range s.holdRigs() {
		for _, label := range holdStaleLabels {
			issues, err := s.holdBeads(ctx, rig, label)
			if err != nil {
				return nil, fmt.Errorf("%s: listing %s holds: %w", rig, label, err)
			}
			for _, is := range issues {
				if is == nil || seen[is.ID] || beads.IssueStatus(strings.TrimSpace(is.Status)).IsTerminal() {
					continue
				}
				seen[is.ID] = true
				if holdStaleExempt(is.Labels) {
					continue
				}
				it, ok, err := s.judgeHold(ctx, rig, is)
				if err != nil {
					s.d.logger.Printf("attention: collector %s: skipped %s: %v", attention.KindHoldStale, is.ID, err)
					continue
				}
				if ok {
					out = append(out, it)
				}
			}
		}
	}
	return out, nil
}

// judgeHold judges one held bead: the deferral check first, so a bead parked by
// a future defer_until date raises nothing and its age and dependencies are not
// read; then the two rules. It returns the bead's item, if it raises one.
func (s *attentionSources) judgeHold(ctx context.Context, rig string, is *beads.Issue) (attention.Item, bool, error) {
	verdict, err := holdStaleDeferral(is.DeferUntil, s.now)
	if err != nil {
		return attention.Item{}, false, err
	}
	if verdict == holdStaleWait {
		return attention.Item{}, false, nil
	}
	created, err := time.Parse(time.RFC3339, is.CreatedAt)
	if err != nil {
		return attention.Item{}, false, fmt.Errorf("created %q is not RFC 3339: %w", is.CreatedAt, err)
	}
	age := s.now.Sub(created)
	if age <= holdStaleDepsClosedAfter {
		return attention.Item{}, false, nil
	}

	severity := attention.SeverityMedium
	raised := "over one day, every dependency closed"
	if age > holdStaleAnyDepsAfter {
		severity = attention.SeverityHigh
		raised = "over three days, whatever its dependencies"
	} else {
		full, err := s.holdBead(ctx, rig, is.ID)
		if err != nil {
			return attention.Item{}, false, fmt.Errorf("reading dependencies: %w", err)
		}
		if full == nil {
			return attention.Item{}, false, errors.New("listed as held but not shown")
		}
		if len(beads.UnresolvedBlockerIDs(full.Dependencies)) > 0 {
			return attention.Item{}, false, nil
		}
	}

	return attention.Item{
		Key:      "hold-stale:" + is.ID,
		Kind:     attention.KindHoldStale,
		Severity: severity,
		Rig:      rig,
		Bead:     is.ID,
		Summary: fmt.Sprintf("%s held %s by created time (labels %s); raised: %s",
			is.ID, parkedAge(age), strings.Join(holdStaleLabelsOn(is.Labels), ", "), raised),
	}, true, nil
}

// holdStaleExempt reports whether a bead is an append-only release log, held
// on purpose, so the alert leaves it alone.
func holdStaleExempt(labels []string) bool {
	for _, label := range labels {
		if label == holdStaleReleaseLogLabel {
			return true
		}
	}
	return false
}

// holdStaleLabelsOn is the hold labels a bead carries, in holdStaleLabels order.
func holdStaleLabelsOn(labels []string) []string {
	var out []string
	for _, want := range holdStaleLabels {
		for _, have := range labels {
			if have == want {
				out = append(out, want)
				break
			}
		}
	}
	return out
}

// holdStaleVerdict is whether a held bead is parked until a date (wait) or
// judged by the hold-stale rules (judge).
type holdStaleVerdict string

const (
	holdStaleWait  holdStaleVerdict = "wait"
	holdStaleJudge holdStaleVerdict = "judge"
)

// holdStaleDeferral decides whether a bead is parked by its defer_until date:
// only a date after now waits. An empty date, or a date at or before now,
// judges. A non-empty value that is not RFC 3339 is an error.
func holdStaleDeferral(deferUntil string, now time.Time) (holdStaleVerdict, error) {
	if deferUntil == "" {
		return holdStaleJudge, nil
	}
	until, err := time.Parse(time.RFC3339, deferUntil)
	if err != nil {
		return "", fmt.Errorf("defer_until %q is not RFC 3339: %w", deferUntil, err)
	}
	if until.After(now) {
		return holdStaleWait, nil
	}
	return holdStaleJudge, nil
}

// holdStaleItem picks the hold-stale items out of the kind's previous items, so
// a failed collector keeps only its own (collectAttention).
func holdStaleItem(it attention.Item) bool {
	return it.Kind == attention.KindHoldStale && strings.HasPrefix(it.Key, "hold-stale:")
}
