package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/hostprobe"
)

// deployerCertsProbes is a file reader with a fixed clock that publishes field.
func deployerCertsProbes(t *testing.T, now time.Time, field *hostprobe.Field[[]hostprobe.DeployerCert]) fileHostProbes {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, DeployerCerts: field})
	return p
}

// TestDeployerCertsRead checks the published entries, absent key, refusal, and sentinel.
func TestDeployerCertsRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	entries := []hostprobe.DeployerCert{
		{Name: "gt-deployer-apply", NotAfter: time.Date(2027, 1, 6, 10, 0, 0, 0, time.UTC)},
		{Name: "gt-deployer-ops", Err: "the certificate file is missing"},
	}

	t.Run("present", func(t *testing.T) {
		t.Parallel()
		field, err := deployerCertsProbes(t, now, &hostprobe.Field[[]hostprobe.DeployerCert]{Value: entries}).DeployerCerts()
		if err != nil || field == nil || field.Err != "" || len(field.Value) != 2 {
			t.Fatalf("DeployerCerts = %+v, %v; want the two published entries", field, err)
		}
		if got := field.Value[0]; got.Name != entries[0].Name || !got.NotAfter.Equal(entries[0].NotAfter) || got.Err != "" {
			t.Errorf("entry[0] = %+v, want %+v", got, entries[0])
		}
		if got := field.Value[1]; got.Name != entries[1].Name || got.Err != entries[1].Err || !got.NotAfter.IsZero() {
			t.Errorf("entry[1] = %+v, want %+v", got, entries[1])
		}
	})

	t.Run("absent", func(t *testing.T) {
		t.Parallel()
		p := newFileHostProbes(t.TempDir(), nil, nil)
		p.now = func() time.Time { return now }
		if err := os.MkdirAll(filepath.Dir(p.path), 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"v":%d,"at":%q}`, hostprobe.SchemaVersion, now.Format(time.RFC3339))
		if err := os.WriteFile(p.path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		field, err := p.DeployerCerts()
		if err != nil || field != nil {
			t.Fatalf("DeployerCerts = %+v, %v; want nil field and no error for a file without the key", field, err)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		p := deployerCertsProbes(t, now, nil)
		if err := os.Remove(p.path); err != nil {
			t.Fatal(err)
		}
		field, err := p.DeployerCerts()
		if field != nil || !errors.Is(err, errProbeFileRefused) {
			t.Fatalf("DeployerCerts = %+v, %v; want nil field and a refused probe file", field, err)
		}
	})

	t.Run("outside container mode", func(t *testing.T) {
		t.Parallel()
		host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
		field, err := host.(systemHostProbes).DeployerCerts()
		if field != nil || !errors.Is(err, errDeployerCertsNotPublished) {
			t.Fatalf("DeployerCerts = %+v, %v; want nil field and the not-published sentinel", field, err)
		}
	})
}

// deployerCertCollect runs the registered collector for the kind, so a dropped
// collectors() entry fails here.
func deployerCertCollect(t *testing.T, s *attentionSources) []attention.Item {
	t.Helper()
	for _, c := range s.collectors() {
		if c.kind == attention.KindHostDeployerCert && c.collect != nil {
			items, err := c.collect(t.Context())
			if err != nil {
				t.Fatalf("collector: %v", err)
			}
			return items
		}
	}
	t.Fatal("no host-deployer-cert collector in collectors()")
	return nil
}

// TestCollectHostDeployerCerts: a reading 13 days out raises the item, one far
// out raises none, a nil field raises the not-reported item, a field error
// raises its text, and a refused file raises the probe item and keeps the item
// an earlier tick raised.
func TestCollectHostDeployerCerts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	far := now.Add(200 * 24 * time.Hour)
	certs := func(apply time.Time) *hostprobe.Field[[]hostprobe.DeployerCert] {
		return &hostprobe.Field[[]hostprobe.DeployerCert]{Value: []hostprobe.DeployerCert{
			{Name: "gt-deployer-apply", NotAfter: apply},
			{Name: "gt-deployer-ops", NotAfter: far},
		}}
	}
	for _, tt := range []struct {
		name    string
		field   *hostprobe.Field[[]hostprobe.DeployerCert]
		refused bool
		text    string // "" wants no item
	}{
		{"near", certs(now.Add(13 * 24 * time.Hour)), false, "expires 2026-12-27T12:00:00Z"},
		{"healthy", certs(far), false, ""},
		{"absent", nil, false, "does not report it"},
		{"field error", &hostprobe.Field[[]hostprobe.DeployerCert]{Err: "the certificate file is unreadable"}, false, "the certificate file is unreadable"},
		{"refused", certs(far), true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := deployerCertsProbes(t, now, tt.field)
			s := &attentionSources{host: p, now: now}
			if tt.refused {
				if err := os.Remove(p.path); err != nil {
					t.Fatal(err)
				}
				s.prev = attention.State{Items: []attention.Item{{Key: attention.RuleHostDeployerCert, Kind: attention.KindHostDeployerCert, Summary: "held"}}}
				st := attention.State{Items: deployerCertCollect(t, s)}
				probe, ok := attention.Find(st, hostProbeFailedPrefix+hostProbeDeployerCerts)
				if !ok || probe.Kind != attention.KindHostProbe || probe.Severity != attention.SeverityLow {
					t.Fatalf("probe item = %+v (found %v), want a low host-probe item", probe, ok)
				}
				if !strings.Contains(probe.Summary, errProbeFileRefused.Error()) {
					t.Errorf("probe summary = %q, want the refusal named", probe.Summary)
				}
				if kept, ok := attention.Find(st, attention.RuleHostDeployerCert); len(st.Items) != 2 || !ok || kept.Summary != "held" {
					t.Errorf("items = %+v, want the held rule beside the probe item", st.Items)
				}
				return
			}
			items := deployerCertCollect(t, s)
			if tt.text == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want none", items)
				}
				return
			}
			if len(items) != 1 || items[0].Kind != attention.KindHostDeployerCert || items[0].Severity != attention.SeverityMedium || !strings.HasPrefix(items[0].Key, attention.RuleHostDeployerCert) {
				t.Fatalf("items = %+v, want one medium deployer certificate item", items)
			}
			if !strings.Contains(items[0].Summary, tt.text) {
				t.Errorf("Summary = %q, want %q", items[0].Summary, tt.text)
			}
		})
	}
}
