package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// TestBeadTablePublishCollect: stale, failed and never published raise the
// item; a fresh reading, a file without the field and a fake host without the
// field raise none (gt-c1bq96).
func TestBeadTablePublishCollect(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	stale := &hostprobe.Field[hostprobe.BeadTablePublish]{Value: hostprobe.BeadTablePublish{LastGood: now.Add(-100 * time.Hour)}}
	for _, tt := range []struct {
		name  string
		field *hostprobe.Field[hostprobe.BeadTablePublish]
		host  *fakeHost // nil reads the probe file carrying field
		text  string    // "" wants no item
	}{
		{"stale", stale, nil, "100h0m0s ago"},
		{"failed", &hostprobe.Field[hostprobe.BeadTablePublish]{Err: "exit 1"}, nil, "bead-table publisher failed: exit 1"},
		{"never published", &hostprobe.Field[hostprobe.BeadTablePublish]{}, nil, "no bead-table publish has completed"},
		{"fresh", &hostprobe.Field[hostprobe.BeadTablePublish]{Value: hostprobe.BeadTablePublish{LastGood: now.Add(-time.Hour)}}, nil, ""},
		{"not published", nil, nil, ""},
		{"stale through fakeHost", nil, &fakeHost{beadTablePublish: stale}, "100h0m0s ago"},
		{"fakeHost without the field", nil, &fakeHost{}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var s *attentionSources
			if tt.host != nil {
				s = &attentionSources{host: tt.host, now: now}
			} else {
				p := newFileHostProbes(t.TempDir(), nil, nil)
				p.now = func() time.Time { return now }
				writeFileProbes(t, p, hostprobe.Probes{At: now, BeadTablePublish: tt.field})
				s = &attentionSources{host: p, now: now}
			}
			items, err := s.collectHostBeadTablePublish(t.Context())
			if err != nil {
				t.Fatalf("collectHostBeadTablePublish error = %v, want none", err)
			}
			if tt.text == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != attention.RuleHostBeadTablePublish || items[0].Kind != attention.KindHostBeadTablePublish || items[0].Severity != attention.SeverityLow {
				t.Fatalf("items = %+v, want one low %q item", items, attention.RuleHostBeadTablePublish)
			}
			if !strings.Contains(items[0].Summary, tt.text) {
				t.Errorf("Summary = %q, want %q", items[0].Summary, tt.text)
			}
		})
	}
}

// beadTablePublishCollect runs the table entry for the kind, so a dropped entry fails here.
func beadTablePublishCollect(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	for _, c := range s.collectors() {
		if c.kind == attention.KindHostBeadTablePublish && c.collect != nil {
			items, err := c.collect(t.Context())
			if err != nil {
				t.Fatalf("collector: %v", err)
			}
			return items
		}
	}
	t.Fatal("no host-bead-table-publish collector in collectors()")
	return nil
}

// TestBeadTablePublishCollectRegistered: the collector table holds the publish
// entry, and the entry raises the stale item through the host's reading.
func TestBeadTablePublishCollectRegistered(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s := &attentionSources{host: &fakeHost{beadTablePublish: &hostprobe.Field[hostprobe.BeadTablePublish]{
		Value: hostprobe.BeadTablePublish{LastGood: now.Add(-100 * time.Hour)},
	}}, now: now}
	items := beadTablePublishCollect(t, s)
	if len(items) != 1 || items[0].Key != attention.RuleHostBeadTablePublish {
		t.Fatalf("items = %+v, want one %q item", items, attention.RuleHostBeadTablePublish)
	}
}

// beadTablePublishReadErrHost is a host whose publish read fails, since
// fakeHost itself never errors.
type beadTablePublishReadErrHost struct {
	fakeHost
	err error
}

func (h *beadTablePublishReadErrHost) BeadTablePublish() (*hostprobe.Field[hostprobe.BeadTablePublish], error) {
	return nil, h.err
}

// TestBeadTablePublishCollectReadFailures: a failed read, a refused probe file
// and the outside-container sentinel each raise the probe item, keep the earlier
// publisher item and raise no publisher item of their own (gt-rvagcg).
func TestBeadTablePublishCollectReadFailures(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	readErr := errors.New("publish probe read failed")
	for _, tt := range []struct {
		name string
		host func(t *testing.T) hostProbes
		text string
	}{
		{"read error", func(*testing.T) hostProbes {
			return &beadTablePublishReadErrHost{err: readErr}
		}, readErr.Error()},
		{"refused probe file", func(t *testing.T) hostProbes {
			p := beadTablePublishProbes(t, now, nil)
			if err := os.Remove(p.path); err != nil {
				t.Fatal(err)
			}
			return p
		}, errProbeFileRefused.Error()},
		{"outside container mode", func(t *testing.T) hostProbes {
			return attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
		}, errBeadTablePublishNotPublished.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &attentionSources{host: tt.host(t), now: now}
			s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostBeadTablePublish, Kind: attention.KindHostBeadTablePublish, Summary: "held"}}}
			st := attention.State{Items: beadTablePublishCollect(t, s)}
			probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeBeadTablePublish)
			if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
				t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
			}
			if !strings.Contains(probe.Summary, tt.text) {
				t.Errorf("probe summary = %q, want %q named", probe.Summary, tt.text)
			}
			if kept, ok := attention.Find(st, attention.RuleHostBeadTablePublish); len(st.Items) != 2 || !ok || kept.Summary != "held" {
				t.Errorf("items = %+v, want the held publisher item beside the probe item and no raised publisher item", st.Items)
			}
		})
	}
}
