package daemonimage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testHMCommit     = "abcdef0123456789abcdef0123456789abcdef01"
	testDevopsCommit = "1234567890abcdef1234567890abcdef12345678"
	// testOtherCommit is a commit neither checkout is pinned to.
	testOtherCommit = "9999999999999999999999999999999999999999"
	// testPluginObject is the object id the fake listing gives every plugin entry.
	testPluginObject = "2222222222222222222222222222222222222222"
	// testHMVersionVar is the -X target the tools fixture stamps hm with, a
	// made-up path: no file here spells hm's own module path (gt-q81f1j).
	testHMVersionVar = "example.test/hm/internal/cli.Version"
)

// testReleaseVersion is the version the go command stamps release-reporter with
// when it builds from testDevopsCommit: a pseudo-version past a tag.
var testReleaseVersion = "v0.1.4-0.20261105123045-" + testDevopsCommit[:12]

// checkout is one fake source checkout: the commits it holds, the commit its HEAD
// is at, and whether its worktree has changes. fail names the one read that errors
// for this checkout: HEAD or status.
type checkout struct {
	holds []string
	head  string
	dirty bool
	fail  string
}

// pluginEntry is one entry the fake commit lists under ops/plugins: the mode and
// type ls-tree prints, its path in the commit, and the bytes git show reads from
// it. unreadable makes git show fail for it; raw, when set, is the listing entry
// printed in place of the usual fields.
type pluginEntry struct {
	mode, kind, path, body string
	unreadable             bool
	raw                    string
}

// testPlugins is the plugin tree the fake commit holds: an executable and a data
// file in one plugin's directory, and a README at the top of ops/plugins.
func testPlugins() []pluginEntry {
	return []pluginEntry{
		{mode: "100755", kind: "blob", path: "ops/plugins/sweep/sweep", body: "echo sweep\n"},
		{mode: "100644", kind: "blob", path: "ops/plugins/sweep/sweep.toml", body: "name = \"sweep\"\n"},
		{mode: "100644", kind: "blob", path: "ops/plugins/README.md", body: "plugins\n"},
	}
}

// toolsGit is a bdbuild.Git over checkouts keyed by directory. It answers the
// commands BuildTools and its builds run, records each worktree a build adds,
// and touches no file.
type toolsGit struct {
	checkouts map[string]checkout
	adds      []worktreeAdd
	// showErr is what a `git show` returns instead of the app list; onShow runs
	// first, so a test can change the build context before the list is staged.
	showErr error
	onShow  func()
	// plugins is the listing the fake commit gives ops/plugins; lsErr is what its
	// ls-tree returns instead.
	plugins []pluginEntry
	lsErr   error
}

func (g *toolsGit) git(dir string, args ...string) ([]byte, error) {
	co, ok := g.checkouts[dir]
	if !ok {
		return nil, errors.New("fatal: not a git repository: " + dir)
	}
	switch {
	case args[0] == "worktree":
		if len(args) == 5 && args[1] == "add" {
			g.adds = append(g.adds, worktreeAdd{src: dir, dir: args[3], commit: args[4]})
		}
		return nil, nil
	case args[0] == "show":
		if g.onShow != nil {
			g.onShow()
		}
		if g.showErr != nil {
			return nil, g.showErr
		}
		if strings.HasSuffix(args[1], ":"+CloudCheckAppsPath) {
			return []byte("fractals-prod=https://example.test app=fractals\n"), nil
		}
		for _, e := range g.plugins {
			if args[1] != testDevopsCommit+":"+e.path {
				continue
			}
			if e.unreadable {
				return nil, errors.New("fatal: unable to read blob")
			}
			return []byte(e.body), nil
		}
		return nil, errors.New("fake git: unexpected show " + args[1])
	case args[0] == "ls-tree":
		if g.lsErr != nil {
			return nil, g.lsErr
		}
		if len(args) != 6 || args[1] != "-r" || args[2] != "-z" || args[3] != testDevopsCommit || args[4] != "--" || args[5] != DevopsPluginsPath+"/" {
			return nil, errors.New("fake git: unexpected ls-tree " + strings.Join(args, " "))
		}
		var listing string
		for _, e := range g.plugins {
			if e.raw != "" {
				listing += e.raw + "\x00"
				continue
			}
			listing += e.mode + " " + e.kind + " " + testPluginObject + "\t" + e.path + "\x00"
		}
		return []byte(listing), nil
	case args[0] == "rev-parse" && args[1] == "--verify":
		rev := strings.TrimSuffix(args[2], "^{commit}")
		if rev == "HEAD" {
			if co.fail == "HEAD" {
				return nil, errors.New("fatal: HEAD is unreadable")
			}
			return []byte(co.head + "\n"), nil
		}
		if slices.Contains(co.holds, rev) {
			return []byte(rev + "\n"), nil
		}
		// git resolves an abbreviation to the full commit it prefixes.
		for _, h := range co.holds {
			if strings.HasPrefix(h, rev) {
				return []byte(h + "\n"), nil
			}
		}
		return nil, errors.New("fatal: bad revision '" + rev + "'")
	case args[0] == "status":
		if co.fail == "status" {
			return nil, errors.New("fatal: the index is unreadable")
		}
		if co.dirty {
			return []byte(" M internal/x.go\n"), nil
		}
		return nil, nil
	}
	return nil, errors.New("fake git: unexpected " + strings.Join(args, " "))
}

