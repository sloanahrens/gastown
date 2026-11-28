package daemon

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/hostprobe"
)

// desktopPruneProbes is a file reader with a fixed clock that publishes field.
func desktopPruneProbes(t *testing.T, now time.Time, field *hostprobe.Field[hostprobe.DesktopPrune]) fileHostProbes {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, DesktopPrune: field})
	return p
}

// TestDesktopPruneReadFile: the file reader returns the published reading, nil
// for a file without the field, and an error for a refused file.
func TestDesktopPruneReadFile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	lastGood := now.Add(-2 * time.Hour)

	t.Run("published", func(t *testing.T) {
		t.Parallel()
		field, err := desktopPruneProbes(t, now, &hostprobe.Field[hostprobe.DesktopPrune]{
			Value: hostprobe.DesktopPrune{LastGood: lastGood},
		}).DesktopPrune()
		if err != nil {
			t.Fatalf("DesktopPrune error = %v, want none", err)
		}
		if field == nil {
			t.Fatal("DesktopPrune = nil, want the reading the file carries")
		}
		if field.Err != "" || !field.Value.LastGood.Equal(lastGood) {
			t.Errorf("DesktopPrune = %+v, want the published last_good %v", *field, lastGood)
		}
	})

	t.Run("no field", func(t *testing.T) {
		t.Parallel()
		field, err := desktopPruneProbes(t, now, nil).DesktopPrune()
		if err != nil {
			t.Fatalf("DesktopPrune error = %v, want none for a file without the field", err)
		}
		if field != nil {
			t.Errorf("DesktopPrune = %+v, want nil for a file without the field", *field)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		p := desktopPruneProbes(t, now, nil)
		if err := os.Remove(p.path); err != nil {
			t.Fatal(err)
		}
		field, err := p.DesktopPrune()
		if field != nil {
			t.Errorf("DesktopPrune = %+v, want nil for a refused file", *field)
		}
		if !errors.Is(err, errProbeFileRefused) {
			t.Errorf("DesktopPrune error = %v, want a refused probe file", err)
		}
	})
}

// TestDesktopPruneReadOutsideContainerMode: the machine's own reader answers
// with the sentinel, not a nil field that would read as a clean host.
func TestDesktopPruneReadOutsideContainerMode(t *testing.T) {
	t.Parallel()
	host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
	field, err := host.(systemHostProbes).DesktopPrune()
	if field != nil {
		t.Errorf("DesktopPrune = %+v, want no field outside container mode", *field)
	}
	if !errors.Is(err, errDesktopPruneNotPublished) {
		t.Errorf("DesktopPrune error = %v, want the not-published sentinel", err)
	}
}
