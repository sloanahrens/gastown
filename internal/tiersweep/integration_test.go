package tiersweep

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// taggedTest is a test file the integration build tag selects.
const taggedTest = "//go:build integration\n\npackage x\n"

// plainTest is a test file the integration build tag does not select.
const plainTest = "package x\n"

// noDocker is a docker.txt with no container package, so a nested-module case
// runs only the packages it names.
const noDocker = "# no container packages\n"

// fakeRepo is the Source a test injects. Listings are keyed by directory and
// pattern ("." "*_test.go"), file contents by path. A missing listing is empty.
type fakeRepo struct {
	lists   map[string][]string
	listErr map[string]error
	files   map[string]string
}

func (r *fakeRepo) LsFiles(dir, pattern string) ([]string, error) {
	key := dir + " " + pattern
	if err := r.listErr[key]; err != nil {
		return nil, err
	}
	return r.lists[key], nil
}

func (r *fakeRepo) ReadFile(name string) ([]byte, error) {
	text, ok := r.files[name]
	if !ok {
		return nil, fmt.Errorf("no such file: %s: %w", name, fs.ErrNotExist)
	}
	return []byte(text), nil
}

// baseRepo is a repository with no test files and no container packages.
func baseRepo() *fakeRepo {
	return &fakeRepo{
		lists:   map[string][]string{},
		listErr: map[string]error{},
		files:   map[string]string{dockerList: noDocker},
	}
}

// tierCall is one Exec call the integration tier made.
type tierCall struct {
	dir  string
	env  []string
	argv []string
}

// fakeTier is the Exec a test injects. It answers git rev-parse, the trigger's
// two verbs and each go test by directory and package, and records every call.
// Nothing runs.
type fakeTier struct {
	head       string
	headFails  bool
	skipsOut   string
	skipsCode  int
	recordCode int
	// codes maps "dir pkg" to a go test exit code. A package with no entry passes.
	codes map[string]int
	calls []tierCall
}

func (f *fakeTier) exec(dir string, env []string, argv []string, out io.Writer) int {
	f.calls = append(f.calls, tierCall{dir: dir, env: env, argv: argv})
	switch {
	case argv[0] == "git":
		if f.headFails {
			return 128
		}
		fmt.Fprintln(out, f.head)
		return 0
	case f.isTriggerVerb(argv, "skips"):
		fmt.Fprint(out, f.skipsOut)
		return f.skipsCode
	case f.isTriggerVerb(argv, "record"):
		if f.recordCode != 0 {
			fmt.Fprintln(out, "tiertrigger: record: boom")
		}
		return f.recordCode
	}
	return f.codes[dir+" "+argv[len(argv)-1]]
}

// isTriggerVerb reports whether argv is the trigger command for verb.
func (f *fakeTier) isTriggerVerb(argv []string, verb string) bool {
	return argv[1] == "run" && argv[len(argv)-2] == verb
}

// testRuns lists each go test call as "dir pkg", in order.
func (f *fakeTier) testRuns() []string {
	var runs []string
	for _, c := range f.calls {
		if c.argv[0] == "gt" {
			runs = append(runs, c.dir+" "+c.argv[len(c.argv)-1])
		}
	}
	return runs
}

// triggerCalls lists the trigger calls for verb.
func (f *fakeTier) triggerCalls(verb string) []tierCall {
	var calls []tierCall
	for _, c := range f.calls {
		if f.isTriggerVerb(c.argv, verb) {
			calls = append(calls, c)
		}
	}
	return calls
}

// testCgoEnv is the CgoEnv seam of every Sweep a unit test builds and runs
// through the gt build: it answers "no extra cgo entries" itself, so the build
// never reaches buildflags.ICUCgoEnv, which starts `brew --prefix icu4c` on a
// Mac and fails the package's subprocess tripwire. A test of the
// build's cgo entries sets its own canned CgoEnv, as
// TestGTBuildCarriesTheICUCgoEnv does.
func testCgoEnv([]string) []string { return nil }

