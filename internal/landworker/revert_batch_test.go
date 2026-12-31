package landworker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/land"
)

const (
	batchMidSHA  = "1111111111111111111111111111111111111111"
	batchTopBase = "2222222222222222222222222222222222222222"
)

// batchHarness returns a revert harness whose landings file holds the batch
// gt-b1, gt-b2, gt-b3 bottom first, stacked from greenSHA to redSHA, and the
// top member's record naming all three.
func batchHarness(t *testing.T) (*revertHarness, land.LandingRecord) {
	t.Helper()
	h := newRevertHarness(t, greenSHA)
	h.files.recs = []land.LandingRecord{
		{BeadID: "gt-b1", Rig: "gastown", Target: "main", Base: greenSHA, LandedCommit: batchMidSHA},
		{BeadID: "gt-b2", Rig: "gastown", Target: "main", Base: batchMidSHA, LandedCommit: batchTopBase},
		{BeadID: "gt-b3", Rig: "gastown", Target: "main", Base: batchTopBase, LandedCommit: redSHA},
	}
	rec := land.LandingRecord{BeadID: "gt-b3", Rig: "gastown", Target: "main", Base: batchTopBase, LandedCommit: redSHA,
		BatchBeads: []string{"gt-b1", "gt-b2", "gt-b3"}}
	return h, rec
}

// diffByBead makes the harness report the changed paths given for each member.
func (h *revertHarness) diffByBead(changed map[string][]string) {
	h.r.Diff = func(_ context.Context, rec land.LandingRecord) ([]string, error) {
		return changed[rec.BeadID], nil
	}
}

func TestBatchCulprit(t *testing.T) {
	t.Parallel()
	t.Run("names the one member whose diff can have moved the failing package", func(t *testing.T) {
		t.Parallel()
		h, rec := batchHarness(t)
		h.diffByBead(map[string][]string{
			"gt-b1": {"docs/a.md"},
			"gt-b2": {"internal/a/a.go"},
			"gt-b3": {"scripts/lint.sh"},
		})
		member, why := h.r.batchCulprit(context.Background(), rec, greenSHA, blame{packages: []string{pkgA}})
		if why != "" || member.BeadID != "gt-b2" || member.LandedCommit != batchTopBase {
			t.Fatalf("batchCulprit = (%+v, %q); want gt-b2 and no why", member, why)
		}
	})
	for _, tc := range []struct {
		name    string
		setup   func(h *revertHarness, rec *land.LandingRecord)
		wantWhy []string
	}{
		{
			name: "none can have moved it",
			setup: func(h *revertHarness, _ *land.LandingRecord) {
				h.diffByBead(map[string][]string{"gt-b1": {"docs/a.md"}, "gt-b2": {"docs/b.md"}, "gt-b3": {"docs/c.md"}})
			},
			wantWhy: []string{"0 members of the batch", "gt-b1, gt-b2, gt-b3"},
		},
		{
			name: "two can have moved it",
			setup: func(h *revertHarness, _ *land.LandingRecord) {
				h.diffByBead(map[string][]string{"gt-b1": {"internal/a/a.go"}, "gt-b2": {"docs/b.md"}, "gt-b3": {"internal/b/b.go"}})
			},
			wantWhy: []string{"2 members of the batch", "gt-b1, gt-b2, gt-b3"},
		},
		{
			name: "a member has no landing record",
			setup: func(_ *revertHarness, rec *land.LandingRecord) {
				rec.BatchBeads = []string{"gt-b1", "gt-missing", "gt-b3"}
			},
			wantWhy: []string{"gt-missing"},
		},
		{
			name: "a member's landing record is unreadable",
			setup: func(h *revertHarness, _ *land.LandingRecord) {
				h.files.err = errors.New("landings file unreadable")
			},
			wantWhy: []string{"gt-b1"},
		},
		{
			name: "the first member is not based on the last green",
			setup: func(h *revertHarness, _ *land.LandingRecord) {
				h.files.recs[0].Base = "5555555555555555555555555555555555555555"
			},
			wantWhy: []string{"gt-b1", "55555555", "66666666"},
		},
		{
			name: "the top member is not the red commit",
			setup: func(h *revertHarness, _ *land.LandingRecord) {
				h.files.recs[2].LandedCommit = "9999999999999999999999999999999999999999"
			},
			wantWhy: []string{"gt-b3", "99999999", "77777777"},
		},
		{
			name: "the record names no batch members",
			setup: func(_ *revertHarness, rec *land.LandingRecord) {
				rec.BatchBeads = nil
			},
			wantWhy: []string{"gt-b3"},
		},
		{
			name: "the landings file is unavailable",
			setup: func(h *revertHarness, _ *land.LandingRecord) {
				h.r.Landings = nil
			},
			wantWhy: []string{"gt-b3"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, rec := batchHarness(t)
			tc.setup(h, &rec)
			member, why := h.r.batchCulprit(context.Background(), rec, greenSHA, blame{packages: []string{pkgA}})
			if why == "" {
				t.Fatalf("batchCulprit returned (%+v, \"\"); want a why", member)
			}
			if member.BeadID != "" {
				t.Errorf("member = %+v; want the zero record when why is set", member)
			}
			for _, want := range tc.wantWhy {
				if !strings.Contains(why, want) {
					t.Errorf("why = %q; want it to contain %q", why, want)
				}
			}
		})
	}
}

