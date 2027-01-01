package tiersweep

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// raceSweep is a Sweep over fake for one race run, logging into a fresh
// temporary directory, over a repository with tests in ./a and ./b. The clock
// stands still, so every elapsed time reads 0s.
func raceSweep(t *testing.T, fake *fakeTier) *Sweep {
	t.Helper()
	at := time.Date(2026, time.October, 30, 0, 0, 0, 0, time.UTC)
	return &Sweep{
		Opts:   Options{Timeout: "7m", LogDir: t.TempDir()},
		Exec:   fake.exec,
		Src:    raceRepo([]string{"a/a_test.go", "b/b_test.go"}, nil),
		Stderr: io.Discard,
		Now:    func() time.Time { return at },
	}
}

func TestRaceCommandLine(t *testing.T) {
	t.Parallel()
	fake := &fakeTier{}
	s := raceSweep(t, fake)
	s.raceTier(raceRuns)
	want := []string{
		"gt", "slot", "run", "--", "env", "GT_TEST_DOCKER=1",
		"go", "test", "-count=1", "-timeout", "7m", "-json",
		"-race", "-tags", "integration",
		"-run", "^TestCommandTreeWalkIsReadOnlyUnderParallelTests$",
		"./internal/cmd",
	}
	if len(fake.calls) != 1 {
		t.Fatalf("race ran %d commands, want 1: %v", len(fake.calls), fake.calls)
	}
	if got := fake.calls[0]; got.dir != "." || !reflect.DeepEqual(got.argv, want) {
		t.Errorf("race ran in %q as %q, want in \".\" as %q", got.dir, got.argv, want)
	}
}

func TestRaceRunsInTheSweepEnvironment(t *testing.T) {
	t.Parallel()
	fake := &fakeTier{}
	s := raceSweep(t, fake)
	s.Environ = []string{"PATH=/usr/bin"}
	s.Opts.Tested = "abc123"
	s.raceTier(raceRuns)
	want := []string{"PATH=/usr/bin", "TIER_SWEEP_TESTED=abc123", "TIER_SWEEP_SKIP="}
	if len(fake.calls) != 1 {
		t.Fatalf("race ran %d commands, want 1: %v", len(fake.calls), fake.calls)
	}
	if got := fake.calls[0].env; !reflect.DeepEqual(got, want) {
		t.Errorf("race ran with env %q, want %q", got, want)
	}
}

func TestRaceSummary(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		code int
		// want is the summary line; %s is the log directory the sweep writes.
		want string
		red  bool
	}{
		{
			name: "pass",
			code: 0,
			want: "tier-sweep: race GREEN passed=1 failed=0 skipped=0 (logs %s) in 0s",
		},
		{
			name: "fail",
			code: 1,
			want: "tier-sweep: race RED passed=0 failed=1 skipped=0 failed: ./internal/cmd~integration-walk (logs %s) in 0s",
			red:  true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTier{codes: map[string]int{". ./internal/cmd": c.code}}
			s := raceSweep(t, fake)
			line, red := s.raceTier(raceRuns)
			want := fmt.Sprintf(c.want, s.Opts.LogDir)
			if line != want || red != c.red {
				t.Errorf("raceTier(raceRuns) = %q, %v; want %q, %v", line, red, want, c.red)
			}
		})
	}
}

func TestRaceTierRunsEveryEntryAndSumsTheirCounts(t *testing.T) {
	t.Parallel()
	runs := []raceRun{
		{pkgs: []string{"./one"}, args: []string{"-race", "-run", "One"}},
		{pkgs: []string{"./two"}, args: []string{"-race", "-run", "Two"}},
	}
	head := []string{"gt", "slot", "run", "--", "env", "GT_TEST_DOCKER=1",
		"go", "test", "-count=1", "-timeout", "7m", "-json"}
	want := [][]string{
		append(append(append([]string{}, head...), runs[0].args...), "./one"),
		append(append(append([]string{}, head...), runs[1].args...), "./two"),
	}
	fake := &fakeTier{}
	s := raceSweep(t, fake)
	line, red := s.raceTier(runs)
	if w := fmt.Sprintf("tier-sweep: race GREEN passed=2 failed=0 skipped=0 (logs %s) in 0s", s.Opts.LogDir); line != w || red {
		t.Errorf("raceTier() = %q, %v; want %q, false", line, red, w)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("race ran %d commands, want 2", len(fake.calls))
	}
	for i := range want {
		if got := fake.calls[i].argv; !reflect.DeepEqual(got, want[i]) {
			t.Errorf("race call %d ran %q, want %q", i, got, want[i])
		}
	}
	fake = &fakeTier{codes: map[string]int{". ./two": 1}}
	s = raceSweep(t, fake)
	line, red = s.raceTier(runs)
	if w := fmt.Sprintf("tier-sweep: race RED passed=1 failed=1 skipped=0 failed: ./two (logs %s) in 0s", s.Opts.LogDir); line != w || !red {
		t.Errorf("raceTier() = %q, %v; want %q, true", line, red, w)
	}
	// A RED in the first entry is not masked by a later pass.
	fake = &fakeTier{codes: map[string]int{". ./one": 1}}
	s = raceSweep(t, fake)
	line, red = s.raceTier(runs)
	if w := fmt.Sprintf("tier-sweep: race RED passed=1 failed=1 skipped=0 failed: ./one (logs %s) in 0s", s.Opts.LogDir); line != w || !red {
		t.Errorf("raceTier() = %q, %v; want %q, true", line, red, w)
	}
}

