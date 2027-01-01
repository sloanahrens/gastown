package land

import (
	"errors"
	"go/build"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/steveyegge/gastown/internal/cmdtree"
)

// NameStatusArgs is the `git diff` argument list every name-status reader
// runs: -z, so git writes each path as it is and never octal-quotes a
// non-ASCII name. The revs go after it.
func NameStatusArgs(revs ...string) []string {
	return append([]string{"diff", "--name-status", "-z", "-M"}, revs...)
}

// ChangedPackages maps `git diff --name-status -z -M` output to the Go package
// directories whose tests the change can affect, sorted and relative to the
// repo root ("internal/land", never "./internal/land"). It returns an error
// for output that is not NUL-separated, rather than selecting nothing.
//
// A .go file names its own directory, unless it sits in one the go tool skips
// (testdata, or a name beginning with "." or "_"): a .go file there is a
// fixture, not a package member, and names the owning package like any other
// fixture. A file of any other kind (an embedded template, a
// fixture) names the nearest ancestor directory that holds Go files, because
// that package is the one that reads it; a file with no such ancestor, such as
// docs/x.md, names nothing. Both sides of a rename and a deleted file count,
// so a package that lost a file is still tested. A directory with no Go files
// left is dropped: `go test` of a deleted package is an error, not a pass.
//
// The guards that judge paths outside their own package are GuardSelects,
// not this: testing the package a guard file lives in would run its whole
// suite, minutes of it in internal/cmd and internal/polecat.
//
// hasGo reports whether a repo-relative directory holds a non-test or test
// .go file; tests replace it, PackageDirHasGo is the real one.
func ChangedPackages(nameStatus string, hasGo func(dir string) bool) ([]string, error) {
	seen := map[string]bool{}
	err := eachChange(nameStatus, func(_, now, gone []string) {
		for _, files := range [][]string{now, gone} {
			for _, file := range files {
				if dir := owningPackage(file, hasGo); dir != "" {
					seen[dir] = true
				}
			}
		}
	})
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(seen))
	for d := range seen {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs, nil
}

// GuardSelect names the tree-wide guard tests one package contributes to
// presubmit: the package directory and the test functions to run there.
type GuardSelect struct {
	Package string
	Tests   []string
}

// ContentReader returns one version of a repo-relative changed file: head
// selects HEAD's, false the base's. An absent file is nil bytes and no error; a
// file that cannot be read is an error, which fires the guard.
type ContentReader func(rel string, head bool) ([]byte, error)

// GuardSelects returns the tree-wide guard tests whose inputs nameStatus
// changed and the guards every non-empty diff runs, sorted by package. An
// empty diff returns nil, and a guard whose package holds no Go is left out.
// It supplies no ContentReader, so every guard answers by path alone and a
// guard without a removal rule is selected only by a path that exists after the
// change: a deletion or a rename out selects nothing. GuardSelectsWithContent takes the reader a removal rule needs.
func GuardSelects(nameStatus string, hasGo func(dir string) bool) ([]GuardSelect, error) {
	return GuardSelectsWithContent(nameStatus, hasGo, nil)
}

// GuardSelectsWithContent is GuardSelects with a reader for each changed
// file's two versions. A reader only narrows the one set of paths a guard names
// in contentPaths: a record there selects the tokens guard when its gt and bd
// invocations changed, judged from the base version for a deletion
// or a rename out. Every other path rule is unchanged, so a record a path
// selects without a reader still selects with one, including a rename out of a
// path-judged file. With a nil reader the result is GuardSelects's.
func GuardSelectsWithContent(nameStatus string, hasGo func(dir string) bool, read ContentReader) ([]GuardSelect, error) {
	tripped := make([]bool, len(treeWideGuards))
	err := eachChange(nameStatus, func(_, now, gone []string) {
		for i, g := range treeWideGuards {
			if !tripped[i] && hasGo(g.pkg) && g.trips(now, gone, read) {
				tripped[i] = true
			}
		}
	})
	if err != nil {
		return nil, err
	}
	// A package runs every entry's tests once any entry trips, since the entry
	// that tripped can share an input with one whose predicate misses the
	// changed path (err wide). A package holding an always entry selects only
	// its tripped entries: the always entry already selects the package on
	// every non-empty diff, so the union would put every other entry's tests on
	// every diff.
	trippedPkg := map[string]bool{}
	alwaysPkg := map[string]bool{}
	for i, g := range treeWideGuards {
		if g.always {
			alwaysPkg[g.pkg] = true
		}
		if tripped[i] {
			trippedPkg[g.pkg] = true
		}
	}
	tests := map[string][]string{}
	for i, g := range treeWideGuards {
		if tripped[i] || (trippedPkg[g.pkg] && !alwaysPkg[g.pkg]) {
			tests[g.pkg] = append(tests[g.pkg], g.tests...)
		}
	}
	if len(tests) == 0 {
		return nil, nil
	}
	sel := make([]GuardSelect, 0, len(tests))
	for pkg := range tests {
		names := tests[pkg]
		sort.Strings(names)
		sel = append(sel, GuardSelect{Package: pkg, Tests: names})
	}
	sort.Slice(sel, func(i, j int) bool { return sel[i].Package < sel[j].Package })
	return sel, nil
}

func anyJudged(g treeWideGuard, files []string) bool {
	for _, file := range files {
		if g.judges(file) {
			return true
		}
	}
	return false
}

