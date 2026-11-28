package tiersweep

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSweepMemHost: a watch asks the fake Tick for a 500 ms ticker, stop reports
// the fixture's peak or a failed read's error and stops the ticker; a host with
// no CgroupDir or no Tick gets nil, and ProcessHost has a Tick (gt-v22m0o).
func TestSweepMemHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		after string // memory.stat after the first read; "" deletes it
		want  int64
		err   error
	}{
		{"a raised reading", "anon 8192\nshmem 512\n", 8704, nil},
		{"a failed read", "", 0, fs.ErrNotExist},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "memory.stat")
			if err := os.WriteFile(path, []byte("anon 4096\nshmem 512\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var every time.Duration
			stops := 0
			host := Host{
				CgroupDir: filepath.Dir(path),
				Tick: func(d time.Duration) (<-chan time.Time, func()) {
					every = d
					return make(chan time.Time), func() { stops++ }
				},
			}
			stop := peakSampler(host)()
			if tc.after == "" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(tc.after), 0o600); err != nil {
				t.Fatal(err)
			}
			value, err := stop()
			if value != tc.want || !errors.Is(err, tc.err) || every != 500*time.Millisecond || stops != 1 {
				t.Fatalf("stop() = %d, %v, ticker every %v stopped %d times; want %d, %v, 500ms, 1", value, err, every, stops, tc.want, tc.err)
			}
		})
	}
	t.Run("no watch", func(t *testing.T) {
		t.Parallel()
		if peakSampler(Host{Tick: ProcessHost.Tick}) != nil || peakSampler(Host{CgroupDir: "container"}) != nil {
			t.Fatal("a host with no CgroupDir or no Tick got a watch; want nil")
		}
		if ProcessHost.Tick == nil {
			t.Fatal("ProcessHost.Tick = nil; want a ticker")
		}
	})
}
