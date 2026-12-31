package daemon

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// hostProbes carries the Mac test read, so a host that lacks it does not
// compile: the read is not an optional interface a host may quietly omit.
var _ = hostProbes.MacTests

const macTestsOwnCommit = "abcdef1234567890"

// macTestsSource is the sources a tick hands the collector, its host publishing
// field and this daemon built at macTestsOwnCommit and started at startedAt.
func macTestsSource(t *testing.T, now, startedAt time.Time, field *hostprobe.Field[hostprobe.MacTests]) *attentionSources {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, MacTests: field})
	return &attentionSources{
		host:            p,
		now:             now,
		ownCommit:       func() string { return macTestsOwnCommit },
		daemonStartedAt: func() time.Time { return startedAt },
	}
}

// macTestsCollect runs the table entry for the kind, so a dropped entry fails here.
func macTestsCollect(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	for _, c := range s.collectors() {
		if c.kind == attention.KindHostMacTests && c.collect != nil {
			items, err := c.collect(t.Context())
			if err != nil {
				t.Fatalf("collector: %v", err)
			}
			return items
		}
	}
	t.Fatal("no host-mac-tests collector in collectors()")
	return nil
}

// A published reading decides the rule: each red cause raises the item, a green
// run for the running commit raises none, an older commit raises only after the
// daemon has been up more than two hours, and a nil field raises nothing.
func TestMacTestsCollectReadsTheProbeFile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	running := hostprobe.MacTests{Commit: macTestsOwnCommit}
	for _, tt := range []struct {
		name  string
		field *hostprobe.Field[hostprobe.MacTests]
		up    time.Duration
		text  string // "" wants no item
	}{
		{"publisher error", &hostprobe.Field[hostprobe.MacTests]{Err: "exit 1"}, 0, "Mac test run failed: exit 1"},
		{"failed", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit, Failed: []string{"pkg TestFail"}}}, 0, "failed: pkg TestFail"},
		{"skipped", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit, Skipped: []string{"pkg TestSkip"}}}, 0, "skipped: pkg TestSkip"},
		{"missing", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit, Missing: []string{"pkg TestMiss"}}}, 0, "missing: pkg TestMiss"},
		{"green for the running commit", &hostprobe.Field[hostprobe.MacTests]{Value: running}, 0, ""},
		{"older commit at 1 hour", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: "111111111111"}}, time.Hour, ""},
		{"older commit at 3 hours", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: "111111111111"}}, 3 * time.Hour, "Mac test result is for commit"},
		{"no result at 3 hours", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{}}, 3 * time.Hour, "no Mac test result"},
		{"nil field", nil, 3 * time.Hour, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := macTestsSource(t, now, now.Add(-tt.up), tt.field)
			items := macTestsCollect(t, s)
			if tt.text == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != attention.RuleHostMacTests || items[0].Kind != attention.KindHostMacTests || items[0].Severity != attention.SeverityLow {
				t.Fatalf("items = %+v, want one low %q item", items, attention.RuleHostMacTests)
			}
			if !strings.Contains(items[0].Summary, tt.text) {
				t.Errorf("Summary = %q, want %q", items[0].Summary, tt.text)
			}
		})
	}
}

// A refused probe file raises the probe item and keeps the rule item an earlier tick raised.
func TestMacTestsCollectRefusedFileKeepsTheRule(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := macTestsSource(t, now, now, nil)
	if err := os.Remove(s.host.(fileHostProbes).path); err != nil {
		t.Fatal(err)
	}
	s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostMacTests, Kind: attention.KindHostMacTests, Summary: "held"}}}
	st := attention.State{Items: macTestsCollect(t, s)}
	probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeMacTests)
	if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
		t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
	}
	if !strings.Contains(probe.Summary, errProbeFileRefused.Error()) {
		t.Errorf("probe summary = %q, want the refusal named", probe.Summary)
	}
	if kept, ok := attention.Find(st, attention.RuleHostMacTests); len(st.Items) != 2 || !ok || kept.Summary != "held" {
		t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
	}
}

// TestMacTestsCollectOutsideContainerMode: outside container mode the daemon
// cannot read the Mac test state, so the registered collector raises the probe
// item naming why and keeps the Mac test item an earlier tick raised.
func TestMacTestsCollectOutsideContainerMode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
	s := &attentionSources{host: host, now: now, ownCommit: func() string { return macTestsOwnCommit }}
	s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostMacTests, Kind: attention.KindHostMacTests, Summary: "held"}}}
	st := attention.State{Items: macTestsCollect(t, s)}
	probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeMacTests)
	if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
		t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
	}
	if !strings.Contains(probe.Summary, errMacTestsNotPublished.Error()) {
		t.Errorf("probe summary = %q, want the sentinel named", probe.Summary)
	}
	if kept, ok := attention.Find(st, attention.RuleHostMacTests); len(st.Items) != 2 || !ok || kept.Summary != "held" {
		t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
	}
}