// newIntegration is a Sweep over repo and fake, logging into a fresh temporary
// directory and writing its stderr to the returned buffer. The clock stands
// still, so every elapsed time reads 0s.
func newIntegration(t *testing.T, repo *fakeRepo, fake *fakeTier, skip, trigger string) (*Sweep, *bytes.Buffer) {
	t.Helper()
	stderr := &bytes.Buffer{}
	at := time.Date(2026, time.October, 30, 0, 0, 0, 0, time.UTC)
	return &Sweep{
		Opts:    Options{SkipList: skip, Timeout: "7m", LogDir: t.TempDir(), Trigger: trigger},
		Exec:    fake.exec,
		Src:     repo,
		Environ: []string{"PATH=/fake/bin"},
		CgoEnv:  testCgoEnv,
		Stderr:  stderr,
		Now:     func() time.Time { return at },
	}, stderr
}

// setTracker puts one nested module, tracker, with one tagged package at
// store/pgtest. The root lists the same file, which must not run from the root.
func setTracker(r *fakeRepo) {
	r.lists[". */go.mod"] = []string{"tracker/go.mod"}
	r.lists[". *_test.go"] = []string{"tracker/store/pgtest/x_test.go"}
	r.lists["tracker *_test.go"] = []string{"store/pgtest/x_test.go"}
	r.files["tracker/store/pgtest/x_test.go"] = taggedTest
}

// TestIntegrationNestedModuleRunsInItsDirectory: a nested module's tagged
// package runs with the module as its directory, and never from the root.
func TestIntegrationNestedModuleRunsInItsDirectory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		setup     func(r *fakeRepo)
		codes     map[string]int
		skip      string
		wantRuns  []string
		wantFrag  string
		wantLines []string
		noLines   []string
	}{
		{
			name:     "a package in tracker runs with cwd tracker",
			setup:    setTracker,
			wantRuns: []string{"tracker ./store/pgtest"},
			wantFrag: "integration GREEN passed=1 failed=0 skipped=0",
		},
		{
			name:     "a failure names ./tracker/store/pgtest",
			setup:    setTracker,
			codes:    map[string]int{"tracker ./store/pgtest": 1},
			wantRuns: []string{"tracker ./store/pgtest"},
			wantFrag: "integration RED passed=0 failed=1 skipped=0 failed: ./tracker/store/pgtest",
		},
		{
			name: "a module with no tagged package runs nothing and prints nothing",
			setup: func(r *fakeRepo) {
				r.lists[". */go.mod"] = []string{"other/go.mod"}
				r.lists["other *_test.go"] = []string{"plain_test.go"}
				r.files["other/plain_test.go"] = plainTest
				r.lists[". *_test.go"] = []string{"r/r_test.go"}
				r.files["r/r_test.go"] = taggedTest
			},
			wantRuns: []string{". ./r"},
			wantFrag: "integration GREEN passed=1 failed=0 skipped=0",
			noLines:  []string{"other"},
		},
		{
			name: "a tagged file at the module root runs as ./tracker",
			setup: func(r *fakeRepo) {
				r.lists[". */go.mod"] = []string{"tracker/go.mod"}
				r.lists[". *_test.go"] = []string{"tracker/root_test.go"}
				r.lists["tracker *_test.go"] = []string{"root_test.go"}
				r.files["tracker/root_test.go"] = taggedTest
			},
			wantRuns:  []string{"tracker ./"},
			wantFrag:  "integration GREEN passed=1 failed=0 skipped=0",
			wantLines: []string{"tier-sweep: integration ./tracker ..."},
		},
		{
			name: "a file ending in go.mod is not a module",
			setup: func(r *fakeRepo) {
				r.lists[". */go.mod"] = []string{"tracker/go.mod", "extra/notgo.mod"}
				r.lists[". *_test.go"] = []string{"extra/x_test.go"}
				r.files["extra/x_test.go"] = taggedTest
			},
			wantRuns: []string{". ./extra"},
			wantFrag: "integration GREEN passed=1 failed=0 skipped=0",
		},
		{
			name:     "the same skip entry applies to a nested package",
			setup:    setTracker,
			skip:     "integration:./tracker/store/pgtest",
			wantFrag: "integration GREEN passed=0 failed=0 skipped=1",
			wantLines: []string{
				"tier-sweep: integration ./tracker/store/pgtest SKIPPED (TIER_SWEEP_SKIP)",
			},
		},
		{
			name: "a package under a deeper module runs in that module only",
			setup: func(r *fakeRepo) {
				r.lists[". */go.mod"] = []string{"tracker/go.mod", "tracker/store/go.mod"}
				r.lists[". *_test.go"] = []string{"tracker/store/pg/x_test.go"}
				r.lists["tracker *_test.go"] = []string{"store/pg/x_test.go"}
				r.lists["tracker/store *_test.go"] = []string{"pg/x_test.go"}
				r.files["tracker/store/pg/x_test.go"] = taggedTest
			},
			wantRuns: []string{"tracker/store ./pg"},
			wantFrag: "integration GREEN passed=1 failed=0 skipped=0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := baseRepo()
			tc.setup(repo)
			fake := &fakeTier{head: "abc123", codes: tc.codes}
			s, stderr := newIntegration(t, repo, fake, tc.skip, "")
			line, _ := s.Integration()
			if !reflect.DeepEqual(fake.testRuns(), tc.wantRuns) {
				t.Errorf("go test runs = %v, want %v", fake.testRuns(), tc.wantRuns)
			}
			if !strings.Contains(line, tc.wantFrag) {
				t.Errorf("summary = %q, want it to contain %q", line, tc.wantFrag)
			}
			for _, want := range tc.wantLines {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr.String(), want)
				}
			}
			for _, no := range tc.noLines {
				if strings.Contains(stderr.String(), no) {
					t.Errorf("stderr = %q, want no mention of %q", stderr.String(), no)
				}
			}
		})
	}
}

