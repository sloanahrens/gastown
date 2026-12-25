package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/land"
)

// gateSlowRun is one run of rig, over its tier bar or not, with its tier and pole seconds.
func gateSlowRun(rig string, over bool, tierS, poleS float64) land.GateRun {
	return land.GateRun{Rig: rig, Over: over, TierS: tierS, TierBarS: 300, PolePkg: "./internal/daemon", PoleS: poleS}
}

func TestGateSlowAttentionItems(t *testing.T) {
	t.Parallel()
	over := gateSlowRun("gastown", true, 400, 120)
	clean := gateSlowRun("gastown", false, 200, 40)
	pole := gateSlowRun("gastown", false, 200, 90)
	beads := gateSlowRun("beads", true, 400, 120)
	cases := []struct {
		name  string
		rig   string
		runs  []land.GateRun
		items int
	}{
		{"three over-bar runs raise one item", "gastown", []land.GateRun{over, over, over}, 1},
		{"two over-bar runs raise none", "gastown", []land.GateRun{over, over}, 0},
		{"a clean newest run raises none", "gastown", []land.GateRun{over, over, clean}, 0},
		{"three pole-bound runs raise none", "gastown", []land.GateRun{pole, pole, pole}, 0},
		{"over-bar and pole-bound runs mixed raise none", "gastown", []land.GateRun{over, pole, over}, 0},
		{"only the last three runs count", "gastown", []land.GateRun{clean, over, over, over}, 1},
		{"an over-bar run before a clean newest three raises none", "gastown", []land.GateRun{over, over, over, clean}, 0},
		{"another rig's runs do not count", "gastown", []land.GateRun{over, over, beads}, 0},
		{"the item is keyed by the rig it reads", "beads", []land.GateRun{beads, beads, beads}, 1},
		{"no runs raise none", "gastown", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := gateSlowItems(tc.runs, tc.rig)
			if len(got) != tc.items {
				t.Fatalf("gateSlowItems returned %d items, want %d: %+v", len(got), tc.items, got)
			}
			if tc.items == 0 {
				return
			}
			newest := tc.runs[len(tc.runs)-1]
			for _, it := range got {
				if it.Kind != attention.KindGateSlow {
					t.Errorf("item %+v kind %q, want %q", it, it.Kind, attention.KindGateSlow)
				}
				if !gateSlowOwned(it) {
					t.Errorf("the gate-slow owns predicate does not own %+v", it)
				}
				if it.Key != "gate-slow:"+tc.rig || it.Severity != attention.SeverityMedium {
					t.Errorf("item key %q severity %q, want gate-slow:%s medium", it.Key, it.Severity, tc.rig)
				}
				if !strings.Contains(it.Summary, "were over the tier bar") || !strings.Contains(it.Summary, newest.PolePkg) || !strings.Contains(it.Summary, fmt.Sprintf("tier %.0fs", newest.TierS)) {
					t.Errorf("summary %q does not say the runs were over the tier bar and name pole %q and tier %.0fs", it.Summary, newest.PolePkg, newest.TierS)
				}
			}
		})
	}
}

// TestGateSlowSummaryLoad1: the summary names the median Load1 of the judged
// runs that carry one, the mean when two do, and "load1 unread" when none do.
func TestGateSlowSummaryLoad1(t *testing.T) {
	t.Parallel()
	load := func(v float64) *float64 { return &v }
	cases := []struct {
		name  string
		loads []*float64
		want  string
	}{
		{"three loads print the median, not the newest run's load",
			[]*float64{load(12.4), load(8.6), load(3.2)},
			"gastown: the last 3 gate runs were over the tier bar; tier 400s, median load1 9, pole ./internal/daemon 120s"},
		{"one unread load prints the mean of the other two",
			[]*float64{load(12.4), nil, load(3.2)},
			"gastown: the last 3 gate runs were over the tier bar; tier 400s, median load1 8, pole ./internal/daemon 120s"},
		{"no load reads load1 unread",
			[]*float64{nil, nil, nil},
			"gastown: the last 3 gate runs were over the tier bar; tier 400s, load1 unread, pole ./internal/daemon 120s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var runs []land.GateRun
			for _, l := range tc.loads {
				r := gateSlowRun("gastown", true, 400, 120)
				r.Load1 = l
				runs = append(runs, r)
			}
			got := gateSlowItems(runs, "gastown")
			if len(got) != 1 {
				t.Fatalf("gateSlowItems returned %d items, want 1", len(got))
			}
			if got[0].Summary != tc.want {
				t.Errorf("summary = %q, want %q", got[0].Summary, tc.want)
			}
		})
	}
}

func TestGateSlowAttentionFailedRead(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC))
	// A directory where the log file belongs: the open succeeds and the scan fails.
	if err := os.MkdirAll(filepath.Join(f.d.config.TownRoot, ".runtime", "metrics", "gate-runs.jsonl"), 0o755); err != nil {
		t.Fatalf("making the unreadable log: %v", err)
	}
	prev := attention.State{Items: []attention.Item{
		{Kind: attention.KindGateSlow, Key: "gate-slow:gastown", Severity: attention.SeverityMedium, Summary: "previous gate-slow"},
		{Kind: attention.KindPolecatStall, Key: "stall:gastown/opal", Severity: attention.SeverityHigh, Summary: "another collector's item"},
	}}
	var logs strings.Builder
	logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }
	got := collectAttention(context.Background(), prev, []attentionCollector{{collect: f.src.collectGateSlow, owns: gateSlowOwned}}, logf)

	if len(got) != 1 || got[0].Summary != "previous gate-slow" {
		t.Fatalf("a failed read kept %+v, want only the previous gate-slow item", got)
	}
	if !strings.Contains(logs.String(), "land: reading") {
		t.Errorf("the failed read is not logged; log: %q", logs.String())
	}
}

// TestGateSlowAttentionCollectOneItemPerSlowRig: a run log naming two slow rigs,
// gastown twice over the window and beads once, raises exactly one item per
// slow rig, so a rig an extra run names is not raised twice.
func TestGateSlowAttentionCollectOneItemPerSlowRig(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC))
	appendRun := func(rig string) {
		t.Helper()
		if err := land.AppendGateRun(f.d.config.TownRoot, gateSlowRun(rig, true, 400, 120)); err != nil {
			t.Fatalf("appending a %s gate run: %v", rig, err)
		}
	}
	for i := 0; i < gateSlowWindow; i++ {
		appendRun("gastown")
	}
	for i := 0; i < gateSlowWindow; i++ {
		appendRun("beads")
	}
	// gastown runs once more after beads, so the log names it twice even though
	// its newest gateSlowWindow runs are still all over the tier bar.
	appendRun("gastown")

	items, err := f.src.collectGateSlow(context.Background())
	if err != nil {
		t.Fatalf("collectGateSlow: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("collectGateSlow returned %d items, want one per slow rig (2): %+v", len(items), items)
	}
	raised := make(map[string]int)
	for _, it := range items {
		raised[it.Key]++
	}
	for _, key := range []string{"gate-slow:gastown", "gate-slow:beads"} {
		if raised[key] != 1 {
			t.Errorf("item %q raised %d times, want exactly once; items: %+v", key, raised[key], items)
		}
	}
}
