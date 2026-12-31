package landworker

import (
	"context"
	"errors"
	"strings"
	"testing"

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
