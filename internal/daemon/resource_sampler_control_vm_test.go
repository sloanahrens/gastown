package daemon

import (
	"bytes"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/workspaceid"
)

// controlVMReadFiles serves fake proc files by the path after /proc/.
func controlVMReadFiles(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		body, ok := files[strings.TrimPrefix(path, "/proc/")]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(body), nil
	}
}

// controlVMStatText is a /proc/stat with cores cores and the given busy and idle ticks.
func controlVMStatText(cores int, busy, idle uint64) string {
	var text strings.Builder
	fmt.Fprintf(&text, "cpu  %d 0 %d %d 0 0 0 0 0 0\n", busy/2, busy-busy/2, idle)
	for i := range cores {
		fmt.Fprintf(&text, "cpu%d 0 0 0 0 0 0 0 0 0 0\n", i)
	}
	text.WriteString("intr 0\nctxt 0\nbtime 1700000000\n")
	return text.String()
}

// controlVMProcFiles is one healthy read: four cores, 1500 of 10000 ticks busy.
func controlVMProcFiles() map[string]string {
	return map[string]string{
		"loadavg":         "0.52 0.58 0.59 1/1234 56789\n",
		"pressure/cpu":    "some avg10=1.50 avg60=0.50 avg300=0.10 total=999\n",
		"pressure/memory": "some avg10=2.25 avg60=1.00 avg300=0.50 total=888\nfull avg10=0.75 avg60=0.25 avg300=0.10 total=777\n",
		"stat":            controlVMStatText(4, 1500, 8500),
		"meminfo":         "MemTotal:       16384000 kB\nMemFree:        1638400 kB\nMemAvailable:   8192000 kB\n",
	}
}

// newControlVMSampleDaemon is a daemon and patrol over read logging to the returned buffer.
func newControlVMSampleDaemon(t *testing.T, town string, at time.Time, read func(string) ([]byte, error)) (*Daemon, *resourceSamplerPatrol, *bytes.Buffer, *clockwork.FakeClock) {
	t.Helper()
	var logs bytes.Buffer
	clock := clockwork.NewFakeClockAt(at)
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(&logs, "", 0), clock: clock, controlVMRead: read}
	return d, &resourceSamplerPatrol{}, &logs, clock
}

// TestDaemonControlVMSample: two calls append two gt-control rows with cpu_pct
// null then set; a failed load, read or append writes no row and logs one line.
func TestDaemonControlVMSample(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 14, 11, 0, 0, 0, time.UTC)

	t.Run("two calls append two rows", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		files := controlVMProcFiles()
		d, p, logs, clock := newControlVMSampleDaemon(t, town, t0, controlVMReadFiles(files))
		metrics := filepath.Join(town, ".runtime", "metrics")
		p.sampleControlVM(d)
		// 1500 more busy ticks over 10000 aggregate ticks on four cores is 60 percent of one core.
		files["stat"] = controlVMStatText(4, 3000, 17000)
		clock.Advance(time.Minute)
		p.sampleControlVM(d)

		rows := sandboxSamplerDayRows(t, metrics, t0.Add(time.Minute))
		if len(rows) != 2 {
			t.Fatalf("rows = %d, want 2", len(rows))
		}
		if rows[0].Name != "gt-control" || rows[1].Name != "gt-control" {
			t.Errorf("row names = %q, %q, want gt-control", rows[0].Name, rows[1].Name)
		}
		if rows[0].CPUPct != nil {
			t.Errorf("first row cpu_pct = %v, want null", *rows[0].CPUPct)
		}
		if rows[1].CPUPct == nil {
			t.Fatal("second row cpu_pct is null, want 60")
		}
		if *rows[1].CPUPct != 60 {
			t.Errorf("second row cpu_pct = %v, want 60", *rows[1].CPUPct)
		}
		if logs.Len() != 0 {
			t.Errorf("logs = %q, want none", logs.String())
		}
	})

	t.Run("nil read appends nothing and logs nothing", func(t *testing.T) {
		t.Parallel()
		town := t.TempDir()
		// A malformed map would fail the load, so the nil check runs before it.
		writeTownFile(t, town, workspaceid.File, "{not json")
		d, p, logs, _ := newControlVMSampleDaemon(t, town, t0, nil)
		p.sampleControlVM(d)
		if rows := sandboxSamplerDayRows(t, filepath.Join(town, ".runtime", "metrics"), t0); len(rows) != 0 {
			t.Errorf("rows = %d, want 0", len(rows))
		}
		if logs.Len() != 0 {
			t.Errorf("logs = %q, want none", logs.String())
		}
	})

	t.Run("failures write no row and log one line", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                        string
			noStat, badMap, blockAppend bool
		}{
			{name: "unreadable stat", noStat: true},
			{name: "workspace map does not parse", badMap: true},
			{name: "append fails", blockAppend: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				town := t.TempDir()
				files := controlVMProcFiles()
				if tc.noStat {
					delete(files, "stat")
				}
				if tc.badMap {
					writeTownFile(t, town, workspaceid.File, "{not json")
				}
				if tc.blockAppend {
					dayDir := filepath.Join(town, ".runtime", "metrics", sandboxSamplerDayFile(t, t0))
					if err := os.MkdirAll(dayDir, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				d, p, logs, _ := newControlVMSampleDaemon(t, town, t0, controlVMReadFiles(files))

				p.sampleControlVM(d)

				if rows := sandboxSamplerDayRows(t, filepath.Join(town, ".runtime", "metrics"), t0); len(rows) != 0 {
					t.Errorf("rows = %d, want 0", len(rows))
				}
				lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
				if len(lines) != 1 || !strings.HasPrefix(lines[0], "control vm sample: ") {
					t.Errorf("logs = %q, want one line starting %q", logs.String(), "control vm sample: ")
				}
			})
		}
	})
}

// TestTriggerNodeContainerSamplerAppendsControlVM: the node container dispatch
// samples the control VM too, so one queued run appends a gt-control row.
func TestTriggerNodeContainerSamplerAppendsControlVM(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	d := nodeDiskDaemon(t, newFakeCLIFor(func(cliCall) cliReply { return cliReply{} }), nodeDiskPatrol(ciCacheTestContext))
	d.clock = clockwork.NewFakeClockAt(t0)
	d.controlVMRead = controlVMReadFiles(controlVMProcFiles())
	p := d.resourceSampler()
	var queued []func()
	d.diskMaint.dispatch = func(fn func()) { queued = append(queued, fn) }
	d.triggerNodeContainerSampler(p, t0)
	if len(queued) != 1 {
		t.Fatalf("dispatches = %d, want 1", len(queued))
	}
	for _, fn := range queued {
		fn()
	}
	metrics := filepath.Join(d.config.TownRoot, ".runtime", "metrics")
	control := 0
	for _, row := range sandboxSamplerDayRows(t, metrics, t0) {
		if row.Name == "gt-control" {
			control++
		}
	}
	if control != 1 {
		t.Errorf("gt-control rows = %d, want 1", control)
	}
}