// redBatchHarness is a batch harness whose top record names the batch and
// whose gt-b2 member is the culprit bead: its diff is the only Go input.
func redBatchHarness(t *testing.T) *revertHarness {
	t.Helper()
	h, rec := batchHarness(t)
	h.files.recs[2].BatchBeads = rec.BatchBeads
	h.bd.Seed(beads.Issue{ID: "gt-b2", Title: "batch work", Status: "closed", Type: "task", Assignee: "gastown/polecats/opal"})
	h.diffByBead(map[string][]string{
		"gt-b1": {"docs/a.md"},
		"gt-b2": {"internal/a/a.go"},
		"gt-b3": {"scripts/lint.sh"},
	})
	return h
}

// A red batch reverts the one member whose diff can have moved the failing
// package, not the top member whose record names the batch.
func TestRedMainRevertsTheBatchMemberThatCanHaveBrokenMain(t *testing.T) {
	t.Parallel()
	h := redBatchHarness(t)
	h.red(context.Background(), PostLand{BeadID: "gt-b3", Commit: redSHA, Target: "main"})

	wantBranch := RevertBranch("gt-b2", batchTopBase)
	if len(h.reverts) != 1 || h.reverts[0] != batchTopBase+" on "+wantBranch {
		t.Fatalf("reverts built %v; want %s on %s", h.reverts, batchTopBase, wantBranch)
	}
	rv := h.revertBeads(t)
	if len(rv) != 1 || rv[0].Title != RevertTitle("gastown", "gt-b2") || !beads.HasLabel(rv[0], land.LabelReadyToLand) {
		t.Fatalf("revert beads %+v; want one for gt-b2, ready to land", rv)
	}
	if culprit, landed, ok := ParseRevertNote(rv[0].Notes); !ok || culprit != "gt-b2" || landed != batchTopBase {
		t.Fatalf("revert note %q; want gt-b2 at %s", rv[0].Notes, batchTopBase)
	}
	if s := h.lastStatus(); !strings.HasSuffix(s, "reverting gt-b2 as "+rv[0].ID) {
		t.Fatalf("status %q; want the revert of gt-b2 named", s)
	}
	if st, _ := h.state.Load(); st.Revert == nil || st.Revert.Culprit != "gt-b2" || st.Revert.Bead != rv[0].ID {
		t.Fatalf("state %+v; want the revert of gt-b2 in flight as %s", st, rv[0].ID)
	}
}

// A red batch that no single member can be blamed for files no revert and
// says why.
func TestRedMainFilesNoRevertWhenABatchHasNoSingleCulprit(t *testing.T) {
	t.Parallel()
	h := redBatchHarness(t)
	h.diffByBead(map[string][]string{
		"gt-b1": {"internal/a/a.go"},
		"gt-b2": {"internal/b/b.go"},
		"gt-b3": {"docs/c.md"},
	})
	h.red(context.Background(), PostLand{BeadID: "gt-b3", Commit: redSHA, Target: "main"})

	if len(h.reverts) != 0 || len(h.revertBeads(t)) != 0 {
		t.Fatalf("reverts %v, beads %+v; want none when the batch has no single culprit", h.reverts, h.revertBeads(t))
	}
	if s := h.lastStatus(); !strings.Contains(s, "no revert: 2 members of the batch can have moved what failed (gt-b1, gt-b2, gt-b3)") {
		t.Fatalf("status %q; want the batch's no-culprit reason", s)
	}
	if st, _ := h.state.Load(); st.Revert != nil {
		t.Fatalf("state %+v; no revert was filed, so none is in flight", st)
	}
}
