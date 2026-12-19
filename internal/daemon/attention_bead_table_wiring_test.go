package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
)

// TestBeadTablePublishOutsideContainerMode: outside container mode the machine
// itself cannot read the bead-table publisher's state, so the collector
// registered in attention.go raises the probe item naming the not-published
// sentinel and keeps the publisher item an earlier tick raised. A reader that
// answered with no error would leave the daemon silent, and the probe item's
// absence fails this test (gt-op5eqk).
func TestBeadTablePublishOutsideContainerMode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
	s := &attentionSources{host: host, now: now}
	s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostBeadTablePublish, Kind: attention.KindHostBeadTablePublish, Summary: "held"}}}
	st := attention.State{Items: beadTablePublishCollect(t, s)}
	probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeBeadTablePublish)
	if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
		t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
	}
	if !strings.Contains(probe.Summary, errBeadTablePublishNotPublished.Error()) {
		t.Errorf("probe summary = %q, want the sentinel named", probe.Summary)
	}
	if kept, ok := attention.Find(st, attention.RuleHostBeadTablePublish); len(st.Items) != 2 || !ok || kept.Summary != "held" {
		t.Errorf("items = %+v, want the held publisher item beside the probe item", st.Items)
	}
}
