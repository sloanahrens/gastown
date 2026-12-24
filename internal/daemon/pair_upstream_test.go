package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/templates"
)

// upstreamWarnLine is the preflight's warning as the images build prints it.
const upstreamWarnLine = templates.SweepDockerUpstreamWarningMarker + " " + templates.SweepDockerUpstreamImage + " has layers the registry no longer serves: "

// TestUpstreamWarnItemNamesTheLine: the marker's line, cut at 300 bytes and ending at
// its newline, is the one item's Summary, keyed by the rig at the run's commit.
func TestUpstreamWarnItemNamesTheLine(t *testing.T) {
	t.Parallel()
	line := upstreamWarnLine + strings.Repeat("x", 300)
	r, api := inputGapRig(t, "pin-drift guard: ok\n"+line+"\nlater output\n")

	items := upstreamWarnItems(context.Background(), r, nil)

	want := "images build " + api.runs[0].CommitSHA[:12] + ": " + line[:300]
	if len(items) != 1 || items[0].Key != "deploy-pair-upstream-warn:gastown:not-served" || items[0].Kind != attention.KindDeployPairUpstreamWarn ||
		items[0].Severity != attention.SeverityLow || items[0].Rig != "gastown" || items[0].SHA != api.runs[0].CommitSHA || items[0].Summary != want {
		t.Errorf("items = %+v, want one item with summary %q at the run's commit", items, want)
	}
}

// TestUpstreamWarnItemClearsWhenTheBuildIsClean: a log that was read and lacks the
// marker gives no item, held or not.
func TestUpstreamWarnItemClearsWhenTheBuildIsClean(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-upstream-warn:gastown:not-served", Kind: attention.KindDeployPairUpstreamWarn, Rig: "gastown"}
	r, _ := inputGapRig(t, pairGapLog)
	for _, prev := range [][]attention.Item{{held}, nil} {
		if got := upstreamWarnItems(context.Background(), r, prev); len(got) != 0 {
			t.Errorf("a clean log with %d held: items = %+v, want none", len(prev), got)
		}
	}
}

// TestUpstreamWarnItemKeyNamesTheClass: the key's class is decided by the line's
// start, before the 300-byte cut, so a cannot-check error that quotes the
// not-served phrase stays cannot-check.
func TestUpstreamWarnItemKeyNamesTheClass(t *testing.T) {
	t.Parallel()
	cannotCheck := templates.SweepDockerUpstreamWarningMarker + " " + templates.SweepDockerUpstreamImage + " cannot be checked: "
	held := attention.Item{Key: "deploy-pair-upstream-warn:gastown:cannot-check", Kind: attention.KindDeployPairUpstreamWarn, Rig: "gastown"}
	tests := []struct {
		name string
		log  string
		prev []attention.Item
		want []string
	}{
		{name: "not-served line", log: upstreamWarnLine + "sha256:1\n", want: []string{"deploy-pair-upstream-warn:gastown:not-served"}},
		{name: "cannot-check line", log: cannotCheck + "registry unreachable\n", want: []string{"deploy-pair-upstream-warn:gastown:cannot-check"}},
		{name: "cannot-check line quoting the not-served phrase", log: cannotCheck + templates.SweepDockerUpstreamNotServed + "\n", want: []string{"deploy-pair-upstream-warn:gastown:cannot-check"}},
		{name: "held cannot-check and newest log says not-served", log: upstreamWarnLine + "x\n", prev: []attention.Item{held}, want: []string{"deploy-pair-upstream-warn:gastown:not-served"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, _ := inputGapRig(t, tt.log)
			var got []string
			for _, it := range upstreamWarnItems(context.Background(), r, tt.prev) {
				got = append(got, it.Key)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("item keys = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestUpstreamWarnItemUnreadableKeepsTheHeldItem: a listing or log that cannot be read
// keeps the held item and adds the unreadable item; an empty listing keeps a held item
// and gives nothing when none is held, since a rig that never built has nothing to raise.
func TestUpstreamWarnItemUnreadableKeepsTheHeldItem(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-upstream-warn:gastown:cannot-check", Kind: attention.KindDeployPairUpstreamWarn, Rig: "gastown"}
	unreadable := pairReadyUnreadableItem("gastown", errors.New("x")).Key
	tests := []struct {
		name  string
		prev  []attention.Item
		apply func(*fakePairAPI)
		want  []string
	}{
		{name: "a listing that cannot be read keeps the held item", prev: []attention.Item{held}, apply: func(api *fakePairAPI) { api.runErr = errors.New("boom") }, want: []string{held.Key, unreadable}},
		{name: "a log that cannot be read keeps the held item", prev: []attention.Item{held}, apply: func(api *fakePairAPI) { api.logErr = errors.New("boom") }, want: []string{held.Key, unreadable}},
		{name: "an empty log keeps the held item", prev: []attention.Item{held}, apply: func(api *fakePairAPI) { api.logs[10] = " \n" }, want: []string{held.Key, unreadable}},
		{name: "an empty listing keeps the held item", prev: []attention.Item{held}, apply: func(api *fakePairAPI) { api.runs = nil }, want: []string{held.Key, unreadable}},
		{name: "an empty listing with nothing held gives nothing", apply: func(api *fakePairAPI) { api.runs = nil }, want: nil},
		{name: "a listing that cannot be read with nothing held adds the unreadable item", apply: func(api *fakePairAPI) { api.runErr = errors.New("boom") }, want: []string{unreadable}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, api := inputGapRig(t, upstreamWarnLine+"x\n")
			tt.apply(api)

			var got []string
			for _, it := range upstreamWarnItems(context.Background(), r, tt.prev) {
				got = append(got, it.Key)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("item keys = %v, want %v", got, tt.want)
			}
		})
	}
}