// TestIntegrationRootTestdataFileIsKept pins the script's gap: a root-level
// testdata/ file is not excluded from the tagged list, only one under a
// directory with something before the slash is.
func TestIntegrationRootTestdataFileIsKept(t *testing.T) {
	t.Parallel()
	repo := baseRepo()
	repo.lists[". *_test.go"] = []string{"testdata/x_test.go"}
	repo.files["testdata/x_test.go"] = taggedTest
	fake := &fakeTier{head: "abc123"}
	s, _ := newIntegration(t, repo, fake, "", "")
	line, red := s.Integration()
	if want := []string{". ./testdata"}; !reflect.DeepEqual(fake.testRuns(), want) {
		t.Errorf("go test runs = %v, want %v", fake.testRuns(), want)
	}
	if red || !strings.Contains(line, "integration GREEN passed=1") {
		t.Errorf("summary = %q (red %v), want GREEN passed=1", line, red)
	}
}

// TestIntegrationNamesOrder: the names keep the script's order. The root's
// failures come first, then each nested module's, then the untagged group,
// which "untagged:" labels as the names after it.
func TestIntegrationNamesOrder(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setup    func(r *fakeRepo)
		codes    map[string]int
		wantFrag string
	}{
		{
			name: "a root failure survives a nested module that reports nothing",
			setup: func(r *fakeRepo) {
				r.lists[". */go.mod"] = []string{"other/go.mod"}
				r.lists["other *_test.go"] = []string{"plain_test.go"}
				r.files["other/plain_test.go"] = plainTest
				r.lists[". *_test.go"] = []string{"r/r_test.go"}
				r.files["r/r_test.go"] = taggedTest
			},
			codes:    map[string]int{". ./r": 1},
			wantFrag: "integration RED passed=0 failed=1 skipped=0 failed: ./r",
		},
		{
			name: "a nested failure precedes the untagged group",
			setup: func(r *fakeRepo) {
				setTracker(r)
				r.lists[". *_test.go"] = append(r.lists[". *_test.go"], "r/r_test.go")
				r.files["r/r_test.go"] = taggedTest
				r.files[dockerList] = "internal/beads\ninternal/testutil\n"
			},
			codes: map[string]int{
				". ./r":                  1,
				"tracker ./store/pgtest": 1,
				". ./internal/beads":     1,
				". ./internal/testutil":  1,
			},
			wantFrag: "integration RED passed=0 failed=4 skipped=0 failed: ./r ./tracker/store/pgtest untagged:./internal/beads ./internal/testutil",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := baseRepo()
			tc.setup(repo)
			fake := &fakeTier{head: "abc123", codes: tc.codes}
			s, _ := newIntegration(t, repo, fake, "", "")
			line, red := s.Integration()
			if !red || !strings.Contains(line, tc.wantFrag) {
				t.Errorf("summary = %q, want it to contain %q", line, tc.wantFrag)
			}
		})
	}
}

