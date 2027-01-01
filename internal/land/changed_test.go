package land

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestChangedPackages(t *testing.T) {
	t.Parallel()
	// The tree after the change: these directories hold Go files. A testdata
	// directory holds one too once a fixture is written in Go, and the go tool
	// still does not build it.
	live := map[string]bool{
		"internal/land":    true,
		"internal/cmd":     true,
		"internal/formula": true,
		"internal/newhome": true,
		"internal/oldhome": true, // lost one file but keeps others
		"cmd/gt":           true,

		"internal/testpolicy":                           true,
		"internal/testpolicy/testdata/docker/qualified": true,
		"internal/land/testdata/case":                   true,
		"internal/land/_build":                          true,
	}
	hasGo := func(dir string) bool { return live[dir] }

	tests := []struct {
		name string
		diff string
		want []string
	}{
		{"empty diff", "", nil},
		{"one modified go file", "M\x00internal/land/gate.go\x00", []string{"internal/land"}},
		{"test file counts", "M\x00internal/land/gate_test.go\x00", []string{"internal/land"}},
		{
			"two files one package, sorted and deduplicated",
			"M\x00internal/land/gate.go\x00A\x00internal/cmd/done.go\x00M\x00internal/land/changed.go\x00",
			[]string{"internal/cmd", "internal/land"},
		},
		{
			"rename across packages names both sides",
			"R095\x00internal/oldhome/a.go\x00internal/newhome/a.go\x00",
			[]string{"internal/newhome", "internal/oldhome"},
		},
		{
			"rename within a package",
			"R100\x00internal/land/a.go\x00internal/land/b.go\x00",
			[]string{"internal/land"},
		},
		{
			// A copy leaves its source untouched, so only the destination's
			// package is retested.
			"copy names only the destination",
			"C075\x00internal/land/a.go\x00internal/newhome/a.go\x00",
			[]string{"internal/newhome"},
		},
		{
			"deleted package is dropped",
			"D\x00internal/gone/x.go\x00D\x00internal/gone/x_test.go\x00",
			nil,
		},
		{
			"deleted file in a surviving package is kept",
			"D\x00internal/oldhome/b.go\x00",
			[]string{"internal/oldhome"},
		},
		{
			"rename out of a deleted package keeps only the new side",
			"R100\x00internal/gone/a.go\x00internal/newhome/a.go\x00",
			[]string{"internal/newhome"},
		},
		{"markdown names nothing", "M\x00docs/testing.md\x00M\x00README.md\x00", nil},
		{"makefile and scripts name nothing", "M\x00Makefile\x00A\x00scripts/x.sh\x00", nil},
		{
			"testdata maps to the owning package",
			"A\x00internal/land/testdata/case/input.txt\x00",
			[]string{"internal/land"},
		},
		{
			// The go tool skips a testdata directory, so the fixture package
			// is internal/testpolicy — not the fixture directory itself, which
			// `go test` cannot build.
			"a go fixture under testdata maps to the owning package",
			"M\x00internal/testpolicy/testdata/docker/qualified/x_test.go\x00",
			[]string{"internal/testpolicy"},
		},
		{
			"an underscored directory is a fixture directory too",
			"M\x00internal/land/_build/gen.go\x00",
			[]string{"internal/land"},
		},
		{
			// A fixture with no enclosing package has no owner to name, and
			// the fixture directory itself must never be handed to `go test`,
			// which cannot build it.
			"a testdata fixture with no enclosing package is skipped",
			"M\x00plugins/foo/testdata/x.go\x00",
			nil,
		},
		{
			"embedded file maps to the owning package",
			"M\x00internal/formula/formulas/mol-x.formula.toml\x00",
			[]string{"internal/formula"},
		},
		{
			"non-go file in a directory under no package",
			"M\x00plugins/foo/run.sh\x00",
			nil,
		},
		{"go.mod names nothing", "M\x00go.mod\x00M\x00go.sum\x00", nil},
		{"blank fields and a dangling status are skipped", "\x00M\x00internal/cmd/x.go\x00M", []string{"internal/cmd"}},
		{"dot-slash paths are cleaned", "M\x00./internal/cmd/x.go\x00", []string{"internal/cmd"}},
		{
			// git -z writes the name as it is: the non-ASCII byte is not
			// quoted to octal, so the .go suffix survives to name the package.
			"non-ASCII added file names its package",
			"A\x00internal/cmd/café_test.go\x00",
			[]string{"internal/cmd"},
		},
		{
			"tab and quote in a name are not separators",
			"M\x00internal/cmd/tab\tname\"q\".go\x00",
			[]string{"internal/cmd"},
		},
		{
			// The record is cut short: its path never arrived, so it names
			// nothing rather than the "." an empty path cleans to.
			"a truncated rename record names nothing",
			"R100\x00internal/cmd/a.go\x00",
			nil,
		},
		{
			"a truncated record after a whole one keeps the whole one",
			"M\x00internal/cmd/x.go\x00R100\x00internal/cmd/a.go\x00",
			[]string{"internal/cmd"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ChangedPackages(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("ChangedPackages: %v", err)
			}
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ChangedPackages = %v, want %v", got, tt.want)
			}
		})
	}
}

// Output without -z separates fields with tabs and ends lines with newlines,
// and git quotes a non-ASCII name in it. The NUL reader cannot find the paths
// in that, so it must refuse the output, not select nothing.
func TestChangedPackagesRejectsOutputWithoutNUL(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	for name, diff := range map[string]string{
		"quoted non-ASCII added file": "A\tinternal/cmd/caf\\303\\251_test.go\n",
		"plain modified file":         "M\tinternal/land/gate.go\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, err := ChangedPackages(diff, hasGo); err == nil {
				t.Errorf("ChangedPackages(%q) = %v, want an error", diff, got)
			}
			if _, err := GuardSelects(diff, hasGo); err == nil {
				t.Errorf("GuardSelects(%q) returned no error", diff)
			}
			if _, err := ChangedPaths(diff); err == nil {
				t.Errorf("ChangedPaths(%q) returned no error", diff)
			}
		})
	}
}