// versionGo is a Go runner whose go version -m prints info and returns no error.
func versionGo(info string) func(string, []string, ...string) ([]byte, error) {
	return func(string, []string, ...string) ([]byte, error) { return []byte(info), nil }
}

// versionInfo is go version -m output for a release-reporter binary whose main
// module is at version: the header, the package path, and the mod line that
// carries the version, as the go command prints it.
func versionInfo(version string) string {
	return "release-reporter: go1.27.1\n" +
		"\tpath\tgt.local/devops/cmd/release-reporter\n" +
		"\tmod\tgt.local/devops\t" + version + "\t\n" +
		"\tbuild\t-buildmode=exe\n" +
		"\tbuild\tvcs.modified=false\n"
}

// toolsBuilder is a Builder ready to build the tools: the hm and devops checkouts
// clean and at their pins, the output directory out, over run and the fake git.
// Its go reads back testReleaseVersion, a pseudo-version of testDevopsCommit.
func toolsBuilder(t *testing.T) (Builder, *fakeRunner, *toolsGit) {
	t.Helper()
	run := &fakeRunner{}
	g := &toolsGit{checkouts: map[string]checkout{
		"/src/hm":     {holds: []string{testHMCommit}, head: testHMCommit},
		"/src/devops": {holds: []string{testDevopsCommit}, head: testDevopsCommit},
	}, plugins: testPlugins()}
	return Builder{
		Run:          run.run,
		Git:          g.git,
		Go:           versionGo(versionInfo(testReleaseVersion)),
		Environ:      testEnv,
		Out:          t.TempDir(),
		HMSrc:        "/src/hm",
		HMCommit:     testHMCommit,
		HMVersionVar: testHMVersionVar,
		DevopsSrc:    "/src/devops",
		DevopsCommit: testDevopsCommit,
	}, run, g
}

