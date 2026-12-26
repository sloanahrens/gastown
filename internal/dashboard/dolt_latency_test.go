package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/townhealth"
)

func TestDoltLatencyFromHealthDrawsThePing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	r := townhealth.Report{At: now.Add(-30 * time.Second), Fields: []townhealth.Field{
		{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Green, Value: "p50 7ms"},
	}}
	s, err := DoltLatencyFromHealth(r, now, time.Minute)
	if err != nil {
		t.Fatalf("DoltLatencyFromHealth: %v", err)
	}
	if !slices.Equal(s.Head, []string{"value", "verdict", "age"}) || len(s.Rows) != 1 || !slices.Equal(s.Rows[0], []string{"p50 7ms", "green", "30s"}) {
		t.Errorf("section = %+v, want value/verdict/age row p50 7ms, green, 30s", s)
	}
	if !strings.Contains(s.Note, "daemon's ping p50") {
		t.Errorf("note = %q, want the daemon's ping p50", s.Note)
	}
}

func TestDoltLatencyFromHealthSaysStale(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	r := townhealth.Report{At: now.Add(-time.Hour), Fields: []townhealth.Field{{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Green, Value: "p50 7ms", Detail: "p50 latency 7ms"}}}
	s, err := DoltLatencyFromHealth(r, now, 5*time.Minute)
	if err != nil {
		t.Fatalf("DoltLatencyFromHealth: %v", err)
	}
	if len(s.Rows) != 1 || !slices.Equal(s.Rows[0], []string{"p50 7ms", "stale", "1h"}) {
		t.Errorf("rows = %v, want one row p50 7ms, stale, 1h", s.Rows)
	}
}

func TestDoltLatencyFromHealthUnreachableAndMissing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	const why = "dial tcp 127.0.0.1:3307: connect: connection refused"
	r := townhealth.Report{At: now.Add(-10 * time.Second), Fields: []townhealth.Field{
		{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Red, Value: "unreachable", Detail: why},
	}}
	s, err := DoltLatencyFromHealth(r, now, time.Minute)
	if err != nil {
		t.Fatalf("DoltLatencyFromHealth: %v", err)
	}
	if len(s.Rows) != 1 || !slices.Equal(s.Rows[0], []string{"unreachable", "red: " + why, "10s"}) {
		t.Errorf("rows = %v, want unreachable with red and its detail", s.Rows)
	}
	missing := townhealth.Report{At: now, Fields: []townhealth.Field{{Name: townhealth.FieldTick, Tag: townhealth.Recorded, Verdict: townhealth.Green, Value: "ok"}}}
	_, err = DoltLatencyFromHealth(missing, now, time.Minute)
	if err == nil || !strings.Contains(err.Error(), townhealth.FieldDolt) {
		t.Errorf("missing dolt field error = %v, want one naming %q", err, townhealth.FieldDolt)
	}
}