// TestIntegrationTriggerSkipsAndRecord: the container trigger's skips reach the
// runner, a passing container run records exactly once, and a red or unrunnable
// trigger never fails the tier on its own.
func TestIntegrationTriggerSkipsAndRecord(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		trigger     string
		skipsOut    string
		skipsCode   int
		recordCode  int
		codes       map[string]int
		wantRuns    []string
		wantRecords int
		wantStderr  string
		wantEnv     string
		wantFrag    string
	}{
		{
			name:        "a package the trigger reports not due is skipped",
			skipsOut:    "integration-docker:./internal/beads\n",
			wantRuns:    []string{". ./internal/testutil"},
			wantRecords: 1,
			wantStderr:  "tier-sweep: integration-docker ./internal/beads SKIPPED (TIER_SWEEP_SKIP)",
			wantFrag:    "integration GREEN passed=1 failed=0 skipped=1",
		},
		{
			name:        "a passing container run records once",
			wantRuns:    []string{". ./internal/beads", ". ./internal/testutil"},
			wantRecords: 1,
			wantFrag:    "integration GREEN passed=2 failed=0 skipped=0",
		},
		{
			name:        "a red container run never records",
			codes:       map[string]int{". ./internal/beads": 1},
			wantRuns:    []string{". ./internal/beads", ". ./internal/testutil"},
			wantRecords: 0,
			wantFrag:    "integration RED passed=1 failed=1 skipped=0 failed: untagged:./internal/beads",
		},
		{
			name:        "a trigger that cannot run leaves every package running and the tier GREEN",
			skipsOut:    "tier-sweep: TIER_SWEEP_TRIGGER: skips integration-docker failed (boom); every container package runs\n",
			skipsCode:   1,
			wantRuns:    []string{". ./internal/beads", ". ./internal/testutil"},
			wantRecords: 1,
			wantStderr:  "every container package runs",
			wantFrag:    "integration GREEN passed=2 failed=0 skipped=0",
		},
		{
			name:        "a failing record is ignored and the tier stays GREEN",
			recordCode:  1,
			wantRuns:    []string{". ./internal/beads", ". ./internal/testutil"},
			wantRecords: 1,
			wantStderr:  "tiertrigger: record: boom",
			wantFrag:    "integration GREEN passed=2 failed=0 skipped=0",
		},
		{
			name:        "TIER_SWEEP_TRIGGER=0 reaches the child",
			trigger:     "0",
			wantRuns:    []string{". ./internal/beads", ". ./internal/testutil"},
			wantRecords: 1,
			wantEnv:     "TIER_SWEEP_TRIGGER=0",
			wantFrag:    "integration GREEN passed=2 failed=0 skipped=0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := baseRepo()
			repo.files[dockerList] = "internal/beads\ninternal/testutil\n"
			fake := &fakeTier{
				head:       "abc123",
				skipsOut:   tc.skipsOut,
				skipsCode:  tc.skipsCode,
				recordCode: tc.recordCode,
				codes:      tc.codes,
			}
			s, stderr := newIntegration(t, repo, fake, "", tc.trigger)
			line, _ := s.Integration()
			if !reflect.DeepEqual(fake.testRuns(), tc.wantRuns) {
				t.Errorf("go test runs = %v, want %v", fake.testRuns(), tc.wantRuns)
			}
			// The sweep asks the trigger once which packages are due: a second
			// skips call would decide twice.
			if got := len(fake.triggerCalls("skips")); got != 1 {
				t.Errorf("skips calls = %d, want 1", got)
			}
			if got := len(fake.triggerCalls("record")); got != tc.wantRecords {
				t.Errorf("record calls = %d, want %d", got, tc.wantRecords)
			}
			for _, c := range fake.triggerCalls("record") {
				if !reflect.DeepEqual(c.argv, triggerArgv("record")) {
					t.Errorf("record argv = %v, want %v", c.argv, triggerArgv("record"))
				}
			}
			if !strings.Contains(line, tc.wantFrag) {
				t.Errorf("summary = %q, want it to contain %q", line, tc.wantFrag)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantStderr)
			}
			for _, c := range append(fake.triggerCalls("skips"), fake.triggerCalls("record")...) {
				if !envHas(c.env, "TIER_SWEEP_TESTED=abc123") {
					t.Errorf("trigger env %v lacks TIER_SWEEP_TESTED=abc123", c.env)
				}
				if tc.wantEnv != "" && !envHas(c.env, tc.wantEnv) {
					t.Errorf("trigger env %v lacks %s", c.env, tc.wantEnv)
				}
			}
		})
	}
}

