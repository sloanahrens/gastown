package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/sweeprunner"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

// testSHA is the commit every case tests: 40 lower-case hex digits.
const testSHA = "4f2a9c1e8b7d6a5f4e3d2c1b0a9f8e7d6c5b4a39"

// harness is one run wired to fakes: the output and work directories are real
// temp dirs, so the result is written and read back by the production code,
// while the clone, the sweep and the clock are scripted.
type harness struct {
	deps      Deps
	out       string
	work      string
	cloneAt   []string
	sweepAt   []string
	overrides map[string]string
	stdout    bytes.Buffer
	stderr    bytes.Buffer
}

// newHarness wires a run: clone and sweep do what the case scripts, and every
// other seam writes and reads a real t.TempDir().
func newHarness(t *testing.T, clone func(repo, sha, work string) error, sweep func(args []string, overrides map[string]string, stdout, stderr io.Writer) int) *harness {
	t.Helper()
	h := &harness{out: t.TempDir(), work: t.TempDir()}
	start := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	calls := 0
	h.deps = Deps{
		Clone: func(repo, sha, work string) error {
			h.cloneAt = []string{repo, sha, work}
			if clone == nil {
				return nil
			}
			return clone(repo, sha, work)
		},
		Sweep: func(args []string, overrides map[string]string, stdout, stderr io.Writer) int {
			h.sweepAt = args
			h.overrides = overrides
			if sweep == nil {
				return 0
			}
			return sweep(args, overrides, stdout, stderr)
		},
		// The tree ships the Go sweep unless a case says otherwise, so the cases
		// written before the choice existed keep taking the in-process path.
		TreeHas:     func(_ string, rel string) (bool, error) { return rel == goSweepDir, nil },
		WriteResult: sweeprunner.Write,
		MkdirTemp:   func(string, string) (string, error) { return h.work, nil },
		MkdirAll:    os.MkdirAll,
		// The work directory is the case's own temp dir: removing it would take
		// the rest of the case's files with it.
		RemoveAll: func(string) error { return nil },
		Lstat:     os.Lstat,
		Environ:   []string{},
		Now: func() time.Time {
			calls++
			return start.Add(time.Duration(calls) * time.Second)
		},
		// An empty claim: the trim finds both cache trees and removes nothing.
		Trim: diskCacheTrim(emptyClaimRoot(t)),
	}
	return h
}

// run runs one command line against the harness and returns the exit code.
func (h *harness) run(args ...string) int {
	return Run(args, &h.stdout, &h.stderr, h.deps)
}

// resultFileExists reports whether the run left a result in the output directory.
func (h *harness) resultFileExists(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(h.out, sweeprunner.ResultFileName))
	return err == nil
}

// TestRunWritesResultForAPassingSweep: a passing sweep leaves a result.json that
// reads back with both tiers GREEN, the rig and sha the run was given, and the
// run exits 0.
func TestRunWritesResultForAPassingSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
		logDir := overrides[tiersweep.EnvLogDir]
		fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=66 failed=0 skipped=0 (logs %s) in 2m0s\n", logDir)
		fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs %s) in 30s\n", logDir)
		return 0
	})
	code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration,race", "--jobs", "4",
		"--out", h.out, "--repo", "/repo.git")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
	}
	r, err := sweeprunner.Read(h.out, "gastown", testSHA)
	if err != nil {
		t.Fatalf("read the result: %v", err)
	}
	if r.Rig != "gastown" || r.SHA != testSHA {
		t.Errorf("result names rig %q sha %q, want gastown %s", r.Rig, r.SHA, testSHA)
	}
	if !r.Finished.After(r.Started) {
		t.Errorf("finished %s is not after started %s", r.Finished, r.Started)
	}
	verdicts, err := sweeprunner.ToTierResults(r)
	if err != nil {
		t.Fatalf("convert the result: %v", err)
	}
	for _, tier := range []string{tiersweep.TierIntegration, tiersweep.TierRace} {
		if v := verdicts[tier]; v.Verdict != "GREEN" {
			t.Errorf("tier %s = %+v, want GREEN", tier, v)
		}
	}
	if want := []string{"/repo.git", testSHA, h.work}; !equal(h.cloneAt, want) {
		t.Errorf("clone ran with %q, want %q", h.cloneAt, want)
	}
	if want := []string{"--root", h.work, "integration", "race"}; !equal(h.sweepAt, want) {
		t.Errorf("sweep ran with %q, want %q", h.sweepAt, want)
	}
	if got := h.overrides[tiersweep.EnvLogDir]; got != filepath.Join(h.out, "logs") {
		t.Errorf("sweep log directory = %q, want %q", got, filepath.Join(h.out, "logs"))
	}
	if got := h.overrides[tiersweep.EnvTested]; got != testSHA {
		t.Errorf("sweep tested = %q, want %q", got, testSHA)
	}
	if got := h.overrides[envJobs]; got != "4" {
		t.Errorf("sweep jobs = %q, want 4", got)
	}
	if got := h.overrides[tiersweep.EnvNoSlot]; got != "1" {
		t.Errorf("sweep %s = %q, want 1: the runner container has no town for gt slot run", tiersweep.EnvNoSlot, got)
	}
	// The summary lines are echoed to the process's stdout, which is what the
	// container's log shows a reader.
	for _, tier := range []string{"integration", "race"} {
		if !strings.Contains(h.stdout.String(), "tier-sweep: "+tier+" GREEN") {
			t.Errorf("stdout = %q, want the %s summary line", h.stdout.String(), tier)
		}
	}
}

// TestRunReadsTheContainerEnvironment: with no --rig, --sha, --tiers or --jobs on
// the command line, the run takes the values the rendered container sets.
func TestRunReadsTheContainerEnvironment(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
		fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
		return 0
	})
	h.deps.Environ = []string{
		sweeprunner.EnvRig + "=gastown",
		sweeprunner.EnvSHA + "=" + testSHA,
		sweeprunner.EnvTiers + "=integration",
		sweeprunner.EnvJobs + "=8",
	}
	if code := h.run("--out", h.out, "--repo", "/repo.git"); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
	}
	r, err := sweeprunner.Read(h.out, "gastown", testSHA)
	if err != nil {
		t.Fatalf("read the result: %v", err)
	}
	if r.Rig != "gastown" || r.SHA != testSHA {
		t.Errorf("result names rig %q sha %q, want gastown %s", r.Rig, r.SHA, testSHA)
	}
	if want := []string{"--root", h.work, "integration"}; !equal(h.sweepAt, want) {
		t.Errorf("sweep ran with %q, want %q", h.sweepAt, want)
	}
	if got := h.overrides[envJobs]; got != "8" {
		t.Errorf("sweep jobs = %q, want 8", got)
	}
}

// TestRunReportsRedAndStillExitsZero: the run's exit code speaks for whether a
// result exists, not for the verdicts in it. A failing tier and a clone that
// never ran both leave a result the daemon can read, and both exit 0.
func TestRunReportsRedAndStillExitsZero(t *testing.T) {
	t.Parallel()

	t.Run("a failing tier names its failed package in the result", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: integration RED passed=65 failed=1 skipped=4 failed: ./internal/daemon (logs %s) in 28m50s\n",
				overrides[tiersweep.EnvLogDir])
			return 1
		})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		r, err := sweeprunner.Read(h.out, "gastown", testSHA)
		if err != nil {
			t.Fatalf("read the result: %v", err)
		}
		verdicts, err := sweeprunner.ToTierResults(r)
		if err != nil {
			t.Fatalf("convert the result: %v", err)
		}
		got := verdicts[tiersweep.TierIntegration]
		if got.Verdict != "RED" || got.Failed != 1 || !equal(got.FailedNames, []string{"./internal/daemon"}) {
			t.Errorf("integration = %+v, want RED with ./internal/daemon failed", got)
		}
	})

	t.Run("a failed clone is a RED result with the git error", func(t *testing.T) {
		t.Parallel()
		const gitErr = "fatal: '/repo.git' does not appear to be a git repository\n" +
			"fatal: Could not read from remote repository.\x1b[0m"
		h := newHarness(t, func(string, string, string) error { return errors.New(gitErr) },
			func([]string, map[string]string, io.Writer, io.Writer) int {
				t.Error("the sweep ran after the clone failed")
				return 0
			})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration,race", "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		r, err := sweeprunner.Read(h.out, "gastown", testSHA)
		if err != nil {
			t.Fatalf("read the result: %v", err)
		}
		if len(r.Tiers) != 2 {
			t.Fatalf("result holds %d tiers, want 2", len(r.Tiers))
		}
		verdicts, err := sweeprunner.ToTierResults(r)
		if err != nil {
			t.Fatalf("convert the result: %v", err)
		}
		for _, tier := range []string{tiersweep.TierIntegration, tiersweep.TierRace} {
			if got := verdicts[tier]; got.Verdict != "RED" {
				t.Errorf("tier %s = %+v, want RED", tier, got)
			}
		}
		if !strings.Contains(r.Tiers[0].Summary, "fatal: '/repo.git' does not appear to be a git repository") {
			t.Errorf("summary %q does not hold the git error", r.Tiers[0].Summary)
		}
		// The error is two lines and a terminal escape; the summary the daemon
		// parses is one line and holds no control character.
		if strings.ContainsAny(r.Tiers[0].Summary, "\n\r\x1b") {
			t.Errorf("summary %q holds a line break or a control character", r.Tiers[0].Summary)
		}
	})

	t.Run("a tier the sweep printed no line for is RED", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, _ map[string]string, stdout, _ io.Writer) int {
			// A line too short to be a summary line, and nothing for race: the
			// sweep was cut before it reached the tier.
			fmt.Fprintln(stdout, "tier-sweep: race")
			return 0
		})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration,race", "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		r, err := sweeprunner.Read(h.out, "gastown", testSHA)
		if err != nil {
			t.Fatalf("read the result: %v", err)
		}
		verdicts, err := sweeprunner.ToTierResults(r)
		if err != nil {
			t.Fatalf("convert the result: %v", err)
		}
		for _, tier := range []string{tiersweep.TierIntegration, tiersweep.TierRace} {
			got := verdicts[tier]
			if got.Verdict != "RED" || len(got.FailedNames) == 0 || !strings.Contains(strings.Join(got.FailedNames, " "), "no summary line") {
				t.Errorf("tier %s = %+v, want RED naming the missing summary line", tier, got)
			}
		}
	})
}

// TestRunRefusesBadArguments: a command line the runner cannot use exits 2 with
// the usage line, runs neither step, and leaves no result behind.
func TestRunRefusesBadArguments(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{"a rig that is a path", []string{"--rig", "../x", "--sha", testSHA}},
		{"a short sha", []string{"--rig", "gastown", "--sha", "abc123"}},
		{"no sha", []string{"--rig", "gastown"}},
		{"a tier the sweep does not offer", []string{"--rig", "gastown", "--sha", testSHA, "--tiers", "integration,nope"}},
		{"a tier named twice", []string{"--rig", "gastown", "--sha", testSHA, "--tiers", "integration,integration"}},
		{"zero jobs", []string{"--rig", "gastown", "--sha", testSHA, "--jobs", "0"}},
		{"more jobs than a spec renders", []string{"--rig", "gastown", "--sha", testSHA, "--jobs", "17"}},
		{"a jobs value that is not a number", []string{"--rig", "gastown", "--sha", testSHA, "--jobs", "many"}},
		{"no rig", []string{"--sha", testSHA}},
		{"an argument that is not a flag", []string{"integration"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t,
				func(string, string, string) error {
					t.Error("the clone ran for a refused command line")
					return nil
				},
				func([]string, map[string]string, io.Writer, io.Writer) int {
					t.Error("the sweep ran for a refused command line")
					return 0
				})
			args := append(append([]string{}, tc.args...), "--out", h.out, "--repo", "/repo.git")
			if code := h.run(args...); code != UsageExit {
				t.Fatalf("exit code = %d, want %d (stderr %q)", code, UsageExit, h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), usage) {
				t.Errorf("stderr = %q, want the usage line %q", h.stderr.String(), usage)
			}
			if h.resultFileExists(t) {
				t.Error("a refused command line wrote a result")
			}
		})
	}
}

