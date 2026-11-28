package tiersweep

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSweepMemPeakWired: a run with a Tick records the watched memory peak on a
// race line; a host with no Tick records none (gt-0hbpc5).
func TestSweepMemPeakWired(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	// ownTick's channel is never sent on, so the first read and the read in stop give the peak.
	ownTick := func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
	// sweep runs the race tier over one root-module test package; memory.stat's anon and shmem sum to 1234.
	sweep := func(tick func(time.Duration) (<-chan time.Time, func())) []string {
		repo := baseRepo()
		oneTagged(repo)
		var stdout, stderr bytes.Buffer
		code := Run([]string{TierRace}, &stdout, &stderr, Deps{
			CgoEnv: testCgoEnv,
			Src:    repo,
			Exec:   (&fakeTier{}).exec,
			Host: Host{
				Env:      func(name string) string { return map[string]string{EnvLogDir: logDir}[name] },
				MkdirAll: os.MkdirAll, WriteFile: os.WriteFile, AppendFile: appendToFile,
				CgroupDir: "/cgroup", Tick: tick,
				ReadFile: func(path string) ([]byte, error) {
					if filepath.Base(path) == "memory.stat" {
						return []byte("anon 1000\nshmem 234\n"), nil
					}
					return nil, os.ErrNotExist
				},
			},
		})
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
		}
		data, err := os.ReadFile(filepath.Join(logDir, TimingsName))
		if err != nil {
			t.Fatalf("read the timings: %v", err)
		}
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	if lines := sweep(ownTick); !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, `"tier":"`+TierRace+`"`) && strings.Contains(l, `"mem_peak_bytes":1234`)
	}) {
		t.Errorf("no race line recorded the peak: %q", lines)
	}
	for _, line := range sweep(nil) {
		if strings.Contains(line, `"mem_peak_bytes"`) {
			t.Errorf("timings line %q holds a peak, want none", line)
		}
	}
}