// triggerLogicWords name the trigger's state, its daily decision, its zone and
// its git reads: the sweep names none of them.
var triggerLogicWords = []string{"state.json", "DiffNameOnly", "DailyRunDue", "DailyZone", ".runtime", "GT_TOWN_ROOT", "git diff", "git log", "go list"}

// triggerLogicHits returns one "line N names <word>" entry for the first
// occurrence of each trigger-logic word in src, in word order.
func triggerLogicHits(src string) []string {
	var hits []string
	for _, word := range triggerLogicWords {
		if i := strings.Index(src, word); i >= 0 {
			hits = append(hits, fmt.Sprintf("line %d names %q", 1+strings.Count(src[:i], "\n"), word))
		}
	}
	return hits
}

// TestIntegrationHoldsNoTriggerLogic pins that the sweep stays a thin caller of
// the trigger: integration.go names none of its state or git reads, even in a
// comment. If it fails, move that logic back into internal/tiertrigger.
func TestIntegrationHoldsNoTriggerLogic(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("integration.go")
	if err != nil {
		t.Fatalf("read integration.go: %v", err)
	}
	for _, hit := range triggerLogicHits(string(src)) {
		t.Errorf("integration.go %s: the trigger's decision belongs to internal/tiertrigger", hit)
	}
}

// TestTriggerLogicHitsDrivesTheFailingBranch drives the scan over sources the
// test writes, so the branch that reports a hit does not depend on the real
// integration.go: a clean source reports nothing, each logic word is reported
// with its line, and a word in a comment counts.
func TestTriggerLogicHitsDrivesTheFailingBranch(t *testing.T) {
	t.Parallel()
	t.Run("a clean source reports nothing", func(t *testing.T) {
		t.Parallel()
		if hits := triggerLogicHits("package tiersweep\n\nfunc run() {}\n"); len(hits) != 0 {
			t.Errorf("triggerLogicHits(clean) = %q, want none", hits)
		}
	})
	t.Run("each word is reported with its line", func(t *testing.T) {
		t.Parallel()
		for _, word := range triggerLogicWords {
			hits := triggerLogicHits("package tiersweep\n\n// uses " + word + " here\n")
			want := []string{fmt.Sprintf("line 3 names %q", word)}
			if !reflect.DeepEqual(hits, want) {
				t.Errorf("triggerLogicHits(%q) = %q, want %q", word, hits, want)
			}
		}
	})
	t.Run("two words are both reported in word order", func(t *testing.T) {
		t.Parallel()
		hits := triggerLogicHits("a\nDailyZone\nstate.json\n")
		want := []string{`line 3 names "state.json"`, `line 2 names "DailyZone"`}
		if !reflect.DeepEqual(hits, want) {
			t.Errorf("triggerLogicHits() = %q, want %q", hits, want)
		}
	})
}

// TestIntegrationUnnamedHeadRecordsNothing: when git cannot name HEAD, the
// trigger is not asked which packages are due and nothing is recorded, so no
// record is stamped with an empty commit. Every container package runs and the
// tier stays GREEN.
func TestIntegrationUnnamedHeadRecordsNothing(t *testing.T) {
	t.Parallel()
	repo := baseRepo()
	repo.files[dockerList] = "internal/beads\ninternal/testutil\n"
	fake := &fakeTier{headFails: true, skipsOut: "integration-docker:./internal/beads\n"}
	s, _ := newIntegration(t, repo, fake, "", "")
	line, red := s.Integration()
	if got := len(fake.triggerCalls("skips")); got != 0 {
		t.Errorf("skips calls = %d, want 0", got)
	}
	if got := len(fake.triggerCalls("record")); got != 0 {
		t.Errorf("record calls = %d, want 0", got)
	}
	if want := []string{". ./internal/beads", ". ./internal/testutil"}; !reflect.DeepEqual(fake.testRuns(), want) {
		t.Errorf("go test runs = %v, want %v", fake.testRuns(), want)
	}
	if !strings.Contains(line, "integration GREEN passed=2 failed=0 skipped=0") || red {
		t.Errorf("Integration() = %q, %v; want GREEN with both packages passed", line, red)
	}
}