// ChangedPaths returns every path `git diff --name-status -z` names, both
// sides of a rename or copy, cleaned and slash-separated. A tree-wide guard
// reads the same records the package and guard selection read.
func ChangedPaths(nameStatus string) ([]string, error) {
	var paths []string
	err := eachChange(nameStatus, func(names, _, _ []string) {
		paths = append(paths, names...)
	})
	if err != nil {
		return nil, err
	}
	return paths, nil
}

// errNotNUL is returned for name-status output that has tab or newline
// separators and no NUL: `git diff --name-status` without -z. Read as NUL
// records it names no path, so package selection would fail open and select
// nothing; the caller fails instead.
var errNotNUL = errors.New("name-status output is not NUL-separated: run git diff with -z")

// eachChange calls fn once per `git diff --name-status -z` record with every
// path the record names, the paths that exist after the change and the paths
// it removed: a guard that judges the tree as it will stand reads the second,
// a guard that ratchets a baseline down reads the third.
//
// A copy's source is unchanged, so only its destination is now or gone, but
// the source is still in names. A rename names both sides and a deletion only
// the removed path.
//
// With -z, git writes each field NUL-terminated and never quotes a name, so a
// path holding a non-ASCII byte, a tab or a quote arrives as written. Without
// -z git quotes such a path ("caf\303\251.go") and the .go suffix is lost.
func eachChange(nameStatus string, fn func(names, now, gone []string)) error {
	if !strings.Contains(nameStatus, "\x00") && strings.ContainsAny(nameStatus, "\t\n") {
		return errNotNUL
	}
	// Fields alternate: a status (M, A, D, R100, C75 ...), then one path, or
	// old and new for a rename or copy. An empty status is skipped: a trailing
	// NUL leaves one. A record cut short, with no path or an empty one, ends
	// the scan: no later record can be read past it.
	fields := strings.Split(nameStatus, "\x00")
	for i := 0; i < len(fields); {
		status := fields[i]
		if status == "" {
			i++
			continue
		}
		n := 1
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			n = 2
		}
		if i+n >= len(fields) || !completePaths(fields[i+1:i+1+n]) {
			break
		}
		names := make([]string, 0, n)
		for _, f := range fields[i+1 : i+1+n] {
			names = append(names, path.Clean(filepath.ToSlash(f)))
		}
		i += 1 + n
		switch {
		case strings.HasPrefix(status, "D"):
			fn(names, nil, names)
		case strings.HasPrefix(status, "R"):
			fn(names, names[1:], names[:1])
		case strings.HasPrefix(status, "C"):
			fn(names, names[1:], nil)
		default:
			fn(names, names, nil)
		}
	}
	return nil
}

// completePaths reports whether every path field of a record is present and
// non-empty.
func completePaths(paths []string) bool {
	for _, p := range paths {
		if p == "" {
			return false
		}
	}
	return true
}

// owningPackage is the package directory file belongs to, or "".
func owningPackage(file string, hasGo func(dir string) bool) string {
	file = path.Clean(filepath.ToSlash(file))
	dir := path.Dir(file)
	if strings.HasSuffix(file, ".go") && !isFixtureDir(dir) {
		if hasGo(dir) {
			return dir
		}
		return ""
	}
	for ; dir != "." && dir != "/"; dir = path.Dir(dir) {
		if !isFixtureDir(dir) && hasGo(dir) {
			return dir
		}
	}
	return ""
}

// isFixtureDir reports whether dir is not a package directory, mirroring the
// go tool: `./...` skips a directory named testdata and one whose name begins
// with "." or "_". A .go file there is a fixture, not a package member, so it
// maps to the package that reads it — and a directory the go tool skips must
// never be handed to `go test`, which cannot build it.
func isFixtureDir(dir string) bool {
	if dir == "." || dir == "/" {
		return false
	}
	for _, elem := range strings.Split(dir, "/") {
		if elem == "testdata" || strings.HasPrefix(elem, ".") || strings.HasPrefix(elem, "_") {
			return true
		}
	}
	return false
}

// PackageDirHasGo reports whether repoRoot/dir holds a .go file a build
// constraint does not exclude and belongs to the root module. A directory
// inside a nested module (a go.mod in it or above it, below repoRoot) is not
// one: `go test` from the root cannot build it, and the Makefile tests those
// modules in their own directory. A directory whose only Go files the build
// excludes is not one either: it holds no package, and `go test` of it fails
// with "build constraints exclude all Go files".
func PackageDirHasGo(repoRoot, dir string) bool {
	if inNestedModule(repoRoot, dir) {
		return false
	}
	full := filepath.Join(repoRoot, filepath.FromSlash(dir))
	entries, err := os.ReadDir(full)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		match, err := build.Default.MatchFile(full, e.Name())
		if err != nil {
			// A file the build cannot judge is kept: `go test` of the directory
			// reports it, and dropping the directory would hide the failure.
			return true
		}
		if match {
			return true
		}
	}
	return false
}

// inNestedModule reports whether dir, or an ancestor of it below repoRoot,
// holds a go.mod: the directory then belongs to that module, not the root's.
func inNestedModule(repoRoot, dir string) bool {
	for d := path.Clean(filepath.ToSlash(dir)); d != "." && d != "/"; d = path.Dir(d) {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(d), "go.mod")); err == nil {
			return true
		}
	}
	return false
}