// TestRunRefusesAFlagWithNoValue: a flag at the end of the command line has no
// value to take, and the runner says so rather than reading it as unnamed.
func TestRunRefusesAFlagWithNoValue(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, nil)
	if code := h.run("--rig", "gastown", "--out", h.out, "--repo", "/repo.git", "--sha"); code != UsageExit {
		t.Fatalf("exit code = %d, want %d (stderr %q)", code, UsageExit, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), usage) {
		t.Errorf("stderr = %q, want the usage line", h.stderr.String())
	}
}

// TestRunRefusesRelativePaths: the output directory and the repository are
// paths this process resolves, so a relative one would land wherever the
// process happens to start.
func TestRunRefusesRelativePaths(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"the output directory": {"--out", "out", "--repo", "/repo.git"},
		"the repository":       {"--repo", "repo"},
	}
	for name, paths := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, nil, nil)
			args := append([]string{"--rig", "gastown", "--sha", testSHA, "--out", h.out}, paths...)
			if code := h.run(args...); code != UsageExit {
				t.Fatalf("exit code = %d, want %d (stderr %q)", code, UsageExit, h.stderr.String())
			}
		})
	}
}

// TestRunRefusesABadEnvironment: a value the container sets that the runner
// cannot use is refused before anything runs.
func TestRunRefusesABadEnvironment(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, nil)
	h.deps.Environ = []string{sweeprunner.EnvJobs + "=many"}
	if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != UsageExit {
		t.Fatalf("exit code = %d, want %d (stderr %q)", code, UsageExit, h.stderr.String())
	}
}

// TestRunFailsWhenItCannotPrepareTheRun: no output directory and no work
// directory are both runs that cannot leave a result, so they exit non-zero
// instead of reading as a sweep of nothing.
func TestRunFailsWhenItCannotPrepareTheRun(t *testing.T) {
	t.Parallel()
	t.Run("the output directory", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, nil)
		h.deps.MkdirAll = func(string, fs.FileMode) error { return errors.New("read-only file system") }
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != FailureExit {
			t.Fatalf("exit code = %d, want %d (stderr %q)", code, FailureExit, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "read-only") {
			t.Errorf("stderr = %q, want it to name the failure", h.stderr.String())
		}
		if h.cloneAt != nil {
			t.Error("the clone ran without an output directory to write the result into")
		}
	})
	t.Run("the work directory", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, nil)
		h.deps.MkdirTemp = func(string, string) (string, error) { return "", errors.New("no space left") }
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != FailureExit {
			t.Fatalf("exit code = %d, want %d (stderr %q)", code, FailureExit, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "no space left") {
			t.Errorf("stderr = %q, want it to name the failure", h.stderr.String())
		}
	})
}

// TestSweepRunTimings: the Go sweep gets a timings file beside GOCACHE named for
// the rig and tiers, so its next run starts longest first; a refused path leaves
// the variable unset with one line and the run still returns its tiers.
func TestSweepRunTimings(t *testing.T) {
	t.Parallel()
	claim := t.TempDir()
	for _, tc := range []struct{ tiers, file string }{
		{"integration,race", "timings-gastown-integration+race.jsonl"},
		{"race", "timings-gastown-race.jsonl"},
	} {
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git", "--tiers", tc.tiers); code != 0 {
			t.Fatalf("%s: exit code = %d, want 0 (stderr %q)", tc.tiers, code, h.stderr.String())
		}
		if got, want := h.overrides[tiersweep.EnvTimings], filepath.Join(claim, tc.file); got != want {
			t.Errorf("%s timings = %q, want %q", tc.tiers, got, want)
		}
	}
	h := newHarness(t, nil, nil)
	if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git", "--tiers", "integration"); code != 0 {
		t.Fatalf("empty GOCACHE: exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
	}
	if v, ok := h.overrides[tiersweep.EnvTimings]; ok {
		t.Errorf("empty GOCACHE timings = %q, want the variable unset", v)
	}
	if !strings.Contains(h.stderr.String(), "timings file unset: GOCACHE is empty") {
		t.Errorf("stderr = %q, want the line naming why the timings file is unset", h.stderr.String())
	}
}

// TestWorkDirUsesTheCacheClaim: the clone lands in <parent of
// GOCACHE>/work/<rig>-<tiers>, so later sweeps of the same rig and tiers hit
// the Go build cache, and a leftover clone is removed before the clone starts.
func TestWorkDirUsesTheCacheClaim(t *testing.T) {
	t.Parallel()
	t.Run("a fixed directory named for the rig and tiers", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		h.deps.RemoveAll = os.RemoveAll
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git", "--tiers", "integration,race"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		want := filepath.Join(claim, "work", "gastown-integration+race")
		if len(h.cloneAt) != 3 || h.cloneAt[2] != want {
			t.Errorf("clone ran in %q, want %q", h.cloneAt, want)
		}
		if strings.Contains(h.stderr.String(), "temporary work directory") {
			t.Errorf("stderr = %q, want no fallback line", h.stderr.String())
		}
	})
	t.Run("two tier sets get two directories", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		env := []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		first := newHarness(t, nil, nil)
		first.deps.Environ = env
		first.deps.RemoveAll = os.RemoveAll
		if code := first.run("--rig", "gastown", "--sha", testSHA, "--out", first.out, "--repo", "/repo.git", "--tiers", "integration"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, first.stderr.String())
		}
		second := newHarness(t, nil, nil)
		second.deps.Environ = env
		second.deps.RemoveAll = os.RemoveAll
		if code := second.run("--rig", "gastown", "--sha", testSHA, "--out", second.out, "--repo", "/repo.git", "--tiers", "race"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, second.stderr.String())
		}
		if len(first.cloneAt) != 3 || len(second.cloneAt) != 3 || first.cloneAt[2] == second.cloneAt[2] {
			t.Errorf("the two tier sets shared a work directory: %q and %q", first.cloneAt, second.cloneAt)
		}
	})
	t.Run("a leftover clone is removed before the clone starts", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		stale := filepath.Join(claim, "work", "gastown-integration", "stale")
		if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
			t.Fatalf("making the leftover clone: %v", err)
		}
		if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
			t.Fatalf("writing the leftover file: %v", err)
		}
		h := newHarness(t, func(_, _, _ string) error {
			if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the leftover clone is still there when the clone starts: %v", err)
			}
			return nil
		}, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		h.deps.RemoveAll = os.RemoveAll
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git", "--tiers", "integration"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
	})
}

// TestWorkDirFallsBackToATempDirectory: every way the stable path can be
// unusable falls back to a temporary directory with one stderr line and never
// fails the run.
func TestWorkDirFallsBackToATempDirectory(t *testing.T) {
	t.Parallel()
	t.Run("GOCACHE is empty", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, nil)
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		for _, want := range []string{"GOCACHE is empty", "build-cache saving is lost"} {
			if !strings.Contains(h.stderr.String(), want) {
				t.Errorf("stderr = %q, want it to contain %q", h.stderr.String(), want)
			}
		}
	})
	t.Run("GOCACHE is not absolute", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=relative/gocache"}
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		if !strings.Contains(h.stderr.String(), "is not absolute") {
			t.Errorf("stderr = %q, want it to name the unusable GOCACHE", h.stderr.String())
		}
	})
	t.Run("the stable directory cannot be made", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		h.deps.MkdirAll = func(path string, perm fs.FileMode) error {
			if strings.HasPrefix(path, claim) {
				return errors.New("read-only file system")
			}
			return os.MkdirAll(path, perm)
		}
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		if !strings.Contains(h.stderr.String(), "read-only file system") {
			t.Errorf("stderr = %q, want it to name the failure", h.stderr.String())
		}
	})
	t.Run("the leftover clone cannot be removed", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		// Only the clone under the claim fails: the removal of a stale result
		// runs through the same seam and must be spared here, so the
		// case still drives the fallback the test is about.
		h.deps.RemoveAll = func(path string) error {
			if path == filepath.Join(h.out, sweeprunner.ResultFileName) {
				return nil
			}
			return errors.New("device busy")
		}
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		if !strings.Contains(h.stderr.String(), "device busy") {
			t.Errorf("stderr = %q, want it to name the removal that failed", h.stderr.String())
		}
	})
	t.Run("the entry cannot be read", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		h.deps.Lstat = func(string) (fs.FileInfo, error) { return nil, errors.New("permission denied") }
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		if !strings.Contains(h.stderr.String(), "permission denied") {
			t.Errorf("stderr = %q, want it to name the unreadable entry", h.stderr.String())
		}
	})
	t.Run("the work directory is not a directory", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		work := filepath.Join(claim, "work", "gastown-integration")
		if err := os.MkdirAll(filepath.Dir(work), 0o755); err != nil {
			t.Fatalf("making the work parent: %v", err)
		}
		if err := os.WriteFile(work, []byte("not a directory"), 0o644); err != nil {
			t.Fatalf("planting the file: %v", err)
		}
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git", "--tiers", "integration"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		if !strings.Contains(h.stderr.String(), work+" is not a directory") {
			t.Errorf("stderr = %q, want it to name the entry", h.stderr.String())
		}
	})
	t.Run("the filesystem seams are not wired", func(t *testing.T) {
		t.Parallel()
		claim, fallback := t.TempDir(), t.TempDir()
		d := Deps{
			Environ:   []string{"GOCACHE=" + filepath.Join(claim, "gocache")},
			MkdirTemp: func(string, string) (string, error) { return fallback, nil },
		}
		var stderr bytes.Buffer
		work, err := workDirectory(d, options{Rig: "gastown", Tiers: []string{"integration"}}, &stderr)
		if err != nil {
			t.Fatalf("workDirectory: %v", err)
		}
		if work != fallback {
			t.Errorf("work directory = %q, want the fallback %q", work, fallback)
		}
		if !strings.Contains(stderr.String(), "not wired") {
			t.Errorf("stderr = %q, want it to name the unwired seams", stderr.String())
		}
	})
	t.Run("the fallback seam is not wired either", func(t *testing.T) {
		t.Parallel()
		claim := t.TempDir()
		d := Deps{Environ: []string{"GOCACHE=" + filepath.Join(claim, "gocache")}}
		var stderr bytes.Buffer
		if _, err := workDirectory(d, options{Rig: "gastown", Tiers: []string{"integration"}}, &stderr); err == nil {
			t.Fatal("workDirectory returned no error with no way to make a work directory")
		}
		if !strings.Contains(stderr.String(), "not wired") {
			t.Errorf("stderr = %q, want the fallback line", stderr.String())
		}
	})
}