// TestIntegrationSkipListHasNoLeadingSpace: a due skip added to an empty base
// list is the whole TIER_SWEEP_SKIP value, with no leading space, in the test
// runs' environment.
func TestIntegrationSkipListHasNoLeadingSpace(t *testing.T) {
	t.Parallel()
	repo := baseRepo()
	repo.files[dockerList] = "internal/beads\ninternal/testutil\n"
	fake := &fakeTier{head: "abc123", skipsOut: "integration-docker:./internal/beads\n"}
	s, _ := newIntegration(t, repo, fake, "", "")
	s.Integration()
	const want = "TIER_SWEEP_SKIP=integration-docker:./internal/beads"
	for _, c := range fake.calls {
		if c.argv[0] == "gt" && !envHas(c.env, want) {
			t.Errorf("test run %v env lacks %q", c.argv, want)
		}
	}
}

// TestIntegrationExportReachesTestRuns: the commit under test and the skip list
// are exported to every go test run, as the script exports them, not only to
// the trigger's children.
func TestIntegrationExportReachesTestRuns(t *testing.T) {
	t.Parallel()
	repo := baseRepo()
	repo.files[dockerList] = "internal/beads\n"
	fake := &fakeTier{head: "abc123"}
	s, _ := newIntegration(t, repo, fake, "integration:./internal/x", "")
	s.Integration()
	runs := 0
	for _, c := range fake.calls {
		if c.argv[0] != "gt" {
			continue
		}
		runs++
		if !envHas(c.env, "TIER_SWEEP_TESTED=abc123") || !envHas(c.env, "TIER_SWEEP_SKIP=integration:./internal/x") {
			t.Errorf("test run %v env = %v, want the exported commit and skip list", c.argv, c.env)
		}
	}
	if runs == 0 {
		t.Fatal("no go test run was made")
	}
}

// TestIntegrationEmptyIsRed: a tier with no tagged package and no container
// package is RED with no names, the same as any tier that counted nothing.
func TestIntegrationEmptyIsRed(t *testing.T) {
	t.Parallel()
	fake := &fakeTier{head: "abc123"}
	s, _ := newIntegration(t, baseRepo(), fake, "", "")
	line, red := s.Integration()
	want := fmt.Sprintf("tier-sweep: integration RED passed=0 failed=0 skipped=0 (logs %s) in 0s", s.Opts.LogDir)
	if line != want || !red {
		t.Errorf("Integration() = %q, %v; want %q, true", line, red, want)
	}
	if runs := fake.testRuns(); len(runs) != 0 {
		t.Errorf("go test runs = %v, want none", runs)
	}
}

// TestIntegrationUnreadableListIsRed: a list the tier cannot read runs nothing
// and is RED with no names. An empty list would pass without a run.
func TestIntegrationUnreadableListIsRed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(r *fakeRepo)
		want  string
	}{
		{
			name: "the nested module list fails",
			setup: func(r *fakeRepo) {
				r.listErr[". */go.mod"] = errors.New("ls-files broke")
			},
			want: "list nested modules",
		},
		{
			name: "the root test file list fails",
			setup: func(r *fakeRepo) {
				r.listErr[". *_test.go"] = errors.New("ls-files broke")
			},
			want: "list test files: ls-files broke",
		},
		{
			name: "a nested module's test file list fails",
			setup: func(r *fakeRepo) {
				setTracker(r)
				r.listErr["tracker *_test.go"] = errors.New("ls-files broke")
			},
			want: "list test files in tracker",
		},
		{
			name: "docker.txt is missing",
			setup: func(r *fakeRepo) {
				delete(r.files, dockerList)
			},
			want: "read " + dockerList,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := baseRepo()
			tc.setup(repo)
			fake := &fakeTier{head: "abc123"}
			s, stderr := newIntegration(t, repo, fake, "", "")
			line, red := s.Integration()
			if !red || !strings.Contains(line, "integration RED passed=0 failed=0 skipped=0") {
				t.Errorf("Integration() = %q, %v; want a RED summary with no names", line, red)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to name %q", stderr.String(), tc.want)
			}
			if runs := fake.testRuns(); len(runs) != 0 {
				t.Errorf("go test runs = %v, want none", runs)
			}
		})
	}
}