// entriesIn lists the names in dir, or nothing when dir cannot be read, so a
// refusal that names no directory can still assert that it wrote nothing.
func entriesIn(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// argAfter returns the argument after flag in argv, or "" when flag is absent.
func argAfter(argv []string, flag string) string {
	for i := range argv {
		if argv[i] == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

func TestDeployBuildsHMAndReporters(t *testing.T) {
	t.Parallel()
	b, run, g := toolsBuilder(t)
	paths, err := b.BuildTools(context.Background())
	if err != nil {
		t.Fatalf("BuildTools: %v", err)
	}
	want := []string{filepath.Join(b.Out, "hm"), filepath.Join(b.Out, "devops-reporter"), filepath.Join(b.Out, "release-reporter"), filepath.Join(b.Out, "cloudcheck")}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("BuildTools paths = %q, want %q", paths, want)
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("BuildTools returned %s, which is not written: %v", p, err)
		}
	}
	got := outEntries(t, b.Out)
	slices.Sort(got)
	if !reflect.DeepEqual(got, []string{"cloud-check.apps", "cloudcheck", "devops-plugins", "devops-reporter", "hm", "release-reporter"}) {
		t.Errorf("the build context holds %v after a build, want the four tools, their app list and the plugin tree only", got)
	}
	apps, err := os.ReadFile(filepath.Join(b.Out, CloudCheckAppsName))
	if err != nil {
		t.Fatalf("reading the staged app list: %v", err)
	}
	if !strings.Contains(string(apps), "fractals-prod=") {
		t.Errorf("the staged app list = %q, want the file at the pinned commit", apps)
	}

	if len(run.calls) != 4 {
		t.Fatalf("ran %d builds, want 4", len(run.calls))
	}
	for i, pkg := range []string{HMPackage, DevopsReporterPackage, ReleaseReporterPackage, DevopsCloudCheckPackage} {
		c := run.calls[i]
		if got := c.argv[len(c.argv)-1]; got != pkg {
			t.Errorf("build %d compiles %q, want %q", i, got, pkg)
		}
		if !slices.Contains(c.env, "GOOS=linux") || !slices.Contains(c.env, "GOARCH=arm64") {
			t.Errorf("build %d env = %q, want the linux/arm64 cross-compile", i, c.env)
		}
	}
	if got, want := argAfter(run.calls[0].argv, "-ldflags"), "-s -w -X "+testHMVersionVar+"="+testHMCommit; got != want {
		t.Errorf("hm ldflags = %q, want the strip flags and the stamp %q", got, want)
	}

	if len(g.adds) != 4 {
		t.Fatalf("made %d worktrees, want 4", len(g.adds))
	}
	wantAdds := []struct{ src, commit string }{
		{"/src/hm", testHMCommit},
		{"/src/devops", testDevopsCommit},
		{"/src/devops", testDevopsCommit},
		{"/src/devops", testDevopsCommit},
	}
	for i, w := range wantAdds {
		if g.adds[i].src != w.src || g.adds[i].commit != w.commit {
			t.Errorf("worktree %d = %+v, want a worktree of %s at %s", i, g.adds[i], w.src, w.commit)
		}
	}
}

// TestBuildToolsStampsHMWithItsCommit: hm's build carries the whole -ldflags value
// of the variable HMVersionVar names, set to the commit the pin resolved, so the
// image's `hm version` answers the skew monitor (gt-q81f1j). The symbol is the
// fixture's: no file here spells hm's module path.
func TestBuildToolsStampsHMWithItsCommit(t *testing.T) {
	t.Parallel()
	b, run, _ := toolsBuilder(t)
	if _, err := b.BuildTools(context.Background()); err != nil {
		t.Fatalf("BuildTools: %v", err)
	}
	if got, want := argAfter(run.calls[0].argv, "-ldflags"), "-s -w -X "+testHMVersionVar+"="+testHMCommit; got != want {
		t.Errorf("hm -ldflags = %q, want %q", got, want)
	}
}

// TestBuildToolsRefusesAnEmptyHMVersionVar: a Builder with no HMVersionVar runs
// no build and returns an error naming the field, so an image build never leaves
// hm unstamped and reporting "dev" to the skew monitor (gt-d6j2mo). The builder
// is otherwise ready, so the empty symbol is the only refused input.
func TestBuildToolsRefusesAnEmptyHMVersionVar(t *testing.T) {
	t.Parallel()
	b, run, _ := toolsBuilder(t)
	b.HMVersionVar = ""
	_, err := b.BuildTools(context.Background())
	if err == nil {
		t.Fatal("BuildTools built the tools with no HMVersionVar")
	}
	if !strings.Contains(err.Error(), "HMVersionVar") {
		t.Errorf("error = %v, want it to name HMVersionVar", err)
	}
	if len(run.calls) != 0 {
		t.Errorf("ran %d builds, want none", len(run.calls))
	}
	if names := entriesIn(b.Out); len(names) != 0 {
		t.Errorf("wrote %v, want nothing", names)
	}
}

// TestBuildToolsPlanLineStampsHM: the plan line of the hm build carries the stamp
// the build runs, so for the full sha the pins file requires the plan an operator
// reads is the command that runs (gt-k8u7ap). The symbol is made up: no file here
// spells hm's module path.
func TestBuildToolsPlanLineStampsHM(t *testing.T) {
	t.Parallel()
	stamp := "-X " + testHMVersionVar + "=" + testHMCommit

	p := planBuilder(t)
	p.HMVersionVar = testHMVersionVar
	lines, err := p.Plan(testRev)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	want := "build hm: " + strings.Join(goBuildArgv(filepath.Join(p.Out, "hm"), HMPackage, stamp), " ") + "   (clean worktree of /src/hm at " + testHMCommit + ")"
	if !slices.Contains(lines, want) {
		t.Errorf("Plan has no %q:\n%s", want, strings.Join(lines, "\n"))
	}

	b, run, _ := toolsBuilder(t)
	if _, err := b.BuildTools(context.Background()); err != nil {
		t.Fatalf("BuildTools: %v", err)
	}
	if got, want := argAfter(run.calls[0].argv, "-ldflags"), "-s -w "+stamp; got != want {
		t.Errorf("hm build -ldflags = %q, want %q, the plan line's stamp", got, want)
	}
}

// TestBuildToolsPlanLineNamesAnAbbreviatedPin: the plan prints the hm pin as
// written, so an abbreviated pin's line ends by saying the build stamps the sha
// git resolves it to, and the build's argv carries that sha; a full pin's line
// has no note (gt-uh6u2g).
func TestBuildToolsPlanLineNamesAnAbbreviatedPin(t *testing.T) {
	t.Parallel()
	short := testHMCommit[:7]
	p := planBuilder(t)
	p.HMVersionVar, p.HMCommit = testHMVersionVar, short
	lines, err := p.Plan(testRev)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	want := "build hm: " + strings.Join(goBuildArgv(filepath.Join(p.Out, "hm"), HMPackage, "-X "+testHMVersionVar+"="+short), " ") + "   (clean worktree of /src/hm at " + short + ") " + abbreviatedPinNote
	if !slices.Contains(lines, want) {
		t.Errorf("Plan has no %q:\n%s", want, strings.Join(lines, "\n"))
	}

	b, run, _ := toolsBuilder(t)
	b.HMCommit = short
	if _, err := b.BuildTools(context.Background()); err != nil {
		t.Fatalf("BuildTools: %v", err)
	}
	if got, want := argAfter(run.calls[0].argv, "-ldflags"), "-s -w -X "+testHMVersionVar+"="+testHMCommit; got != want {
		t.Errorf("hm build -ldflags = %q, want the resolved full sha %q", got, want)
	}

	full := planBuilder(t)
	full.HMVersionVar = testHMVersionVar
	if lines, err = full.Plan(testRev); err != nil {
		t.Fatalf("Plan with a full pin: %v", err)
	}
	if i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, abbreviatedPinNote) }); i >= 0 {
		t.Errorf("a full pin's plan carries the abbreviated-pin note: %q", lines[i])
	}
}