// TestRaceTierRunsEveryPackageOfOneEntry: an entry that names several packages
// runs each with the entry's args and label, so a package after the first is
// run, counted and named rather than silently dropped.
func TestRaceTierRunsEveryPackageOfOneEntry(t *testing.T) {
	t.Parallel()
	entry := raceRun{pkgs: []string{"./one", "./two"}, args: []string{"-race", "-run", "Shared"}, label: "shared"}
	fake := &fakeTier{codes: map[string]int{". ./two": 1}}
	s := raceSweep(t, fake)
	line, red := s.raceTier([]raceRun{entry})
	want := fmt.Sprintf("tier-sweep: race RED passed=1 failed=1 skipped=0 failed: ./two~shared (logs %s) in 0s", s.Opts.LogDir)
	if line != want || !red {
		t.Errorf("raceTier(%v) = %q, %v; want %q, true", []raceRun{entry}, line, red, want)
	}
	if got, want := fake.testRuns(), []string{". ./one", ". ./two"}; !slices.Equal(got, want) {
		t.Errorf("raceTier(%v) ran %q, want %q", []raceRun{entry}, got, want)
	}
	head := []string{"gt", "slot", "run", "--", "env", "GT_TEST_DOCKER=1", "go", "test", "-count=1", "-timeout", "7m", "-json"}
	for _, pkg := range entry.pkgs {
		want := append(append(append([]string{}, head...), entry.args...), pkg)
		if got := goTestCall(t, fake, ".", pkg); !reflect.DeepEqual(got, want) {
			t.Errorf("race ran %s as %q, want %q", pkg, got, want)
		}
	}
}