// TestWorkDirFallsBackWhenTheClaimPathIsPlanted: a symlink at the work parent
// or at the work directory could make a removal or the clone land outside the
// claim, so the run falls back and leaves the link's target untouched.
func TestWorkDirFallsBackWhenTheClaimPathIsPlanted(t *testing.T) {
	t.Parallel()
	t.Run("the work parent is a symlink", func(t *testing.T) {
		t.Parallel()
		claim, outside := t.TempDir(), t.TempDir()
		sentinel := filepath.Join(outside, "keep")
		if err := os.WriteFile(sentinel, []byte("x"), 0o644); err != nil {
			t.Fatalf("writing the sentinel: %v", err)
		}
		workParent := filepath.Join(claim, "work")
		if err := os.Symlink(outside, workParent); err != nil {
			t.Fatalf("planting the symlink: %v", err)
		}
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		var removed []string
		h.deps.RemoveAll = func(path string) error { removed = append(removed, path); return nil }
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		for _, want := range []string{workParent + " is a symlink", "build-cache saving is lost"} {
			if !strings.Contains(h.stderr.String(), want) {
				t.Errorf("stderr = %q, want it to contain %q", h.stderr.String(), want)
			}
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Errorf("the sentinel outside the claim was touched: %v", err)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 {
			t.Errorf("the link target holds %d entries, want only the sentinel (err %v)", len(entries), err)
		}
		for _, path := range removed {
			if strings.HasPrefix(path, claim+string(filepath.Separator)) {
				t.Errorf("RemoveAll ran on %q, built under the claim", path)
			}
		}
	})
	t.Run("the work directory is a symlink", func(t *testing.T) {
		t.Parallel()
		claim, outside := t.TempDir(), t.TempDir()
		sentinel := filepath.Join(outside, "keep")
		if err := os.WriteFile(sentinel, []byte("x"), 0o644); err != nil {
			t.Fatalf("writing the sentinel: %v", err)
		}
		work := filepath.Join(claim, "work", "gastown-integration")
		if err := os.MkdirAll(filepath.Dir(work), 0o755); err != nil {
			t.Fatalf("making the work parent: %v", err)
		}
		if err := os.Symlink(outside, work); err != nil {
			t.Fatalf("planting the symlink: %v", err)
		}
		h := newHarness(t, nil, nil)
		h.deps.Environ = []string{"GOCACHE=" + filepath.Join(claim, "gocache")}
		var removed []string
		h.deps.RemoveAll = func(path string) error { removed = append(removed, path); return nil }
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git", "--tiers", "integration"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if len(h.cloneAt) != 3 || h.cloneAt[2] != h.work {
			t.Errorf("clone ran in %q, want the temporary directory %q", h.cloneAt, h.work)
		}
		for _, want := range []string{work + " is a symlink", "build-cache saving is lost"} {
			if !strings.Contains(h.stderr.String(), want) {
				t.Errorf("stderr = %q, want it to contain %q", h.stderr.String(), want)
			}
		}
		if _, err := os.Stat(sentinel); err != nil {
			t.Errorf("the sentinel outside the claim was touched: %v", err)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 {
			t.Errorf("the link target holds %d entries, want only the sentinel (err %v)", len(entries), err)
		}
		for _, path := range removed {
			if strings.HasPrefix(path, claim+string(filepath.Separator)) {
				t.Errorf("RemoveAll ran on %q, built under the claim", path)
			}
		}
	})
}

// TestWorkDirRefusesUnsafeNames: a rig or tier that is not one path element
// never reaches a path under the claim, because a value such as "../x" would
// make filepath.Join resolve outside it and the removal would delete there.
// The rows call workDirectory directly: parseArgs already refuses these values
// before a run starts, so this is the path builder's own guard.
func TestWorkDirRefusesUnsafeNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, field, value, rig string
		tiers                   []string
	}{
		{"rig ../x", "rig", "../x", "../x", []string{"integration"}},
		{"rig a/b", "rig", "a/b", "a/b", []string{"integration"}},
		{"rig ..", "rig", "..", "..", []string{"integration"}},
		{"rig empty", "rig", "", "", []string{"integration"}},
		{"rig absolute", "rig", "/etc", "/etc", []string{"integration"}},
		{"tier ../x", "tier", "../x", "gastown", []string{"../x"}},
		{"tier a/b", "tier", "a/b", "gastown", []string{"a/b"}},
		{"tier ..", "tier", "..", "gastown", []string{".."}},
		{"tier empty", "tier", "", "gastown", []string{""}},
		{"tier absolute", "tier", "/etc", "gastown", []string{"/etc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claim, outside, fallback := t.TempDir(), t.TempDir(), t.TempDir()
			sentinel := filepath.Join(outside, "keep")
			if err := os.WriteFile(sentinel, []byte("x"), 0o644); err != nil {
				t.Fatalf("writing the sentinel: %v", err)
			}
			var removed []string
			d := Deps{
				Environ:   []string{"GOCACHE=" + filepath.Join(claim, "gocache")},
				MkdirTemp: func(string, string) (string, error) { return fallback, nil },
				MkdirAll:  os.MkdirAll,
				RemoveAll: func(path string) error { removed = append(removed, path); return nil },
				Lstat:     os.Lstat,
			}
			var stderr bytes.Buffer
			work, err := workDirectory(d, options{Rig: tc.rig, Tiers: tc.tiers}, &stderr)
			if err != nil {
				t.Fatalf("workDirectory: %v", err)
			}
			if work != fallback {
				t.Errorf("work directory = %q, want the fallback %q", work, fallback)
			}
			for _, want := range []string{tc.field + " " + fmt.Sprintf("%q", tc.value), "build-cache saving is lost"} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr.String(), want)
				}
			}
			if _, err := os.Stat(sentinel); err != nil {
				t.Errorf("the sentinel outside the claim was touched: %v", err)
			}
			if _, err := os.Stat(filepath.Join(claim, "work")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the claim gained %q: %v", filepath.Join(claim, "work"), err)
			}
			for _, path := range removed {
				if strings.HasPrefix(path, claim+string(filepath.Separator)) {
					t.Errorf("RemoveAll ran on %q, built under the claim", path)
				}
			}
		})
	}
}

// TestRunKeepsTheResultWhenCleanupFails: the work tree is scratch, so a
// removal that fails is one stderr line and the result stands.
func TestRunKeepsTheResultWhenCleanupFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
		fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
		return 0
	})
	// Only the work directory's removal fails: the stale result's removal
	// runs through the same seam and must be spared here, so the
	// case still drives the cleanup after the result was written.
	h.deps.RemoveAll = func(path string) error {
		if path == filepath.Join(h.out, sweeprunner.ResultFileName) {
			return nil
		}
		return errors.New("device busy")
	}
	if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "device busy") {
		t.Errorf("stderr = %q, want it to name the removal that failed", h.stderr.String())
	}
	if _, err := sweeprunner.Read(h.out, "gastown", testSHA); err != nil {
		t.Errorf("read the result: %v", err)
	}
}

// TestCloneWithReportsGitFailures: the clone the result records is the one this
// file builds (safe.directory for the read-only mount on the upload-pack process, a
// transport clone, the sha fetched from origin, a detached checkout, the commit named origin/main), and a step that fails is the error
// the run reports rather than a tree the sweep would test at the wrong commit.
func TestCloneWithReportsGitFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fails func(args []string) bool
		out   string
		want  string
		calls int
	}{
		{
			name:  "the clone",
			fails: func(args []string) bool { return args[0] == "clone" },
			out:   "fatal: '/repo.git' does not appear to be a git repository",
			want:  "git clone /repo.git: fatal: '/repo.git' does not appear to be a git repository",
			calls: 1, // the fetch and the checkout are not attempted on a tree that was never made
		},
		{
			name:  "the fetch",
			fails: func(args []string) bool { return args[0] == "fetch" },
			out:   "fatal: remote error: upload-pack: not our ref " + testSHA,
			want:  "git fetch " + testSHA + ": fatal: remote error: upload-pack: not our ref " + testSHA,
			calls: 2, // the checkout is not attempted without the commit in the clone
		},
		{
			name:  "the checkout",
			fails: func(args []string) bool { return args[0] == "checkout" },
			out:   "fatal: reference is not a tree",
			want:  "git checkout " + testSHA + ": fatal: reference is not a tree",
			calls: 3, // the update-ref is not run on a tree that was not checked out
		},
		{
			name:  "the update-ref",
			fails: func(args []string) bool { return args[0] == "update-ref" },
			out:   "fatal: cannot lock ref 'refs/remotes/origin/main'",
			want:  "git update-ref " + testSHA + ": fatal: cannot lock ref 'refs/remotes/origin/main'",
			calls: 4,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			run := func(_ string, args ...string) (int, string) {
				calls = append(calls, args)
				if tc.fails(args) {
					return 128, tc.out
				}
				return 0, ""
			}
			err := cloneWith(run, "/repo.git", testSHA, "/work")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to hold %q", err, tc.want)
			}
			if len(calls) != tc.calls {
				t.Fatalf("git ran %d times, want %d: %q", len(calls), tc.calls, calls)
			}
			if got, want := strings.Join(calls[0], " "), "clone --no-local --upload-pack git -c safe.directory='/repo.git' upload-pack /repo.git /work"; got != want {
				t.Errorf("clone ran %q, want %q", got, want)
			}
			wantCalls := []string{"checkout --detach " + testSHA, "update-ref refs/remotes/origin/main " + testSHA}
			for i := 2; i < tc.calls && i-2 < len(wantCalls); i++ {
				if got := strings.Join(calls[i], " "); got != wantCalls[i-2] {
					t.Errorf("git call %d ran %q, want %q", i, got, wantCalls[i-2])
				}
			}
		})
	}
}

// TestCloneFetchesTheShaAfterTheCloneAndBeforeTheCheckout pins the order a sweep's
// tree is made in, and the directory each step runs in: the clone runs where no
// tree exists yet, and the fetch, the checkout and the update-ref run in the work tree the clone made.
// Dropping the update-ref leaves three calls and turns this red.
func TestCloneFetchesTheShaAfterTheCloneAndBeforeTheCheckout(t *testing.T) {
	t.Parallel()
	type call struct {
		dir  string
		args []string
	}
	var calls []call
	run := func(dir string, args ...string) (int, string) {
		calls = append(calls, call{dir, args})
		return 0, ""
	}
	if err := cloneWith(run, "/repo.git", testSHA, "/work"); err != nil {
		t.Fatalf("cloneWith: %v", err)
	}
	if len(calls) != 4 {
		t.Fatalf("git ran %d times, want 4 (clone, fetch, checkout, update-ref): %q", len(calls), calls)
	}
	wantArgs := []string{
		"clone --no-local --upload-pack git -c safe.directory='/repo.git' upload-pack /repo.git /work",
		"fetch --upload-pack git -c safe.directory='/repo.git' upload-pack origin -- " + testSHA,
		"checkout --detach " + testSHA,
		"update-ref refs/remotes/origin/main " + testSHA,
	}
	for i, want := range wantArgs {
		if got := strings.Join(calls[i].args, " "); got != want {
			t.Errorf("git call %d ran %q, want %q", i, got, want)
		}
	}
	if calls[0].dir != "" {
		t.Errorf("clone ran in %q, want no directory", calls[0].dir)
	}
	for _, c := range calls[1:] {
		if c.dir != "/work" {
			t.Errorf("%s ran in %q, want the work tree /work", c.args[0], c.dir)
		}
	}
}