// guardTriggers names, per guard package in treeWideGuards, a diff that
// trips its guard tests. TestGuardSelects fails when the table grows a
// package this list does not name, so a new guard cannot land untested.
var guardTriggers = []struct {
	pkg     string
	trigger string
}{
	{"internal/testpolicy", "M\x00internal/land/gate_test.go\x00"},
	{"internal/cmdtree", "M\x00internal/templates/roles/polecat.md.tmpl\x00"},
	{"internal/formula", "M\x00internal/cmd/prime_output.go\x00"},
	{"internal/cmd", "M\x00Makefile\x00"},
	// The cluster-render and runner-drift tests render deploy/k8s from the
	// values internal/imagevalues writes, so a manifest change is their input.
	{"internal/cmd", "M\x00deploy/k8s/forgejo-runner/runner.go\x00"},
	{"internal/daemonimage", "M\x00deploy/daemon/Dockerfile\x00"},
	{"deploy/k8s/daemon", "M\x00deploy/daemon/Dockerfile\x00"},
	{"internal/makegate", "M\x00Makefile\x00"},
	{"internal/makegate", "M\x00plugins/polecat-image/plugin.md\x00"},
	{"internal/bdgate", "M\x00internal/session/lifecycle.go\x00"},
	{"internal/polecat", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/beads", "M\x00internal/plugin/dispatch.go\x00"},
	{"internal/modguard", "A\x00internal/newpkg/new.go\x00"},
	{"internal/beadsql", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/sweeprunner", "M\x00internal/daemon/tier_sweep.go\x00"},
	{"internal/config", "M\x00cmd/gt/main.go\x00"},
	// A file added anywhere under internal/ is input to both of the config
	// package's tree scans, so it must select the entry.
	{"internal/config", "A\x00internal/newpkg/new.go\x00"},
	{"internal/townconfig", "M\x00cmd/gt/main.go\x00"},
	{"internal/guardlint", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/manifestdata", "M\x00deploy/k8s/daemon/daemon.go\x00"},
	// TestRetiredRunnerNameIsGoneFromCode walks every file under internal,
	// cmd, deploy and docs, so a doc and a non-Go deploy file are both its
	// input.
	{"internal/daemon", "M\x00docs/reference.md\x00"},
	{"internal/daemon", "M\x00deploy/k8s/daemon/daemon.yaml\x00"},
	{"internal/doctor", "M\x00internal/daemon/patrol.go\x00"},
	// Any non-test Go file is the os.Getwd ratchet's input.
	{"internal/callercwd", "M\x00internal/cmd/seat_ship_cmd.go\x00"},
	// TestHoldSitesAreTheOnlyReaders walks every non-test Go file under
	// internal/ outside internal/ring, so a change to any of them is its input.
	{"internal/ring", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/hosttools", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/rig", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/tmux", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/doltserver", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/deps", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/git", "M\x00internal/daemon/patrol.go\x00"},
	// TestNoTerminalBackgroundProbe walks every non-test Go file under
	// internal/, so a change to any of them is its input.
	{"internal/ui", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/testdb", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/testutil", "M\x00internal/daemon/patrol.go\x00"},
	{"internal/land", "M\x00.om.json\x00"},
	// A new scanning test can be in any package, test files included, and the
	// exemption list is the completeness guard's other input.
	{"internal/land", "A\x00internal/foo/x_test.go\x00"},
	{"internal/land", "M\x00" + scanningExemptionsPath + "\x00"},
	// A non-test Go file under internal/ and a forgejoprobe file are inputs.
	{"internal/forgejotest", "M\x00internal/widget/widget.go\x00"},
	{"internal/forgejoresync", "M\x00internal/forgejoprobe/git.go\x00"},
	// TestCheck runs over every _test.go, so a changed one is its input.
	{"internal/mactests", "M\x00internal/mactests/mactests_test.go\x00"},
	// The always entries run on any non-empty diff; a docs-only path is the
	// change no predicate names.
	{"internal/mayorrig", unguarded},
	{"internal/podengine", unguarded},
	{"internal/gtwrap", "M\x00docs/design/gt-in-container-cutover.md\x00"},
	{"internal/presubmit", "A\x00internal/beads/newpkg/x_integration_test.go\x00"},
	{"internal/repoguard", "A\x00scripts/new.sh\x00"},
	{"internal/repoguard", "D\x00scripts/gone.sh\x00"},
	{"internal/repoguard", "R100\x00scripts/old.sh\x00scripts/new.sh\x00"},
	{"internal/repoguard", "M\x00internal/repoguard/plugin-run-sh.txt\x00"},
	{"internal/repoguard", "M\x00internal/repoguard/shell-scripts.txt\x00"},
	{"internal/session", "M\x00deploy/polecat/policy.yaml\x00"},
	{"internal/townstate", "M\x00deploy/daemon/secrets.yaml\x00"},
}

// guardRequiredTests names, per guard package, the test functions that must
// appear in the package's selection whichever path triggered it: a name added
// to an entry without its selection carrying it is the miss presubmit exists to
// close. Packages absent here only need some test to run.
var guardRequiredTests = map[string][]string{
	// Both scan the whole internal/ tree: one every non-test Go file for a
	// hand-built registry URL, the other every file that names a data file.
	"internal/config": {
		"TestImageRegistryBaseNotPrependedInSource",
		"TestOwnerPlaceholderFilesHaveOnlyKnownReaders",
	},
	// A row selecting internal/land for a new scanning test must carry the
	// completeness guard itself, not just the package.
	"internal/land": {"TestEveryTreeScanningTestIsRegistered"},
}

// unguarded is a changed path no guard predicate reads: a plan doc under
// docs/plans, which the retired-name guard skips by name and no other entry's
// predicate names, so a branch holding only this one triggers no path guard.
// The always entries still run.
const unguarded = "M\x00docs/plans/old-plan.md\x00"

// alwaysPackages are the guards every non-empty diff must run: no path
// predicate can stand for any of them. The tests each one runs
// come from treeWideGuards, so a rename there needs no edit here.
var alwaysPackages = []string{"internal/mayorrig", "internal/podengine", "internal/testpolicy"}

// alwaysSelection is the selection a non-empty diff that trips no path
// predicate returns: alwaysPackages, each with the tests treeWideGuards gives
// it, sorted by package and test. It fails when the table's always entries and
// alwaysPackages disagree, so neither can drop one unnoticed.
func alwaysSelection(t *testing.T) []GuardSelect {
	t.Helper()
	marked := map[string]bool{}
	byPkg := map[string][]string{}
	for _, g := range treeWideGuards {
		if !g.always {
			continue
		}
		marked[g.pkg] = true
		byPkg[g.pkg] = append(byPkg[g.pkg], g.tests...)
	}
	required := map[string]bool{}
	for _, pkg := range alwaysPackages {
		required[pkg] = true
		if !marked[pkg] {
			t.Errorf("treeWideGuards does not mark %s always", pkg)
		}
	}
	for pkg := range marked {
		if !required[pkg] {
			t.Errorf("treeWideGuards marks %s always; alwaysPackages does not name it", pkg)
		}
	}
	sel := make([]GuardSelect, 0, len(byPkg))
	for _, pkg := range alwaysPackages {
		tests, ok := byPkg[pkg]
		if !ok {
			continue
		}
		sort.Strings(tests)
		sel = append(sel, GuardSelect{Package: pkg, Tests: tests})
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].Package < sel[j].Package })
	return sel
}

func TestChangedPaths(t *testing.T) {
	t.Parallel()
	got, err := ChangedPaths("R100\x00internal/a\x00internal/b\x00D\x00internal/gone.go\x00C075\x00x/src.go\x00x/dst.go\x00M\x00./y.go\x00")
	if err != nil {
		t.Fatalf("ChangedPaths: %v", err)
	}
	// A copy's source is named too: the tree-wide check reads both sides.
	want := []string{"internal/a", "internal/b", "internal/gone.go", "x/src.go", "x/dst.go", "y.go"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedPaths = %q, want %q", got, want)
	}
}

func TestGuardSelects(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }

	// A docs-only diff trips no predicate, but the always entries run on any
	// non-empty diff.
	want := alwaysSelection(t)
	if got, err := GuardSelects(unguarded, hasGo); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("GuardSelects(%q) = %v, %v, want the always guards %v", unguarded, got, err, want)
	}
	// A deletion is a change record too: a test file that goes still runs
	// testpolicy, through its always entry. Other guards can fire
	// on the path as well, so only the always package is asserted.
	deleted, err := GuardSelects("D\x00internal/land/old_test.go\x00", hasGo)
	if err != nil {
		t.Fatalf("GuardSelects(deleted test file): %v", err)
	}
	found := false
	for _, s := range deleted {
		if s.Package == "internal/testpolicy" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("GuardSelects(deleted test file) = %v, want internal/testpolicy among them", deleted)
	}
	if got, err := GuardSelects("", hasGo); err != nil || got != nil {
		t.Errorf("GuardSelects(empty) = %v, %v, want nil", got, err)
	}
	for _, tc := range guardTriggers {
		t.Run(tc.pkg, func(t *testing.T) {
			t.Parallel()
			got, err := GuardSelects(tc.trigger, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tc.trigger, err)
			}
			for _, s := range got {
				if s.Package == tc.pkg {
					if len(s.Tests) == 0 {
						t.Fatalf("%s triggered with no tests to run", tc.pkg)
					}
					for _, name := range guardRequiredTests[tc.pkg] {
						if !contains(s.Tests, name) {
							t.Errorf("%s tests = %v; want %s among them", tc.pkg, s.Tests, name)
						}
					}
					return
				}
			}
			t.Errorf("GuardSelects(%q) = %v, want %s among them", tc.trigger, got, tc.pkg)
		})
	}
}

// TestGuardSelectsTheSweepOnlyPgtestGuard: an added or changed test file under
// internal, cmd or deploy is input to TestEverySweepOnlyIntegrationDirIsListed,
// which walks every test file there, so presubmit selects it; a non-test file,
// a deleted test file and a docs-only diff are not its input.
func TestGuardSelectsTheSweepOnlyPgtestGuard(t *testing.T) {
	t.Parallel()
	const guard = "TestEverySweepOnlyIntegrationDirIsListed"
	for _, tc := range []struct {
		diff string
		want bool
	}{
		{"A\x00internal/beads/newpkg/x_integration_test.go\x00", true},
		{"M\x00cmd/gt/x_test.go\x00", true},
		{"M\x00deploy/polecat/x_test.go\x00", true},
		{"M\x00internal/beads/newpkg/x.go\x00", false},
		{"D\x00internal/beads/newpkg/x_integration_test.go\x00", false},
		{unguarded, false},
	} {
		sel, err := GuardSelects(tc.diff, func(string) bool { return true })
		if err != nil {
			t.Fatalf("GuardSelects(%q): %v", tc.diff, err)
		}
		if got := slices.Contains(selection(sel, "internal/presubmit"), guard); got != tc.want {
			t.Errorf("GuardSelects(%q) selects internal/presubmit %s = %v, want %v", tc.diff, guard, got, tc.want)
		}
	}
}