// TestDeployRefusesUnpinnedOrDirtyHMAndDevopsSources: each refusal names the pin
// or the checkout the operator must fix, and runs nothing and writes nothing.
func TestDeployRefusesUnpinnedOrDirtyHMAndDevopsSources(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		breakIt func(*Builder, *toolsGit)
		want    string
	}{
		{"no hm pin", func(b *Builder, _ *toolsGit) { b.HMCommit = "" }, "no hm pin"},
		{"no devops pin", func(b *Builder, _ *toolsGit) { b.DevopsCommit = "" }, "no devops pin"},
		{"no --hm-src and no hm pin", func(b *Builder, _ *toolsGit) { b.HMSrc = "" }, "no --hm-src and no hm pin"},
		{"no --devops-src and no devops pin", func(b *Builder, _ *toolsGit) { b.DevopsSrc = "" }, "no --devops-src and no devops pin"},
		{"a hm pin that is not hex", func(b *Builder, _ *toolsGit) { b.HMCommit = "main" }, "hm pin \"main\" is not a 7+ character hex commit"},
		{"a hm pin the checkout does not hold", func(b *Builder, g *toolsGit) {
			co := g.checkouts["/src/hm"]
			co.holds = nil
			g.checkouts["/src/hm"] = co
		}, "hm pin " + testHMCommit + " is not a commit of /src/hm"},
		{"an hm checkout not at its pin", func(_ *Builder, g *toolsGit) {
			co := g.checkouts["/src/hm"]
			co.head = testOtherCommit
			g.checkouts["/src/hm"] = co
		}, "not its pin"},
		{"a devops checkout not at its pin", func(_ *Builder, g *toolsGit) {
			co := g.checkouts["/src/devops"]
			co.head = testOtherCommit
			g.checkouts["/src/devops"] = co
		}, "not its pin"},
		{"a dirty hm checkout", func(_ *Builder, g *toolsGit) {
			co := g.checkouts["/src/hm"]
			co.dirty = true
			g.checkouts["/src/hm"] = co
		}, "uncommitted changes"},
		{"a dirty devops checkout", func(_ *Builder, g *toolsGit) {
			co := g.checkouts["/src/devops"]
			co.dirty = true
			g.checkouts["/src/devops"] = co
		}, "uncommitted changes"},
		{"the canonical clone as --devops-src", func(b *Builder, _ *toolsGit) { b.DevopsSrc = "/town/rig/mayor/rig" }, "canonical clone"},
		{"no runner", func(b *Builder, _ *toolsGit) { b.Run = nil }, "no runner"},
		{"no git", func(b *Builder, _ *toolsGit) { b.Git = nil }, "no git to resolve"},
		{"no go to read the version", func(b *Builder, _ *toolsGit) { b.Go = nil }, "no go to read the release-reporter version"},
		{"no output directory", func(b *Builder, _ *toolsGit) { b.Out = "" }, "no output directory for the tools"},
		{"a relative output directory", func(b *Builder, _ *toolsGit) { b.Out = filepath.Join("rel", "out") }, "is not absolute"},
		{"an hm checkout whose HEAD cannot be read", func(_ *Builder, g *toolsGit) {
			co := g.checkouts["/src/hm"]
			co.fail = "HEAD"
			g.checkouts["/src/hm"] = co
		}, "cannot read HEAD of the hm checkout"},
		{"a devops checkout whose status cannot be read", func(_ *Builder, g *toolsGit) {
			co := g.checkouts["/src/devops"]
			co.fail = "status"
			g.checkouts["/src/devops"] = co
		}, "cannot read the status of the devops checkout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, run, g := toolsBuilder(t)
			tc.breakIt(&b, g)
			paths, err := b.BuildTools(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("BuildTools = %q, %v; want an error naming %q", paths, err, tc.want)
			}
			if len(run.calls) != 0 {
				t.Errorf("a refused build ran %d commands", len(run.calls))
			}
			if got := entriesIn(b.Out); len(got) != 0 {
				t.Errorf("a refused build left %v in the build context", got)
			}
		})
	}
}