// TestCloneRefusesANonHexSHABeforeAnyGitCall: a sha that is neither 40 nor 64
// lower-case hex digits never reaches git's argv, so no git step runs for it.
func TestCloneRefusesANonHexSHABeforeAnyGitCall(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, sha string }{
		{"short", testSHA[:39]},
		{"one digit over SHA-1", testSHA + "0"},
		{"between the two lengths", strings.Repeat("a", 50)},
		{"upper case", strings.ToUpper(testSHA)},
		{"not hex", strings.Repeat("g", 40)},
		{"SHA-256 length, not hex", strings.Repeat("g", 64)},
		{"flag-like", "--upload-pack=touch x"},
		{"with a space", testSHA + " HEAD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			run := func(_ string, _ ...string) (int, string) {
				calls++
				return 0, ""
			}
			err := cloneWith(run, "/repo.git", tc.sha, "/work")
			if err == nil || !strings.Contains(err.Error(), "is not 40 or 64 lower-case hex digits") {
				t.Fatalf("error = %v, want the refusal for %q", err, tc.sha)
			}
			if calls != 0 {
				t.Errorf("git ran %d times for a refused sha, want 0", calls)
			}
		})
	}
}

// TestEnvironWithAppendsTheOverridesInOrder: the environment a sweep's children
// see does not depend on map iteration order.
func TestEnvironWithAppendsTheOverridesInOrder(t *testing.T) {
	t.Parallel()
	got := environWith([]string{"PATH=/bin", "GT_TEST_DOCKER=1"}, map[string]string{"TIER_SWEEP_JOBS": "4", "TIER_SWEEP_LOGDIR": "/out/logs"})
	want := []string{"PATH=/bin", "GT_TEST_DOCKER=1", "TIER_SWEEP_JOBS=4", "TIER_SWEEP_LOGDIR=/out/logs"}
	if !equal(got, want) {
		t.Errorf("environWith = %q, want %q", got, want)
	}
}

// TestParseArgsHoldsTheRenderedSpecRules: every rule sweeprunner.Spec.Validate
// has over a field the entrypoint receives refuses both the spec and the
// command line, so the daemon cannot render a run the entrypoint will not
// start. The rules over the fields the container never passes (image, limits,
// context, run id) have no flag; those are covered by sweeprunner's own tests.
func TestParseArgsHoldsTheRenderedSpecRules(t *testing.T) {
	t.Parallel()
	valid := sweeprunner.Spec{
		Rig: "gastown", SHA: testSHA, Image: "gastown-polecat:dev",
		CPUs: 4, MemoryGB: 8, Jobs: 4,
		OutDir: sweeprunner.OutputDir, RepoDir: sweeprunner.RepoMount,
		Context: "colima-gt-sbx", RunID: "run-1",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("the base spec is not valid: %v", err)
	}
	cases := []struct {
		name  string
		spoil func(*sweeprunner.Spec)
		args  []string
	}{
		{"a rig that is not a segment", func(s *sweeprunner.Spec) { s.Rig = "../x" },
			[]string{"--rig", "../x", "--sha", testSHA}},
		{"a short sha", func(s *sweeprunner.Spec) { s.SHA = "abc123" },
			[]string{"--rig", "gastown", "--sha", "abc123"}},
		{"a tier the sweep does not offer", func(s *sweeprunner.Spec) { s.Tiers = []string{"integration", "nope"} },
			[]string{"--rig", "gastown", "--sha", testSHA, "--tiers", "integration,nope"}},
		{"a tier named twice", func(s *sweeprunner.Spec) { s.Tiers = []string{"integration", "integration"} },
			[]string{"--rig", "gastown", "--sha", testSHA, "--tiers", "integration,integration"}},
		{"zero jobs", func(s *sweeprunner.Spec) { s.Jobs = 0 },
			[]string{"--rig", "gastown", "--sha", testSHA, "--jobs", "0"}},
		{"more jobs than a spec renders", func(s *sweeprunner.Spec) { s.Jobs = 17 },
			[]string{"--rig", "gastown", "--sha", testSHA, "--jobs", "17"}},
		{"an output directory that is relative", func(s *sweeprunner.Spec) { s.OutDir = "out" },
			[]string{"--rig", "gastown", "--sha", testSHA, "--out", "out", "--repo", sweeprunner.RepoMount}},
		{"an output directory with a colon", func(s *sweeprunner.Spec) { s.OutDir = "/a:b" },
			[]string{"--rig", "gastown", "--sha", testSHA, "--out", "/a:b", "--repo", sweeprunner.RepoMount}},
		{"a repository that is relative", func(s *sweeprunner.Spec) { s.RepoDir = "repo" },
			[]string{"--rig", "gastown", "--sha", testSHA, "--out", sweeprunner.OutputDir, "--repo", "repo"}},
		{"a repository with a colon", func(s *sweeprunner.Spec) { s.RepoDir = "/a:b" },
			[]string{"--rig", "gastown", "--sha", testSHA, "--out", sweeprunner.OutputDir, "--repo", "/a:b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := valid
			tc.spoil(&bad)
			if err := bad.Validate(); err == nil {
				t.Errorf("sweeprunner.Spec.Validate accepted %+v", bad)
			}
			args := tc.args
			if !slices.Contains(args, "--out") {
				args = append(args, "--out", sweeprunner.OutputDir)
			}
			if !slices.Contains(args, "--repo") {
				args = append(args, "--repo", sweeprunner.RepoMount)
			}
			if _, err := parseArgs(args, nil); err == nil {
				t.Errorf("parseArgs accepted %q", args)
			}
		})
	}
}

// TestRunFailsWhenTheResultCannotBeWritten: a run that cannot leave a result
// says so on stderr and exits non-zero, since the daemon has nothing to read.
func TestRunFailsWhenTheResultCannotBeWritten(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, nil)
	h.deps.WriteResult = func(string, sweeprunner.Result) error { return errors.New("disk full") }
	if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != FailureExit {
		t.Fatalf("exit code = %d, want %d", code, FailureExit)
	}
	if !strings.Contains(h.stderr.String(), "disk full") {
		t.Errorf("stderr = %q, want it to name the write failure", h.stderr.String())
	}
}

// progressAt reads the progress record the runner left in dir.
func progressAt(t *testing.T, dir string) Progress {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, progressFileName))
	if err != nil {
		t.Fatalf("read the progress record: %v", err)
	}
	var p Progress
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("decode the progress record %q: %v", data, err)
	}
	return p
}

// TestRunWritesProgress: the runner writes progress.json before the sweep starts,
// with the first tier running, and again after each summary line on the sweep's
// stdout. A line split across writes is read once, and a final line the sweep ends
// without a newline is read when the sweep returns. A progress write that fails is
// printed to stderr and changes nothing the run reports.
func TestRunWritesProgress(t *testing.T) {
	t.Parallel()

	t.Run("the first tier is running before the sweep starts", func(t *testing.T) {
		t.Parallel()
		var h *harness
		var atStart Progress
		h = newHarness(t, nil, func(_ []string, _ map[string]string, _, _ io.Writer) int {
			atStart = progressAt(t, h.out)
			return 0
		})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration,race", "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if atStart.Rig != "gastown" || atStart.SHA != testSHA {
			t.Errorf("progress names rig %q sha %q, want gastown %s", atStart.Rig, atStart.SHA, testSHA)
		}
		if atStart.Running != tiersweep.TierIntegration || len(atStart.Tiers) != 0 {
			t.Errorf("progress at start = %+v, want integration running and no tier finished", atStart)
		}
	})

	t.Run("each summary line moves the running tier on", func(t *testing.T) {
		t.Parallel()
		var h *harness
		var midLine, afterIntegration Progress
		h = newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			logDir := overrides[tiersweep.EnvLogDir]
			integration, _ := tiersweep.Summary(tiersweep.TierIntegration, logDir, 66, 0, 0, "", 120)
			race, _ := tiersweep.Summary(tiersweep.TierRace, logDir, 3, 0, 0, "", 30)
			// The integration line arrives in two writes; the record moves on only
			// once its newline is written.
			fmt.Fprint(stdout, integration[:20])
			midLine = progressAt(t, h.out)
			fmt.Fprint(stdout, integration[20:]+"\n")
			afterIntegration = progressAt(t, h.out)
			// The race line is the sweep's last output and has no newline.
			fmt.Fprint(stdout, race)
			return 0
		})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration,race", "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
		}
		if midLine.Running != tiersweep.TierIntegration || len(midLine.Tiers) != 0 {
			t.Errorf("progress mid-line = %+v, want integration still running", midLine)
		}
		wantIntegration := []ProgressTier{{Tier: tiersweep.TierIntegration, Verdict: "GREEN", Passed: 66, Secs: 120}}
		if !slices.Equal(afterIntegration.Tiers, wantIntegration) || afterIntegration.Running != tiersweep.TierRace {
			t.Errorf("progress after integration = %+v, want integration finished and race running", afterIntegration)
		}
		final := progressAt(t, h.out)
		wantFinal := append(wantIntegration, ProgressTier{Tier: tiersweep.TierRace, Verdict: "GREEN", Passed: 3, Secs: 30})
		if !slices.Equal(final.Tiers, wantFinal) || final.Running != "" {
			t.Errorf("final progress = %+v, want both tiers finished and nothing running", final)
		}
	})

	t.Run("a failed progress write is printed and leaves the result alone", func(t *testing.T) {
		t.Parallel()
		var h *harness
		h = newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			// A directory where progress.json belongs makes the rename that publishes
			// the next record fail, and the start record has already been written.
			path := filepath.Join(h.out, progressFileName)
			if err := os.Remove(path); err != nil {
				t.Fatalf("remove the start record: %v", err)
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatalf("make the blocking directory: %v", err)
			}
			line, _ := tiersweep.Summary(tiersweep.TierIntegration, overrides[tiersweep.EnvLogDir], 66, 0, 0, "", 120)
			fmt.Fprintln(stdout, line)
			return 0
		})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git"); code != 0 {
			t.Fatalf("exit code = %d, want 0: a progress write never fails the run (stderr %q)", code, h.stderr.String())
		}
		named := 0
		for _, line := range strings.Split(h.stderr.String(), "\n") {
			if strings.Contains(line, "write progress") {
				named++
			}
		}
		if named != 1 {
			t.Errorf("stderr = %q, want one line naming the progress write", h.stderr.String())
		}
		r, err := sweeprunner.Read(h.out, "gastown", testSHA)
		if err != nil {
			t.Fatalf("read the result: %v", err)
		}
		verdicts, err := sweeprunner.ToTierResults(r)
		if err != nil {
			t.Fatalf("convert the result: %v", err)
		}
		if v := verdicts[tiersweep.TierIntegration]; v.Verdict != "GREEN" || v.Passed != 66 {
			t.Errorf("integration = %+v, want GREEN with 66 passed as the sweep printed it", v)
		}
	})
}

