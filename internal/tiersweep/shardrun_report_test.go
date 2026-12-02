package tiersweep

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// shardFaultLog runs the fixture with the TestA shard running fault in place of
// the fake, and returns the package log, which must come from a failed package.
func shardFaultLog(t *testing.T, fault func(out io.Writer) int) string {
	f := &shardFake{listed: fixtureTests}
	var stderr bytes.Buffer
	r := shardRunner(t, f, &stderr)
	r.Exec = func(dir string, env []string, argv []string, out io.Writer) int {
		if pattern := runFlag(argv); pattern != "" && slices.Contains(argv, "test2json") && regexp.MustCompile(pattern).MatchString("TestA") {
			return fault(out)
		}
		return f.exec(dir, env, argv, out)
	}
	if counts := r.Tier(TierIntegration, ".", nil, taggedArgs, []string{fixturePkg}); counts.Failed != 1 {
		t.Fatalf("counts = %+v, want the package failed; stderr:\n%s", counts, stderr.String())
	}
	return readShardLog(t, r.LogDir)
}

// TestShardCaptureErrorInLog: a malformed event (a JSON object whose Elapsed is a
// string) in a shard's stream puts a FAIL shard line naming the shard and error.
func TestShardCaptureErrorInLog(t *testing.T) {
	t.Parallel()
	log := shardFaultLog(t, func(out io.Writer) int {
		fmt.Fprintln(out, `{"Action":"run","Elapsed":"soon"}`)
		return 0
	})
	if !regexp.MustCompile(`(?m)^FAIL shard [123]/3: .*malformed go test -json event$`).MatchString(log) {
		t.Errorf("log has no FAIL shard line naming the shard and the capture error:\n%s", log)
	}
}

// TestShardSignalExitInLog: a shard that exits -1 with no error puts a FAIL shard
// line naming the shard and the signal death in the package log.
func TestShardSignalExitInLog(t *testing.T) {
	t.Parallel()
	log := shardFaultLog(t, func(io.Writer) int { return -1 })
	if !regexp.MustCompile(`(?m)^FAIL shard [123]/3: exit -1: .*signal$`).MatchString(log) {
		t.Errorf("log has no FAIL shard line naming the shard and the signal death:\n%s", log)
	}
}

// TestShardPassingLogUnchanged: a passing sharded package writes no FAIL shard line.
func TestShardPassingLogUnchanged(t *testing.T) {
	t.Parallel()
	f := &shardFake{listed: fixtureTests}
	var stderr bytes.Buffer
	r := shardRunner(t, f, &stderr)
	if counts := r.Tier(TierIntegration, ".", nil, taggedArgs, []string{fixturePkg}); counts.Passed != 1 {
		t.Fatalf("counts = %+v, want the package passed; stderr:\n%s", counts, stderr.String())
	}
	if log := readShardLog(t, r.LogDir); strings.Contains(log, "FAIL shard") {
		t.Errorf("a passing package's log has a FAIL shard line:\n%s", log)
	}
}

// shardTimings runs the fixture with a timings file and returns its text, shard lines and counts.
func shardTimings(t *testing.T, r *Runner, stderr *bytes.Buffer) (string, []Timing, Counts) {
	t.Helper()
	path := filepath.Join(t.TempDir(), TimingsName)
	r.Timings = OpenTimings(path, ProcessHost, stderr)
	counts := r.Tier(TierIntegration, ".", nil, taggedArgs, []string{fixturePkg})
	r.Timings.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read timings: %v", err)
	}
	var shards []Timing
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var tm Timing
		if err := json.Unmarshal([]byte(line), &tm); err != nil {
			t.Fatalf("timings line %q: %v", line, err)
		}
		if tm.Kind == kindShard {
			shards = append(shards, tm)
		}
	}
	if len(shards) != 3 {
		t.Fatalf("shard lines = %d, want 3; timings:\n%s", len(shards), data)
	}
	return string(data), shards, counts
}

// TestShardTimingCarriesTheCgroup: a shard's line carries its cgroup counters and
// memory peak when Sample and Peak are set, and neither key when they are not.
func TestShardTimingCarriesTheCgroup(t *testing.T) {
	t.Parallel()
	t.Run("sampled", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		r := shardRunner(t, &shardFake{listed: fixtureTests}, &stderr)
		// Run the shards at once, as a real sweep does, so the counter is shared
		// by concurrent goroutines: how many steps land between one shard's two
		// samples depends on the interleaving, so guard it and assert only the step.
		r.Jobs = 3
		const step int64 = 100
		var mu sync.Mutex
		var usage int64
		r.Sample = func() (CgroupSample, error) {
			mu.Lock()
			defer mu.Unlock()
			usage += step
			return CgroupSample{CPUUS: usage}, nil
		}
		r.Peak = func() func() (int64, error) { return func() (int64, error) { return 4096, nil } }
		_, shards, _ := shardTimings(t, r, &stderr)
		for _, tm := range shards {
			if tm.Cgroup == nil {
				t.Errorf("shard %s line carries no cgroup; want the counters", tm.Shard)
				continue
			}
			if tm.Cgroup.CPUUS <= 0 || tm.Cgroup.CPUUS%step != 0 || tm.MemPeakBytes != 4096 {
				t.Errorf("shard %s line: cpu_us %d, mem_peak_bytes %d; want a positive multiple of %d and 4096", tm.Shard, tm.Cgroup.CPUUS, tm.MemPeakBytes, step)
			}
		}
	})
	t.Run("unsampled", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		r := shardRunner(t, &shardFake{listed: fixtureTests}, &stderr)
		data, _, _ := shardTimings(t, r, &stderr)
		if strings.Contains(data, `"cgroup"`) || strings.Contains(data, `"mem_peak_bytes"`) {
			t.Errorf("unsampled timings carry a cgroup or memory key:\n%s", data)
		}
	})
}

// TestShardTimingCgroupReadFailureIsNamedAndHarmless: a failed Sample leaves the
// cgroup key out, names the failure once on stderr and keeps the exit codes.
func TestShardTimingCgroupReadFailureIsNamedAndHarmless(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	r := shardRunner(t, &shardFake{listed: fixtureTests}, &stderr)
	r.Sample = func() (CgroupSample, error) { return CgroupSample{}, errors.New("cpu.stat: no such file") }
	peakErr := errors.New("memory.current: no such file")
	r.Peak = func() func() (int64, error) { return func() (int64, error) { return 0, peakErr } }
	_, shards, counts := shardTimings(t, r, &stderr)
	if counts.Passed != 1 || counts.Failed != 0 {
		t.Errorf("counts = %+v, want the package passed; stderr:\n%s", counts, stderr.String())
	}
	for _, tm := range shards {
		if tm.Cgroup != nil || tm.MemPeakBytes != 0 || tm.Exit != 0 {
			t.Errorf("shard %s line: cgroup %+v, mem_peak_bytes %d, exit %d; want no cgroup, no peak and exit 0", tm.Shard, tm.Cgroup, tm.MemPeakBytes, tm.Exit)
		}
	}
	if n := strings.Count(stderr.String(), "cpu.stat: no such file"); n != 1 {
		t.Errorf("stderr names the read failure %d times, want once:\n%s", n, stderr.String())
	}
}