// TestDeployRefusesAnAbsentBuildContext: the tools are staged inside the build
// context, so a context that does not exist stops the build before any compile.
func TestDeployRefusesAnAbsentBuildContext(t *testing.T) {
	t.Parallel()
	b, run, _ := toolsBuilder(t)
	b.Out = filepath.Join(t.TempDir(), "absent")
	_, err := b.BuildTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot stage the tools") {
		t.Fatalf("BuildTools error = %v, want one naming the staging failure", err)
	}
	if len(run.calls) != 0 {
		t.Errorf("a build with no context ran %d commands", len(run.calls))
	}
}

// TestDeployNamesAToolItCannotMoveIntoTheContext: a path already holding a
// directory cannot take the binary, and the error names the tool.
func TestDeployNamesAToolItCannotMoveIntoTheContext(t *testing.T) {
	t.Parallel()
	b, _, _ := toolsBuilder(t)
	if err := os.MkdirAll(filepath.Join(b.Out, "hm", "stuck"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths, err := b.BuildTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot move hm into") {
		t.Fatalf("BuildTools = %q, %v; want an error naming hm's move", paths, err)
	}
	if paths != nil {
		t.Errorf("a failed move returned paths %q", paths)
	}
}

// TestDeployBuildFailureLeavesNothing: a build that fails returns its error and no
// paths, and leaves no tool in the build context.
func TestDeployBuildFailureLeavesNothing(t *testing.T) {
	t.Parallel()
	b, run, _ := toolsBuilder(t)
	run.failPkg = ReleaseReporterPackage
	paths, err := b.BuildTools(context.Background())
	if err == nil {
		t.Fatalf("BuildTools = %q, nil; want the failed build's error", paths)
	}
	if paths != nil {
		t.Errorf("a failed build returned paths %q", paths)
	}
	if got := outEntries(t, b.Out); len(got) != 0 {
		t.Errorf("a failed build left %v in the build context", got)
	}
}

// TestDeployRefusesAnAppListItCannotReadAtItsPin: a pin that holds no app list
// is refused, the error names the path, and no tool is left in the context.
func TestDeployRefusesAnAppListItCannotReadAtItsPin(t *testing.T) {
	t.Parallel()
	b, _, g := toolsBuilder(t)
	g.showErr = errors.New("fatal: path 'ops/cloud-check.apps' does not exist in the commit")
	paths, err := b.BuildTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot read "+CloudCheckAppsPath) {
		t.Fatalf("BuildTools = %q, %v; want an error naming the app list", paths, err)
	}
	if paths != nil {
		t.Errorf("a refused app list returned paths %q", paths)
	}
	if got := outEntries(t, b.Out); len(got) != 0 {
		t.Errorf("a refused app list left %v in the build context", got)
	}
}

