package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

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