// TestRaceTierKeepsTwoEntriesOnOnePackageApart: a labeled entry keeps its own
// log file and resume key from another entry on the same package, an empty
// label keeps the name it has today, and a bad label is refused before any run.
func TestRaceTierKeepsTwoEntriesOnOnePackageApart(t *testing.T) {
	t.Parallel()
	first := raceRun{pkgs: []string{"./a"}, args: []string{"-run", "First"}, label: "first"}
	plain := raceRun{pkgs: []string{"./a"}, args: []string{"-run", "Plain"}}
	// ran lists each go test's -run value, read from the flag, not argv's layout.
	ran := func(fake *fakeTier) (got []string) {
		for _, c := range fake.calls {
			for i := 0; i+1 < len(c.argv); i++ {
				if c.argv[i] == "-run" {
					got = append(got, c.argv[i+1])
				}
			}
		}
		return got
	}
	// Either order: neither entry inherits the other's label, and each writes
	// the log its own name gives it.
	for _, runs := range [][]raceRun{{first, plain}, {plain, first}} {
		fake := &fakeTier{}
		s := raceSweep(t, fake)
		s.raceTier(runs)
		entries, err := os.ReadDir(s.Opts.LogDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 || entries[0].Name() != LogName(TierRace, "./a") || entries[1].Name() != LogName(TierRace, "./a~first") {
			t.Errorf("raceTier(%v) logs = %v, want one per entry", runs, entries)
		}
	}
	path := filepath.Join(t.TempDir(), "resume.jsonl")
	seedResume(t, path, "shaA", "", TierRace, "./a~first")
	fake := &fakeTier{}
	s := raceSweep(t, fake)
	s.Resume = &Resume{Path: path, Key: primeKey("shaA"), ReadFile: os.ReadFile, AppendFile: appendToFile}
	s.raceTier([]raceRun{first, plain})
	if got := ran(fake); !slices.Equal(got, []string{"Plain"}) {
		t.Errorf("with a record for the labeled entry raceTier ran %q, want only the plain entry", got)
	}
	fake = &fakeTier{}
	s = raceSweep(t, fake)
	s.Opts.SkipList = "race:./a~first"
	want := fmt.Sprintf("tier-sweep: race GREEN passed=1 failed=0 skipped=1 (logs %s) in 0s", s.Opts.LogDir)
	if line, red := s.raceTier([]raceRun{first, plain}); line != want || red || !slices.Equal(ran(fake), []string{"Plain"}) {
		t.Errorf("skipping the labeled entry = %q, %v, ran %q; want %q, false, [Plain]", line, red, ran(fake), want)
	}
	fake = &fakeTier{codes: map[string]int{". ./a": 1}}
	s = raceSweep(t, fake)
	line, red := s.raceTier([]raceRun{plain})
	want = fmt.Sprintf("tier-sweep: race RED passed=0 failed=1 skipped=0 failed: ./a (logs %s) in 0s", s.Opts.LogDir)
	if line != want || !red {
		t.Errorf("raceTier with no label = %q, %v; want %q, true", line, red, want)
	}
	var stderr bytes.Buffer
	fake = &fakeTier{}
	s = raceSweep(t, fake)
	s.Stderr = &stderr
	line, red = s.raceTier([]raceRun{{pkgs: []string{"./a"}, args: []string{"-run", "Bad"}, label: "a b"}})
	want = fmt.Sprintf(`tier-sweep: race RED passed=0 failed=0 skipped=0 (logs %s) in 0s`, s.Opts.LogDir)
	if line != want || !red || len(fake.calls) != 0 {
		t.Errorf("raceTier with a space in the label = %q, %v, ran %v; want %q, true, no command", line, red, fake.calls, want)
	}
	if got, want := stderr.String(), `tier-sweep: race: label "a b" is not [A-Za-z0-9._-]+`+"\n"; got != want {
		t.Errorf("raceTier with a space in the label wrote stderr %q, want %q", got, want)
	}
}

// TestRaceTierRefusesTwoEntriesWithOnePackageAndLabel: two entries that would
// share one name, log file and resume key are refused before any run, naming
// the pair, while entries that differ in package or label still run. An entry
// naming no package is refused before any run too, naming its label.
func TestRaceTierRefusesTwoEntriesWithOnePackageAndLabel(t *testing.T) {
	t.Parallel()
	labeled := raceRun{pkgs: []string{"./one"}, args: []string{"-run", "One"}, label: "x"}
	plain := raceRun{pkgs: []string{"./one"}, args: []string{"-run", "One"}}
	other := plain
	other.label = "y"
	green := "tier-sweep: race GREEN passed=2 failed=0 skipped=0 (logs %s) in 0s"
	cases := []struct {
		name string
		runs []raceRun
		// want is the summary line; %s is the log directory the sweep writes.
		want string
		red  bool
		ran  int
		// stderr is the one refusal line a RED table writes, if any.
		stderr string
	}{
		{"same package and label", []raceRun{labeled, labeled}, "tier-sweep: race RED passed=0 failed=0 skipped=0 (logs %s) in 0s", true, 0, "tier-sweep: race: ./one~x is listed twice\n"},
		{"same package different labels", []raceRun{labeled, other}, green, false, 2, ""},
		{"same package one label empty", []raceRun{labeled, plain}, green, false, 2, ""},
		{"no package", []raceRun{{pkgs: nil, args: []string{"-run", "One"}, label: "empty"}}, "tier-sweep: race RED passed=0 failed=0 skipped=0 (logs %s) in 0s", true, 0, "tier-sweep: race: entry \"empty\" has no package\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			fake := &fakeTier{}
			s := raceSweep(t, fake)
			s.Stderr = &stderr
			line, red := s.raceTier(c.runs)
			want := fmt.Sprintf(c.want, s.Opts.LogDir)
			if line != want || red != c.red {
				t.Errorf("raceTier(%v) = %q, %v; want %q, %v", c.runs, line, red, want, c.red)
			}
			if len(fake.calls) != c.ran {
				t.Errorf("raceTier(%v) ran %d commands, want %d", c.runs, len(fake.calls), c.ran)
			}
			if c.stderr != "" {
				if got := stderr.String(); got != c.stderr {
					t.Errorf("raceTier(%v) wrote stderr %q, want %q", c.runs, got, c.stderr)
				}
			}
		})
	}
}

// TestRaceTierRunsEveryListedPackageUnderRace: Race() runs raceRuns' entries
// and then every listed test package under -race, so a racy test in any package
// turns the tier RED. A listing that cannot be read is RED and runs nothing,
// not even raceRuns' own entries.
func TestRaceTierRunsEveryListedPackageUnderRace(t *testing.T) {
	t.Parallel()
	t.Run("every listed package runs under -race and a failure names it", func(t *testing.T) {
		t.Parallel()
		fake := &fakeTier{codes: map[string]int{". ./b": 1}}
		s := raceSweep(t, fake)
		line, red := s.Race()
		want := fmt.Sprintf("tier-sweep: race RED passed=2 failed=1 skipped=0 failed: ./b~all-packages (logs %s) in 0s", s.Opts.LogDir)
		if line != want || !red {
			t.Errorf("Race() = %q, %v; want %q, true", line, red, want)
		}
		if got, want := fake.testRuns(), []string{". ./internal/cmd", ". ./a", ". ./b"}; !slices.Equal(got, want) {
			t.Fatalf("Race() ran %q, want %q", got, want)
		}
		for _, pkg := range []string{"./a", "./b"} {
			want := []string{"gt", "slot", "run", "--", "env", "GT_TEST_DOCKER=1", "go", "test", "-count=1", "-timeout", "7m", "-json", "-race", pkg}
			if got := goTestCall(t, fake, ".", pkg); !reflect.DeepEqual(got, want) {
				t.Errorf("Race() ran %s as %q, want %q", pkg, got, want)
			}
		}
	})
	t.Run("an unreadable list is RED and runs nothing", func(t *testing.T) {
		t.Parallel()
		repo := baseRepo()
		repo.listErr[". *_test.go"] = errors.New("git listing: boom")
		fake := &fakeTier{}
		s := raceSweep(t, fake)
		var stderr strings.Builder
		s.Src, s.Stderr = repo, &stderr
		line, red := s.Race()
		want := fmt.Sprintf("tier-sweep: race RED passed=0 failed=0 skipped=0 (logs %s) in 0s", s.Opts.LogDir)
		if line != want || !red {
			t.Errorf("Race() = %q, %v; want %q, true", line, red, want)
		}
		if got, want := stderr.String(), "tier-sweep: race: list test files: git listing: boom\n"; got != want {
			t.Errorf("stderr = %q, want %q", got, want)
		}
		if len(fake.calls) != 0 {
			t.Errorf("Race() ran %v on an unreadable list, want no command", fake.calls)
		}
	})
}