// TestDeployNamesAnAppListItCannotStage: a staging path that is already a
// directory cannot take the app list, and the error names the file.
func TestDeployNamesAnAppListItCannotStage(t *testing.T) {
	t.Parallel()
	b, _, g := toolsBuilder(t)
	g.onShow = func() {
		stages, err := filepath.Glob(filepath.Join(b.Out, ".daemonimage-tools-*"))
		if err != nil || len(stages) != 1 {
			t.Fatalf("staging directories = %q, %v; want the one build stage", stages, err)
		}
		if err := os.Mkdir(filepath.Join(stages[0], CloudCheckAppsName), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := b.BuildTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot stage "+CloudCheckAppsName) {
		t.Fatalf("BuildTools = %q, %v; want an error naming the staged app list", paths, err)
	}
	if paths != nil {
		t.Errorf("an unstaged app list returned paths %q", paths)
	}
}

// TestDeployNamesAnAppListItCannotMoveIntoTheContext: a path already holding a
// directory cannot take the app list, and the error names the file.
func TestDeployNamesAnAppListItCannotMoveIntoTheContext(t *testing.T) {
	t.Parallel()
	b, _, _ := toolsBuilder(t)
	if err := os.Mkdir(filepath.Join(b.Out, CloudCheckAppsName), 0o755); err != nil {
		t.Fatal(err)
	}
	paths, err := b.BuildTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot move "+CloudCheckAppsName+" into") {
		t.Fatalf("BuildTools = %q, %v; want an error naming the app list's move", paths, err)
	}
	if paths != nil {
		t.Errorf("a failed move returned paths %q", paths)
	}
}

// atStageOnce returns a git show hook that runs do once, against the build's
// staging directory. The app list is the build's first show, before any plugin
// is read, so the change is in place before the plugin tree is staged.
func atStageOnce(t *testing.T, out string, do func(stage string) error) func() {
	done := false
	return func() {
		if done {
			return
		}
		done = true
		stages, err := filepath.Glob(filepath.Join(out, ".daemonimage-tools-*"))
		if err != nil || len(stages) != 1 {
			t.Fatalf("staging directories = %q, %v; want the one build stage", stages, err)
		}
		if err := do(stages[0]); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDeployStagesTheDevopsPlugins: each file under ops/plugins lands under
// devops-plugins with the mode git records for it (0755 or 0644), its bytes and
// the fixed modification time, and the directories it is staged in carry the
// fixed time too.
func TestDeployStagesTheDevopsPlugins(t *testing.T) {
	t.Parallel()
	b, _, _ := toolsBuilder(t)
	if _, err := b.BuildTools(context.Background()); err != nil {
		t.Fatalf("BuildTools: %v", err)
	}
	root := filepath.Join(b.Out, DevopsPluginsName)
	for _, e := range testPlugins() {
		path := filepath.Join(root, strings.TrimPrefix(e.path, DevopsPluginsPath+"/"))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("staged %s: %v", e.path, err)
		}
		want := os.FileMode(0o644)
		if e.mode == "100755" {
			want = 0o755
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", e.path, info.Mode().Perm(), want)
		}
		if !info.ModTime().Equal(pinnedInputMtime()) {
			t.Errorf("%s has modification time %v, want the fixed %v", e.path, info.ModTime(), pinnedInputMtime())
		}
		if body, err := os.ReadFile(path); err != nil || string(body) != e.body {
			t.Errorf("%s = %q, %v; want the file at the pin %q", e.path, body, err, e.body)
		}
	}
	for _, dir := range []string{root, filepath.Join(root, "sweep")} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("staged directory %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Errorf("staged %s is not a directory", dir)
		}
		if !info.ModTime().Equal(pinnedInputMtime()) {
			t.Errorf("directory %s has modification time %v, want the fixed %v", dir, info.ModTime(), pinnedInputMtime())
		}
	}
}

// TestDeployRefusesADevopsPluginTree: a plugin tree that cannot be read whole is
// refused, the error names what failed, and the build context is left empty. The
// rows are a tree with no file, a listing git cannot print, each entry the image
// cannot copy, and a file git cannot read.
func TestDeployRefusesADevopsPluginTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		plugins []pluginEntry
		lsErr   error
		wantErr string
	}{
		{"no file", nil, nil, "no files under ops/plugins"},
		{"a listing git cannot read", nil, errors.New("fatal: bad tree"), "cannot list ops/plugins"},
		{"a symlink", []pluginEntry{{mode: "120000", kind: "blob", path: "ops/plugins/link"}}, nil, "ops/plugins/link at " + testDevopsCommit + " is a blob of mode 120000"},
		{"a submodule", []pluginEntry{{mode: "160000", kind: "commit", path: "ops/plugins/vendor"}}, nil, "ops/plugins/vendor at " + testDevopsCommit + " is a commit of mode 160000"},
		{"a path outside the directory", []pluginEntry{{mode: "100644", kind: "blob", path: "ops/cloud-check.apps"}}, nil, "lists ops/cloud-check.apps, outside ops/plugins"},
		{"a listing with no tab", []pluginEntry{{raw: "100644 blob"}}, nil, "cannot read the listing of ops/plugins"},
		{"a file git cannot read", []pluginEntry{{mode: "100644", kind: "blob", path: "ops/plugins/README.md", unreadable: true}}, nil, "cannot read ops/plugins/README.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, _, g := toolsBuilder(t)
			g.plugins, g.lsErr = tc.plugins, tc.lsErr
			paths, err := b.BuildTools(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || paths != nil {
				t.Fatalf("BuildTools = %q, %v; want an error containing %q and no paths", paths, err, tc.wantErr)
			}
			if got := outEntries(t, b.Out); len(got) != 0 {
				t.Errorf("a refused plugin tree left %v in the build context", got)
			}
		})
	}
}