// TestRunTakesTheVerdictFromTheSweepExit: the sweep's exit status is the
// verdict and the summary line only supplies its counts. A GREEN line beside a
// non-zero exit is RED, a tier the sweep never reported is RED with the sweep's
// own complaint, and a sweep that produced no exit status at all is a run that
// cannot report a result.
func TestRunTakesTheVerdictFromTheSweepExit(t *testing.T) {
	t.Parallel()

	t.Run("a clean exit keeps the GREEN line", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=7 failed=0 skipped=0 (logs %s) in 1s\n",
				overrides[tiersweep.EnvLogDir])
			return 0
		})
		verdict, summary := runAndRead(t, h, "integration")
		if verdict.Verdict != "GREEN" {
			t.Errorf("integration = %+v, want GREEN", verdict)
		}
		if strings.Contains(summary, "sweep exited") {
			t.Errorf("summary %q names a contradiction the run did not have", summary)
		}
	})

	t.Run("a non-zero exit turns a GREEN line RED", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=7 failed=0 skipped=0 (logs %s) in 1s\n",
				overrides[tiersweep.EnvLogDir])
			return 1
		})
		got := runAndReadOne(t, h, "integration")
		if got.Result.Verdict != "RED" {
			t.Errorf("integration = %+v, want RED from the sweep's exit status", got.Result)
		}
		if !strings.Contains(got.Note, "sweep exited 1") {
			t.Errorf("note %q does not record the exit status beside a GREEN line", got.Note)
		}
		// The counts the sweep printed are still the counts the result holds.
		if got.Result.Passed != 7 {
			t.Errorf("passed = %d, want the printed 7", got.Result.Passed)
		}
	})

	t.Run("a non-zero exit beside one RED tier leaves the GREEN tier GREEN", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=9 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
			fmt.Fprintf(stdout, "tier-sweep: integration RED passed=6 failed=1 skipped=0 failed: pkg/a (logs %s) in 2s\n", overrides[tiersweep.EnvLogDir])
			return 1
		})
		got := runAndReadAll(t, h, "race", "integration")
		if got["race"].Result.Verdict != "GREEN" {
			t.Errorf("race = %+v, want GREEN: the sweep ran it and it passed, the failure is integration's", got["race"].Result)
		}
		if strings.Contains(got["race"].Summary, "sweep exited") {
			t.Errorf("the GREEN tier's summary %q names a contradiction it does not have", got["race"].Summary)
		}
		if got["integration"].Result.Verdict != "RED" || strings.Contains(got["integration"].Summary, "sweep exited") {
			t.Errorf("integration = %+v, summary %q, want the sweep's own RED line unchanged", got["integration"].Result, got["integration"].Summary)
		}
	})

	t.Run("a non-zero exit beside only GREEN lines turns each RED, naming the contradiction", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=9 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=7 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
			return 3
		})
		got := runAndReadAll(t, h, "race", "integration")
		for _, tier := range []string{"race", "integration"} {
			if !strings.Contains(got[tier].Summary, " RED ") || !strings.Contains(got[tier].Note, "sweep exited 3") {
				t.Errorf("%s summary %q / note %q, want RED with the exit named in the note: no tier can be blamed", tier, got[tier].Summary, got[tier].Note)
			}
			if got[tier].Result.Verdict != "RED" {
				t.Errorf("%s = %+v, want RED", tier, got[tier].Result)
			}
		}
	})

	t.Run("a non-zero exit with no line is RED with the sweep's words", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, _ map[string]string, _, stderr io.Writer) int {
			fmt.Fprintln(stderr, "tier-sweep: could not count the integration packages")
			return 1
		})
		verdict, summary := runAndRead(t, h, "integration")
		if verdict.Verdict != "RED" {
			t.Errorf("integration = %+v, want RED", verdict)
		}
		for _, want := range []string{"exit 1", "could not count the integration packages"} {
			if !strings.Contains(summary, want) {
				t.Errorf("summary %q does not hold %q", summary, want)
			}
		}
	})

	t.Run("a sweep that never exited is an error, not a verdict", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func([]string, map[string]string, io.Writer, io.Writer) int {
			return sweepNoExit
		})
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--out", h.out, "--repo", "/repo.git"); code != FailureExit {
			t.Fatalf("exit code = %d, want %d", code, FailureExit)
		}
		if !strings.Contains(h.stderr.String(), "did not exit") {
			t.Errorf("stderr = %q, want it to name the sweep that did not exit", h.stderr.String())
		}
		if h.resultFileExists(t) {
			t.Error("a run whose sweep never exited wrote a result")
		}
	})
}

// runAndRead runs one integration-tier sweep against h and returns its verdict
// and stored summary line.
func runAndRead(t *testing.T, h *harness, tier string) (sweeprunner.TierResult, string) {
	t.Helper()
	if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", tier, "--out", h.out, "--repo", "/repo.git"); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
	}
	r, err := sweeprunner.Read(h.out, "gastown", testSHA)
	if err != nil {
		t.Fatalf("read the result: %v", err)
	}
	verdicts, err := sweeprunner.ToTierResults(r)
	if err != nil {
		t.Fatalf("convert the result: %v", err)
	}
	return verdicts[tier], r.Tiers[0].Summary
}

// tierRead is one tier of a read result: its verdict, the summary line the
// result holds for it, and the note the runner recorded beside it.
type tierRead struct {
	Result  sweeprunner.TierResult
	Summary string
	Note    string
}

// runAndReadAll runs the runner for several tiers and returns each tier's
// verdict and summary line.
func runAndReadAll(t *testing.T, h *harness, tiers ...string) map[string]tierRead {
	t.Helper()
	if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", strings.Join(tiers, ","), "--out", h.out, "--repo", "/repo.git"); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr %q)", code, h.stderr.String())
	}
	r, err := sweeprunner.Read(h.out, "gastown", testSHA)
	if err != nil {
		t.Fatalf("read the result: %v", err)
	}
	verdicts, err := sweeprunner.ToTierResults(r)
	if err != nil {
		t.Fatalf("convert the result: %v", err)
	}
	out := map[string]tierRead{}
	for _, tier := range r.Tiers {
		out[tier.Tier] = tierRead{Result: verdicts[tier.Tier], Summary: tier.Summary, Note: tier.Note}
	}
	return out
}

// runAndReadOne runs one tier's sweep and returns its verdict, summary and note.
func runAndReadOne(t *testing.T, h *harness, tier string) tierRead {
	t.Helper()
	return runAndReadAll(t, h, tier)[tier]
}

// TestRunSanitisesTheSweepOutput: whatever the sweep prints is data a reader is
// shown and the daemon acts on, so the runner strips what a terminal would
// interpret, caps what would cost memory, and takes the log path from its own
// run directory rather than from the line.
func TestRunSanitisesTheSweepOutput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		line        string
		wantVerdict string
		check       func(t *testing.T, logDir, summary, note string)
	}{
		{
			name:        "a terminal escape",
			line:        "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) \x1b[31min 1s\x1b[0m\n",
			wantVerdict: "GREEN",
			check: func(t *testing.T, _, summary, _ string) {
				if strings.Contains(summary, "\x1b") {
					t.Errorf("summary %q holds a terminal escape", summary)
				}
			},
		},
		{
			name:        "a NUL byte",
			line:        "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) in 1s\x00\n",
			wantVerdict: "GREEN",
			check: func(t *testing.T, _, summary, _ string) {
				if strings.ContainsRune(summary, 0) {
					t.Errorf("summary %q holds a NUL byte", summary)
				}
			},
		},
		{
			name:        "a line larger than the cap",
			line:        "tier-sweep: integration RED passed=0 failed=1 skipped=0 failed: " + strings.Repeat("x", 1<<20) + " (logs %s) in 1s\n",
			wantVerdict: "RED",
			check: func(t *testing.T, _, summary, note string) {
				if len(summary) > maxSummaryBytes {
					t.Errorf("summary is %d bytes, want at most %d", len(summary), maxSummaryBytes)
				}
				// A line past the capture cap cannot be kept whole; the note says what was lost.
				if !strings.Contains(note, "output truncated:") {
					t.Errorf("note %q does not record the output the run dropped", note)
				}
			},
		},
		{
			name:        "invalid UTF-8",
			line:        "tier-sweep: integration RED passed=0 failed=1 skipped=0 failed: \xff\xfe (logs %s) in 1s\n",
			wantVerdict: "RED",
			check: func(t *testing.T, _, summary, _ string) {
				if !utf8.ValidString(summary) {
					t.Errorf("summary %q is not valid UTF-8", summary)
				}
			},
		},
		{
			name:        "a log path the sweep chose",
			line:        "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs ../../etc) in 1s\n",
			wantVerdict: "GREEN",
			check: func(t *testing.T, logDir, summary, _ string) {
				if !strings.Contains(summary, "(logs "+logDir+")") {
					t.Errorf("summary %q does not name the run's own log directory %q", summary, logDir)
				}
				if strings.Contains(summary, "../../etc") {
					t.Errorf("summary %q keeps the path the sweep chose", summary)
				}
			},
		},
		{
			name:        "a line that looks like JSON",
			line:        "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 failed: {\"verdict\":\"RED\"} (logs %s) in 1s\n",
			wantVerdict: "GREEN",
			check: func(t *testing.T, logDir, summary, _ string) {
				// The payload stays the text it was, and the path is still the
				// runner's own: nothing in the line is read as a document or a path.
				if !strings.Contains(summary, "(logs "+logDir+")") {
					t.Errorf("summary %q does not name the run's own log directory", summary)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
				fmt.Fprintf(stdout, tc.line, overrides[tiersweep.EnvLogDir])
				return 0
			})
			got := runAndReadOne(t, h, "integration")
			// A line the runner leaves unsafe fails Read, which is the whole
			// point: runAndReadOne would have failed the case already.
			if got.Result.Verdict != tc.wantVerdict {
				t.Errorf("verdict = %q, want the line's own %q beside a clean exit", got.Result.Verdict, tc.wantVerdict)
			}
			tc.check(t, filepath.Join(h.out, "logs"), got.Summary, got.Note)
		})
	}
}

// TestRunKeepsTheEndOfTheSweepOutput: the verdicts and the sweep's own complaint
// come last, so the runner keeps the end of each stream — a verdict printed
// after megabytes of progress is still read, and a reason is quoted from the
// sweep's last words — and says in the result what it had to drop.
func TestRunKeepsTheEndOfTheSweepOutput(t *testing.T) {
	t.Parallel()

	t.Run("a verdict after more than the cap is still found", func(t *testing.T) {
		t.Parallel()
		progress := "go: downloading example.com/x v1.2.3 (100%)\n"
		noise := strings.Repeat(progress, 3*maxCaptureBytes/len(progress)+1)
		var printed int
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			line := fmt.Sprintf("tier-sweep: integration GREEN passed=7 failed=0 skipped=0 (logs %s) in 1s\n",
				overrides[tiersweep.EnvLogDir])
			io.WriteString(stdout, noise)
			io.WriteString(stdout, line)
			printed = len(noise) + len(line)
			return 0
		})
		got := runAndReadOne(t, h, "integration")
		if got.Result.Verdict != "GREEN" {
			t.Errorf("integration = %+v, want the GREEN line printed after %d bytes of progress", got.Result, len(noise))
		}
		want := fmt.Sprintf("output truncated: %d bytes dropped from the head", printed-maxCaptureBytes)
		if !strings.Contains(got.Note, want) {
			t.Errorf("note %q does not hold %q", got.Note, want)
		}
	})

	t.Run("output under the cap is kept whole", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintln(stdout, "tier-sweep: integration: 66 packages")
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=66 failed=0 skipped=0 (logs %s) in 2m0s\n",
				overrides[tiersweep.EnvLogDir])
			return 0
		})
		verdict, summary := runAndRead(t, h, "integration")
		if verdict.Verdict != "GREEN" || verdict.Passed != 66 {
			t.Errorf("integration = %+v, want GREEN with the printed 66", verdict)
		}
		if strings.Contains(summary, "output truncated:") {
			t.Errorf("summary %q reports dropped output the run kept whole", summary)
		}
	})

	t.Run("stderr over the cap keeps its last lines", func(t *testing.T) {
		t.Parallel()
		progress := "internal/daemon: package still building\n"
		noise := strings.Repeat(progress, maxStderrCapture/len(progress)+1)
		const complaint = "tier-sweep: could not count the integration packages\n"
		var printed int
		h := newHarness(t, nil, func(_ []string, _ map[string]string, _, stderr io.Writer) int {
			io.WriteString(stderr, noise)
			io.WriteString(stderr, complaint)
			printed = len(noise) + len(complaint)
			return 1
		})
		got := runAndReadOne(t, h, "integration")
		if got.Result.Verdict != "RED" {
			t.Errorf("integration = %+v, want RED", got.Result)
		}
		if !strings.Contains(got.Summary, "could not count the integration packages") {
			t.Errorf("summary %q does not quote the sweep's last line", got.Summary)
		}
		want := fmt.Sprintf("output truncated: %d bytes dropped from the head", printed-maxStderrCapture)
		if !strings.Contains(got.Note, want) {
			t.Errorf("note %q does not hold %q", got.Note, want)
		}
	})
}

