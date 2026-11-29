package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestDesktopPruneOutsideContainerMode: outside container mode the machine
// itself cannot read the cleanup state, so the collector registered in
// attention.go raises the probe item naming why and keeps the cleanup item an
// earlier tick raised. A reader that answered with no error would leave the
// daemon silent, and the probe item's absence fails this test (gt-nc23ii).
func TestDesktopPruneOutsideContainerMode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
	s := &attentionSources{host: host, now: now}
	s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostDesktopPrune, Kind: attention.KindHostDesktopPrune, Summary: "held"}}}
	st := attention.State{Items: desktopPruneCollect(t, s)}
	probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeDesktopPrune)
	if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
		t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
	}
	if !strings.Contains(probe.Summary, errDesktopPruneNotPublished.Error()) {
		t.Errorf("probe summary = %q, want the sentinel named", probe.Summary)
	}
	if kept, ok := attention.Find(st, attention.RuleHostDesktopPrune); len(st.Items) != 2 || !ok || kept.Summary != "held" {
		t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
	}
}