// TestDeployRefusesADevopsPluginFileItCannotStage: a plugin file whose staging
// step fails is refused and named, and the build context is left empty. The first
// two rows block the file's path in the staging directory; the last three fail
// the mode, the file's fixed modification time and a directory's.
func TestDeployRefusesADevopsPluginFileItCannotStage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, b *Builder, g *toolsGit)
		wantErr string
	}{
		{"a file where a plugin's directory belongs", func(t *testing.T, b *Builder, g *toolsGit) {
			g.onShow = atStageOnce(t, b.Out, func(stage string) error {
				return os.WriteFile(filepath.Join(stage, DevopsPluginsName), nil, 0o644)
			})
		}, "devops-plugins/sweep/sweep: "},
		{"a plugin file the write refuses", func(t *testing.T, b *Builder, _ *toolsGit) {
			b.writeFile = func(string, []byte, os.FileMode) error { return errors.New("write refused") }
		}, "cannot stage "},
		{"a mode that cannot be set", func(t *testing.T, b *Builder, _ *toolsGit) {
			b.chmod = func(string, os.FileMode) error { return errors.New("chmod refused") }
		}, "cannot set the mode of "},
		{"a modification time that cannot be set", func(t *testing.T, b *Builder, _ *toolsGit) {
			b.chtimes = func(name string, _, _ time.Time) error {
				if strings.Contains(name, DevopsPluginsName) {
					return errors.New("chtimes refused")
				}
				return nil
			}
		}, "cannot give "},
		{"a directory modification time that cannot be set", func(t *testing.T, b *Builder, _ *toolsGit) {
			b.chtimes = func(name string, _, _ time.Time) error {
				if strings.HasSuffix(name, DevopsPluginsName+"/sweep") {
					return errors.New("chtimes refused")
				}
				return nil
			}
		}, "devops-plugins/sweep the fixed modification time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, _, g := toolsBuilder(t)
			tc.setup(t, &b, g)
			paths, err := b.BuildTools(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || paths != nil {
				t.Fatalf("BuildTools = %q, %v; want an error containing %q and no paths", paths, err, tc.wantErr)
			}
			if got := outEntries(t, b.Out); len(got) != 0 {
				t.Errorf("a refused plugin file left %v in the build context", got)
			}
		})
	}
}