// TestGuardSelectsTheParentWalkingGuards: a non-test Go file under internal/ is
// input to TestForgejotestOnlyImportedByTests, which walks the module from its
// parent, and a changed _test.go file is input to TestCheck in internal/mactests,
// which runs over every test file; a docs-only diff is the input of neither.
func TestGuardSelectsTheParentWalkingGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		diff, pkg, guard string
		want             bool
	}{
		{"M\x00internal/widget/widget.go\x00", "internal/forgejotest", "TestForgejotestOnlyImportedByTests", true},
		{"M\x00internal/mactests/mactests_test.go\x00", "internal/mactests", "TestCheck", true},
		{unguarded, "internal/forgejotest", "TestForgejotestOnlyImportedByTests", false},
		{unguarded, "internal/mactests", "TestCheck", false},
	} {
		sel, err := GuardSelects(tc.diff, func(string) bool { return true })
		if err != nil {
			t.Fatalf("GuardSelects(%q): %v", tc.diff, err)
		}
		if got := slices.Contains(selection(sel, tc.pkg), tc.guard); got != tc.want {
			t.Errorf("GuardSelects(%q) selects %s %s = %v, want %v", tc.diff, tc.pkg, tc.guard, got, tc.want)
		}
	}
}

// TestGuardSelectsTheImageRegistryGuard: a non-test Go file under
// internal/vmstart is input to TestImageRegistryBaseNotPrependedInSource, which
// walks the whole internal/ tree, so presubmit runs it; a docs-only diff is no
// input of the guard, so presubmit leaves it out.
func TestGuardSelectsTheImageRegistryGuard(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	const guard = "TestImageRegistryBaseNotPrependedInSource"
	for _, tc := range []struct {
		name string
		diff string
		want bool
	}{
		{"a non-test Go file under internal/vmstart", "M\x00internal/vmstart/registry.go\x00", true},
		{"a docs-only change", unguarded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := GuardSelects(tc.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tc.diff, err)
			}
			selected := false
			for _, s := range got {
				if s.Package == "internal/config" && slices.Contains(s.Tests, guard) {
					selected = true
				}
			}
			if selected != tc.want {
				t.Errorf("GuardSelects(%q) = %v; internal/config carries %s = %v, want %v", tc.diff, got, guard, selected, tc.want)
			}
		})
	}
}

// TestGuardSelectsATierSweepChangeRunsTheSweeprunnerShapeGuard: the daemon's
// tier_sweep.go is the file TestTierResultCarriesTheDaemonShape parses, so a
// change to it, or its deletion, selects the sweeprunner test; another daemon
// file does not.
func TestGuardSelectsATierSweepChangeRunsTheSweeprunnerShapeGuard(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	for _, tc := range []struct {
		name, diff string
		want       bool
	}{
		{"a change to tier_sweep.go", "M\x00internal/daemon/tier_sweep.go\x00", true},
		{"another daemon file", "M\x00internal/daemon/patrol.go\x00", false},
		{"a deletion of tier_sweep.go", "D\x00internal/daemon/tier_sweep.go\x00", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := GuardSelects(tc.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects: %v", err)
			}
			selected := false
			for _, s := range got {
				if s.Package == "internal/sweeprunner" && slices.Contains(s.Tests, "TestTierResultCarriesTheDaemonShape") {
					selected = true
				}
			}
			if selected != tc.want {
				t.Errorf("GuardSelects(%q) = %v; sweeprunner shape guard selected = %v, want %v", tc.diff, got, selected, tc.want)
			}
		})
	}
}

// TestGuardSelectsPolecatImageStandardDirOnDockerfile: a changed or deleted
// deploy/polecat/Dockerfile selects TestPolecatImageStandardDir.
func TestGuardSelectsPolecatImageStandardDirOnDockerfile(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	for diff, want := range map[string]bool{
		"M\x00deploy/polecat/Dockerfile\x00":  true,
		"D\x00deploy/polecat/Dockerfile\x00":  true,
		"M\x00deploy/polecat/go-floor.sh\x00": false,
	} {
		t.Run(diff, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", diff, err)
			}
			if got := slices.Contains(selection(sel, "internal/session"), "TestPolecatImageStandardDir"); got != want {
				t.Errorf("GuardSelects(%q) selects TestPolecatImageStandardDir = %v, want %v", diff, got, want)
			}
		})
	}
}

// selection returns the tests sel runs for pkg.
func selection(sel []GuardSelect, pkg string) []string {
	for _, s := range sel {
		if s.Package == pkg {
			return s.Tests
		}
	}
	return nil
}

// TestGuardSelectsRunsThePodengineTestOnlyOnTheFileItReads: the podengine
// always entry runs only its own test, so the package's judged entry is
// selected only when daemon_config.go changed; another config file and a diff
// no predicate names leave it out.
func TestGuardSelectsRunsThePodengineTestOnlyOnTheFileItReads(t *testing.T) {
	t.Parallel()
	const judged = "TestTierSweepGateIsTheRegistrySetting"
	for _, tc := range []struct {
		diff string
		want bool
	}{
		{"M\x00internal/config/daemon_config.go\x00", true},
		{"D\x00internal/config/daemon_config.go\x00", true},
		{"M\x00internal/config/agent.go\x00", false},
		{unguarded, false},
	} {
		sel, err := GuardSelects(tc.diff, func(string) bool { return true })
		if err != nil {
			t.Fatalf("GuardSelects(%q): %v", tc.diff, err)
		}
		if got := slices.Contains(selection(sel, "internal/podengine"), judged); got != tc.want {
			t.Errorf("GuardSelects(%q) selects %s = %v, want %v", tc.diff, judged, got, tc.want)
		}
	}
}

// TestGuardSelectsKeepsEveryEntryOfAPackageWithNoAlwaysEntry: a package with no
// always entry runs all its entries' tests once any entry trips, so an entry
// that tripped brings in one whose predicate misses the changed path (err
// wide). Only a package holding an always entry selects per entry.
func TestGuardSelectsKeepsEveryEntryOfAPackageWithNoAlwaysEntry(t *testing.T) {
	t.Parallel()
	// A Makefile change trips internal/cmd's command-tokens entry and not its
	// cluster-render one, which must still run.
	sel, err := GuardSelects("M\x00Makefile\x00", func(string) bool { return true })
	if err != nil {
		t.Fatalf("GuardSelects: %v", err)
	}
	var want []string
	for _, g := range treeWideGuards {
		if g.pkg == "internal/cmd" {
			want = append(want, g.tests...)
		}
	}
	sort.Strings(want)
	if got := selection(sel, "internal/cmd"); !slices.Equal(got, want) {
		t.Errorf("GuardSelects(Makefile) internal/cmd tests = %v, want every entry's %v", got, want)
	}
}

// TestGuardSelectsAClusterRenderChangeRunsTheBdGatewayRenderTests: the three
// internal/cmd cluster-render and runner-drift tests render deploy/k8s from the
// values internal/imagevalues writes, and two landings failed the Forgejo gate
// on them after presubmit left internal/cmd out as heavy. A diff
// under either path must select them; one outside both must not.
func TestGuardSelectsAClusterRenderChangeRunsTheBdGatewayRenderTests(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	required := []string{
		"TestTownClusterDriftReportsTheGateRunnersDindShareAndItsQuota",
		"TestClusterRenderBdGatewayWorkload",
		"TestClusterRenderBdGatewayTokenSecret",
	}
	internalCmdTests := func(t *testing.T, diff string) []string {
		t.Helper()
		sel, err := GuardSelects(diff, hasGo)
		if err != nil {
			t.Fatalf("GuardSelects(%q): %v", diff, err)
		}
		for _, s := range sel {
			if s.Package == "internal/cmd" {
				return s.Tests
			}
		}
		return nil
	}
	for _, diff := range []string{
		"M\x00deploy/k8s/forgejo-runner/runner.go\x00",
		"M\x00deploy/k8s/daemon/bdgateway.go\x00",
		"M\x00internal/imagevalues/imagevalues.go\x00",
	} {
		tests := internalCmdTests(t, diff)
		for _, name := range required {
			if !contains(tests, name) {
				t.Errorf("GuardSelects(%q) internal/cmd tests = %v; want %s among them", diff, tests, name)
			}
		}
	}
	// deploy/daemon is outside deploy/k8s, and the doc is outside both paths:
	// neither is input to the render tests.
	for _, diff := range []string{unguarded, "M\x00deploy/daemon/Dockerfile\x00"} {
		if tests := internalCmdTests(t, diff); tests != nil {
			t.Errorf("GuardSelects(%q) internal/cmd tests = %v; want none", diff, tests)
		}
	}
	// The selection sorts its names, so the stated order lives in the entry.
	for _, g := range treeWideGuards {
		if g.pkg != "internal/cmd" || g.judges == nil || !g.judges("deploy/k8s/forgejo-runner/runner.go") {
			continue
		}
		if !reflect.DeepEqual(g.tests, required) {
			t.Errorf("internal/cmd cluster-render entry tests = %v, want %v in that order", g.tests, required)
		}
		// A deletion selects it too: TestGuardSelectsDeletedDeployFile.
		return
	}
	t.Error("no internal/cmd entry judges deploy/k8s/forgejo-runner/runner.go")
}