// noteRun runs a sweep printing beyond the capture cap, then lines with %s filled in.
func noteRun(t *testing.T, lines []string, code int, tiers ...string) (map[string]tierRead, int) {
	t.Helper()
	var printed int
	h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
		progress := "go: downloading example.com/x v1.2.3 (100%)\n"
		noise := strings.Repeat(progress, 3*maxCaptureBytes/len(progress)+1)
		io.WriteString(stdout, noise)
		printed = len(noise)
		for _, line := range lines {
			line = fmt.Sprintf(line, overrides[tiersweep.EnvLogDir])
			io.WriteString(stdout, line)
			printed += len(line)
		}
		return code
	})
	return runAndReadAll(t, h, tiers...), printed
}

// TestSweepRunNote: a run's notes — the bytes it dropped and the exit status that
// contradicts a GREEN line — are not failed units. They live in Tier.Note, never
// in the summary line whose failed: group the daemon splits on spaces.
func TestSweepRunNote(t *testing.T) {
	t.Parallel()
	const dropped = "output truncated: %d bytes dropped from the head"

	t.Run("a truncated run keeps the note off every summary and the byte count in every note", func(t *testing.T) {
		t.Parallel()
		const pkg = "./internal/race"
		got, printed := noteRun(t, []string{"tier-sweep: integration RED passed=12 failed=1 skipped=0 failed: " + pkg + " (logs %s) in 3m2s\n"}, 0, "race", "integration")
		want := fmt.Sprintf(dropped, printed-maxCaptureBytes)
		for _, tier := range []string{"race", "integration"} {
			if got[tier].Note != want {
				t.Errorf("%s note = %q, want %q", tier, got[tier].Note, want)
			}
		}
		g := got["integration"]
		if strings.Contains(g.Summary, "output truncated") || !strings.Contains(g.Summary, "failed: "+pkg+" (logs ") {
			t.Errorf("summary %q, want the failing package with no note", g.Summary)
		}
		if len(g.Result.FailedNames) != 1 || g.Result.FailedNames[0] != pkg {
			t.Errorf("failed names = %q, want exactly %q", g.Result.FailedNames, pkg)
		}
	})

	t.Run("a non-zero exit beside only GREEN lines puts the contradiction in the note", func(t *testing.T) {
		t.Parallel()
		const pkg = "./pkg/a"
		got, printed := noteRun(t, []string{"tier-sweep: integration GREEN passed=7 failed=0 skipped=0 failed: " + pkg + " (logs %s) in 1s\n"}, 1, "integration")
		g := got["integration"]
		// Both notes arrive on this tier, so they must be joined with "; ".
		want := fmt.Sprintf(dropped, printed-maxCaptureBytes) + "; sweep exited 1 beside a GREEN summary line"
		if g.Result.Verdict != "RED" || g.Note != want {
			t.Errorf("integration = %+v, note %q, want RED with note %q", g.Result, g.Note, want)
		}
		if strings.Contains(g.Summary, "output truncated") || strings.Contains(g.Summary, "sweep exited") {
			t.Errorf("summary %q carries a note, want both only in the note", g.Summary)
		}
		if len(g.Result.FailedNames) != 1 || g.Result.FailedNames[0] != pkg {
			t.Errorf("failed names = %q, want the printed %q and none added", g.Result.FailedNames, pkg)
		}
	})
}

// TestSweepRunCarriesTheRaceTrialLine: the race tier's integration-tagged trial
// prints its result on stderr, where the tail can drop it; the runner reads it
// line by line and joins it into the race tier's note only.
func TestSweepRunCarriesTheRaceTrialLine(t *testing.T) {
	t.Parallel()
	const (
		trial       = "tier-sweep: race: integration-tagged trial: 45s, peak memory 104857600 bytes, passed=5 failed=0"
		failedTrial = "tier-sweep: race: integration-tagged trial: 12s, peak memory 4096 bytes, passed=7 failed=2 failed: ./internal/cmd~tagged ./pkg/b~tagged"
		noiseLine   = "internal/daemon: package still building\n"
	)
	noise := strings.Repeat(noiseLine, maxStderrCapture/len(noiseLine)+2)
	// runCase runs a fake sweep written by write and returns the read tiers and log dir.
	runCase := func(t *testing.T, tiers []string, write func(stdout, stderr io.Writer, logDir string)) (map[string]tierRead, string) {
		t.Helper()
		h := newHarness(t, nil, func(_ []string, o map[string]string, stdout, stderr io.Writer) int {
			write(stdout, stderr, o[tiersweep.EnvLogDir])
			return 0
		})
		return runAndReadAll(t, h, tiers...), filepath.Join(h.out, "logs")
	}
	bothGreen := func(stdout, stderr io.Writer, logDir string) {
		fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=2 failed=0 skipped=0 (logs %s) in 1s\n", logDir)
		fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs %s) in 2s\n", logDir)
	}
	t.Run("a trial line past the stderr cap reaches only the race note", func(t *testing.T) {
		t.Parallel()
		got, _ := runCase(t, []string{"integration", "race"}, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, stderr, logDir)
			fmt.Fprintln(stderr, trial)
			io.WriteString(stderr, noise)
		})
		if !strings.Contains(got["race"].Note, trial) || strings.Contains(got["integration"].Note, trial) {
			t.Errorf("notes race=%q integration=%q, want the trial line only in race", got["race"].Note, got["integration"].Note)
		}
	})
	t.Run("no trial line leaves every note as it was", func(t *testing.T) {
		t.Parallel()
		got, _ := runCase(t, []string{"integration", "race"}, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, stderr, logDir)
			io.WriteString(stderr, noise)
		})
		want := fmt.Sprintf("output truncated: %d bytes dropped from the head", len(noise)-maxStderrCapture)
		if got["integration"].Note != want || got["race"].Note != want {
			t.Errorf("notes integration=%q race=%q, want %q", got["integration"].Note, got["race"].Note, want)
		}
	})
	t.Run("a failed trial names its packages beside a GREEN summary", func(t *testing.T) {
		t.Parallel()
		got, logDir := runCase(t, []string{"race"}, func(stdout, stderr io.Writer, logDir string) {
			fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=9 failed=0 skipped=0 (logs %s) in 30s\n", logDir)
			fmt.Fprintln(stderr, failedTrial)
		})
		g := got["race"]
		wantSummary := fmt.Sprintf("tier-sweep: race GREEN passed=9 failed=0 skipped=0 (logs %s) in 30s", logDir)
		if g.Result.Verdict != "GREEN" || g.Summary != wantSummary {
			t.Errorf("race = %+v, summary %q, want GREEN with summary %q", g.Result, g.Summary, wantSummary)
		}
		if !strings.Contains(g.Note, "./internal/cmd~tagged") || !strings.Contains(g.Note, "./pkg/b~tagged") {
			t.Errorf("race note %q does not name both failed trial packages", g.Note)
		}
	})
	t.Run("an unterminated trial line is flushed", func(t *testing.T) {
		t.Parallel()
		got, _ := runCase(t, []string{"race"}, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, stderr, logDir)
			io.WriteString(stderr, trial)
		})
		if !strings.Contains(got["race"].Note, trial) {
			t.Errorf("race note %q does not hold the unterminated trial line %q", got["race"].Note, trial)
		}
	})
}