// raceRepo is a fake repository with the race tier's test listing and nested
// module listing.
func raceRepo(testFiles, goMods []string) *fakeRepo {
	repo := baseRepo()
	repo.lists[". *_test.go"] = testFiles
	repo.lists[". */go.mod"] = goMods
	return repo
}

// TestRacePackageList covers the race tier's root-module package list: every
// package RacePackages finds, in its order, less raceExcluded, with the nested
// modules returned beside it. A listing that cannot be read is an error, while
// no test file is an empty list.
//
//testpolicy:allow parallel — swaps the package-level raceExcluded that racePackageList reads, so no parallel test may run beside it
func TestRacePackageList(t *testing.T) {
	t.Run("the production exclusion list drops nothing", func(t *testing.T) {
		got, _, err := racePackageList(&Sweep{Src: raceRepo([]string{"alpha/a_test.go", "beta/b_test.go"}, nil)})
		if err != nil {
			t.Fatalf("racePackageList() error = %v, want nil", err)
		}
		if want := []string{"./alpha", "./beta"}; !slices.Equal(got, want) {
			t.Errorf("racePackageList() = %q, want %q: a test race is a defect to fix, not a skip", got, want)
		}
	})
	t.Run("two tracked test dirs give both packages", func(t *testing.T) {
		got, _, err := racePackageList(&Sweep{Src: raceRepo([]string{"zeta/z_test.go", "pkg.go", "alpha/a_test.go"}, nil)})
		if err != nil {
			t.Fatalf("racePackageList() error = %v, want nil", err)
		}
		if want := []string{"./alpha", "./zeta"}; !slices.Equal(got, want) {
			t.Errorf("racePackageList() = %q, want %q", got, want)
		}
	})
	t.Run("a test in a nested module is left out", func(t *testing.T) {
		got, _, err := racePackageList(&Sweep{Src: raceRepo([]string{"alpha/a_test.go", "tracker/y_test.go"}, []string{"tracker/go.mod"})})
		if err != nil {
			t.Fatalf("racePackageList() error = %v, want nil", err)
		}
		if want := []string{"./alpha"}; !slices.Equal(got, want) {
			t.Errorf("racePackageList() = %q, want %q: a nested module's test is not the root tier's", got, want)
		}
	})
	t.Run("an unreadable module listing is an error", func(t *testing.T) {
		repo := baseRepo()
		repo.listErr[". */go.mod"] = errors.New("git listing: boom")
		_, _, err := racePackageList(&Sweep{Src: repo})
		if err == nil || !strings.Contains(err.Error(), "list nested modules") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("racePackageList() error = %v, want it to name the read and its cause", err)
		}
	})
	t.Run("an unreadable test listing is an error", func(t *testing.T) {
		repo := baseRepo()
		repo.listErr[". *_test.go"] = errors.New("git listing: boom")
		_, _, err := racePackageList(&Sweep{Src: repo})
		if err == nil || !strings.Contains(err.Error(), "list test files") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("racePackageList() error = %v, want it to name the read and its cause", err)
		}
	})
	t.Run("no test file is an empty list", func(t *testing.T) {
		got, _, err := racePackageList(&Sweep{Src: baseRepo()})
		if err != nil {
			t.Fatalf("racePackageList() error = %v, want nil", err)
		}
		if len(got) != 0 {
			t.Errorf("racePackageList() = %q, want no packages", got)
		}
	})
	t.Run("an excluded name is dropped", func(t *testing.T) {
		repo := raceRepo([]string{"alpha/a_test.go", "beta/b_test.go"}, nil)
		//testpolicy:allow no-global-swap — the exclusion list is the input under test
		raceExcluded = []string{"./beta"}
		t.Cleanup(func() {
			//testpolicy:allow no-global-swap — restores the exclusion list for later tests
			raceExcluded = nil
		})
		got, _, err := racePackageList(&Sweep{Src: repo})
		if err != nil {
			t.Fatalf("racePackageList() error = %v, want nil", err)
		}
		if want := []string{"./alpha"}; !slices.Equal(got, want) {
			t.Errorf("racePackageList() = %q, want %q", got, want)
		}
	})
}