// treeWideGuards are the repo's guard tests that read paths outside their own
// package, each with the inputs that make it fail. presubmit runs the guard
// tests a branch's changed paths trigger, so a branch that breaks one learns
// it in seconds rather than at the landing gate minutes later.
//
// Add an entry when a test reads a file its own package does not own, with
// the paths it reads. Err wide: a predicate wider than the test only costs a
// guard run, while a narrower one is the miss this table exists to close.
//
// A guard that scans the whole tree has no path predicate that can stand for
// it — every file is its input, and the file that breaks it may be new — so an
// always entry runs on every non-empty diff whatever the branch touched.
// Every presubmit pays that cost, so an entry earns its place
// only with a landing miss the path predicates could not catch. An always
// entry carries neither judges nor removal: it runs on every non-empty diff,
// so a predicate it can never consult would be dead configuration.
//
// Left out on purpose: internal/guardlint, docs-lint and repo-guards (make
// lint already runs them before presubmit tests anything); internal/config's
// env-read guard, which the table triggers by path, so widen it only if a bead
// shows a miss; the rest of internal/cmd's guard tests, slow to compile and not
// shown to be tree-wide — its cluster-render and runner-drift tests are in on
// purpose, since two landings failed the gate on them (runs 13463 and 12995); the
// repoguard and docslint integration tests (build tag
// integration, covered by lint). None of the always entries needs Docker, the
// network or the Dolt container.
//
// removal marks a guard a deletion can fail: one that ratchets a baseline
// down (a vanished entry is stale) or opens a path that must exist. A guard
// that judges only the new content of a file cannot fail on a removal.
var treeWideGuards = []treeWideGuard{
	{
		// The sandbox policy is data the openshell backend sends with every
		// sandbox, and TestPolecatImageStandardDir pins what the polecat image
		// puts under /etc/gt. Both read their files, so a deletion fails.
		pkg:   "internal/session",
		tests: []string{"TestPolecatPolicyAllowsOnlyTheReviewedEgress", "TestPolecatPolicyLetsOnlyNodeReachTheNpmRegistryAndFonts", "TestPolecatImageStandardDir"},
		judges: func(rel string) bool {
			return rel == "deploy/polecat/policy.yaml" || rel == "deploy/polecat/Dockerfile"
		},
		removal: true,
	},
	{
		// TestSecretsManifestNamesAreSecretShaped reads the secrets manifest's
		// names against townstate.SecretShape, so a branch that adds a secret
		// with an odd name runs the guard that refuses it. The test reads the
		// file, so deleting it fails the test too.
		pkg:     "internal/townstate",
		tests:   []string{"TestSecretsManifestNamesAreSecretShaped"},
		judges:  func(rel string) bool { return rel == "deploy/daemon/secrets.yaml" },
		removal: true,
	},
	{
		// TestTierResultCarriesTheDaemonShape parses tierSweepTierResult out of the
		// daemon's tier_sweep.go and holds sweeprunner.TierResult to its fields, so a
		// field added there fails a package the change does not touch: gt-jie24r
		// passed presubmit twice and failed the gate. Deleting the file fails the
		// test too.
		pkg:     "internal/sweeprunner",
		tests:   []string{"TestTierResultCarriesTheDaemonShape"},
		judges:  func(rel string) bool { return rel == "internal/daemon/tier_sweep.go" },
		removal: true,
	},
	{
		// TestEverySweepOnlyIntegrationDirIsListed reads every test file under
		// internal, cmd and deploy, so an integration test that imports pgtest
		// in any of them is its input: a directory missing from
		// sweepOnlyIntegrationDirs fails it before post-land runs the tests
		// without PostgreSQL. A deleted file cannot fail it.
		pkg:   "internal/presubmit",
		tests: []string{"TestEverySweepOnlyIntegrationDirIsListed"},
		judges: func(rel string) bool {
			return strings.HasSuffix(rel, "_test.go") &&
				(strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "cmd/") || strings.HasPrefix(rel, "deploy/"))
		},
	},
	{
		// TestHookTestsPatternMatchesATest reads the hook rule package's test
		// files under internal/makegate, so a rename that silences a hook
		// pattern fails it; a deletion can fail it too.
		pkg:     "internal/presubmit",
		tests:   []string{"TestHookTestsPatternMatchesATest"},
		judges:  func(rel string) bool { return strings.HasPrefix(rel, "internal/makegate/") },
		removal: true,
	},
	// The always entries: guards that scan the whole tree, so no path
	// predicate can name their input, and a new file is exactly the change
	// that breaks them. Every non-empty diff runs them.
	{
		// TestRepoMayorRig walks every non-test Go file in the repo and holds
		// the <rig>/mayor/rig uses it finds equal to the allowlist.
		// A deleted file counts: its allowlist entry is stale once the use is
		// gone. The allowlist itself is its input too.
		pkg:    "internal/mayorrig",
		tests:  []string{"TestRepoMayorRig"},
		always: true,
	},
	{
		// TestEveryEngineSiteHasARowPerFunction scans every non-test Go file
		// under internal/ for a docker exec site and holds
		// docs/design/pod-engine.md's inventory to one row per site.
		// A deletion counts: the guard opens each file the
		// inventory cites.
		pkg:    "internal/podengine",
		tests:  []string{"TestEveryEngineSiteHasARowPerFunction"},
		always: true,
	},
	{
		// TestTierSweepGateIsTheRegistrySetting reads
		// internal/config/daemon_config.go for the field the document's tier
		// sweep rows cite, so a change to it must run the test. The package's
		// always entry runs only its own test, so the read needs an entry.
		// A deletion counts: the test opens the file.
		pkg:     "internal/podengine",
		tests:   []string{"TestTierSweepGateIsTheRegistrySetting"},
		judges:  func(rel string) bool { return rel == "internal/config/daemon_config.go" },
		removal: true,
	},
	{
		// TestPolicy, TestUnitTierMain, TestDockerTier and friends walk every
		// package directory in the module, so they judge test files the
		// branch never touches. A deletion counts: the lists they
		// ratchet (unconverted.txt and the rest) go stale when the last test
		// file of a listed package is removed with it.
		//
		// TestUnionMergeOnlyOnGrowOnlyLists reads the repo-root .gitattributes
		// and the lists it marks merge=union, so those paths are inputs too.
		//
		// always: its input is every test file in the tree.
		pkg: "internal/testpolicy",
		tests: []string{"TestPolicy", "TestUnitTierMain", "TestAllowedTools", "TestRealGit",
			"TestGitFree", "TestDockerTier", "TestUnionMergeOnlyOnGrowOnlyLists"},
		always: true,
	},
	{
		// The agent prose allowlist scans templates, formula prose and the
		// hints gt's commands print, and its baseline only shrinks.
		pkg:     "internal/cmdtree",
		tests:   []string{"TestAgentProseBdAllowlist"},
		judges:  agentProse,
		removal: true,
	},
	{
		// TestAgentFormulasTeachJSONForBeadReads lives in internal/formula but
		// reads the polecat prime output in internal/cmd, so a change to that
		// file must run it. The test opens the file, so deleting it fails the
		// test too.
		pkg:     "internal/formula",
		tests:   []string{"TestAgentFormulasTeachJSONForBeadReads"},
		judges:  func(rel string) bool { return rel == "internal/cmd/prime_output.go" },
		removal: true,
	},
	{
		// TestCommandTokensResolve scans the same tree through ScanRepo and
		// TestMakefileHandsTheContainerOptInToTheSuite reads the Makefile.
		// Non-cmd Go under internal/ or cmd/ (contentPaths) is left to its
		// gt and bd invocations when a reader is supplied, so an edit that
		// changes none of them skips the test's build; Go under
		// internal/cmd and every other path keep their path rule.
		pkg:           "internal/cmd",
		tests:         []string{"TestCommandTokensResolve", "TestMakefileHandsTheContainerOptInToTheSuite"},
		judges:        func(rel string) bool { return rel == "Makefile" || commandTreeInputs(rel) },
		contentPaths:  commandTokenContent,
		judgesContent: commandTokensChanged,
	},
	{
		// The cluster-render and runner-drift tests render deploy/k8s from the
		// values internal/imagevalues writes, but live in internal/cmd, which
		// presubmit leaves out as heavy. Two landings reached the Forgejo gate
		// having broken them (runs 13463 and 12995: the dind share drift, and
		// the bd gateway workload and its token secret). -run keeps the run to
		// these three tests; the cost is compiling the internal/cmd test
		// binary (about 10 to 30 seconds), paid only by a diff under these two
		// paths. A deletion counts too: the tests import the Go packages under
		// both paths, so a removed file there can break their build.
		// The rest of internal/cmd's guard tests stay out.
		pkg: "internal/cmd",
		tests: []string{
			"TestTownClusterDriftReportsTheGateRunnersDindShareAndItsQuota",
			"TestClusterRenderBdGatewayWorkload",
			"TestClusterRenderBdGatewayTokenSecret",
		},
		judges: func(rel string) bool {
			return strings.HasPrefix(rel, "deploy/k8s/") || strings.HasPrefix(rel, "internal/imagevalues/")
		},
		removal: true,
	},
	{
		// TestGTPinMatchesTheSharedBuildArgv pins the daemon image's gt build
		// against the shared argv helper the polecat context command also uses;
		// the polecat side's own call is pinned in internal/polecat/imagectx.
		// The Dockerfile tests read the daemon image's Dockerfile, whose
		// deletion they fail on.
		pkg: "internal/daemonimage",
		tests: []string{"TestGTPinMatchesTheSharedBuildArgv", "TestDaemonDockerfileHasNoBuildStep",
			"TestDaemonDockerfileFetchesNothingAndInstallsOnlyThePackages",
			"TestDaemonDockerfileCopiesOnlyTheBinariesAndDolt", "TestDaemonDockerfileMatchesTheImageTable"},
		judges:  func(rel string) bool { return rel == "deploy/daemon/Dockerfile" },
		removal: true,
	},
	{
		// TestHelperRunsAsTheDaemonImageDoes reads the same Dockerfile to hold
		// the seed helper's pinned user to the user the image runs as.
		pkg:     "deploy/k8s/daemon",
		tests:   []string{"TestHelperRunsAsTheDaemonImageDoes"},
		judges:  func(rel string) bool { return rel == "deploy/daemon/Dockerfile" },
		removal: true,
	},
	{
		// TestClaudeDirGoneGuard walks internal/ and deploy/ for the two retired
		// flag names, so a non-test Go file under either root can break it: one
		// that names a flag, or the deletion of the refusal's file. The source-read
		// scan cannot see that file's read (it is a constant passed through
		// FromSlash), so this entry is what judges it.
		pkg:   "deploy/k8s/daemon",
		tests: []string{"TestClaudeDirGoneGuard"},
		judges: func(rel string) bool {
			return nonTestGo(rel) && (strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "deploy/"))
		},
		removal: true,
	},
	{
		// TestPolecatImageRecipe and TestPolecatImagePluginDocMatchesTheRecipe
		// read the Makefile's polecat-image recipe and the plugin doc an agent
		// runs that recipe from.
		pkg:     "internal/makegate",
		tests:   []string{"TestPolecatImageRecipe", "TestPolecatImagePluginDocMatchesTheRecipe"},
		judges:  func(rel string) bool { return rel == "Makefile" || rel == "plugins/polecat-image/plugin.md" },
		removal: true,
	},
	{
		pkg:     "internal/bdgate",
		tests:   []string{"TestEverySessionStartCallsTheGate"},
		judges:  func(rel string) bool { return sessionStartFiles[rel] },
		removal: true,
	},
	{
		pkg: "internal/polecat",
		tests: []string{
			"TestNoWorkstateInputLiteralsOutsideConstructor",
			"TestNoCanIgnoreStaleCleanupStatusCallsOutsidePolecat",
		},
		judges: underInternal,
	},
	{
		pkg: "internal/beads",
		tests: []string{
			"TestNoShellBdWritesToAgentBeads",
			"TestBdSubprocessPolicyInHardenedPackages",
			"TestNoAdHocBdSubprocessesOutsideBeads",
			"TestMachineModeOptOutsAreEnumerated",
			"TestNoGoFileImportsBeadsLibrary",
		},
		judges:  underInternal,
		removal: true,
	},
	{
		// TestEnvArgsGuardOnTree reads every *_test.go in the module, so any
		// Go change trips it.
		pkg:     "internal/modguard",
		tests:   []string{"TestEnvArgsGuardOnTree", "TestNoNewRawBdSites"},
		judges:  goFile,
		removal: true,
	},
	{
		pkg: "internal/beadsql",
		tests: []string{
			"TestNoDirectSQLReadsOfBdTablesOutsideBeadsql",
			"TestBdSQLStatementsComeFromBeadsql",
		},
		judges: underInternal,
	},
	{
		pkg: "internal/config",
		tests: []string{
			"TestNoNewGTEnvReads",
			"TestNoAgentNamePresetLookups",
			"TestRetiredConfigFilesAreReadThroughTheLoaders",
			// Walks every non-test Go file under internal/ for a hand-built
			// registry URL, so any such file is its input.
			"TestImageRegistryBaseNotPrependedInSource",
			// Walks the tree for every file that names a data file and holds
			// the list of known readers, so a new file that names one is its
			// input too.
			"TestOwnerPlaceholderFilesHaveOnlyKnownReaders",
		},
		judges:  underInternalOrCmd,
		removal: true,
	},
	{
		pkg:     "internal/townconfig",
		tests:   []string{"TestDoltDatabaseIsReadThroughTheKernel"},
		judges:  underInternalOrCmd,
		removal: true,
	},
	{
		pkg:     "internal/guardlint",
		tests:   []string{"TestNoNewFailOpenGuards"},
		judges:  underInternal,
		removal: true,
	},
	{
		// TestRetiredRunnerNameIsGoneFromCode walks every file under internal,
		// cmd, deploy and docs for the retired Docker Forgejo runner's name,
		// skipping _test.go files and docs/plans, so any other file there is
		// its input, Go or not: a name added in a package the change does not
		// touch otherwise passes presubmit and fails later. A
		// deletion is its input too: deleting the last file under one of
		// those directories leaves WalkDir no base to open, and a scan that
		// drops under 100 files fails, so the walk can fail on a deletion
		// alone.
		pkg:   "internal/daemon",
		tests: []string{"TestRetiredRunnerNameIsGoneFromCode"},
		judges: func(rel string) bool {
			if strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "docs/plans/") {
				return false
			}
			return strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "cmd/") ||
				strings.HasPrefix(rel, "deploy/") || strings.HasPrefix(rel, "docs/")
		},
		removal: true,
	},
	{
		// TestNoLiteralPodTownRootOutsideTheConstant walks every non-test Go
		// file under deploy, internal and cmd for a literal pod town root, so
		// each of those is its input. It also fails when deploy/k8s/daemon/
		// daemon.go is absent, so a deletion counts too.
		pkg:   "internal/manifestdata",
		tests: []string{"TestNoLiteralPodTownRootOutsideTheConstant"},
		judges: func(rel string) bool {
			return nonTestGo(rel) && (strings.HasPrefix(rel, "deploy/") || strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "cmd/"))
		},
		removal: true,
	},
	{
		// TestRoleOverridesHaveNoReader walks every non-test Go file under the
		// repo root (skipping vendor and dot directories) and stats go.mod, so
		// each of those is its input. The check's own file is its one allowed
		// hit, so deleting that file fails it too.
		pkg:     "internal/doctor",
		tests:   []string{"TestRoleOverridesHaveNoReader"},
		judges:  func(rel string) bool { return nonTestGo(rel) || rel == "go.mod" },
		removal: true,
	},
	{
		// TestGuardPackagesDoNotReadTheVariable reads the guard sources it
		// names, the tap_guard files directly under internal/cmd and the
		// guardlint package with its baseline, and fails when one of them
		// imports callercwd or names GT_CALLER_CWD. The list is not a tree
		// walk, so only those files select it. A deleted input fails its read,
		// so a deletion is its input too.
		pkg:     "internal/callercwd",
		tests:   []string{"TestGuardPackagesDoNotReadTheVariable"},
		judges:  callerReaderInput,
		removal: true,
	},
	{
		// TestHoldSitesAreTheOnlyReaders walks every non-test Go file under
		// internal/ except internal/ring, which it skips, so any such file is
		// its input. A deleted hold site fails its one-call-per-site check, so
		// a deletion is its input too.
		pkg:     "internal/ring",
		tests:   []string{"TestHoldSitesAreTheOnlyReaders"},
		judges:  func(rel string) bool { return underInternal(rel) && !strings.HasPrefix(rel, "internal/ring/") },
		removal: true,
	},
	{
		// The os.Getwd ratchet reads every non-test Go file in the repo and the
		// allowlist it checks against. A removed file can leave an entry that no
		// longer calls os.Getwd, so a deletion is its input too.
		pkg:     "internal/callercwd",
		tests:   []string{"TestNoDirectGetwd", "TestGetwdAllowlistCanOnlyShrink"},
		judges:  func(rel string) bool { return nonTestGo(rel) || rel == "internal/callercwd/testdata/getwd-allow.txt" },
		removal: true,
	},
	{
		// TestRepoHostTools and TestRepoDarwinFiles walk every non-test Go file
		// in the module and read the host-tools allowlist, so a non-test Go
		// file's change or deletion, and a change to the allowlist, are their
		// inputs. A deleted allowlist fails its read. repoRoot
		// stats go.mod to find the root, so a deleted go.mod makes them fail
		// or scan a parent's tree.
		pkg:   "internal/hosttools",
		tests: []string{"TestRepoHostTools", "TestRepoDarwinFiles"},
		judges: func(rel string) bool {
			return nonTestGo(rel) || rel == "go.mod" || rel == "internal/hosttools/testdata/host-tools-allow.txt"
		},
		removal: true,
	},
	{
		pkg:    "internal/rig",
		tests:  []string{"TestNoMergeSettingsCommandCallsOutsideResolver"},
		judges: underInternal,
	},
	{
		pkg:    "internal/tmux",
		tests:  []string{"TestNoAutoRespawnHookInTheTree"},
		judges: underInternal,
	},
	{
		pkg:    "internal/doltserver",
		tests:  []string{"TestNoGoSourceWritesBdTables"},
		judges: underInternal,
	},
	{
		pkg:    "internal/deps",
		tests:  []string{"TestNoBDGoInstallAnywhere"},
		judges: underInternalOrCmd,
	},
	{
		// TestNoExitStatusTextMatchUnderInternal parses every non-test Go
		// file under internal/ for an error's text matched against an
		// "exit status" literal, which reads a fatal exit 128 as the
		// ordinary exit 1. It reads the whole tree, not its own
		// package, so any such file is its input.
		pkg:    "internal/git",
		tests:  []string{"TestNoExitStatusTextMatchUnderInternal"},
		judges: underInternal,
	},
	{
		// TestNoTerminalBackgroundProbe parses every non-test Go file under
		// internal/ for a direct termenv or lipgloss terminal background
		// query, so any such file is its input. A deletion cannot
		// add a call, so it sets no removal rule.
		pkg:    "internal/ui",
		tests:  []string{"TestNoTerminalBackgroundProbe"},
		judges: underInternal,
	},
	{
		pkg:    "internal/testdb",
		tests:  []string{"TestOneDefinition"},
		judges: nonTestGo,
	},
	{
		pkg: "internal/testutil",
		tests: []string{
			"TestNoParallelTestsReachProcessGlobalSwaps",
			"TestHermeticHarnessEnforced",
		},
		judges: goFile,
	},
	{
		// The shipped-rubric tests read the repo-root .om.json, which no
		// package owns, so a change to the rubric alone names no package in
		// ChangedPackages and the guards would run only at the landing gate.
		// A deletion counts: the tests open the file, and a
		// landing that removed the rubric would take the gate with it.
		pkg: "internal/land",
		tests: []string{
			"TestShippedOMRubricIsGradeable",
			"TestShippedOMRubricCarriesInstructionProliferationCriterion",
			"TestShippedOMRubricCarriesScriptsAreDebtCriterion",
			"TestShippedOMThresholdIsGastownBar",
		},
		judges:  func(rel string) bool { return rel == ".om.json" },
		removal: true,
	},
	{
		// TestEveryTreeScanningTestIsRegistered walks the tree for tests that
		// scan it and holds each to a treeWideGuards entry or an exemption
		// line, so a new scanner in any package, a _test.go file included, is
		// its input. The exemption list is its other input. A deletion counts:
		// a removed file leaves its test's exemption line stale.
		pkg:   "internal/land",
		tests: []string{"TestEveryTreeScanningTestIsRegistered"},
		judges: func(rel string) bool {
			return goFile(rel) || rel == "internal/land/testdata/unregistered-scanners.txt"
		},
		removal: true,
	},
	{
		// Any .sh file is the guard's input: it holds the tracked scripts to
		// the shrinking allowlist in internal/repoguard/shell-scripts.txt.
		// The real listing is git ls-files, so the tree check is
		// integration-tier — the unit tier runs no git (realgit.txt), and its
		// guard takes an injected lister. A deletion or a rename counts too:
		// the script's allowlist line must go in the same change.
		//
		// The plugin shim guard reads the same .sh paths through Glob and
		// ReadFile, so its checkout test is integration-tier too.
		//
		// Both allowlists are inputs a branch can change on its own: a line
		// that lost its reason, or a line added for a script that is gone,
		// would otherwise run no guard until the landing gate.
		pkg: "internal/repoguard",
		tests: []string{
			"TestIntegrationNoNewShellScripts",
			"TestIntegrationPluginRunShTree",
			// The control turns the guard red on each bad line shape, which
			// the clean-tree guard cannot.
			"TestIntegrationAllowlistRejectsRealTree",
		},
		judges: func(rel string) bool {
			return strings.HasSuffix(rel, ".sh") ||
				rel == "internal/repoguard/plugin-run-sh.txt" ||
				rel == "internal/repoguard/shell-scripts.txt"
		},
		removal: true,
	},
	{
		// The cutover runbook guard holds the runbook's pre-check list equal to
		// the list install prints, so an edit to either alone fails it. A
		// removal counts: the guard opens the file.
		pkg:     "internal/gtwrap",
		tests:   []string{"TestCutoverRunbookNamesEveryPrecheck"},
		judges:  func(rel string) bool { return rel == "docs/design/gt-in-container-cutover.md" },
		removal: true,
	},
	{
		// TestForgejotestOnlyImportedByTests opens the module from its parent
		// and fails on a non-test Go file under internal/ or cmd/ that imports
		// the fake, so each of those is its input.
		pkg:    "internal/forgejotest",
		tests:  []string{"TestForgejotestOnlyImportedByTests"},
		judges: underInternalOrCmd,
	},
	{
		// TestRunChildrenBuiltOnlyByScrubbedConstructors walks the production
		// files of internal/forgejoresync and internal/forgejoprobe, so each
		// non-test Go file under either is its input. A deletion counts too:
		// a listed constructor must still make the call it is listed for.
		pkg:   "internal/forgejoresync",
		tests: []string{"TestRunChildrenBuiltOnlyByScrubbedConstructors"},
		judges: func(rel string) bool {
			return nonTestGo(rel) && (strings.HasPrefix(rel, "internal/forgejoresync/") || strings.HasPrefix(rel, "internal/forgejoprobe/"))
		},
		removal: true,
	},
	{
		// TestCheck runs Check over every _test.go in its "real tree passes"
		// row, so each test file and the list it checks are its input.
		pkg:   "internal/mactests",
		tests: []string{"TestCheck"},
		judges: func(rel string) bool {
			return strings.HasSuffix(rel, "_test.go") || rel == "internal/mactests/list.txt"
		},
		removal: true,
	},
	{
		// TestTreeWideGuardsCoverEverySourceReadingTest scans every _test.go
		// under internal and deploy for reads of other packages' Go files, so
		// each Go file under either is its input. A deletion counts too.
		pkg:   "internal/land",
		tests: []string{"TestTreeWideGuardsCoverEverySourceReadingTest"},
		judges: func(rel string) bool {
			return goFile(rel) && (strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "deploy/"))
		},
		removal: true,
	},
}