// TestSweepRunCarriesSkipReport: the skip report lines on stderr reach the note
// of the tier they name, read as they arrive and capped to fit the note.
func TestSweepRunCarriesSkipReport(t *testing.T) {
	t.Parallel()
	fixtureA := []string{
		"tier-sweep: integration-docker: 0 test(s) skipped in all",
		`tier-sweep: integration: skipped "tmux not installed": 2 test(s): ./a CaseOne, ./b CaseTwo`,
		"tier-sweep: integration: 3 more skip reason(s) not listed",
		`tier-sweep: race: skipped "a \"quoted\": reason": 1 test(s): ./c CaseThree`,
	}
	bothGreen := func(stdout io.Writer, logDir string) {
		fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=2 failed=0 skipped=0 (logs %s) in 1s\n", logDir)
		fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs %s) in 2s\n", logDir)
	}
	runSkip := func(t *testing.T, write func(stdout, stderr io.Writer, logDir string)) map[string]tierRead {
		t.Helper()
		h := newHarness(t, nil, func(_ []string, o map[string]string, stdout, stderr io.Writer) int {
			write(stdout, stderr, o[tiersweep.EnvLogDir])
			return 0
		})
		return runAndReadAll(t, h, "integration", "race")
	}
	t.Run("fixture A reaches each tier's note and the verdicts stay GREEN", func(t *testing.T) {
		t.Parallel()
		got := runSkip(t, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, logDir)
			for _, line := range fixtureA {
				fmt.Fprintln(stderr, line)
			}
		})
		wantIntegration := `docker: 0 test(s) skipped in all; skipped "tmux not installed": 2 test(s); 3 more skip reason(s) not listed`
		wantRace := `skipped "a \"quoted\": reason": 1 test(s)`
		if got["integration"].Note != wantIntegration || got["race"].Note != wantRace {
			t.Errorf("notes integration=%q race=%q, want %q and %q", got["integration"].Note, got["race"].Note, wantIntegration, wantRace)
		}
		for _, tier := range []string{"integration", "race"} {
			if got[tier].Result.Verdict != "GREEN" {
				t.Errorf("%s = %+v, want GREEN", tier, got[tier].Result)
			}
		}
	})
	t.Run("a skip line before the stderr cap still reaches its tier", func(t *testing.T) {
		t.Parallel()
		noiseLine := "internal/daemon: package still building\n"
		noise := strings.Repeat(noiseLine, maxStderrCapture/len(noiseLine)+2)
		got := runSkip(t, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, logDir)
			fmt.Fprintln(stderr, fixtureA[2])
			io.WriteString(stderr, noise)
		})
		const want = "3 more skip reason(s) not listed"
		if !strings.Contains(got["integration"].Note, want) || strings.Contains(got["race"].Note, want) {
			t.Errorf("notes integration=%q race=%q, want %q only in integration", got["integration"].Note, got["race"].Note, want)
		}
	})
	t.Run("a per-package line and near misses leave both notes empty", func(t *testing.T) {
		t.Parallel()
		got := runSkip(t, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, logDir)
			fmt.Fprintln(stderr, "tier-sweep: integration ./a: 1 test(s) skipped: CaseA")
			fmt.Fprintln(stderr, "tier-sweep: integration: skipped tmux: 2 test(s): ./a CaseOne")
			fmt.Fprintln(stderr, "  tier-sweep: race: 0 test(s) skipped in all")
		})
		if got["integration"].Note != "" || got["race"].Note != "" {
			t.Errorf("notes integration=%q race=%q, want both empty", got["integration"].Note, got["race"].Note)
		}
	})
	t.Run("a reason of 118 bytes is kept whole and one of 119 is cut", func(t *testing.T) {
		t.Parallel()
		got := runSkip(t, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, logDir)
			fmt.Fprintf(stderr, "tier-sweep: race: skipped \"%s\": 1 test(s): ./p CaseA\n", strings.Repeat("x", 118))
			fmt.Fprintf(stderr, "tier-sweep: integration: skipped \"%s\": 1 test(s): ./q CaseB\n", strings.Repeat("x", 119))
		})
		wantRace := `skipped "` + strings.Repeat("x", 118) + `": 1 test(s)`
		wantIntegration := `skipped "` + strings.Repeat("x", 115) + `..."` + `: 1 test(s)`
		if got["race"].Note != wantRace || got["integration"].Note != wantIntegration {
			t.Errorf("notes race=%q integration=%q, want %q and %q", got["race"].Note, got["integration"].Note, wantRace, wantIntegration)
		}
	})
	t.Run("race reasons are kept up to 40 and counted past that", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{40, 41} {
			got := runSkip(t, func(stdout, stderr io.Writer, logDir string) {
				bothGreen(stdout, logDir)
				for i := 0; i < n; i++ {
					fmt.Fprintf(stderr, "tier-sweep: race: skipped \"r%02d\": 1 test(s): ./p CaseX\n", i)
				}
			})
			var parts []string
			for i := 0; i < 40; i++ {
				parts = append(parts, fmt.Sprintf(`skipped "r%02d": 1 test(s)`, i))
			}
			want := strings.Join(parts, "; ")
			if n > 40 {
				want += "; and 1 more"
			}
			if got["race"].Note != want {
				t.Errorf("%d reasons: race note = %q, want %q", n, got["race"].Note, want)
			}
		}
	})
	t.Run("40 reasons of 100 bytes keep the 16th and not the 17th", func(t *testing.T) {
		t.Parallel()
		got := runSkip(t, func(stdout, stderr io.Writer, logDir string) {
			bothGreen(stdout, logDir)
			for i := 0; i < 40; i++ {
				fmt.Fprintf(stderr, "tier-sweep: race: skipped \"%03d%s\": 1 test(s): ./p CaseX\n", i, strings.Repeat("x", 97))
			}
		})
		var parts []string
		for i := 0; i < 16; i++ {
			parts = append(parts, fmt.Sprintf(`skipped "%03d%s": 1 test(s)`, i, strings.Repeat("x", 97)))
		}
		if want := strings.Join(parts, "; ") + "; and 24 more"; got["race"].Note != want {
			t.Errorf("race note = %q, want %q", got["race"].Note, want)
		}
	})
}

// TestSweepRunCarriesSweepWarnings: warning lines on stderr reach the first
// requested tier's note, so a green sweep that ran degraded says so in its result.
func TestSweepRunCarriesSweepWarnings(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, stderrText string) map[string]tierRead {
		t.Helper()
		h := newHarness(t, nil, func(_ []string, o map[string]string, stdout, stderr io.Writer) int {
			logDir := o[tiersweep.EnvLogDir]
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=2 failed=0 skipped=0 (logs %s) in 1s\n", logDir)
			fmt.Fprintf(stdout, "tier-sweep: race GREEN passed=3 failed=0 skipped=0 (logs %s) in 2s\n", logDir)
			io.WriteString(stderr, stderrText)
			return 0
		})
		return runAndReadAll(t, h, "integration", "race")
	}
	t.Run("fixture B reaches the integration note, leaves race empty and keeps both GREEN", func(t *testing.T) {
		t.Parallel()
		const fixtureB = "tier-sweep: build gt: go build ./cmd/gt exited 1; its output is in /x/build.log; TIER_SWEEP_GT_BIN is unset for the tests\n" +
			"tier-sweep: integration ./a ...\ntier-sweep: pruned /x/old\ntier-sweep: race: trial: list test files: boom\n"
		const want = "warnings: build gt: go build ./cmd/gt exited 1; its output is in /x/build.log; TIER_SWEEP_GT_BIN is unset for the tests; race: trial: list test files: boom"
		got := run(t, fixtureB)
		if got["integration"].Note != want || got["race"].Note != "" {
			t.Errorf("notes integration=%q race=%q, want %q and empty", got["integration"].Note, got["race"].Note, want)
		}
		for _, tier := range []string{"integration", "race"} {
			if got[tier].Result.Verdict != "GREEN" {
				t.Errorf("%s = %+v, want GREEN", tier, got[tier].Result)
			}
		}
	})
	t.Run("every warning alternative reaches the note and progress lines stay out", func(t *testing.T) {
		t.Parallel()
		for _, line := range []string{
			"build gt: missing", "resume: off", "prune old logs: boom", "remove /x: boom",
			"timings: unreadable", "log directory cleanup skipped: busy", "race: engine events: boom",
			"integration: shard plan: boom", "race: trial: list test files: boom", "race: read result: boom",
			"race: ./a: unknown line junk", "race: integration-tagged trial: read stamp failed",
			"race: integration-tagged trial: parse stamp failed", "race: integration-tagged trial: write stamp failed",
		} {
			got := run(t, "tier-sweep: "+line+"\n")
			if want := "warnings: " + line; got["integration"].Note != want || got["race"].Note != "" {
				t.Errorf("warning %q: notes integration=%q race=%q, want %q and empty", line, got["integration"].Note, got["race"].Note, want)
			}
		}
		for _, line := range []string{
			"tier-sweep: integration ./a ...", "tier-sweep: pruned /x/old",
			"tier-sweep: race: integration-tagged trial: not due, last run 10m ago",
		} {
			got := run(t, line+"\n")
			if got["integration"].Note != "" || got["race"].Note != "" {
				t.Errorf("progress line %q: notes integration=%q race=%q, want both empty", line, got["integration"].Note, got["race"].Note)
			}
		}
	})
	t.Run("a warning before the stderr cap still reaches the note", func(t *testing.T) {
		t.Parallel()
		noiseLine := "internal/daemon: package still building\n"
		got := run(t, "tier-sweep: resume: off\n"+strings.Repeat(noiseLine, maxStderrCapture/len(noiseLine)+2))
		if !strings.HasSuffix(got["integration"].Note, "; warnings: resume: off") {
			t.Errorf("integration note = %q, want the warning after the dropped-output note", got["integration"].Note)
		}
	})
	t.Run("30 warnings keep the 20th and a 1000-byte line is cut to 300", func(t *testing.T) {
		t.Parallel()
		var b strings.Builder
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(&b, "tier-sweep: resume: off %02d\n", i)
		}
		if got := run(t, b.String()); !strings.Contains(got["integration"].Note, "resume: off 20") || strings.Contains(got["integration"].Note, "resume: off 21") {
			t.Errorf("30 warnings: integration note = %q, want the 20th and not the 21st", got["integration"].Note)
		}
		got := run(t, "tier-sweep: resume: "+strings.Repeat("x", 1000)+"\n")
		if want := "warnings: resume: " + strings.Repeat("x", 292); got["integration"].Note != want {
			t.Errorf("1000-byte line: integration note = %q, want %q", got["integration"].Note, want)
		}
	})
}

// TestRunnerTurnsTheContainerTriggerOff: the runner container holds no town, so
// the container-package trigger cannot keep its state there: every record fails
// and no skip is ever found, so each container package runs and the run prints a
// failed record. TIER_SWEEP_TRIGGER=0 asks the sweep for every container package
// without that call.
func TestRunnerTurnsTheContainerTriggerOff(t *testing.T) {
	t.Parallel()

	t.Run("the Go sweep runs with the trigger off", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
			return 0
		})
		h.deps.TreeHas = func(_ string, rel string) (bool, error) { return rel == goSweepDir, nil }
		runAndRead(t, h, "integration")
		if got := h.overrides[tiersweep.EnvTrigger]; got != "0" {
			t.Errorf("sweep %s = %q, want 0: the runner container has no town to keep the trigger's state in", tiersweep.EnvTrigger, got)
		}
	})
}

// TestRunChoosesTheSweepTheTreeShips: the runner runs a tree's Go sweep in
// process. A tree without it is RED with the reason, and no sweep runs.
func TestRunChoosesTheSweepTheTreeShips(t *testing.T) {
	t.Parallel()

	t.Run("a tree with cmd/tier-sweep runs the Go sweep in process", func(t *testing.T) {
		t.Parallel()
		var asked []string
		h := newHarness(t, nil, func(_ []string, overrides map[string]string, stdout, _ io.Writer) int {
			fmt.Fprintf(stdout, "tier-sweep: integration GREEN passed=1 failed=0 skipped=0 (logs %s) in 1s\n", overrides[tiersweep.EnvLogDir])
			return 0
		})
		h.deps.TreeHas = func(_ string, rel string) (bool, error) {
			asked = append(asked, rel)
			return rel == goSweepDir, nil
		}
		verdict, summary := runAndRead(t, h, "integration")
		if verdict.Verdict != "GREEN" {
			t.Errorf("integration = %+v (%q), want the in-process sweep's GREEN", verdict, summary)
		}
		if !equal(asked, []string{goSweepDir}) {
			t.Errorf("the tree check asked for %q, want only %q: the Go command decides first", asked, goSweepDir)
		}
	})

	t.Run("a tree with only scripts/tier-sweep.sh is RED with the reason and runs no sweep", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func([]string, map[string]string, io.Writer, io.Writer) int {
			t.Error("a sweep ran in a tree that ships no cmd/tier-sweep")
			return sweepNoExit
		})
		var asked []string
		h.deps.TreeHas = func(_ string, rel string) (bool, error) {
			asked = append(asked, rel)
			return rel == "scripts/tier-sweep.sh", nil
		}
		got := runAndReadAll(t, h, "integration", "race")
		for _, tier := range []string{"integration", "race"} {
			if got[tier].Result.Verdict != "RED" {
				t.Errorf("%s = %+v, want RED: scripts/tier-sweep.sh is not a sweep", tier, got[tier].Result)
			}
			if !strings.Contains(got[tier].Summary, noSweepReason) {
				t.Errorf("%s summary %q does not name the reason %q", tier, got[tier].Summary, noSweepReason)
			}
		}
		if !equal(asked, []string{goSweepDir}) {
			t.Errorf("the tree check asked for %q, want only %q", asked, goSweepDir)
		}
	})

	t.Run("a tree with no sweep command is RED with the reason", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func([]string, map[string]string, io.Writer, io.Writer) int {
			t.Error("the Go sweep ran in a tree with no sweep command")
			return sweepNoExit
		})
		h.deps.TreeHas = func(string, string) (bool, error) { return false, nil }
		got := runAndReadAll(t, h, "integration", "race")
		for _, tier := range []string{"integration", "race"} {
			if got[tier].Result.Verdict != "RED" {
				t.Errorf("%s = %+v, want RED: nothing ran", tier, got[tier].Result)
			}
			if !strings.Contains(got[tier].Summary, noSweepReason) {
				t.Errorf("%s summary %q does not name the reason %q", tier, got[tier].Summary, noSweepReason)
			}
		}
	})

	t.Run("a tree the run cannot read is RED with the error", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, func([]string, map[string]string, io.Writer, io.Writer) int {
			t.Error("a sweep ran in a tree the run could not read")
			return sweepNoExit
		})
		h.deps.TreeHas = func(_ string, rel string) (bool, error) {
			if rel == goSweepDir {
				return false, errors.New("input/output error")
			}
			return false, nil
		}
		verdict, summary := runAndRead(t, h, "integration")
		if verdict.Verdict != "RED" {
			t.Errorf("integration = %+v, want RED for a tree it cannot read", verdict)
		}
		if !strings.Contains(summary, "input/output error") {
			t.Errorf("summary %q does not hold the read error", summary)
		}
	})

	t.Run("a tree check that is not wired is RED", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, nil, nil)
		h.deps.TreeHas = nil
		verdict, summary := runAndRead(t, h, "integration")
		if verdict.Verdict != "RED" {
			t.Errorf("integration = %+v, want RED", verdict)
		}
		if !strings.Contains(summary, "not wired") {
			t.Errorf("summary %q does not name the tree check that is not wired", summary)
		}
	})
}

