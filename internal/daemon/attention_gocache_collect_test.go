package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// hostProbes carries the Go cache trim read, so a host that lacks it does not
// compile: the read is not an optional interface a host may quietly omit
// (gt-ewvydy).
var _ = hostProbes.GoCacheTrim

// gocacheSource is the sources a tick hands the collector, its host publishing
// field as a Mac's host agent does.
func gocacheSource(t *testing.T, now time.Time, field *hostprobe.Field[hostprobe.GoCacheTrim]) *attentionSources {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, GoCacheTrim: field})
	return &attentionSources{host: p, now: now}
}

// gocacheCollect runs the table entry for the kind, so a dropped entry fails here.
func gocacheCollect(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	for _, c := range s.collectors() {
		if c.kind == attention.KindHostGoCacheTrim && c.collect != nil {
			items, err := c.collect(t.Context())
			if err != nil {
				t.Fatalf("collector: %v", err)
			}
			return items
		}
	}
	t.Fatal("no host-gocache-trim collector in collectors()")
	return nil
}

// A published reading decides the rule: a stale, failed or absent trim raises
// the item; a fresh one, or a file without the field, raises none. The read is
// part of hostProbes, so a fakeHost's stale reading reaches the same collector
// (gt-ewvydy).
func TestGoCacheTrimCollectReadsTheProbeFile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		field *hostprobe.Field[hostprobe.GoCacheTrim]
		fake  bool   // build the sources over a fakeHost instead of the probe file
		text  string // "" wants no item
	}{
		{"stale", &hostprobe.Field[hostprobe.GoCacheTrim]{Value: hostprobe.GoCacheTrim{LastGood: now.Add(-13 * time.Hour)}}, false, "13h0m0s ago"},
		{"stale through fakeHost", &hostprobe.Field[hostprobe.GoCacheTrim]{Value: hostprobe.GoCacheTrim{LastGood: now.Add(-13 * time.Hour)}}, true, "13h0m0s ago"},
		{"fresh", &hostprobe.Field[hostprobe.GoCacheTrim]{Value: hostprobe.GoCacheTrim{LastGood: now.Add(-time.Hour)}}, false, ""},
		{"no trim", &hostprobe.Field[hostprobe.GoCacheTrim]{}, false, "no Go cache trim has completed"},
		{"failed", &hostprobe.Field[hostprobe.GoCacheTrim]{Err: "exit 1"}, false, "Go cache trim failed: exit 1"},
		{"not published", nil, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := gocacheSource(t, now, tt.field)
			if tt.fake {
				h := healthyHost()
				h.goCacheTrim = tt.field
				s = &attentionSources{host: h, now: now}
			}
			items := gocacheCollect(t, s)
			if tt.text == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != attention.RuleHostGoCacheTrim || items[0].Kind != attention.KindHostGoCacheTrim || items[0].Severity != attention.SeverityLow {
				t.Fatalf("items = %+v, want one low %q item", items, attention.RuleHostGoCacheTrim)
			}
			if !strings.Contains(items[0].Summary, tt.text) {
				t.Errorf("Summary = %q, want %q", items[0].Summary, tt.text)
			}
		})
	}
}

// A refused file raises the probe item and keeps the rule item an earlier tick raised.
func TestGoCacheTrimCollectRefusedFileKeepsTheRule(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	s := gocacheSource(t, now, nil)
	if err := os.Remove(s.host.(fileHostProbes).path); err != nil {
		t.Fatal(err)
	}
	s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostGoCacheTrim, Kind: attention.KindHostGoCacheTrim, Summary: "held"}}}
	st := attention.State{Items: gocacheCollect(t, s)}
	probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeGoCache)
	if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
		t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
	}
	if !strings.Contains(probe.Summary, errProbeFileRefused.Error()) {
		t.Errorf("probe summary = %q, want the refusal named", probe.Summary)
	}
	if kept, ok := attention.Find(st, attention.RuleHostGoCacheTrim); len(st.Items) != 2 || !ok || kept.Summary != "held" {
		t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
	}
}

// TestGoCacheTrimCollectOutsideContainerMode: the host outside container mode
// cannot read the trim state, so the registered collector raises the probe item
// naming why and keeps the trim item an earlier tick raised.
func TestGoCacheTrimCollectOutsideContainerMode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
	s := &attentionSources{host: host, now: now}
	s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostGoCacheTrim, Kind: attention.KindHostGoCacheTrim, Summary: "held"}}}
	st := attention.State{Items: gocacheCollect(t, s)}
	probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeGoCache)
	if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
		t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
	}
	if !strings.Contains(probe.Summary, errGoCacheTrimNotPublished.Error()) {
		t.Errorf("probe summary = %q, want the sentinel named", probe.Summary)
	}
	if kept, ok := attention.Find(st, attention.RuleHostGoCacheTrim); len(st.Items) != 2 || !ok || kept.Summary != "held" {
		t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
	}
}