// treeWideGuard is one guard package's inputs: the test functions to run and
// predicates over a repo-relative changed path. always marks a guard every
// non-empty diff runs, whatever paths changed; an always entry sets no
// predicate, since none could change its selection.
//
// judges is the whole path rule. contentPaths names the paths a reader hands to
// judgesContent instead, with the record's path at the base and at HEAD (a
// rename's old and new). GuardSelectsWithContent states the reader's contract.
type treeWideGuard struct {
	pkg           string
	tests         []string
	judges        func(rel string) bool
	contentPaths  func(rel string) bool
	judgesContent func(baseRel, headRel string, read ContentReader) bool
	removal       bool
	always        bool
}

// trips reports whether one diff record selects g. A content-judged record
// names its path at the base and at HEAD: a rename's old and new, and the same
// path otherwise (a copy is an addition at its destination). With a reader,
// contentPaths are left out of judges and decided by judgesContent.
func (g treeWideGuard) trips(now, gone []string, read ContentReader) bool {
	if g.always {
		return true
	}
	pathNow, pathGone := now, gone
	if g.contentPaths != nil && read != nil {
		pathNow = omitContentPaths(g.contentPaths, now)
		pathGone = omitContentPaths(g.contentPaths, gone)
	}
	if anyJudged(g, pathNow) || (g.removal && anyJudged(g, pathGone)) {
		return true
	}
	if g.judgesContent == nil || read == nil {
		return false
	}
	var baseRel, headRel string
	switch {
	case len(now) > 0 && len(gone) > 0:
		baseRel, headRel = gone[0], now[0]
	case len(now) > 0:
		baseRel, headRel = now[0], now[0]
	default:
		baseRel, headRel = gone[0], gone[0]
	}
	return g.judgesContent(baseRel, headRel, read)
}