// envHas reports whether env holds the exact entry kv.
func envHas(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

// skipSpec is one skip a fake go test reports: the test and the reason it
// prints, empty for a skip that prints none.
type skipSpec struct {
	test, reason string
}

// groupLines returns the closing skip lines a run wrote to stderr: those that
// start with the tier name, not the per-package skip lines.
func groupLines(stderr *bytes.Buffer) []string {
	var lines []string
	for _, line := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(line, Name+": "+TierIntegration+": ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestSweepNamesSkippedTests: the integration tier ends with its skipped tests
// grouped by reason, most frequent first and ties by reason, ten tests named
// per reason and twenty reasons listed; a skip changes no verdict and leaves
// the summary line byte for byte what a run without one writes.
func TestSweepNamesSkippedTests(t *testing.T) {
	t.Parallel()
	var many []skipSpec
	var named []string
	for i := range 45 {
		many = append(many, skipSpec{test: fmt.Sprintf("TestT%02d", i)})
		if i < 10 {
			named = append(named, "./internal/beads "+fmt.Sprintf("TestT%02d", i))
		}
	}
	wantMany := `tier-sweep: integration: skipped "no reason given": 45 test(s): ` + strings.Join(named, ", ") + ", and 35 more"
	var few []skipSpec
	var fewWant []string
	for i := range 20 {
		reason, test := fmt.Sprintf("reason %02d", i), fmt.Sprintf("TestR%02d", i)
		few = append(few, skipSpec{test, reason})
		if i < 19 {
			fewWant = append(fewWant, fmt.Sprintf(`tier-sweep: integration: skipped "%s": 1 test(s): ./internal/beads %s`, reason, test))
		}
	}
	few = append(few, skipSpec{"TestA", "reason 20"}, skipSpec{"TestB", "reason 20"})
	wantFew := append([]string{
		`tier-sweep: integration: skipped "reason 20": 2 test(s): ./internal/beads TestA, ./internal/beads TestB`,
	}, fewWant...)
	wantFew = append(wantFew, "tier-sweep: integration: 1 more skip reason(s) not listed")
	cases := []struct {
		name  string
		skips map[string][]skipSpec
		want  []string
	}{
		{"two packages", map[string][]skipSpec{
			"./internal/beads":    {{"TestB", ""}},
			"./internal/testutil": {{"TestA", ""}},
		}, []string{`tier-sweep: integration: skipped "no reason given": 2 test(s): ./internal/beads TestB, ./internal/testutil TestA`}},
		{"no skip", nil, []string{"tier-sweep: integration: 0 test(s) skipped in all"}},
		{"45 skips", map[string][]skipSpec{"./internal/beads": many}, []string{wantMany}},
		{"over 20 reasons", map[string][]skipSpec{"./internal/beads": few}, wantFew},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTier{}
			repo := baseRepo()
			repo.lists[". *_test.go"] = []string{"internal/beads/x_test.go", "internal/testutil/x_test.go"}
			repo.files["internal/beads/x_test.go"], repo.files["internal/testutil/x_test.go"] = taggedTest, taggedTest
			s, stderr := newIntegration(t, repo, fake, "", "")
			s.Exec = func(dir string, env []string, argv []string, out io.Writer) int {
				pkg := argv[len(argv)-1]
				if !slices.Contains(argv, "-json") {
					return fake.exec(dir, env, argv, out)
				}
				var events []testEvent
				for _, sk := range tc.skips[pkg] {
					if sk.reason != "" {
						events = append(events, testEvent{Action: "output", Package: pkg, Test: sk.test, Output: "    x_test.go:12: " + sk.reason + "\n"})
					}
					events = append(events, testEvent{Action: "skip", Package: pkg, Test: sk.test, Elapsed: 1})
				}
				fmt.Fprint(out, jsonRun(t, events...))
				return 0
			}
			line, red := s.Integration()
			if got := groupLines(stderr); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("closing skip lines = %q, want %q", got, tc.want)
			}
			wantLine := fmt.Sprintf("tier-sweep: integration GREEN passed=2 failed=0 skipped=0 (logs %s) in 0s", s.Opts.LogDir)
			if line != wantLine || red {
				t.Errorf("Integration() = %q, red %v; want %q", line, red, wantLine)
			}
		})
	}
}
