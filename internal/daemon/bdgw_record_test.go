package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

func windowStats(seq, peak, capacity, refused uint64) bdgateway.GatewayStats {
	return bdgateway.GatewayStats{TooManyCalls: refused, WindowSeq: &seq, WindowPeak: &peak, Capacity: &capacity}
}

func newBDGWTestDaemon(t *testing.T) (*Daemon, *resourceSamplerPatrol) {
	t.Helper()
	clock := clockwork.NewFakeClockAt(time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	d, _, _ := newSamplerDaemon(t, t.TempDir(), clock, &DaemonPatrolConfig{Patrols: &PatrolsConfig{ResourceSampler: &PatrolConfig{Enabled: true}}})
	d.getenv = func(key string) string {
		if key == bdgateway.WorkspaceURLEnv {
			return "http://localhost:7440"
		}
		return ""
	}
	d.diskMaint.dispatch = func(fn func()) { fn() }
	return d, d.resourceSampler()
}

func TestBDGWRecordAppendsEachNewWindow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 23, 30, 0, 0, time.FixedZone("UTC-5", -5*3600))
	stats := []bdgateway.GatewayStats{windowStats(1, 2, 4, 1), windowStats(1, 9, 4, 2), windowStats(2, 5, 4, 3), windowStats(1, 1, 4, 4)}
	n := 0
	r := &bdgwRecorder{metricsDir: filepath.Join(t.TempDir(), ".runtime", "metrics"), now: func() time.Time { return at },
		read: func(context.Context) (bdgateway.GatewayStats, error) { s := stats[n]; n++; return s, nil }}
	for k := 0; k < len(stats); k++ {
		if err := r.record(context.Background()); err != nil {
			t.Fatalf("record %d: %v", k, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(r.metricsDir, "bdgw", "2026-12-25.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ts":"2026-12-25T04:30:00Z","window_seq":1,"window_peak":2,"capacity":4,"refused":1}` + "\n" +
		`{"ts":"2026-12-25T04:30:00Z","window_seq":2,"window_peak":5,"capacity":4,"refused":3}` + "\n" +
		`{"ts":"2026-12-25T04:30:00Z","window_seq":1,"window_peak":1,"capacity":4,"refused":4}` + "\n"
	if got := string(data); got != want {
		t.Errorf("file = %q, want %q", got, want)
	}
}

func TestBDGWRecordSkipsReadErrorAndWindowsWithoutFields(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), ".runtime", "metrics")
	r := &bdgwRecorder{metricsDir: dir, now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
	r.read = func(context.Context) (bdgateway.GatewayStats, error) {
		return bdgateway.GatewayStats{}, errors.New("gateway down")
	}
	if err := r.record(context.Background()); err == nil {
		t.Error("a failed stats read returned no error")
	}
	r.read = func(context.Context) (bdgateway.GatewayStats, error) {
		return bdgateway.GatewayStats{TooManyCalls: 2}, nil
	}
	if err := r.record(context.Background()); err != nil {
		t.Errorf("a body without window fields: %v", err)
	}
	r.read = func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(0, 1, 4, 2), nil }
	if err := r.record(context.Background()); err != nil {
		t.Errorf("a seq 0 window: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bdgw")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("skipped reads created %s: %v", filepath.Join(dir, "bdgw"), err)
	}
}

func TestBDGWRecordFromSamplerNeverOverlaps(t *testing.T) {
	t.Parallel()
	d, p := newBDGWTestDaemon(t)
	reads := 0
	p.bdgw.read = func(context.Context) (bdgateway.GatewayStats, error) {
		reads++
		if reads == 1 {
			d.triggerResourceSampler()
		}
		return windowStats(1, 2, 4, 1), nil
	}
	d.triggerResourceSampler()
	d.triggerResourceSampler()
	if reads != 2 {
		t.Errorf("stats reads = %d, want 2: a tick ran while the first was in flight", reads)
	}
}

func TestBDGWRecordReadErrorLogsOnce(t *testing.T) {
	t.Parallel()
	d, p := newBDGWTestDaemon(t)
	var logs strings.Builder
	d.logger = log.New(&logs, "", 0)
	p.bdgw.read = func(context.Context) (bdgateway.GatewayStats, error) {
		return bdgateway.GatewayStats{}, errors.New("gateway down")
	}
	d.triggerResourceSampler()
	d.triggerResourceSampler()
	if got := strings.Count(logs.String(), "bdgw record: "); got != 1 {
		t.Errorf("log lines = %d, want 1: %q", got, logs.String())
	}
}

func TestBDGWRecordWriteRefusals(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	read := func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(1, 2, 4, 1), nil }
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "bdgw"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dayDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dayDir, "bdgw", "2026-12-24.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	ro := t.TempDir()
	writeBDGWFile(t, filepath.Join(ro, "bdgw", "2026-12-24.jsonl"), "x\n{")
	if err := os.Chmod(filepath.Join(ro, "bdgw", "2026-12-24.jsonl"), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", blocked, dayDir, ro} {
		r := &bdgwRecorder{metricsDir: dir, read: read, now: func() time.Time { return at }}
		if err := r.record(context.Background()); err == nil {
			t.Errorf("record into %q returned no error", dir)
		}
	}
	if err := writeBDGWLine(errWriter{}, "{}\n"); err == nil {
		t.Error("a failed write returned no error")
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestBDGWRecordResumesAfterRestart(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), ".runtime", "metrics")
	day := filepath.Join(dir, "bdgw", "2026-12-24.jsonl")
	if err := os.MkdirAll(filepath.Dir(day), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{"ts":"2026-12-24T12:00:00Z","window_seq":1,"window_peak":2,"capacity":4,"refused":1}` + "\n"
	if err := os.WriteFile(day, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &bdgwRecorder{metricsDir: dir, now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
		read: func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(1, 9, 4, 5), nil }}
	if err := r.record(context.Background()); err != nil {
		t.Fatalf("record of the window already on disk: %v", err)
	}
	r.read = func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(2, 3, 4, 6), nil }
	if err := r.record(context.Background()); err != nil {
		t.Fatalf("record of a new window: %v", err)
	}
	want := existing + `{"ts":"2026-12-24T12:00:00Z","window_seq":2,"window_peak":3,"capacity":4,"refused":6}` + "\n"
	if got, err := os.ReadFile(day); err != nil || string(got) != want {
		t.Errorf("file = %q, err = %v, want %q", got, err, want)
	}
}

func writeBDGWFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBDGWRecordTruncatesTornTail(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), ".runtime", "metrics")
	first := `{"ts":"2026-12-24T12:00:00Z","window_seq":1,"window_peak":2,"capacity":4,"refused":1}` + "\n"
	writeBDGWFile(t, filepath.Join(dir, "bdgw", "2026-12-24.jsonl"), first+`{"ts":"2026-12-24T12:00:00Z","win`)
	r := &bdgwRecorder{metricsDir: dir, now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
		read: func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(2, 3, 4, 6), nil }}
	if err := r.record(context.Background()); err != nil {
		t.Fatalf("record after torn tail: %v", err)
	}
	want := first + `{"ts":"2026-12-24T12:00:00Z","window_seq":2,"window_peak":3,"capacity":4,"refused":6}` + "\n"
	if got, err := os.ReadFile(filepath.Join(dir, "bdgw", "2026-12-24.jsonl")); err != nil || string(got) != want {
		t.Errorf("file = %q, err = %v, want %q", got, err, want)
	}
}

