package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// hostProbes carries the Docker Desktop cleanup read, so a host that lacks it
// does not compile: the read is not an optional interface a host may quietly
// omit (gt-1a240o).
var _ = hostProbes.DesktopPrune

// desktopPruneSource is the sources a tick hands the collector, its host publishing field as a Mac does.
func desktopPruneSource(t *testing.T, now time.Time, field *hostprobe.Field[hostprobe.DesktopPrune]) *attentionSources {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, DesktopPrune: field})
	return &attentionSources{host: p, now: now}
}

// desktopPruneCollect runs the table entry for the kind, so a dropped entry fails here.
func desktopPruneCollect(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	for _, c := range s.collectors() {
		if c.kind == attention.KindHostDesktopPrune && c.collect != nil {
			items, err := c.collect(t.Context())
			if err != nil {
				t.Fatalf("collector: %v", err)
			}
			return items
		}
	}
	t.Fatal("no host-desktop-prune collector in collectors()")
	return nil
}

// A stale, failed or absent cleanup raises the item, and a refused file raises the probe item beside it.
func TestDesktopPruneCollect(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		field *hostprobe.Field[hostprobe.DesktopPrune]
		fake  *fakeHost
		text  string // "" wants no item
	}{
		{"stale", &hostprobe.Field[hostprobe.DesktopPrune]{Value: hostprobe.DesktopPrune{LastGood: now.Add(-100 * time.Hour)}}, nil, "100h0m0s ago"},
		{"fresh", &hostprobe.Field[hostprobe.DesktopPrune]{Value: hostprobe.DesktopPrune{LastGood: now.Add(-time.Hour)}}, nil, ""},
		{"never completed", &hostprobe.Field[hostprobe.DesktopPrune]{}, nil, "no Docker Desktop cleanup has completed"},
		{"failed", &hostprobe.Field[hostprobe.DesktopPrune]{Err: "exit 1"}, nil, "Docker Desktop cleanup failed: exit 1"},
		{"not published", nil, nil, ""},
		{"stale through fakeHost", nil, &fakeHost{desktopPrune: &hostprobe.Field[hostprobe.DesktopPrune]{Value: hostprobe.DesktopPrune{LastGood: now.Add(-100 * time.Hour)}}}, "100h0m0s ago"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var s *attentionSources
			if tt.fake != nil {
				s = &attentionSources{host: tt.fake, now: now}
			} else {
				s = desktopPruneSource(t, now, tt.field)
			}
			items := desktopPruneCollect(t, s)
			if tt.text == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != attention.RuleHostDesktopPrune || items[0].Kind != attention.KindHostDesktopPrune || items[0].Severity != attention.SeverityLow {
				t.Fatalf("items = %+v, want one low %q item", items, attention.RuleHostDesktopPrune)
			}
			if !strings.Contains(items[0].Summary, tt.text) {
				t.Errorf("Summary = %q, want %q", items[0].Summary, tt.text)
			}
		})
	}
	t.Run("refused file keeps the rule", func(t *testing.T) {
		t.Parallel()
		s := desktopPruneSource(t, now, nil)
		if err := os.Remove(s.host.(fileHostProbes).path); err != nil {
			t.Fatal(err)
		}
		s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostDesktopPrune, Kind: attention.KindHostDesktopPrune, Summary: "held"}}}
		st := attention.State{Items: desktopPruneCollect(t, s)}
		probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeDesktopPrune)
		if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
			t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
		}
		if !strings.Contains(probe.Summary, errProbeFileRefused.Error()) {
			t.Errorf("probe summary = %q, want the refusal named", probe.Summary)
		}
		if kept, ok := attention.Find(st, attention.RuleHostDesktopPrune); len(st.Items) != 2 || !ok || kept.Summary != "held" {
			t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
		}
	})
}