// omitContentPaths returns files without the ones a content reader judges, so
// the path rule sees only the paths no reader decides.
func omitContentPaths(judged func(rel string) bool, files []string) []string {
	var kept []string
	for _, rel := range files {
		if !judged(rel) {
			kept = append(kept, rel)
		}
	}
	return kept
}

// sessionStartFiles are the session-start functions TestEverySessionStartCallsTheGate
// opens directly.
var sessionStartFiles = map[string]bool{
	"internal/session/lifecycle.go":       true,
	"internal/polecat/session_manager.go": true,
	"internal/crew/manager.go":            true,
}

// agentProse reports whether rel is a file TestAgentProseBdAllowlist reads:
// the formula prose, role and message templates, plugins, agent commands and
// skills, AGENTS.md, and the internal/cmd Go whose printed hints it scans.
func agentProse(rel string) bool {
	switch {
	case rel == "AGENTS.md":
		return true
	case strings.HasPrefix(rel, "internal/formula/formulas/"):
		return strings.HasSuffix(rel, ".toml")
	case strings.HasPrefix(rel, "internal/templates/"), strings.HasPrefix(rel, "templates/"):
		return strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, ".tmpl")
	case strings.HasPrefix(rel, "plugins/"):
		return strings.HasSuffix(rel, ".sh") || strings.HasSuffix(rel, "/plugin.md")
	case strings.HasPrefix(rel, ".claude/commands/"), strings.HasPrefix(rel, ".claude/skills/"):
		return strings.HasSuffix(rel, ".md")
	}
	return strings.HasPrefix(rel, "internal/cmd/") && nonTestGo(rel)
}