// TestRaceTierRunsNestedModulesInTheirDirectory: Race() runs each nested
// module's test packages in the module's own directory with packages relative
// to it, so ./tracker/store is not run as a root package and a race there
// turns the sweep RED; a module with no test file adds no command.
func TestRaceTierRunsNestedModulesInTheirDirectory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		goMods []string
		files  []string
		// want is each go test call, as "dir pkg", in order.
		want []string
	}{
		{"a nested module's test runs in its own directory", []string{"tracker/go.mod"},
			[]string{"a/a_test.go", "tracker/store/x_test.go"}, []string{". ./internal/cmd", ". ./a", "tracker ./store"}},
		{"a module with no test file adds no command", []string{"empty/go.mod", "tracker/go.mod"},
			[]string{"a/a_test.go"}, []string{". ./internal/cmd", ". ./a"}},
		{"a deeper module's test runs only in its own directory", []string{"tracker/go.mod", "tracker/sub/go.mod"},
			[]string{"a/a_test.go", "tracker/store/x_test.go", "tracker/sub/x/y_test.go"},
			[]string{". ./internal/cmd", ". ./a", "tracker ./store", "tracker/sub ./x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTier{}
			s := raceSweep(t, fake)
			s.Src = raceRepo(c.files, c.goMods)
			if line, red := s.Race(); red {
				t.Fatalf("Race() = %q, RED; want GREEN", line)
			}
			if got := fake.testRuns(); !slices.Equal(got, c.want) {
				t.Errorf("Race() ran %q, want %q", got, c.want)
			}
		})
	}
}

// TestRaceModulePackages covers one nested module's test directories: relative
// to the module (./store for tracker/store), with the module root as ./ and
// testdata, vendor, other modules' files and a nested module's left out.
func TestRaceModulePackages(t *testing.T) {
	t.Parallel()
	// A go.mod in tracker and tracker/sub; a test file in tracker, tracker/sub, tracker/sub/x and tracker/subway.
	nested := []string{"tracker/go.mod", "tracker/sub/go.mod", "tracker/x_test.go",
		"tracker/sub/y_test.go", "tracker/sub/x/z_test.go", "tracker/subway/w_test.go"}
	cases := []struct {
		name   string
		files  []string
		module string
		want   []string
	}{
		{"root and subdirectory", []string{"tracker/go.mod", "tracker/x_test.go", "tracker/store/x_test.go"}, "tracker", []string{"./", "./store"}},
		{"another module's file is left out", []string{"tracker/go.mod", "tracker/x_test.go", "plugins/p_test.go"}, "tracker", []string{"./"}},
		{"testdata and vendor are left out", []string{"tracker/go.mod", "tracker/x_test.go", "tracker/testdata/t_test.go", "tracker/vendor/v/v_test.go"}, "tracker", []string{"./"}},
		{"a non-test file is left out", []string{"tracker/go.mod", "tracker/x.go"}, "tracker", nil},
		{"a deeper module's directories are left out", nested, "tracker", []string{"./", "./subway"}},
		{"a deeper module lists its own directories", nested, "tracker/sub", []string{"./", "./x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := RaceModulePackages(c.files, c.module); !slices.Equal(got, c.want) {
				t.Errorf("RaceModulePackages(%q, %q) = %q, want %q", c.files, c.module, got, c.want)
			}
		})
	}
}

// TestRaceRunsWithPackages covers the race tier's table with the all-packages
// entry: raceRuns' own entries unchanged, then one entry running every package
// racePackageList lists under -race. A listing that cannot be read is returned
// as the error, never as a table quietly missing that entry.
func TestRaceRunsWithPackages(t *testing.T) {
	t.Parallel()
	t.Run("the all-packages entry follows the existing entries", func(t *testing.T) {
		t.Parallel()
		repo := raceRepo([]string{"alpha/a_test.go", "zeta/z_test.go"}, nil)
		before := slices.Clone(raceRuns)
		got, err := raceRunsWithPackages(&Sweep{Src: repo})
		if err != nil {
			t.Fatalf("raceRunsWithPackages() error = %v, want nil", err)
		}
		want := append(slices.Clone(before), raceRun{
			pkgs:  []string{"./alpha", "./zeta"},
			args:  []string{"-race"},
			label: "all-packages",
		})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("raceRunsWithPackages() = %v, want %v", got, want)
		}
		if !reflect.DeepEqual(raceRuns, before) {
			t.Errorf("raceRuns = %v after the call, want it unchanged at %v: a caller must not see the entry appear twice", raceRuns, before)
		}
	})
	t.Run("an unreadable list is an error", func(t *testing.T) {
		t.Parallel()
		repo := baseRepo()
		repo.listErr[". *_test.go"] = errors.New("git listing: boom")
		got, err := raceRunsWithPackages(&Sweep{Src: repo})
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("raceRunsWithPackages() error = %v, want the listing's cause", err)
		}
		if got != nil {
			t.Errorf("raceRunsWithPackages() = %v on error, want nil so no run starts", got)
		}
	})
}