// TestGuardSelectsDeletedDeployFile: the cluster-render and runner-drift tests
// import the Go packages under deploy/k8s and internal/imagevalues, so deleting
// a Go file there breaks their build. A deletion must select the same three
// tests a modification does.
func TestGuardSelectsDeletedDeployFile(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	const diff = "D\x00deploy/k8s/forgejo-runner/runner.go\x00"
	sel, err := GuardSelects(diff, hasGo)
	if err != nil {
		t.Fatalf("GuardSelects(%q): %v", diff, err)
	}
	var tests []string
	for _, s := range sel {
		if s.Package == "internal/cmd" {
			tests = s.Tests
			break
		}
	}
	for _, name := range []string{
		"TestTownClusterDriftReportsTheGateRunnersDindShareAndItsQuota",
		"TestClusterRenderBdGatewayWorkload",
		"TestClusterRenderBdGatewayTokenSecret",
	} {
		if !contains(tests, name) {
			t.Errorf("GuardSelects(%q) internal/cmd tests = %v; want %s among them", diff, tests, name)
		}
	}
}

// TestShellScriptAllowlistChangeRunsTheAllowlistControl: the clean-tree guard
// passes an allowlist edit only if the branch broke nothing, so the control
// that mutates the allowlist and expects the guard red is what a broken line
// trips. A branch that edits shell-scripts.txt has to run it.
func TestShellScriptAllowlistChangeRunsTheAllowlistControl(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	got, err := GuardSelects("M\x00internal/repoguard/shell-scripts.txt\x00", hasGo)
	if err != nil {
		t.Fatalf("GuardSelects: %v", err)
	}
	for _, s := range got {
		if s.Package != "internal/repoguard" {
			continue
		}
		for _, name := range s.Tests {
			if name == "TestIntegrationAllowlistRejectsRealTree" {
				return
			}
		}
		t.Fatalf("%s tests = %v; want the allowlist control among them", s.Package, s.Tests)
	}
	t.Fatalf("GuardSelects = %v; want internal/repoguard among them", got)
}

// TestEveryGuardIsSampled keeps the two lists in step: a guard package the
// sampler does not name has a selection path no test exercises.
func TestEveryGuardIsSampled(t *testing.T) {
	t.Parallel()
	sampled := map[string]bool{}
	for _, tc := range guardTriggers {
		sampled[tc.pkg] = true
	}
	for _, g := range treeWideGuards {
		if !sampled[g.pkg] {
			t.Errorf("treeWideGuards names %s, which guardTriggers does not sample", g.pkg)
		}
	}
	// A required test on a package the sampler does not name would never be
	// checked: the entry could drop the name and no test would see it.
	for pkg := range guardRequiredTests {
		if !sampled[pkg] {
			t.Errorf("guardRequiredTests names %s, which guardTriggers does not sample", pkg)
		}
	}
}

// TestEveryPathGuardHasAPredicate: a non-always entry needs a judges predicate
// to be selected, or presubmit never runs it. The always entries carry none by
// design.
func TestEveryPathGuardHasAPredicate(t *testing.T) {
	t.Parallel()
	for _, g := range treeWideGuards {
		if !g.always && g.judges == nil {
			t.Errorf("%s is not always and judges no path", g.pkg)
		}
	}
}

// TestGuardTable fails when an entry names a test function its package does
// not hold. A rename would otherwise turn the guard into a silent no-op: a
// presubmit run whose -run pattern matches no test passes with "no tests to
// run". The always entries had this check alone; a misspelled
// internal/config name in a path-selected entry showed it must cover every
// entry.
func TestGuardTable(t *testing.T) {
	t.Parallel()
	held := map[string]map[string]bool{}
	for _, g := range treeWideGuards {
		if held[g.pkg] == nil {
			held[g.pkg] = testFunctionsIn(t, g.pkg)
		}
		for _, name := range g.tests {
			if !held[g.pkg][name] {
				t.Errorf("%s names %s, which its test files do not hold", g.pkg, name)
			}
		}
	}
}

// testFunctionsIn returns the top-level functions the package's _test.go files
// declare, parsed from the tree the test runs in.
func testFunctionsIn(t *testing.T, pkg string) map[string]bool {
	t.Helper()
	dir := filepath.Join("..", "..", filepath.FromSlash(pkg))
	parsed, err := parser.ParseDir(token.NewFileSet(), dir, func(fi fs.FileInfo) bool {
		return strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parsing the test files of %s: %v", pkg, err)
	}
	names := map[string]bool{}
	for _, p := range parsed {
		for _, file := range p.Files {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
					names[fn.Name.Name] = true
				}
			}
		}
	}
	return names
}

func TestGuardSelectsRemovals(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }

	tests := []struct {
		name string
		diff string
		want string // the package that must be selected, "" for none
	}{
		{
			// A guard that reads a path directly fails when the path is gone.
			"deleting a session start file selects bdgate",
			"D\x00internal/crew/manager.go\x00",
			"internal/bdgate",
		},
		// A deleted test file runs testpolicy through its always entry, now
		// that the entry carries no removal predicate. TestGuardSelects asserts
		// it on a deletion record.
		{
			// The session policy tests read the file, so its removal fails them.
			"deleting the polecat policy selects session",
			"D\x00deploy/polecat/policy.yaml\x00",
			"internal/session",
		},
		{
			// The always entries still run; no path predicate selects a plan
			// doc, which the retired-name guard skips by name.
			"deleting a plan doc selects no path guard",
			"D\x00docs/plans/old.md\x00",
			"",
		},
		{
			// A guard that ratchets a baseline down fails on the rename away:
			// the file it counted no longer exists.
			"renaming away from agent prose selects cmdtree",
			"R100\x00internal/templates/roles/polecat.md.tmpl\x00internal/templates/roles/polecat.txt\x00",
			"internal/cmdtree",
		},
	}
	// The always entries run on every diff, so the rows below assert on the
	// guards the removal itself triggers.
	always := map[string]bool{}
	for _, g := range treeWideGuards {
		if g.always {
			always[g.pkg] = true
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			var pkgs []string
			for _, s := range sel {
				if always[s.Package] {
					continue
				}
				pkgs = append(pkgs, s.Package)
			}
			sort.Strings(pkgs)
			if tt.want == "" {
				if len(pkgs) != 0 {
					t.Errorf("GuardSelects(%q) = %v, want none", tt.diff, pkgs)
				}
				return
			}
			if !contains(pkgs, tt.want) {
				t.Errorf("GuardSelects(%q) = %v, want %s among them", tt.diff, pkgs, tt.want)
			}
		})
	}
}

