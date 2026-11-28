package tiersweep

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runPeak runs ./internal/a, passing, and ./internal/b, failing, and returns the counts, the timings lines and stderr.
func runPeak(t *testing.T, peak func() func() (int64, error), exec Exec, createLog func(string) (io.WriteCloser, error)) (Counts, string, string) {
	t.Helper()
	logDir, stderr := t.TempDir(), &strings.Builder{}
	r := &Runner{Exec: exec, CreateLog: createLog, LogDir: logDir, Timeout: "7m", Stderr: stderr,
		Peak: peak, Timings: OpenTimings(filepath.Join(logDir, TimingsName), ProcessHost, stderr)}
	got := r.Tier(TierIntegration, ".", nil, nil, []string{"./internal/a", "./internal/b"})
	r.Timings.Close()
	return got, string(r.Timings.Bytes()), stderr.String()
}

// TestSweepMemPeak: a fake Peak starts before each package's command and stops
// after it, and its reading reaches the lines of a passing and a failing package (gt-0s5mz6).
func TestSweepMemPeak(t *testing.T) {
	t.Parallel()
	var events []string
	values, i := []int64{4096, 8192}, 0
	peak := func() func() (int64, error) {
		events = append(events, "start")
		v := values[i]
		i++
		return func() (int64, error) { events = append(events, "stop"); return v, nil }
	}
	fake := &fakeGo{codes: map[string]int{"./internal/b": 1}}
	exec := func(dir string, env []string, argv []string, out io.Writer) int {
		events = append(events, "exec")
		return fake.exec(dir, env, argv, out)
	}
	got, data, _ := runPeak(t, peak, exec, nil)
	lines := strings.Split(strings.TrimSpace(data), "\n")
	if want := "start,exec,stop,start,exec,stop"; strings.Join(events, ",") != want || got.Passed != 1 || got.Failed != 1 {
		t.Fatalf("events = %q, Tier() = %+v, want %q and one pass, one fail", events, got, want)
	}
	if len(lines) != 2 || !strings.Contains(lines[0], `"./internal/a"`) || !strings.Contains(lines[0], `"mem_peak_bytes":4096`) || !strings.Contains(lines[1], `"./internal/b"`) || !strings.Contains(lines[1], `"mem_peak_bytes":8192`) {
		t.Errorf("timings lines = %q, want a's 4096 and b's 8192", lines)
	}
}

// TestSweepMemPeakOff: a nil Peak and a stop that fails leave the key out with
// one pass and one fail and the failure is named once for two packages; a
// package whose log cannot be created fails and starts no watch while the other
// records its peak (gt-0s5mz6).
func TestSweepMemPeakOff(t *testing.T) {
	t.Parallel()
	watches := 0
	noLog := func(path string) (io.WriteCloser, error) {
		if strings.Contains(path, "internal_a") {
			return nil, errors.New("no space")
		}
		return os.Create(path)
	}
	for _, tc := range []struct {
		name      string
		peak      func() func() (int64, error)
		createLog func(string) (io.WriteCloser, error)
		key       bool
		notes     int
		watch     int
		passed    int
		failed    int
	}{
		{"a nil Peak", nil, nil, false, 0, 0, 1, 1},
		{"a stop that fails", func() func() (int64, error) {
			watches++
			return func() (int64, error) { return 2048, errors.New("memory.stat: no anon line") }
		}, nil, false, 1, 2, 1, 1},
		{"a log that cannot be created", func() func() (int64, error) {
			watches++
			return func() (int64, error) { return 2048, nil }
		}, noLog, true, 0, 1, 0, 2},
	} {
		before := watches
		got, data, stderr := runPeak(t, tc.peak, (&fakeGo{codes: map[string]int{"./internal/b": 1}}).exec, tc.createLog)
		key, notes := strings.Contains(data, `"mem_peak_bytes"`), strings.Count(stderr, "timings: cgroup:")
		if got.Passed != tc.passed || got.Failed != tc.failed || key != tc.key || (tc.key && !strings.Contains(data, `"mem_peak_bytes":2048`)) || notes != tc.notes || watches-before != tc.watch {
			t.Errorf("%s: Tier() = %+v, key %t, %d notes, %d watches; timings %q, stderr %q", tc.name, got, key, notes, watches-before, data, stderr)
		}
	}
}
