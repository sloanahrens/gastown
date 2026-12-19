package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// TestBeadTablePublishCollect: stale, failed and never published raise the
// item; a fresh reading, a file without the field and a fake host without the
// read raise none (gt-c1bq96).
func TestBeadTablePublishCollect(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		field *hostprobe.Field[hostprobe.BeadTablePublish]
		fake  bool
		text  string // "" wants no item
	}{
		{"stale", &hostprobe.Field[hostprobe.BeadTablePublish]{Value: hostprobe.BeadTablePublish{LastGood: now.Add(-100 * time.Hour)}}, false, "100h0m0s ago"},
		{"failed", &hostprobe.Field[hostprobe.BeadTablePublish]{Err: "exit 1"}, false, "bead-table publisher failed: exit 1"},
		{"never published", &hostprobe.Field[hostprobe.BeadTablePublish]{}, false, "no bead-table publish has completed"},
		{"fresh", &hostprobe.Field[hostprobe.BeadTablePublish]{Value: hostprobe.BeadTablePublish{LastGood: now.Add(-time.Hour)}}, false, ""},
		{"not published", nil, false, ""},
		{"fake host without the read", nil, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := newFileHostProbes(t.TempDir(), nil, nil)
			p.now = func() time.Time { return now }
			writeFileProbes(t, p, hostprobe.Probes{At: now, BeadTablePublish: tt.field})
			var s *attentionSources
			if tt.fake {
				s = &attentionSources{host: &fakeHost{}, now: now}
			} else {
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