// TestGuardSelectsGetwd: the os.Getwd ratchet runs when a non-test Go file
// changes, when its allowlist changes, and when a Go file is removed, since a
// deleted file can leave an allowlist entry that no longer calls os.Getwd. A
// change under internal/cmd that adds os.Getwd passed presubmit and failed the
// landing's ratchet.
// TestGuardSelectsDoctor: TestRoleOverridesHaveNoReader walks every non-test Go
// file in the repo root and stats go.mod, so the row's judge is true for each
// of them and selects the test; a changed test file or a docs file selects none.
func TestGuardSelectsDoctor(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	const roles = "TestRoleOverridesHaveNoReader"

	tests := []struct {
		name string
		diff string
		want bool // whether TestRoleOverridesHaveNoReader is selected
	}{
		{
			"a changed non-test Go file under internal selects the roles guard",
			"M\x00internal/daemon/patrol.go\x00",
			true,
		},
		{
			"a changed non-test Go file outside internal selects the roles guard",
			"M\x00cmd/gt/main.go\x00",
			true,
		},
		{
			"a removed Go file selects the roles guard",
			"D\x00internal/cmd/gone.go\x00",
			true,
		},
		{
			"a changed go.mod selects the roles guard",
			"M\x00go.mod\x00",
			true,
		},
		{
			"a changed test file selects no roles guard",
			"M\x00internal/cmd/seat_ship_cmd_test.go\x00",
			false,
		},
		{
			"a changed docs file selects no roles guard",
			"M\x00docs/reference.md\x00",
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			var got []string
			for _, s := range sel {
				if s.Package == "internal/doctor" {
					got = s.Tests
				}
			}
			if selected := contains(got, roles); selected != tt.want {
				t.Errorf("GuardSelects(%q) internal/doctor tests = %v; %s selected = %v, want %v", tt.diff, got, roles, selected, tt.want)
			}
		})
	}
}

func TestGuardSelectsGetwd(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	ratchet := []string{"TestGetwdAllowlistCanOnlyShrink", "TestNoDirectGetwd"}

	tests := []struct {
		name string
		diff string
		want []string // the internal/callercwd tests that must be selected, nil for none
	}{
		{
			"a changed internal/cmd Go file selects the ratchet",
			"M\x00internal/cmd/seat_ship_cmd.go\x00",
			ratchet,
		},
		{
			"a changed allowlist selects the ratchet",
			"M\x00internal/callercwd/testdata/getwd-allow.txt\x00",
			ratchet,
		},
		{
			"a removed Go file selects the ratchet",
			"D\x00internal/cmd/gone.go\x00",
			ratchet,
		},
		{
			"a changed test file selects no ratchet test",
			"M\x00internal/cmd/seat_ship_cmd_test.go\x00",
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			var got []string
			for _, s := range sel {
				if s.Package == "internal/callercwd" {
					got = s.Tests
				}
			}
			if tt.want == nil {
				if got != nil {
					t.Errorf("GuardSelects(%q) internal/callercwd tests = %v, want none", tt.diff, got)
				}
				return
			}
			for _, name := range tt.want {
				if !contains(got, name) {
					t.Errorf("GuardSelects(%q) internal/callercwd tests = %v, want %s among them", tt.diff, got, name)
				}
			}
		})
	}
}

// TestGuardSelectsDaemon: TestRetiredRunnerNameIsGoneFromCode walks every file
// under internal, cmd, deploy and docs (docs/plans aside) and skips _test.go,
// so the row is selected by a change or a deletion of exactly those files,
// since a deleted file can leave the walk no directory to open. A test file, a
// docs/plans file or a repo-root file selects nothing.
func TestGuardSelectsDaemon(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	const guard = "TestRetiredRunnerNameIsGoneFromCode"

	tests := []struct {
		name string
		diff string
		want bool // whether TestRetiredRunnerNameIsGoneFromCode is selected
	}{
		{
			"a changed Go file under internal selects the retired name guard",
			"M\x00internal/daemon/patrol.go\x00",
			true,
		},
		{
			"a changed Go file under cmd selects the retired name guard",
			"M\x00cmd/gt/main.go\x00",
			true,
		},
		{
			"a changed non-Go file under deploy selects the retired name guard",
			"M\x00deploy/k8s/daemon/daemon.yaml\x00",
			true,
		},
		{
			"a changed non-Go file under docs selects the retired name guard",
			"M\x00docs/reference.md\x00",
			true,
		},
		{
			"a changed test file selects no retired name guard",
			"M\x00internal/daemon/patrol_test.go\x00",
			false,
		},
		{
			"a changed docs/plans file selects no retired name guard",
			"M\x00docs/plans/old-plan.md\x00",
			false,
		},
		{
			"a changed repo-root file selects no retired name guard",
			"M\x00go.mod\x00",
			false,
		},
		{
			"a deleted non-Go file under deploy selects the retired name guard",
			"D\x00deploy/k8s/daemon/daemon.yaml\x00",
			true,
		},
		{
			"a deleted file under docs selects the retired name guard",
			"D\x00docs/reference.md\x00",
			true,
		},
		{
			"a deleted test file selects no retired name guard",
			"D\x00internal/daemon/patrol_test.go\x00",
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			var got []string
			for _, s := range sel {
				if s.Package == "internal/daemon" {
					got = s.Tests
				}
			}
			if selected := contains(got, guard); selected != tt.want {
				t.Errorf("GuardSelects(%q) internal/daemon tests = %v; %s selected = %v, want %v", tt.diff, got, guard, selected, tt.want)
			}
		})
	}
}

// TestGuardSelectsManifestdata: the internal/manifestdata row runs the pod
// town root guard when a non-test Go file under deploy, internal or cmd
// changes or is removed, and selects nothing for a file the walk never reads.
func TestGuardSelectsManifestdata(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	const guard = "TestNoLiteralPodTownRootOutsideTheConstant"

	tests := []struct {
		name string
		diff string
		want bool // whether TestNoLiteralPodTownRootOutsideTheConstant is selected
	}{
		{
			"a changed non-test Go file under internal selects the pod root guard",
			"M\x00internal/daemon/patrol.go\x00",
			true,
		},
		{
			"a changed non-test Go file under deploy selects the pod root guard",
			"M\x00deploy/k8s/daemon/daemon.go\x00",
			true,
		},
		{
			"a changed non-test Go file under cmd selects the pod root guard",
			"M\x00cmd/gt/main.go\x00",
			true,
		},
		{
			"a removed Go file selects the pod root guard",
			"D\x00deploy/k8s/forgejo-runner/runner.go\x00",
			true,
		},
		{
			"a changed test file selects no pod root guard",
			"M\x00internal/cmd/seat_ship_cmd_test.go\x00",
			false,
		},
		{
			"a changed docs file selects no pod root guard",
			"M\x00docs/reference.md\x00",
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			var got []string
			for _, s := range sel {
				if s.Package == "internal/manifestdata" {
					got = s.Tests
				}
			}
			if selected := contains(got, guard); selected != tt.want {
				t.Errorf("GuardSelects(%q) internal/manifestdata tests = %v; %s selected = %v, want %v", tt.diff, got, guard, selected, tt.want)
			}
		})
	}
}

// TestGuardSelectsCallercwdReaders: the row's judge is true for every file
// TestGuardPackagesDoNotReadTheVariable reads, the guard sources it names, the
// tap_guard files directly under internal/cmd, and the guardlint package with
// its baseline, and false for an unrelated file or a test file. The package
// fan-out that selects this test for any Go file is by design and is not
// asserted here.
func TestGuardSelectsCallercwdReaders(t *testing.T) {
	t.Parallel()
	tests := []struct {
		rel  string
		want bool // whether the row's judge must select the file
	}{
		{"internal/cmd/hook.go", true},
		{"internal/cmd/role.go", true},
		{"internal/cmd/signal_stop.go", true},
		{"internal/workspace/find.go", true},
		{"internal/cmd/tap_guard_dangerous.go", true},
		{"internal/guardlint/guardlint.go", true},
		{"internal/guardlint/baseline.txt", true},
		{"internal/cmd/seat_ship_cmd.go", false},
		{"internal/cmd/tap_guard_dangerous_test.go", false},
		{"internal/guardlint/guardlint_test.go", false},
		{"internal/cmdtree/cmdtree.go", false},
	}
	for _, tt := range tests {
		t.Run(tt.rel, func(t *testing.T) {
			t.Parallel()
			if got := callerReaderInput(tt.rel); got != tt.want {
				t.Errorf("callerReaderInput(%q) = %v, want %v", tt.rel, got, tt.want)
			}
		})
	}
}