// commandTreeInputs reports whether rel is a file TestCommandTokensResolve
// scans. It is wider than agentProse: gt's own scripts, git hooks and role
// configs carry command lines too, and a human or gt runs those, not an
// agent.
func commandTreeInputs(rel string) bool {
	switch {
	case agentProse(rel):
		return true
	case strings.HasPrefix(rel, "scripts/"):
		return strings.HasSuffix(rel, ".sh")
	case strings.HasPrefix(rel, ".githooks/"):
		return true
	case strings.HasPrefix(rel, "internal/config/roles/"):
		return strings.HasSuffix(rel, ".toml")
	case strings.HasPrefix(rel, "internal/"), strings.HasPrefix(rel, "cmd/"):
		return nonTestGo(rel)
	}
	return false
}

// commandTokenContent reports whether rel is a file whose gt and bd
// invocations, not its path alone, decide TestCommandTokensResolve: non-test Go
// under internal/ or cmd/ outside internal/cmd, which ScanRepo reads.
func commandTokenContent(rel string) bool {
	return underInternalOrCmd(rel) && !strings.HasPrefix(rel, "internal/cmd/")
}

// commandTokensChanged is the internal/cmd entry's judgesContent: it reports
// whether the invocations ScanRepo would find in a content-judged Go file
// differ between the base and HEAD. A side absent or outside the scanned tree
// counts as no invocations, so an added, deleted or moved file fires exactly
// when it carried one. Each side is scanned under its own path, since the scan
// reads the bd seam's calls only under internal/beads/. A rename out of a path
// the guard judges by path fires, a read or scan failure fires, and so does a
// rename whose judged base reads back absent. read is never nil.
func commandTokensChanged(baseRel, headRel string, read ContentReader) bool {
	baseJudged, headJudged := commandTokenContent(baseRel), commandTokenContent(headRel)
	if baseRel != headRel && !baseJudged && (baseRel == "Makefile" || commandTreeInputs(baseRel)) {
		return true // a rename out of a path-judged input stays selected
	}
	if !baseJudged && !headJudged {
		return false
	}
	var oldSrc, newSrc []byte
	if baseJudged {
		src, err := read(baseRel, false)
		if err != nil {
			return true
		}
		oldSrc = src
	}
	if headJudged {
		src, err := read(headRel, true)
		if err != nil {
			return true
		}
		newSrc = src
	}
	if baseRel != headRel && baseJudged && oldSrc == nil {
		return true // a rename has a base blob; one that reads absent fails closed
	}
	if oldSrc == nil || newSrc == nil {
		// A side with no file: the side that exists fires the guard when it
		// carries any invocation.
		src, rel := oldSrc, baseRel
		if src == nil {
			src, rel = newSrc, headRel
		}
		refs, err := cmdtree.ScanGo(rel, src)
		return err != nil || len(refs) > 0
	}
	same, err := cmdtree.SameRefsAt(baseRel, oldSrc, headRel, newSrc)
	return err != nil || !same
}