// TestTreeHasReportsWhatTheTreeShips: the production tree check answers from the
// work tree's own filesystem: a path that is there is true, a path that is not
// is false, a path reached through a symbolic link is an error since the tree
// does not ship it itself, and a tree it cannot read is an error rather than a
// missing path.
func TestTreeHasReportsWhatTheTreeShips(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, goSweepDir), 0o755); err != nil {
		t.Fatalf("make the fixture: %v", err)
	}
	// A regular file where the work tree should be: every path inside it reads
	// ENOTDIR, which is a tree the check cannot read, not one without the sweep.
	notATree := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notATree, nil, 0o644); err != nil {
		t.Fatalf("make the fixture: %v", err)
	}
	// A tree whose scripts/tier-sweep.sh is a link to a file outside it: the clone
	// is content the run did not write, and following the link would reach a file
	// the tree does not hold.
	linkedScript := t.TempDir()
	outside := filepath.Join(t.TempDir(), "elsewhere.sh")
	if err := os.WriteFile(outside, nil, 0o644); err != nil {
		t.Fatalf("make the fixture: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(linkedScript, "scripts"), 0o755); err != nil {
		t.Fatalf("make the fixture: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(linkedScript, "scripts/tier-sweep.sh")); err != nil {
		t.Fatalf("make the fixture: %v", err)
	}
	// A tree whose directory on the way to the command is a link.
	linkedDir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(linkedDir, "cmd")); err != nil {
		t.Fatalf("make the fixture: %v", err)
	}
	cases := []struct {
		name    string
		root    string
		rel     string
		want    bool
		wantErr bool
	}{
		{"a path the tree ships", work, goSweepDir, true, false},
		{"a path the tree does not ship", work, "scripts/tier-sweep.sh", false, false},
		{"a tree that cannot be read", notATree, goSweepDir, false, true},
		{"a path that is a link", linkedScript, "scripts/tier-sweep.sh", false, true},
		{"a path under a linked directory", linkedDir, goSweepDir, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := treeHas(tc.root, tc.rel)
			if (err != nil) != tc.wantErr {
				t.Fatalf("treeHas(%q, %q) error = %v, want error %v", tc.root, tc.rel, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("treeHas(%q, %q) = %v, want %v", tc.root, tc.rel, got, tc.want)
			}
		})
	}
}

// equal reports whether two string slices hold the same entries in order.
func equal(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestCloneAcceptsAFullSHA256ObjectName: a 64-digit lower-case hex name is a full
// object name git prints, so it passes the check and reaches the fetch, checkout and update-ref.
func TestCloneAcceptsAFullSHA256ObjectName(t *testing.T) {
	t.Parallel()
	sha256 := strings.Repeat("ab", 32)
	var calls [][]string
	run := func(_ string, args ...string) (int, string) {
		calls = append(calls, args)
		return 0, ""
	}
	if err := cloneWith(run, "/repo.git", sha256, "/work"); err != nil {
		t.Fatalf("cloneWith of a SHA-256 name: %v", err)
	}
	if len(calls) != 4 {
		t.Fatalf("git ran %d times, want 4 (clone, fetch, checkout, update-ref): %q", len(calls), calls)
	}
	if got, want := strings.Join(calls[2], " "), "checkout --detach "+sha256; got != want {
		t.Errorf("checkout ran %q, want %q", got, want)
	}
	if got, want := strings.Join(calls[3], " "), "update-ref refs/remotes/origin/main "+sha256; got != want {
		t.Errorf("update-ref ran %q, want %q", got, want)
	}
}

// TestCloneTrustsOnlyTheGivenRepositoryOnTheUploadPackProcess: the exception for a
// mount owned by another user is on the upload-pack command, for exactly the path
// the runner was handed and never a wildcard, and a path with a quote or a space
// cannot end the quoting. The fetch starts the same upload-pack process, so it carries
// the same exception. A clone or fetch with no upload-pack exception, or a widened one,
// turns this red.
func TestCloneTrustsOnlyTheGivenRepositoryOnTheUploadPackProcess(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, repo, want string }{
		{"plain", "/repo.git", `git -c safe.directory='/repo.git' upload-pack`},
		{"with space", "/my repo.git", `git -c safe.directory='/my repo.git' upload-pack`},
		{"with quote", "'; touch x; '", `git -c safe.directory=''\''; touch x; '\''' upload-pack`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var cloneArgs, fetchArgs []string
			run := func(_ string, args ...string) (int, string) {
				switch args[0] {
				case "clone":
					cloneArgs = args
				case "fetch":
					fetchArgs = args
				}
				return 0, ""
			}
			if err := cloneWith(run, tc.repo, testSHA, "/work"); err != nil {
				t.Fatalf("cloneWith: %v", err)
			}
			for _, step := range []struct {
				name string
				args []string
			}{{"clone", cloneArgs}, {"fetch", fetchArgs}} {
				i := slices.Index(step.args, "--upload-pack")
				if i < 0 || i+1 >= len(step.args) || step.args[i+1] != tc.want {
					t.Fatalf("%s args %q: --upload-pack value is not %q", step.name, step.args, tc.want)
				}
				if strings.Contains(strings.Join(step.args, " "), "safe.directory=*") || strings.Contains(strings.Join(step.args, " "), "safe.directory='*'") {
					t.Errorf("%s args %q trust every repository", step.name, step.args)
				}
			}
		})
	}
}

// TestRunRemovesAStaleResultBeforeItStarts: an output directory a launch reuses
// can hold an earlier attempt's whole result.json. The run removes it before the
// clone, so a run that dies before writing its own is never read as that
// attempt's verdict.
func TestRunRemovesAStaleResultBeforeItStarts(t *testing.T) {
	t.Parallel()
	stale := sweeprunner.Result{
		Rig: "gastown", SHA: testSHA,
		Started:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Finished: time.Date(2026, 1, 1, 0, 5, 0, 0, time.UTC),
		Runner:   sweeprunner.Runner{Backend: runnerBackend, Image: runnerImage, CPUs: 1},
		Tiers:    []sweeprunner.Tier{{Tier: tiersweep.TierIntegration, Summary: "tier-sweep: integration GREEN passed=9 failed=0 skipped=0"}},
	}
	// staleHarness is a run that starts with stale in its output directory, and
	// whose RemoveAll really removes the result file while sparing the harness's
	// work directory.
	staleHarness := func(t *testing.T, clone func(string, string, string) error, sweep func([]string, map[string]string, io.Writer, io.Writer) int) *harness {
		t.Helper()
		var h *harness
		h = newHarness(t, func(repo, sha, work string) error {
			if _, err := os.Stat(filepath.Join(h.out, sweeprunner.ResultFileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the earlier attempt's result is still there when the clone starts (stat: %v)", err)
			}
			return clone(repo, sha, work)
		}, sweep)
		h.deps.RemoveAll = func(path string) error {
			if path == filepath.Join(h.out, sweeprunner.ResultFileName) {
				return os.RemoveAll(path)
			}
			return nil
		}
		if err := sweeprunner.Write(h.out, stale); err != nil {
			t.Fatalf("writing the earlier attempt's result: %v", err)
		}
		return h
	}

	t.Run("a failed clone writes the run's own RED result over the stale one", func(t *testing.T) {
		t.Parallel()
		h := staleHarness(t, func(string, string, string) error {
			return errors.New("fatal: could not read from remote repository")
		}, nil)
		if got, _ := runAndRead(t, h, tiersweep.TierIntegration); got.Verdict != "RED" || got.Passed != 0 {
			t.Errorf("integration = %+v, want the run's own RED, not the earlier attempt's GREEN", got)
		}
	})

	t.Run("a run that cannot report a result leaves none behind", func(t *testing.T) {
		t.Parallel()
		h := staleHarness(t,
			func(string, string, string) error { return nil },
			func([]string, map[string]string, io.Writer, io.Writer) int { return sweepNoExit })
		if code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git"); code != FailureExit {
			t.Fatalf("exit code = %d, want %d (stderr %q)", code, FailureExit, h.stderr.String())
		}
		if h.resultFileExists(t) {
			t.Fatal("a run that could not report a result left the earlier attempt's result.json in place")
		}
	})
}

// TestRunEndsLoudWhenTheStaleResultCannotBeRemoved: a result.json the run cannot
// remove must not be left beside one it writes, so the run ends with
// FailureExit, one line naming the path and the error, before the clone, and
// writes no result.
func TestRunEndsLoudWhenTheStaleResultCannotBeRemoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil, nil)
	removalErr := errors.New("read-only file system")
	resultPath := filepath.Join(h.out, sweeprunner.ResultFileName)
	h.deps.RemoveAll = func(path string) error {
		if path == resultPath {
			return removalErr
		}
		return nil
	}
	writes := 0
	h.deps.WriteResult = func(dir string, r sweeprunner.Result) error {
		writes++
		return sweeprunner.Write(dir, r)
	}
	code := h.run("--rig", "gastown", "--sha", testSHA, "--tiers", "integration", "--out", h.out, "--repo", "/repo.git")
	if code != FailureExit {
		t.Fatalf("exit code = %d, want %d (stderr %q)", code, FailureExit, h.stderr.String())
	}
	if h.cloneAt != nil {
		t.Errorf("the clone ran with %q after a removal that failed, want no clone", h.cloneAt)
	}
	if h.sweepAt != nil {
		t.Errorf("the sweep ran with %q after a removal that failed, want no sweep", h.sweepAt)
	}
	if writes != 0 {
		t.Errorf("WriteResult ran %d times, want none", writes)
	}
	if h.resultFileExists(t) {
		t.Error("the run wrote a result after the removal failed")
	}
	stderr := h.stderr.String()
	if !strings.Contains(stderr, resultPath) {
		t.Errorf("stderr = %q, want it to name %s", stderr, resultPath)
	}
	if !strings.Contains(stderr, removalErr.Error()) {
		t.Errorf("stderr = %q, want it to name the error %q", stderr, removalErr)
	}
	if lines := strings.Count(stderr, "\n"); lines != 1 {
		t.Errorf("stderr holds %d lines, want one: %q", lines, stderr)
	}
}