// TestGuardSelectsRing: TestHoldSitesAreTheOnlyReaders walks every non-test Go
// file under internal/ except internal/ring, so a change to any of them selects
// it, and a deleted hold site fails its one-call-per-site check. A change to a
// test file, or to internal/ring itself, is not input to it.
func TestGuardSelectsRing(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	ring := []string{"TestHoldSitesAreTheOnlyReaders"}

	tests := []struct {
		name string
		diff string
		want []string // the internal/ring tests that must be selected, nil for none
	}{
		{
			"a changed non-test Go file under internal/ selects the hold-sites guard",
			"M\x00internal/daemon/standby.go\x00",
			ring,
		},
		{
			"a deleted hold site selects the hold-sites guard",
			"D\x00internal/dispatch/hold.go\x00",
			ring,
		},
		{
			"a changed test file under internal/ selects no hold-sites test",
			"M\x00internal/daemon/standby_test.go\x00",
			nil,
		},
		{
			"a changed file under internal/ring selects no hold-sites test",
			"M\x00internal/ring/hold.go\x00",
			nil,
		},
		{
			"a docs-only change selects no hold-sites test",
			"M\x00docs/testing.md\x00",
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			got := selection(sel, "internal/ring")
			if tt.want == nil {
				if got != nil {
					t.Errorf("GuardSelects(%q) internal/ring tests = %v, want none", tt.diff, got)
				}
				return
			}
			for _, name := range tt.want {
				if !contains(got, name) {
					t.Errorf("GuardSelects(%q) internal/ring tests = %v, want %s among them", tt.diff, got, name)
				}
			}
		})
	}
}

// TestGuardSelectsHosttools: TestRepoHostTools and TestRepoDarwinFiles walk every
// non-test Go file in the module and read the host-tools allowlist, so a change
// or deletion of a non-test Go file, and a change to the allowlist, select both.
// A deleted go.mod selects both too, since repoRoot stats it. A test file and a
// doc select neither.
func TestGuardSelectsHosttools(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return true }
	hostTools := []string{"TestRepoDarwinFiles", "TestRepoHostTools"}

	tests := []struct {
		name string
		diff string
		want []string // the internal/hosttools tests that must be selected, nil for none
	}{
		{
			"a changed non-test Go file selects both guards",
			"M\x00internal/daemon/patrol.go\x00",
			hostTools,
		},
		{
			"a deleted non-test Go file selects both guards",
			"D\x00internal/dispatch/hold.go\x00",
			hostTools,
		},
		{
			"a deleted go.mod selects both guards, since repoRoot stats it",
			"D\x00go.mod\x00",
			hostTools,
		},
		{
			"a changed allowlist selects both guards",
			"M\x00internal/hosttools/testdata/host-tools-allow.txt\x00",
			hostTools,
		},
		{
			"a changed test file selects no host-tools guard",
			"M\x00internal/hosttools/host_tools_guard_test.go\x00",
			nil,
		},
		{
			"a changed test file elsewhere selects no host-tools guard",
			"M\x00internal/daemon/standby_test.go\x00",
			nil,
		},
		{
			"a docs-only change selects no host-tools guard",
			"M\x00docs/architecture.md\x00",
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			if got := selection(sel, "internal/hosttools"); !slices.Equal(got, tt.want) {
				t.Errorf("GuardSelects(%q) internal/hosttools tests = %v, want %v", tt.diff, got, tt.want)
			}
		})
	}
}

func TestGuardSelectsSkipsMissingPackages(t *testing.T) {
	t.Parallel()
	hasGo := func(string) bool { return false }
	if got, err := GuardSelects("M\x00internal/templates/roles/polecat.md.tmpl\x00", hasGo); err != nil || got != nil {
		t.Errorf("GuardSelects = %v, %v, want nil when the guard package holds no Go", got, err)
	}
}

func TestPackageDirHasGo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "pkg/a.go", "package pkg\n")
	writeFile(t, root, "docs/readme.md", "x\n")
	writeFile(t, root, "nested/deep/b.go", "package deep\n")
	writeFile(t, root, "excluded/gen.go", "//go:build ignore\n\npackage gen\n")
	writeFile(t, root, "withtest/x_test.go", "package withtest\n")

	for dir, want := range map[string]bool{
		"pkg":      true,
		"docs":     false,
		"nested":   false, // only a subdirectory holds Go
		"missing":  false,
		"pkg/a.go": false, // a file, not a directory
		// Its only Go file a build constraint excludes: no package builds, so
		// `go test` of it fails rather than passing.
		"excluded": false,
		// A test file builds, so `go test` of the directory runs.
		"withtest": true,
	} {
		if got := PackageDirHasGo(root, dir); got != want {
			t.Errorf("PackageDirHasGo(%q) = %v, want %v", dir, got, want)
		}
	}
}

// A directory inside a nested module (its own go.mod below the repo root) is
// not a package of the root module: `go test ./tracker/store` from the root
// cannot build it, so presubmit must not select it. The gate and presubmit
// test those modules in their own directory (Makefile TESTED_MODULES).
func TestPackageDirHasGoSkipsNestedModules(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/root\n")
	writeFile(t, root, "pkg/a.go", "package pkg\n")
	writeFile(t, root, "tracker/go.mod", "module example.com/root/tracker\n")
	writeFile(t, root, "tracker/doc.go", "package tracker\n")
	writeFile(t, root, "tracker/store/s.go", "package store\n")
	writeFile(t, root, "plugins/x/go.mod", "module example.com/x\n")
	writeFile(t, root, "plugins/x/y/c.go", "package y\n")

	for dir, want := range map[string]bool{
		"pkg":           true,
		"tracker":       false, // the nested module's own root
		"tracker/store": false,
		"plugins/x/y":   false,
	} {
		if got := PackageDirHasGo(root, dir); got != want {
			t.Errorf("PackageDirHasGo(%q) = %v, want %v", dir, got, want)
		}
	}

	hasGo := func(dir string) bool { return PackageDirHasGo(root, dir) }
	got, err := ChangedPackages("M\x00tracker/store/s.go\x00M\x00pkg/a.go\x00M\x00tracker/go.mod\x00", hasGo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "pkg" {
		t.Errorf("ChangedPackages = %v, want only [pkg]: files in a nested module are not root packages", got)
	}
}

func contains(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// contentReader serves the named base and HEAD file contents and reports every
// other path absent, as a reader must for the side a change leaves without a
// file.
func contentReader(base, head map[string]string) ContentReader {
	return func(rel string, atHead bool) ([]byte, error) {
		files := base
		if atHead {
			files = head
		}
		if src, ok := files[rel]; ok {
			return []byte(src), nil
		}
		return nil, nil
	}
}

// commandTokensSelected reports whether sel runs internal/cmd's tests, which
// hold TestCommandTokensResolve.
func commandTokensSelected(sel []GuardSelect) bool {
	for _, s := range sel {
		if s.Package == "internal/cmd" {
			return true
		}
	}
	return false
}

// TestGuardCommandTokens: with a reader, the tokens guard runs for a non-cmd Go
// change exactly when the file's gt and bd invocations changed, and any read or
// scan failure fires it. With no reader it fires as it always has.
func TestGuardCommandTokens(t *testing.T) {
	t.Parallel()
	const (
		path     = "internal/daemon/patrol.go"
		moved    = "internal/daemon/moved.go"
		none     = "package daemon\n"
		sling    = "package daemon\n\nvar _ = exec.Command(\"gt\", \"sling\")\n"
		hook     = "package daemon\n\nvar _ = exec.Command(\"gt\", \"hook\")\n"
		unparsed = "package daemon {\n"
		// seamPath holds a bd seam call, which the scan reads only under
		// internal/beads/; seamSrc is the same source wherever it moves.
		seamPath = "internal/beads/x.go"
		seamSrc  = "package beads\n\nfunc f(b *Beads) { b.run(\"show\", \"x\") }\n"
	)
	tests := []struct {
		name string
		diff string
		read ContentReader
		want bool
	}{
		{"unchanged invocations", "M\x00" + path + "\x00", contentReader(map[string]string{path: sling}, map[string]string{path: sling}), false},
		{"changed invocation", "M\x00" + path + "\x00", contentReader(map[string]string{path: sling}, map[string]string{path: hook}), true},
		{"added file with an invocation", "A\x00" + path + "\x00", contentReader(nil, map[string]string{path: sling}), true},
		{"added file without one", "A\x00" + path + "\x00", contentReader(nil, map[string]string{path: none}), false},
		{"deleted file that had one", "D\x00" + path + "\x00", contentReader(map[string]string{path: sling}, nil), true},
		{"deleted file without one", "D\x00" + path + "\x00", contentReader(map[string]string{path: none}, nil), false},
		{"rename that changes one", "R100\x00" + path + "\x00" + moved + "\x00", contentReader(map[string]string{path: sling}, map[string]string{moved: hook}), true},
		{"rename that keeps them", "R100\x00" + path + "\x00" + moved + "\x00", contentReader(map[string]string{path: sling}, map[string]string{moved: sling}), false},
		{"rename out of internal/beads keeps a seam call's base", "R100\x00" + seamPath + "\x00" + moved + "\x00", contentReader(map[string]string{seamPath: seamSrc}, map[string]string{moved: seamSrc}), true},
		{"rename out to a path the judge does not read", "R100\x00" + seamPath + "\x00docs/x.go\x00", contentReader(map[string]string{seamPath: seamSrc}, nil), true},
		{"rename out of internal/cmd into a content path", "R100\x00internal/cmd/x.go\x00" + moved + "\x00", contentReader(map[string]string{"internal/cmd/x.go": none}, map[string]string{moved: none}), true},
		{"rename whose base reads back absent", "R100\x00" + path + "\x00" + moved + "\x00", contentReader(nil, map[string]string{moved: none}), true},
		{"scan error", "M\x00" + path + "\x00", contentReader(map[string]string{path: none}, map[string]string{path: unparsed}), true},
		{"unreadable file", "M\x00" + path + "\x00", func(string, bool) ([]byte, error) { return nil, errors.New("unreadable") }, true},
		{"Makefile still fires on its path", "M\x00Makefile\x00", contentReader(map[string]string{"Makefile": none}, map[string]string{"Makefile": none}), true},
		{"internal/cmd Go still fires on its path", "M\x00internal/cmd/root.go\x00", contentReader(map[string]string{"internal/cmd/root.go": none}, map[string]string{"internal/cmd/root.go": none}), true},
		{"a path the judge does not read", "M\x00docs/testing.md\x00", contentReader(nil, nil), false},
	}
	hasGo := func(string) bool { return true }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelectsWithContent(tt.diff, hasGo, tt.read)
			if err != nil {
				t.Fatalf("GuardSelectsWithContent(%q): %v", tt.diff, err)
			}
			if got := commandTokensSelected(sel); got != tt.want {
				t.Errorf("tokens guard selected = %t, want %t (selection %v)", got, tt.want, sel)
			}
		})
	}
}