// TestRaceNoEntryPooled: every race entry, all-packages included, runs its
// serial.txt packages alone; pooled, the compile of ./internal/cmd was killed
// for memory.
func TestRaceNoEntryPooled(t *testing.T) {
	t.Parallel()
	runs, err := raceRunsWithPackages(&Sweep{Src: raceRepo([]string{"alpha/a_test.go"}, nil)})
	if err != nil {
		t.Fatalf("raceRunsWithPackages() error = %v, want nil", err)
	}
	if len(runs) < 2 || runs[len(runs)-1].label != "all-packages" {
		t.Fatalf("race entries = %v, want the fixed entries and all-packages last", runs)
	}
	for _, run := range runs {
		if run.pooled {
			t.Errorf("entry %q is pooled: its serial.txt packages must run alone, or the compiler is killed for memory", run.label)
		}
	}
}

// TestRaceEntryPooled: a pooled entry starts its serial.txt package beside the
// others at 3 jobs, and the entry after it runs its serial package alone.
func TestRaceEntryPooled(t *testing.T) {
	t.Parallel()
	const pooledSerial, afterSerial = "./internal/tmux", "./internal/cmd"
	if !serialPackage(pooledSerial) || !serialPackage(afterSerial) {
		t.Fatalf("%s or %s is not on serial.txt", pooledSerial, afterSerial)
	}
	pkgs := []string{"./a", pooledSerial, "./b", afterSerial, "./c", "./d", "./e"}
	gates := newGates(pkgs)
	t.Cleanup(gates.releaseAll)
	fake := &poolGo{jobs: 3, t: t, hold: gates.channel, started: make(chan string, len(pkgs))}
	s := raceSweep(t, &fakeTier{})
	s.Exec, s.Opts.Jobs = fake.exec, 3
	done := make(chan struct{}, 1)
	go func() {
		s.raceTier([]raceRun{
			{pkgs: pkgs[:3], args: []string{"-race"}, pooled: true},
			{pkgs: pkgs[3:], args: []string{"-race"}},
		})
		done <- struct{}{}
	}()
	// Held with nothing released, the first entry starts all three only if it pools its serial package.
	for i := 0; i < 3; i++ {
		waitOrFail(t, fake.started, "a package of the pooled entry to start beside the held ones")
	}
	for _, pkg := range pkgs[:3] {
		gates.release(pkg)
	}
	// The second entry lists its serial package first, so an inherited Pooled starts it among its first three.
	second := []string{waitOrFail(t, fake.started, "a package of the second entry to start"), waitOrFail(t, fake.started, "a package of the second entry to start"), waitOrFail(t, fake.started, "a package of the second entry to start")}
	gates.releaseAll()
	waitOrFail(t, done, "the tier to count its packages")
	if slices.Contains(second, afterSerial) {
		t.Errorf("the entry after a pooled one started its serial package beside the pool: %q", second)
	}
}

// trialRepo is a fake repository whose race-trial.txt read the case controls.
type trialRepo struct {
	*fakeRepo
	trial string
	err   error
}

func (r trialRepo) ReadFile(name string) ([]byte, error) {
	switch {
	case name != "internal/tiersweep/race-trial.txt":
		return r.fakeRepo.ReadFile(name)
	case r.err != nil:
		return nil, r.err
	case r.trial == "":
		return nil, fs.ErrNotExist
	}
	return []byte(r.trial), nil
}

