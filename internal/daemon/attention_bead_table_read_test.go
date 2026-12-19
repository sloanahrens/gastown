package daemon

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/hostprobe"
)

// beadTablePublishProbes is a file reader with a fixed clock that publishes field.
func beadTablePublishProbes(t *testing.T, now time.Time, field *hostprobe.Field[hostprobe.BeadTablePublish]) fileHostProbes {
	t.Helper()
	p := newFileHostProbes(t.TempDir(), nil, nil)
	p.now = func() time.Time { return now }
	writeFileProbes(t, p, hostprobe.Probes{At: now, BeadTablePublish: field})
	return p
}

// TestBeadTablePublishReadFile: the file reader returns the published reading, nil
// for a file without the field, and an error for a refused file.
func TestBeadTablePublishReadFile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	lastGood := now.Add(-6 * time.Hour)

	t.Run("published", func(t *testing.T) {
		t.Parallel()
		field, err := beadTablePublishProbes(t, now, &hostprobe.Field[hostprobe.BeadTablePublish]{
			Value: hostprobe.BeadTablePublish{LastGood: lastGood},
		}).BeadTablePublish()
		if err != nil {
			t.Fatalf("BeadTablePublish error = %v, want none", err)
		}
		if field == nil {
			t.Fatal("BeadTablePublish = nil, want the reading the file carries")
		}
		if field.Err != "" || !field.Value.LastGood.Equal(lastGood) {
			t.Errorf("BeadTablePublish = %+v, want the published last_good %v", *field, lastGood)
		}
	})

	t.Run("no field", func(t *testing.T) {
		t.Parallel()
		field, err := beadTablePublishProbes(t, now, nil).BeadTablePublish()
		if err != nil {
			t.Fatalf("BeadTablePublish error = %v, want none for a file without the field", err)
		}
		if field != nil {
			t.Errorf("BeadTablePublish = %+v, want nil for a file without the field", *field)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		p := beadTablePublishProbes(t, now, nil)
		if err := os.Remove(p.path); err != nil {
			t.Fatal(err)
		}
		field, err := p.BeadTablePublish()
		if field != nil {
			t.Errorf("BeadTablePublish = %+v, want nil for a refused file", *field)
		}
		if !errors.Is(err, errProbeFileRefused) {
			t.Errorf("BeadTablePublish error = %v, want a refused probe file", err)
		}
	})
}

// TestBeadTablePublishReadOutsideContainerMode: the machine's own reader answers
// with the sentinel, not a nil field that would read as a host that never published.
func TestBeadTablePublishReadOutsideContainerMode(t *testing.T) {
	t.Parallel()
	host := attentionHostProbes(t.TempDir(), func(string) string { return "" }, nil, nil)
	field, err := host.(systemHostProbes).BeadTablePublish()
	if field != nil {
		t.Errorf("BeadTablePublish = %+v, want no field outside container mode", *field)
	}
	if !errors.Is(err, errBeadTablePublishNotPublished) {
		t.Errorf("BeadTablePublish error = %v, want the not-published sentinel", err)
	}
}