// TestGuardCommandTokensNoReader pins GuardSelects's selection, with no
// content reader, for each status of a non-cmd Go file: only a path that exists
// after the change selects the tokens guard, so a deletion and a rename out do
// not.
func TestGuardCommandTokensNoReader(t *testing.T) {
	t.Parallel()
	const (
		path  = "internal/daemon/patrol.go"
		moved = "internal/daemon/moved.go"
	)
	tests := []struct {
		name string
		diff string
		want bool
	}{
		{"modified", "M\x00" + path + "\x00", true},
		{"added", "A\x00" + path + "\x00", true},
		{"renamed to another non-cmd Go path", "R100\x00" + path + "\x00" + moved + "\x00", true},
		{"deleted", "D\x00" + path + "\x00", false},
		{"renamed out to a non-Go path", "R100\x00" + path + "\x00docs/testing.txt\x00", false},
	}
	hasGo := func(string) bool { return true }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sel, err := GuardSelects(tt.diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", tt.diff, err)
			}
			if got := commandTokensSelected(sel); got != tt.want {
				t.Errorf("tokens guard selected = %t, want %t (selection %v)", got, tt.want, sel)
			}
		})
	}
}

// TestGuardSelectsNilReaderMatchesContentless: with no reader GuardSelects and
// GuardSelectsWithContent return the same selection for every status, and a
// content judge never runs.
func TestGuardSelectsNilReaderMatchesContentless(t *testing.T) {
	t.Parallel()
	diffs := []string{
		"M\x00internal/daemon/patrol.go\x00",
		"A\x00internal/daemon/patrol.go\x00",
		"D\x00internal/daemon/patrol.go\x00",
		"R100\x00internal/daemon/patrol.go\x00internal/daemon/moved.go\x00",
		"R100\x00internal/daemon/patrol.go\x00docs/testing.md\x00",
		"M\x00Makefile\x00",
	}
	hasGo := func(string) bool { return true }
	for _, diff := range diffs {
		t.Run(diff, func(t *testing.T) {
			t.Parallel()
			plain, err := GuardSelects(diff, hasGo)
			if err != nil {
				t.Fatalf("GuardSelects(%q): %v", diff, err)
			}
			contentless, err := GuardSelectsWithContent(diff, hasGo, nil)
			if err != nil {
				t.Fatalf("GuardSelectsWithContent(%q, nil): %v", diff, err)
			}
			if !reflect.DeepEqual(plain, contentless) {
				t.Errorf("nil-reader selection %v differs from GuardSelects %v", contentless, plain)
			}
		})
	}
}

// TestTreeWideGuardTripsWithoutReader: a content judge never runs without a
// reader, so a guard that has one answers by path alone.
func TestTreeWideGuardTripsWithoutReader(t *testing.T) {
	t.Parallel()
	g := treeWideGuard{
		judges:       func(rel string) bool { return false },
		contentPaths: commandTokenContent,
		judgesContent: func(string, string, ContentReader) bool {
			t.Error("judgesContent ran with no reader")
			return true
		},
	}
	if g.trips([]string{"internal/daemon/patrol.go"}, nil, nil) {
		t.Error("trips selected a path its judges rule does not name")
	}
	if g.trips(nil, []string{"internal/daemon/patrol.go"}, nil) {
		t.Error("trips selected a deletion its judges rule does not name")
	}
}

// sourceReadCalls are the calls whose string arguments name a file the test reads
// or the path it reads it from.
var sourceReadCalls = map[string]bool{
	"ParseFile": true, "ParseDir": true, "ReadFile": true, "ReadDir": true, "Open": true,
	"Stat": true, "Walk": true, "WalkDir": true, "Join": true,
}

// sourceReadLiterals returns the string literals of one test file that reach a
// read: an argument of a sourceReadCalls call, or a const or var identifier
// holding a literal that is one (a filepath.Join's segments are joined, since the
// path is built from them). A literal in a comment is not in the AST. Known
// misses, not holes: a := variable, a name shadowed in an inner block, a path built by concatenation or read through a
// helper, and a table-struct field passed to a read in a loop; the next such miss
// gets a row.
func sourceReadLiterals(f *ast.File) []string {
	unquote := func(e ast.Expr) (string, bool) {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(lit.Value)
		return v, err == nil
	}
	// held maps an identifier to the literal it holds, per scope: a function's own
	// consts and vars first, then the package-level ones, so two functions that
	// each declare p do not read each other's.
	declared := func(held map[string]string, n ast.Node) map[string]string {
		scope := maps.Clone(held)
		ast.Inspect(n, func(n ast.Node) bool {
			if spec, ok := n.(*ast.ValueSpec); ok {
				for i, name := range spec.Names {
					if i < len(spec.Values) {
						if v, ok := unquote(spec.Values[i]); ok {
							scope[name.Name] = v
						}
					}
				}
			}
			return true
		})
		return scope
	}
	pkgLevel := map[string]string{}
	for _, decl := range f.Decls {
		if _, isFunc := decl.(*ast.FuncDecl); !isFunc {
			pkgLevel = declared(pkgLevel, decl)
		}
	}
	var out []string
	for _, decl := range f.Decls {
		held := pkgLevel
		if fn, isFunc := decl.(*ast.FuncDecl); isFunc {
			held = declared(pkgLevel, fn)
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !sourceReadCalls[sel.Sel.Name] {
				return true
			}
			var segs []string
			for _, arg := range call.Args {
				v, ok := unquote(arg)
				if id, isID := arg.(*ast.Ident); isID {
					v, ok = held[id.Name]
				}
				if ok {
					out = append(out, v)
					segs = append(segs, v)
				}
			}
			if sel.Sel.Name == "Join" {
				out = append(out, path.Join(segs...))
			}
			return true
		})
	}
	return out
}

