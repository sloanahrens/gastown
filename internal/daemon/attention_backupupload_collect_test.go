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

// backupUploadSource is the sources a tick hands the collector, its host publishing
// field, and the probe file's path so a test can take the file away.
func backupUploadSource(t *testing.T, now time.Time, field *hostprobe.Field[hostprobe.BackupUpload]) (*attentionSources, string) {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, BackupUpload: field})
	return &attentionSources{host: p, now: now}, p.path
}

// backupUploadItems runs the table entry for the kind, so a dropped entry fails here.
func backupUploadItems(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	items, err := collectorFor(t, s, attention.KindHostBackupUpload).collect(t.Context())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// TestHostBackupUploadCollect: a stale reading reaches the item list through
// the registered source, and a fresh reading or a host with no uploader raises none.
func TestHostBackupUploadCollect(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	fresh := hostprobe.BackupUpload{ForgejoDump: now.Add(-time.Hour), ForgejoRepos: now.Add(-time.Hour), Dolt: now.Add(-time.Hour), Tracker: now.Add(-time.Hour), ForgejoPackages: now.Add(-time.Hour), Ledger: now.Add(-time.Hour)}
	for _, tt := range []struct {
		name  string
		build func(t *testing.T) *attentionSources
		want  string // "" wants no item
	}{
		{"stale through the source", func(t *testing.T) *attentionSources {
			s, _ := backupUploadSource(t, now, &hostprobe.Field[hostprobe.BackupUpload]{Value: hostprobe.BackupUpload{ForgejoDump: now.Add(-37 * time.Hour), ForgejoRepos: now, Dolt: now, Tracker: now, ForgejoPackages: now, Ledger: now}})
			return s
		}, "forgejo-dump last good upload is 37h0m0s old"},
		{"stale tracker through the source", func(t *testing.T) *attentionSources {
			s, _ := backupUploadSource(t, now, &hostprobe.Field[hostprobe.BackupUpload]{Value: hostprobe.BackupUpload{ForgejoDump: now, ForgejoRepos: now, Dolt: now, Tracker: now.Add(-37 * time.Hour), ForgejoPackages: now, Ledger: now}})
			return s
		}, "tracker last good upload is 37h0m0s old"},
		{"stale through the host", func(t *testing.T) *attentionSources {
			h := healthyHost()
			h.backupUpload = &hostprobe.Field[hostprobe.BackupUpload]{Value: hostprobe.BackupUpload{ForgejoDump: now.Add(-37 * time.Hour), ForgejoRepos: now, Dolt: now, Tracker: now, ForgejoPackages: now, Ledger: now}}
			return &attentionSources{host: h, now: now}
		}, "forgejo-dump last good upload is 37h0m0s old"},
		{"forgejo-packages stale", func(t *testing.T) *attentionSources {
			v := fresh
			v.ForgejoPackages = now.Add(-48 * time.Hour)
			s, _ := backupUploadSource(t, now, &hostprobe.Field[hostprobe.BackupUpload]{Value: v})
			return s
		}, "forgejo-packages last good upload is 48h0m0s old"},
		{"ledger stale", func(t *testing.T) *attentionSources {
			v := fresh
			v.Ledger = now.Add(-48 * time.Hour)
			s, _ := backupUploadSource(t, now, &hostprobe.Field[hostprobe.BackupUpload]{Value: v})
			return s
		}, "ledger last good upload is 48h0m0s old"},
		{"fresh", func(t *testing.T) *attentionSources {
			s, _ := backupUploadSource(t, now, &hostprobe.Field[hostprobe.BackupUpload]{Value: fresh})
			return s
		}, ""},
		{"not installed", func(t *testing.T) *attentionSources {
			return &attentionSources{host: healthyHost(), now: now}
		}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			items := backupUploadItems(t, tt.build(t))
			if tt.want == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Key != attention.RuleHostBackupUpload || items[0].Kind != attention.KindHostBackupUpload || items[0].Severity != attention.SeverityMedium || !strings.Contains(items[0].Summary, tt.want) {
				t.Fatalf("items = %+v, want one medium %q item carrying %q", items, attention.RuleHostBackupUpload, tt.want)
			}
		})
	}
}

// TestHostBackupUploadCollectUnreadable: a refused file, or a host that cannot
// read it, raises the probe item naming why and keeps the upload item an
// earlier tick raised.
func TestHostBackupUploadCollectUnreadable(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	readFailed := errors.New("upload read failed")
	for _, tt := range []struct {
		name  string
		build func(t *testing.T) *attentionSources
		want  error
	}{
		{"refused", func(t *testing.T) *attentionSources {
			s, path := backupUploadSource(t, now, nil)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			return s
		}, errProbeFileRefused},
		{"outside container mode", func(t *testing.T) *attentionSources {
			return &attentionSources{host: attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil), now: now}
		}, errBackupUploadNotPublished},
		{"host read fails", func(t *testing.T) *attentionSources {
			h := healthyHost()
			h.backupErr = readFailed
			return &attentionSources{host: h, now: now}
		}, readFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := tt.build(t)
			s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostBackupUpload, Kind: attention.KindHostBackupUpload, Summary: "held"}}}
			st := attention.State{Items: backupUploadItems(t, s)}
			probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeBackupUpload)
			if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow || !strings.Contains(probe.Summary, tt.want.Error()) {
				t.Fatalf("probe item = %+v (found %v), want a low item naming %q", probe, ok, tt.want)
			}
			if kept, ok := attention.Find(st, attention.RuleHostBackupUpload); len(st.Items) != 2 || !ok || kept.Summary != "held" {
				t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
			}
		})
	}
}
