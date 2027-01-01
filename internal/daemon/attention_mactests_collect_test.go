package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// hostProbes carries the Mac test read, so a host that lacks it does not compile.
var _ = hostProbes.MacTests

const macTestsOwnCommit = "abcdef1234567890"

// macTestsSource is the sources a tick hands the collector: its host publishing
// field, this daemon built at macTestsOwnCommit, and the stamp file at stamp.
func macTestsSource(t *testing.T, now time.Time, stamp string, field *hostprobe.Field[hostprobe.MacTests]) *attentionSources {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, MacTests: field})
	return &attentionSources{host: p, now: now, ownCommit: func() string { return macTestsOwnCommit }, macTestsStamp: stamp}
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

// readMacTestsStamp is the time the stamp file holds; an absent or unparsable file fails the test.
func readMacTestsStamp(t *testing.T, path string) time.Time {
	t.Helper()
	data, err := os.ReadFile(path)
	var rec macTestsStampFile
	if err == nil {
		err = json.Unmarshal(data, &rec)
	}
	if err != nil {
		t.Fatalf("stamp file: %v", err)
	}
	return rec.UnmatchedSince
}

// A published reading decides the rule: each red cause raises the item, a green
// run for the running commit raises none, and an older commit, no result or a
// nil field raises only once the stamp says two hours have passed unmatched.
func TestMacTestsCollectReadsTheProbeFile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		field *hostprobe.Field[hostprobe.MacTests]
		up    time.Duration // how long the result has been unmatched
		text  string        // "" wants no item
	}{
		{"publisher error", &hostprobe.Field[hostprobe.MacTests]{Err: "exit 1"}, 0, "Mac test run failed: exit 1"},
		{"failed", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit, Failed: []string{"pkg TestFail"}}}, 0, "failed: pkg TestFail"},
		{"skipped", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit, Skipped: []string{"pkg TestSkip"}}}, 0, "skipped: pkg TestSkip"},
		{"missing", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit, Missing: []string{"pkg TestMiss"}}}, 0, "missing: pkg TestMiss"},
		{"green for the running commit", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit}}, 0, ""},
		{"older commit at 1 hour", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: "111111111111"}}, time.Hour, ""},
		{"older commit at 3 hours", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: "111111111111"}}, 3 * time.Hour, "Mac test result is for commit"},
		{"no result at 3 hours", &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{}}, 3 * time.Hour, "no Mac test result"},
		{"nil field", nil, 3 * time.Hour, "the probe file has no mac_tests field"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stamp := filepath.Join(t.TempDir(), "mac-tests.json")
			if tt.up > 0 {
				if err := atomicfile.EnsureDirAndWriteJSON(stamp, macTestsStampFile{UnmatchedSince: now.Add(-tt.up)}); err != nil {
					t.Fatal(err)
				}
			}
			items := macTestsCollect(t, macTestsSource(t, now, stamp, tt.field))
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

// A refused or unreadable probe file raises the probe item and keeps the rule
// item an earlier tick raised, as the Go cache trim duty does.
func TestMacTestsCollectRefusedFileKeepsTheRule(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s := macTestsSource(t, now, "", nil)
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

// The clock lives in the stamp file, not in the daemon start: a roll keeps the
// time an earlier tick wrote, and a matching result clears it.
func TestMacTestsCollectClockSurvivesARestart(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	stamp := filepath.Join(t.TempDir(), "attention", "mac-tests.json")
	matching := &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit}}
	other := &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: "111111111111"}}

	if items := macTestsCollect(t, macTestsSource(t, t0, stamp, nil)); len(items) != 0 || !readMacTestsStamp(t, stamp).Equal(t0) {
		t.Fatalf("T0: items = %+v, want none and the stamp at T0", items)
	}
	restarted := macTestsSource(t, t0.Add(3*time.Hour), stamp, nil)
	restarted.daemonStartedAt = func() time.Time { return t0.Add(2*time.Hour + 50*time.Minute) }
	items := macTestsCollect(t, restarted)
	if len(items) != 1 || !strings.Contains(items[0].Summary, "(for 3h0m0s)") || !readMacTestsStamp(t, stamp).Equal(t0) {
		t.Fatalf("T0+3h: items = %+v, want the item for 3h0m0s and the stamp still at T0", items)
	}
	if items := macTestsCollect(t, macTestsSource(t, t0.Add(3*time.Hour+time.Minute), stamp, matching)); len(items) != 0 {
		t.Fatalf("matching: items = %+v, want none", items)
	}
	if _, err := os.Stat(stamp); !os.IsNotExist(err) {
		t.Fatalf("matching: stamp err = %v, want no file", err)
	}
	after := t0.Add(3*time.Hour + 2*time.Minute)
	if items := macTestsCollect(t, macTestsSource(t, after, stamp, other)); len(items) != 0 || !readMacTestsStamp(t, stamp).Equal(after) {
		t.Fatalf("unmatched after a match: items = %+v, want none and the stamp at %v", items, after)
	}
	if err := os.WriteFile(stamp, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	replaced := after.Add(time.Hour)
	if items := macTestsCollect(t, macTestsSource(t, replaced, stamp, nil)); len(items) != 0 || !readMacTestsStamp(t, stamp).Equal(replaced) {
		t.Fatalf("unparsable stamp: items = %+v, want none and the stamp replaced by %v", items, replaced)
	}
}

// A stamp the collector cannot read, remove or write returns the collector's
// error, so the tick keeps the items it already had.
func TestMacTestsCollectStampFailuresReturn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	matching := &hostprobe.Field[hostprobe.MacTests]{Value: hostprobe.MacTests{Commit: macTestsOwnCommit}}
	dir := t.TempDir()
	unreadable := filepath.Join(dir, "read.json")    // a directory is not a file
	unremovable := filepath.Join(dir, "remove.json") // a non-empty directory is not removed
	link := filepath.Join(dir, "link")               // a dangling parent: no file, and no directory to make
	if err := errors.Join(os.Mkdir(unreadable, 0o755), os.MkdirAll(filepath.Join(unremovable, "held"), 0o755), os.Symlink(filepath.Join(dir, "missing"), link)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		stamp string
		field *hostprobe.Field[hostprobe.MacTests]
	}{
		{"unreadable", unreadable, nil},
		{"unremovable", unremovable, matching},
		{"unwritable", filepath.Join(link, "mac-tests.json"), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := macTestsSource(t, now, tt.stamp, tt.field).collectHostMacTests(t.Context()); err == nil {
				t.Fatal("collector error = nil, want the stamp failure returned")
			}
		})
	}
}