// uncoveredSourceReads scans every _test.go under internal/ and deploy/ in fsys for
// a read of an existing Go file of ANOTHER package (internal/x/y.go, ../x/y.go from
// the test's directory, or a Join that builds one). A pair is keyed by the test's
// own directory, so a test under deploy/<pkg> needs an entry for deploy/<pkg>.
// It returns "test file: path" for each one no guard in guards
// selects for that test's package, and separately for each such read in a file
// tagged //go:build integration: presubmit's unit tests do not run those and
// changed.go leaves them out on purpose (lint covers them), so they are exempt,
// and listed so the exemption cannot silently grow.
// Only an entry with a judges predicate covers a read: an always entry runs the
// tests it names, never the reading test, so it covers nothing.
// An error other than a missing target stops the scan.
func uncoveredSourceReads(fsys fs.FS, guards []treeWideGuard) (uncovered, exempt []string, err error) {
	scan := func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, "_test.go") {
			return err
		}
		src, err := fs.ReadFile(fsys, file)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		integration := strings.Contains(string(src[:min(len(src), 200)]), "//go:build integration")
		pkg := path.Dir(file)
		for _, name := range sourceReadLiterals(f) {
			target := name
			if strings.HasPrefix(name, "../") {
				target = path.Join(pkg, name)
			} else if i := strings.Index(name, "internal/"); i >= 0 {
				target = name[i:]
			}
			if !strings.HasSuffix(target, ".go") || !strings.HasPrefix(target, "internal/") || path.Dir(target) == pkg {
				continue
			}
			if _, err := fs.Stat(fsys, target); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return fmt.Errorf("%s reads %s: %w", file, target, err)
			}
			pair := file + ": " + target
			covered := slices.ContainsFunc(guards, func(g treeWideGuard) bool {
				return g.pkg == pkg && g.judges != nil && g.trips([]string{target}, nil, nil)
			})
			switch {
			case covered || slices.Contains(uncovered, pair) || slices.Contains(exempt, pair):
			case integration:
				exempt = append(exempt, pair)
			default:
				uncovered = append(uncovered, pair)
			}
		}
		return nil
	}
	for _, top := range []string{"internal", "deploy"} {
		if err = fs.WalkDir(fsys, top, scan); err != nil {
			break
		}
	}
	return uncovered, exempt, err
}

// permissionDeniedFS fails statting the target with a permission error, as a target
// the scan cannot stat would.
type permissionDeniedFS struct{ fstest.MapFS }

func (f permissionDeniedFS) Stat(name string) (fs.FileInfo, error) {
	if name == "internal/other/o.go" {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrPermission}
	}
	return f.MapFS.Stat(name)
}

// TestTreeWideGuardsCoverEverySourceReadingTest: a test that reads a Go file of
// another package must have a treeWideGuards entry that judges that file, or a
// change to the file passes presubmit and fails the gate (gt-jie24r did). The real
// tree must be covered, and the integration-tier exemption is exactly the three
// reads measured on 2026-11-21; the fixture rows pin what the scan counts.
func TestTreeWideGuardsCoverEverySourceReadingTest(t *testing.T) {
	t.Parallel()
	uncovered, exempt, err := uncoveredSourceReads(os.DirFS("../.."), treeWideGuards)
	if err != nil {
		t.Fatalf("scanning the real tree: %v", err)
	}
	if len(uncovered) != 0 {
		t.Errorf("tests read another package's source with no treeWideGuards entry for it (add one in changed.go):\n%s", strings.Join(uncovered, "\n"))
	}
	wantExempt := []string{
		"internal/done/done_revert_check_integration_test.go: internal/cmd/polecat.go",
		"internal/done/done_revert_check_integration_test.go: internal/slot/main_test.go",
		"internal/makegate/testintegration_integration_test.go: internal/cmd/scheduler_integration_test.go",
	}
	slices.Sort(exempt)
	if !slices.Equal(exempt, wantExempt) {
		t.Errorf("integration-tier reads exempt from the guard table = %q, want exactly %q (a new one needs a guard entry or a reason here)", exempt, wantExempt)
	}
	// tree is a fixture with one reader test (src is the whole file), a file of its
	// own package and a file of another. The deploy/ test reads nothing; it keeps the
	// deploy/ walk root present, so a row with no deploy read is not an error.
	tree := func(src string) fstest.MapFS {
		return fstest.MapFS{
			"internal/reader/r_test.go":   {Data: []byte(src)},
			"internal/reader/own.go":      {Data: []byte("package reader\n")},
			"internal/other/o.go":         {Data: []byte("package other\n")},
			"deploy/k8s/daemon/d_test.go": {Data: []byte("package daemon\n")},
		}
	}
	const pk = "package reader\n"
	covering := []treeWideGuard{{pkg: "internal/reader", judges: func(rel string) bool { return rel == "internal/other/o.go" }}}
	alwaysOnly := []treeWideGuard{{pkg: "internal/reader", tests: []string{"TestAlwaysRuns"}, always: true}}
	pair := []string{"internal/reader/r_test.go: internal/other/o.go"}
	for _, tc := range []struct {
		name       string
		body       string
		guards     []treeWideGuard
		want       []string
		wantExempt []string
	}{
		{"a read with no entry", pk + "func f() { os.ReadFile(\"../other/o.go\") }\n", nil, pair, nil},
		{"the same read with an entry", pk + "func f() { os.ReadFile(\"internal/other/o.go\") }\n", covering, nil, nil},
		{"a read with only an always entry", pk + "func f() { os.ReadFile(\"../other/o.go\") }\n", alwaysOnly, pair, nil},
		{"the same read with a judging entry", pk + "func f() { os.ReadFile(\"../other/o.go\") }\n", covering, nil, nil},
		{"a read through a const", pk + "const p = \"../other/o.go\"\nfunc f() { parser.ParseFile(nil, p, nil, 0) }\n", nil, pair, nil},
		{"a path built by Join", pk + "func f() { os.ReadFile(filepath.Join(root, \"internal\", \"other\", \"o.go\")) }\n", nil, pair, nil},
		{"a Join with a const segment", pk + "const dir = \"other\"\nfunc f() { os.ReadFile(filepath.Join(root, \"internal\", dir, \"o.go\")) }\n", nil, pair, nil},
		{"two functions each declaring p", pk + "func a() { const p = \"../other/o.go\"; os.ReadFile(p) }\nfunc b() { const p = \"../reader/own.go\"; os.ReadFile(p) }\n", nil, pair, nil},
		{"a literal that is data, never read", pk + "var fixture = \"internal/other/o.go\"\n", nil, nil, nil},
		{"a file of the test's own package", pk + "func f() { os.ReadFile(\"internal/reader/own.go\") }\n", nil, nil, nil},
		{"a path named in a comment only", pk + "// reads ../other/o.go\nfunc f() { os.ReadFile(\"x\") }\n", nil, nil, nil},
		{"an integration-tier file", "//go:build integration\n\n" + pk + "func f() { os.ReadFile(\"../other/o.go\") }\n", nil, nil, pair},
	} {
		got, gotExempt, err := uncoveredSourceReads(tree(tc.body), tc.guards)
		if err != nil || !slices.Equal(got, tc.want) || !slices.Equal(gotExempt, tc.wantExempt) {
			t.Errorf("%s: uncovered = %q, exempt = %q, err %v; want %q and %q", tc.name, got, gotExempt, err, tc.want, tc.wantExempt)
		}
	}
	// A test under deploy/ reads the same way. Its pair is keyed by deploy/k8s/daemon,
	// so only an entry for that package covers it: the production table's
	// TestClaudeDirGoneGuard entry does, and an entry for an internal package does not.
	deployTree := func(src string) fstest.MapFS {
		return fstest.MapFS{
			"deploy/k8s/daemon/d_test.go": {Data: []byte(src)},
			"internal/other/o.go":         {Data: []byte("package other\n")},
		}
	}
	deployRead := "package daemon\n\nfunc f() { os.ReadFile(\"../../../internal/other/o.go\") }\n"
	deployPair := []string{"deploy/k8s/daemon/d_test.go: internal/other/o.go"}
	otherPkg := []treeWideGuard{{pkg: "internal/reader", judges: func(rel string) bool { return rel == "internal/other/o.go" }}}
	for _, tc := range []struct {
		name   string
		guards []treeWideGuard
		want   []string
	}{
		{"a deploy test's read with no entry", nil, deployPair},
		{"the same read with the production table", treeWideGuards, nil},
		{"the same read with an entry for an internal package", otherPkg, deployPair},
	} {
		got, _, err := uncoveredSourceReads(deployTree(deployRead), tc.guards)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: uncovered = %q, err %v; want %q", tc.name, got, err, tc.want)
		}
	}
	// A tree with no deploy/ root is a refusal, not a clean scan of nothing.
	noDeploy := fstest.MapFS{"internal/other/o.go": {Data: []byte("package other\n")}}
	if _, _, err := uncoveredSourceReads(noDeploy, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a tree with no deploy/ root: err = %v, want the missing root, not a clean scan", err)
	}
	denied := permissionDeniedFS{tree(pk + "func f() { os.ReadFile(\"../other/o.go\") }\n")}
	if _, _, err := uncoveredSourceReads(denied, nil); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a target that cannot be statted: err = %v, want the permission error, not a skipped read", err)
	}
}