func TestBDGWRecordSeedsYesterdayAcrossMidnight(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), ".runtime", "metrics")
	writeBDGWFile(t, filepath.Join(dir, "bdgw", "2026-12-23.jsonl"), `{"ts":"2026-12-23T23:59:00Z","window_seq":7,"window_peak":2,"capacity":4,"refused":1}`+"\n")
	r := &bdgwRecorder{metricsDir: dir, now: func() time.Time { return time.Date(2026, 12, 24, 0, 1, 0, 0, time.UTC) },
		read: func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(7, 9, 4, 5), nil }}
	if err := r.record(context.Background()); err != nil {
		t.Fatalf("record seq 7: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bdgw", "2026-12-24.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("seq 7 wrote today's file: %v", err)
	}
	r.read = func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(8, 3, 4, 6), nil }
	if err := r.record(context.Background()); err != nil {
		t.Fatalf("record seq 8: %v", err)
	}
	want := `{"ts":"2026-12-24T00:01:00Z","window_seq":8,"window_peak":3,"capacity":4,"refused":6}` + "\n"
	if got, err := os.ReadFile(filepath.Join(dir, "bdgw", "2026-12-24.jsonl")); err != nil || string(got) != want {
		t.Errorf("today = %q, err = %v, want %q", got, err, want)
	}
}

func TestBDGWRecordRefusesUnparsableDayFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), ".runtime", "metrics")
	writeBDGWFile(t, filepath.Join(dir, "bdgw", "2026-12-24.jsonl"), "not json\n")
	r := &bdgwRecorder{metricsDir: dir, now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
		read: func(context.Context) (bdgateway.GatewayStats, error) { return windowStats(1, 2, 4, 1), nil }}
	if err := r.record(context.Background()); err == nil {
		t.Error("a day file with an unparsable last line returned no error")
	}
	if got, err := os.ReadFile(filepath.Join(dir, "bdgw", "2026-12-24.jsonl")); err != nil || string(got) != "not json\n" {
		t.Errorf("file = %q, err = %v, want the unparsable line unchanged", got, err)
	}
}