// TestDeployNamesThePluginTreeItCannotMoveIntoTheContext: a non-empty directory
// already at the destination cannot take the plugin tree, and the error names it.
func TestDeployNamesThePluginTreeItCannotMoveIntoTheContext(t *testing.T) {
	t.Parallel()
	b, _, _ := toolsBuilder(t)
	if err := os.MkdirAll(filepath.Join(b.Out, DevopsPluginsName, "stale"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths, err := b.BuildTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot move "+DevopsPluginsName+" into") || paths != nil {
		t.Fatalf("BuildTools = %q, %v; want an error naming the plugin tree's move and no paths", paths, err)
	}
}

// TestDockerfileCopiesHMAndReporters: the image copies each tool from the build
// context root to /usr/local/bin, once, with mode 0755.
func TestDockerfileCopiesHMAndReporters(t *testing.T) {
	t.Parallel()
	var got []string
	for _, in := range dockerfileInstructions(t, readDockerfile(t)) {
		if in.cmd != "COPY" {
			continue
		}
		_, src, _ := copyOperands(in.args)
		if slices.Contains(toolNames, src) {
			got = append(got, in.cmd+" "+strings.Join(in.args, " "))
		}
	}
	var want []string
	for _, name := range toolNames {
		want = append(want, "COPY --chmod=0755 "+name+" /usr/local/bin/"+name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s copies the tools as %q, want %q", DockerfilePath, got, want)
	}
}

// TestReleaseReporterBuildStampsNoLinkerVariable: release-reporter's version is the
// one the go command stamps from its checkout, so its compile carries no -X flag
// (a -X for a symbol the package lacks is dropped without an error) and does not
// turn VCS stamping off (which leaves the module version at (devel)).
func TestReleaseReporterBuildStampsNoLinkerVariable(t *testing.T) {
	t.Parallel()
	b, run, _ := toolsBuilder(t)
	if _, err := b.BuildTools(context.Background()); err != nil {
		t.Fatalf("BuildTools: %v", err)
	}
	if len(run.calls) != 4 {
		t.Fatalf("ran %d builds, want 4", len(run.calls))
	}
	argv := run.calls[2].argv
	if got := argv[len(argv)-1]; got != ReleaseReporterPackage {
		t.Fatalf("build 2 compiles %q, want %q", got, ReleaseReporterPackage)
	}
	for _, a := range argv {
		if strings.HasPrefix(a, "-X") || strings.HasPrefix(a, "-buildvcs") {
			t.Errorf("release-reporter build argv %q carries %q: its version comes from the checkout, not a flag", argv, a)
		}
	}
}

// TestReleaseReporterVersionIsReadFromTheBinary: BuildTools reads the version the
// go command stamped into the release-reporter it built, with go version -m on that
// binary, and accepts only the vMAJOR.MINOR.PATCH[-pre] form run.sh accepts. A
// refusal names the binary and leaves the build context empty.
func TestReleaseReporterVersionIsReadFromTheBinary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		info   string
		goErr  bool
		refuse string
	}{
		{name: "a pseudo-version past a tag", info: versionInfo("v0.1.4-0.20261105123045-abcdef123456")},
		{name: "a tagged release", info: versionInfo("v0.1.3")},
		{name: "a pre-release", info: versionInfo("v1.2.3-rc.1")},
		{name: "an empty module version", info: versionInfo(""), refuse: "carries no main module version"},
		{name: "no mod line", info: "release-reporter: go1.27.1\n\tpath\tgt.local/devops/cmd/release-reporter\n", refuse: "carries no main module version"},
		{name: "(devel)", info: versionInfo("(devel)"), refuse: "is a (devel) build"},
		{name: "a dirty build", info: versionInfo("v0.1.4-0.20261105123045-abcdef123456+dirty"), refuse: "not vMAJOR.MINOR.PATCH[-pre]"},
		{name: "a version with no v", info: versionInfo("0.1.4"), refuse: "not vMAJOR.MINOR.PATCH[-pre]"},
		{name: "a version with no patch", info: versionInfo("v0.1"), refuse: "not vMAJOR.MINOR.PATCH[-pre]"},
		{name: "go version fails", goErr: true, refuse: "cannot read the version of release-reporter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, run, _ := toolsBuilder(t)
			var readPath string
			b.Go = func(_ string, _ []string, args ...string) ([]byte, error) {
				readPath = args[len(args)-1]
				if tc.goErr {
					return nil, errors.New("go: not found")
				}
				return []byte(tc.info), nil
			}
			paths, err := b.BuildTools(context.Background())
			if built := argAfter(run.calls[2].argv, "-o"); readPath != built {
				t.Fatalf("go version -m read %q, want the binary the build wrote, %q", readPath, built)
			}
			if tc.refuse == "" {
				if err != nil {
					t.Fatalf("BuildTools: %v", err)
				}
				if len(paths) != 4 {
					t.Errorf("BuildTools returned %q, want the four tools", paths)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refuse) || !strings.Contains(err.Error(), "release-reporter") {
				t.Fatalf("BuildTools = %q, %v; want an error naming release-reporter and %q", paths, err, tc.refuse)
			}
			if paths != nil {
				t.Errorf("a refused version returned paths %q", paths)
			}
			if got := outEntries(t, b.Out); len(got) != 0 {
				t.Errorf("a refused version left %v in the build context", got)
			}
		})
	}
}

// The hm repo has no Go files at its root: its main package is cmd/hm. The other
// tests read HMPackage itself, so only this literal catches the constant being
// pointed back at the repository root (the first real image build failed with
// "no Go files" on it).
func TestHMPackageIsTheCmdHmMain(t *testing.T) {
	t.Parallel()
	if HMPackage != "./cmd/hm" {
		t.Fatalf("HMPackage = %q, want ./cmd/hm: the hm repo's main package", HMPackage)
	}
}