// TestRaceTrial covers the integration-tagged race trial: on runs one
// report-only entry last and writes its line; off, missing or unreadable runs
// today's table, a failing trial changes no verdict.
func TestRaceTrial(t *testing.T) {
	t.Parallel()
	const on = "# trial\nintegration-tagged\n"
	today := []string{". ./internal/cmd", ". ./r"}
	cases := []struct {
		name    string
		trial   string
		err     error
		docker  string
		codes   map[string]int
		skip    string
		want    []string
		line    string
		errText string
		summary string
		extra   bool
	}{
		{"on", on, nil, "", nil, "", append(slices.Clone(today), ". ./r"), "tier-sweep: race: integration-tagged trial: 0s, peak memory 0 bytes, passed=1 failed=0\n", "", "passed=2 failed=0 skipped=0", true},
		{"trial failure is report only", on, nil, "", map[string]int{". ./r": 1}, "race:./r~all-packages", []string{". ./internal/cmd", ". ./r"}, "tier-sweep: race: integration-tagged trial: 0s, peak memory 0 bytes, passed=0 failed=1 failed: ./r~tagged\n", "", "passed=1 failed=0 skipped=1", true},
		{"docker package excluded", on, nil, "r\n", nil, "", today, "tier-sweep: race: integration-tagged trial: 0s, peak memory 0 bytes, passed=0 failed=0\n", "", "passed=2 failed=0 skipped=0", false},
		{"missing", "", nil, "", nil, "", today, "", "", "passed=2 failed=0 skipped=0", false},
		{"comments only", "# off\n", nil, "", nil, "", today, "", "", "passed=2 failed=0 skipped=0", false},
		{"malformed", "bogus\n", nil, "", nil, "", today, "", `unknown line "bogus"`, "passed=2 failed=0 skipped=0", false},
		{"read fails", "", errors.New("boom"), "", nil, "", today, "", "boom", "passed=2 failed=0 skipped=0", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			fake := &fakeTier{codes: c.codes}
			s := raceSweep(t, fake)
			repo := s.Src.(*fakeRepo)
			oneTagged(repo)
			if c.docker != "" {
				repo.files[dockerList] = c.docker
			}
			s.Opts.SkipList = c.skip
			s.Src, s.Stderr = trialRepo{repo, c.trial, c.err}, &stderr
			line, red := s.Race()
			want := fmt.Sprintf("tier-sweep: race GREEN %s (logs %s) in 0s", c.summary, s.Opts.LogDir)
			if line != want || red {
				t.Errorf("Race() = %q, %v; want %q, false", line, red, want)
			}
			if got := fake.testRuns(); !slices.Equal(got, c.want) {
				t.Errorf("ran %q, want %q", got, c.want)
			}
			out := stderr.String()
			if c.line == "" {
				if strings.Contains(out, "integration-tagged trial:") {
					t.Errorf("stderr = %q, want no trial line", out)
				}
			} else {
				if !strings.Contains(out, c.line) {
					t.Errorf("stderr = %q, want %q", out, c.line)
				}
				if c.extra {
					want := []string{"gt", "slot", "run", "--", "env", "GT_TEST_DOCKER=1", "go", "test", "-count=1", "-timeout", "7m", "-json", "-race", "-tags", "integration", "./r"}
					last := fake.calls[len(fake.calls)-1]
					if !reflect.DeepEqual(last.argv, want) || !reflect.DeepEqual(last.env, fake.calls[0].env) {
						t.Errorf("last command = %q with env equal to the first race command = %v, want %q", last.argv, reflect.DeepEqual(last.env, fake.calls[0].env), want)
					}
				}
			}
			if c.errText != "" && (strings.Count(out, "race-trial.txt") != 1 || !strings.Contains(out, c.errText)) {
				t.Errorf("stderr = %q, want one line naming race-trial.txt and %q", out, c.errText)
			}
			if c.codes != nil {
				off := &fakeTier{codes: c.codes}
				o := raceSweep(t, off)
				oneTagged(o.Src.(*fakeRepo))
				o.Opts.SkipList = c.skip
				o.Src = trialRepo{o.Src.(*fakeRepo), "# off\n", nil}
				l, r := o.Race()
				if strings.ReplaceAll(l, o.Opts.LogDir, s.Opts.LogDir) != line || r != red {
					t.Errorf("failing trial = %q, %v; trial off = %q, %v; want the same", line, red, l, r)
				}
			}
		})
	}
	t.Run("peak memory is the largest package reading", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		fake := &fakeTier{}
		s := raceSweep(t, fake)
		repo := s.Src.(*fakeRepo)
		repo.lists[". *_test.go"] = []string{"p/p_test.go", "q/q_test.go"}
		repo.files["p/p_test.go"], repo.files["q/q_test.go"] = taggedTest, taggedTest
		s.Src, s.Stderr = trialRepo{repo, on, nil}, &stderr
		var mu sync.Mutex
		reads := []int64{10, 20, 30, 400, 500}
		s.Peak = func() func() (int64, error) {
			mu.Lock()
			v := reads[0]
			reads = reads[1:]
			mu.Unlock()
			return func() (int64, error) { return v, nil }
		}
		if _, red := s.Race(); red {
			t.Fatalf("Race() RED with a passing trial")
		}
		if !strings.Contains(stderr.String(), "peak memory 500 bytes") {
			t.Errorf("stderr = %q, want peak memory 500 bytes", stderr.String())
		}
	})
}