func goFile(rel string) bool    { return strings.HasSuffix(rel, ".go") }
func nonTestGo(rel string) bool { return goFile(rel) && !strings.HasSuffix(rel, "_test.go") }
func underInternal(rel string) bool {
	return nonTestGo(rel) && strings.HasPrefix(rel, "internal/")
}

func underInternalOrCmd(rel string) bool {
	return nonTestGo(rel) && (strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "cmd/"))
}

// callerReaderSources are the guard sources TestGuardPackagesDoNotReadTheVariable
// reads by path: the list its guardSourceFiles names.
var callerReaderSources = map[string]bool{
	"internal/cmd/hook.go":        true,
	"internal/cmd/role.go":        true,
	"internal/cmd/signal_stop.go": true,
	"internal/workspace/find.go":  true,
}

// callerReaderInput reports whether TestGuardPackagesDoNotReadTheVariable reads
// rel: a listed guard source, a tap_guard file directly under internal/cmd, or
// a non-test Go file directly under internal/guardlint with its baseline.
func callerReaderInput(rel string) bool {
	if callerReaderSources[rel] {
		return true
	}
	switch path.Dir(rel) {
	case "internal/cmd":
		return strings.HasPrefix(path.Base(rel), "tap_guard") && nonTestGo(rel)
	case "internal/guardlint":
		return nonTestGo(rel) || rel == "internal/guardlint/baseline.txt"
	}
	return false
}