// TestRaceTrialStamp covers the daily trial stamp, its faults, and an empty stamp.
func TestRaceTrialStamp(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 31, 12, 0, 0, 0, time.UTC)
	today := []string{". ./internal/cmd", ". ./r"}
	trial := append(slices.Clone(today), ". ./r")
	seed := func(t *testing.T, now time.Time, ts string) (*Sweep, *fakeTier, *bytes.Buffer) {
		var stderr bytes.Buffer
		fake := &fakeTier{}
		s := raceSweep(t, fake)
		repo := s.Src.(*fakeRepo)
		oneTagged(repo)
		s.Src, s.Stderr, s.TrialStamp, s.Now = trialRepo{repo, "integration-tagged\n", nil}, &stderr, ts, func() time.Time { return now }
		return s, fake, &stderr
	}
	check := func(t *testing.T, s *Sweep, line string, red bool, fake *fakeTier, want []string) {
		if w := fmt.Sprintf("tier-sweep: race GREEN passed=2 failed=0 skipped=0 (logs %s) in 0s", s.Opts.LogDir); line != w || red {
			t.Errorf("Race() = %q, %v; want %q, false", line, red, w)
		}
		if got := fake.testRuns(); !slices.Equal(got, want) {
			t.Errorf("ran %q, want %q", got, want)
		}
	}
	stamp := filepath.Join(t.TempDir(), "last")
	for i, c := range []struct {
		now    time.Time
		want   []string
		stamp  string
		notDue bool
	}{
		{at, trial, at.Format(time.RFC3339), false},
		{at.Add(time.Hour), today, at.Format(time.RFC3339), true},
		{at.Add(24 * time.Hour), trial, at.Add(24 * time.Hour).Format(time.RFC3339), false},
	} {
		s, fake, out := seed(t, c.now, stamp)
		line, red := s.Race()
		check(t, s, line, red, fake, c.want)
		if data, err := os.ReadFile(stamp); err != nil || string(data) != c.stamp {
			t.Errorf("step %d stamp = %q, %v; want %q", i, data, err, c.stamp)
		}
		if c.notDue != strings.Contains(out.String(), "tier-sweep: race: integration-tagged trial: not due, last run "+at.Format(time.RFC3339)+"\n") {
			t.Errorf("step %d stderr = %q, notDue = %v", i, out.String(), c.notDue)
		}
	}
	for _, c := range []struct {
		name, want string
		read       func(string) ([]byte, error)
		write      func(string, []byte, fs.FileMode) error
	}{
		{"unreadable", "read stamp", func(string) ([]byte, error) { return nil, errors.New("boom") }, nil},
		{"unparsable", "parse stamp", func(string) ([]byte, error) { return []byte("bogus"), nil }, nil},
		{"write fails", "write stamp", nil, func(string, []byte, fs.FileMode) error { return errors.New("boom") }},
	} {
		s, fake, out := seed(t, at, filepath.Join(t.TempDir(), "last"))
		s.ReadHostFile, s.WriteHostFile = c.read, c.write
		line, red := s.Race()
		check(t, s, line, red, fake, trial)
		if got := strings.Count(out.String(), c.want); got != 1 {
			t.Errorf("%s: stderr = %q, want one %q line", c.name, out.String(), c.want)
		}
	}
	s, fake, _ := seed(t, at, "")
	s.ReadHostFile = func(string) ([]byte, error) { t.Error("read a stamp with TrialStamp empty"); return nil, nil }
	s.WriteHostFile = func(string, []byte, fs.FileMode) error { t.Error("wrote a stamp with TrialStamp empty"); return nil }
	line, red := s.Race()
	check(t, s, line, red, fake, trial)
}

// TestRaceTrialStampBesideTimings: Run keeps the trial stamp beside
// TIER_SWEEP_TIMINGS, and a run naming no timings file touches no stamp.
func TestRaceTrialStampBesideTimings(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 31, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		set  bool
	}{{"timings set", true}, {"timings unset", false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repo := baseRepo()
			oneTagged(repo)
			repo.files[raceTrialFile] = "integration-tagged\n"
			timings := ""
			if c.set {
				timings = filepath.Join(t.TempDir(), TimingsName)
			}
			env := map[string]string{EnvLogDir: t.TempDir(), EnvTimings: timings}
			var errw bytes.Buffer
			var reads, writes []string
			code := Run([]string{TierRace}, io.Discard, &errw, Deps{
				CgoEnv: testCgoEnv, Src: repo, Exec: (&fakeTier{head: "abc123"}).exec,
				Now: func() time.Time { return at },
				Host: Host{
					Env:      func(name string) string { return env[name] },
					MkdirAll: os.MkdirAll,
					WriteFile: func(name string, data []byte, perm fs.FileMode) error {
						writes = append(writes, name)
						return os.WriteFile(name, data, perm)
					},
					ReadFile: func(name string) ([]byte, error) {
						reads = append(reads, name)
						return os.ReadFile(name)
					},
					Rename: os.Rename, AppendFile: appendToFile,
				},
			})
			if code != 0 || !strings.Contains(errw.String(), "integration-tagged trial:") {
				t.Fatalf("exit %d, stderr %q, want 0 and the trial line", code, errw.String())
			}
			stamp := filepath.Join(filepath.Dir(timings), "race-trial.stamp")
			if !c.set {
				if slices.ContainsFunc(append(slices.Clone(reads), writes...), func(n string) bool { return filepath.Base(n) == "race-trial.stamp" }) {
					t.Errorf("reads %v, writes %v, touched a stamp with TIER_SWEEP_TIMINGS unset", reads, writes)
				}
				return
			}
			if !slices.Contains(reads, stamp) || !slices.Contains(writes, stamp) {
				t.Errorf("reads %v, writes %v, want the stamp %s read and written", reads, writes, stamp)
			}
			if data, err := os.ReadFile(stamp); err != nil || string(data) != at.Format(time.RFC3339) {
				t.Errorf("stamp = %q, %v; want %q", data, err, at.Format(time.RFC3339))
			}
		})
	}
}
