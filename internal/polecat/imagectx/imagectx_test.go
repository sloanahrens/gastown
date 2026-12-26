package imagectx

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/polecat/bdbuild"
	"github.com/steveyegge/gastown/internal/polecat/seed"
)

// The fixture is a world of commits, mains and a clean gt checkout, held in
// memory. Every seam answers from it and records its call, so a test reads what
// the build ran and proves no engine was reached. Nothing here touches the disk
// except the output directory the test makes, the network or the host's git.

const (
	srcDir    = "/fx/gastown"
	beadsURL  = "http://fx.invalid/beads.git"
	devopsURL = "http://fx.invalid/devops.git"

	gastownRev = "0000000000000000000000000000000000000001"
	bdPin      = "0000000000000000000000000000000000000010"
	devopsPin  = "0000000000000000000000000000000000000020"
	beadsPin   = "0000000000000000000000000000000000000030"
	beadsMain  = "0000000000000000000000000000000000000031"
	devopsNew  = "0000000000000000000000000000000000000041"
)

// engines are the container tools the image build would call. No recorded call
// may name one.
var engines = []string{"docker", "podman", "nerdctl", "buildctl", "ctr", "crictl"}

// goMod is a go.mod with a go line and the requires given.
func goMod(module, goLine string, requires ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "module %s\n\ngo %s\n", module, goLine)
	for _, r := range requires {
		fmt.Fprintf(&b, "require %s\n", r)
	}
	return b.String()
}

// tarOf is a `git archive --format=tar` stream holding files.
func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("tar body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return buf.Bytes()
}

// world is the in-memory repositories and the calls made against them.
type world struct {
	t       *testing.T
	head    string
	dirty   bool
	commits map[string]map[string]string
	// mains maps a URL to the sha its refs/heads/main answers with.
	mains map[string]string
	// moveAfterLsRemote, when set for a URL, makes its main move after the
	// first ls-remote answer: the fetch of main then finds a different tip.
	moveAfterLsRemote map[string]string
	// fetched is the commit each fetch directory's HEAD and FETCH_HEAD name.
	fetched map[string]string
	calls   []string
	// goCalls are the go invocations, separate from calls so a test can assert
	// none ran.
	goCalls []string
	// goEnvs is the environment each go call ran with, and goArgs the argv, both
	// parallel to goCalls.
	goEnvs [][]string
	goArgs [][]string
	// gitEnvCalls are the GitEnv reads, and gitEnvs the environment each ran
	// with, parallel to them.
	gitEnvCalls []string
	gitEnvs     [][]string
	// resolve maps a commit a rev-parse asks for to the commit git answers
	// with, so a test can make a pin resolve to another commit.
	resolve map[string]string
	// The fault knobs: a substring in failRun, failGit or failGo fails the call
	// whose joined argv contains it, so a test drives one failure path. lsRemote
	// replaces an ls-remote answer. The hooks run at a step: onStatus before the
	// tree status is read, onArchive for a commit before its archive is returned,
	// and onGo after a build wrote its output. A test uses them to break the
	// output directory at the point a later step would need it.
	failRun   []string
	failGit   []string
	failGo    []string
	lsRemote  map[string]string
	onStatus  func()
	onArchive map[string]func()
	onGo      func(args []string)
	// out is the output directory the test builds into.
	out string
}

// newWorld is the default world: a clean gt checkout at gastownRev, bd and the
// two seeded rigs at their pins, and beads' main ahead of its pin.
func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t:                 t,
		head:              gastownRev,
		commits:           map[string]map[string]string{},
		mains:             map[string]string{},
		moveAfterLsRemote: map[string]string{},
		fetched:           map[string]string{},
		resolve:           map[string]string{},
		lsRemote:          map[string]string{},
		onArchive:         map[string]func(){},
	}
	w.commits[gastownRev] = map[string]string{
		"go.mod":                     goMod("github.com/steveyegge/gastown", "1.9.0"),
		"deploy/polecat/go-floor.sh": "# the image's Go floor check, as the commit holds it\n",
		"cmd/gt/main.go":             "package main\n",
	}
	w.commits[gastownRev]["docs/standards/test-engineering.md"] = "# the test engineering standard, as the commit holds it\n"
	w.commits[bdPin] = map[string]string{"go.mod": goMod("github.com/steveyegge/beads", "1.10.0")}
	w.commits[devopsPin] = map[string]string{"go.mod": goMod("github.com/steveyegge/devops", "1.8.0", "example.invalid/dep v1.0.0")}
	w.commits[beadsPin] = map[string]string{"go.mod": goMod("github.com/steveyegge/beads", "1.10.0", "example.invalid/dep v1.0.0")}
	w.commits[beadsMain] = map[string]string{"go.mod": goMod("github.com/steveyegge/beads", "1.10.0", "example.invalid/dep v1.0.0")}
	w.mains[devopsURL] = devopsPin
	w.mains[beadsURL] = beadsMain
	return w
}

// inputs is the build the default world stages into out.
func (w *world) inputs(out string) Inputs {
	w.out = out
	return Inputs{
		Src: srcDir,
		Rev: gastownRev,
		Out: out,
		BD:  daemonimage.Pin{Name: "bd", URL: beadsURL, Commit: bdPin},
		Seeds: []seed.Source{
			{Rig: BuildRig, Commit: "0000000000000000000000000000000000000099"},
			{Rig: "devops", Commit: devopsPin},
			{Rig: "beads", Commit: beadsPin},
		},
		SeedURLs: map[string]string{"devops": devopsURL, "beads": beadsURL},
	}
}

func (w *world) seams() Seams {
	return Seams{Run: w.runCmd, Git: w.gitCmd, GitEnv: w.gitEnvCmd, Go: w.goCmd}
}

// gitEnvCmd is the GitEnv seam: it records the read and the environment it ran
// with, then answers through gitCmd, which is the read's whole behaviour.
func (w *world) gitEnvCmd(dir string, env []string, args ...string) ([]byte, error) {
	w.gitEnvCalls = append(w.gitEnvCalls, fmt.Sprintf("git %s %s", dir, strings.Join(args, " ")))
	w.gitEnvs = append(w.gitEnvs, append([]string(nil), env...))
	return w.gitCmd(dir, args...)
}

func (w *world) runCmd(_ context.Context, dir string, _ []string, argv []string) error {
	w.calls = append(w.calls, fmt.Sprintf("run %s %s", dir, strings.Join(argv, " ")))
	if err := w.fault(w.failRun, argv); err != nil {
		return err
	}
	if len(argv) >= 5 && argv[0] == "git" && argv[1] == "fetch" {
		url, ref := argv[len(argv)-2], argv[len(argv)-1]
		if argv[2] == "--unshallow" {
			w.fetched[dir] = w.mains[url]
			return nil
		}
		if _, ok := w.commits[ref]; !ok {
			return fmt.Errorf("fetch: no commit %s at %s", ref, url)
		}
		w.fetched[dir] = ref
	}
	return nil
}

// fault returns the failure a knob names for argv: an error when one of subs is
// a substring of the joined argv, nil otherwise.
func (w *world) fault(subs []string, argv []string) error {
	joined := strings.Join(argv, " ")
	for _, s := range subs {
		if strings.Contains(joined, s) {
			return fmt.Errorf("fake failure on %q", s)
		}
	}
	return nil
}

func (w *world) gitCmd(dir string, args ...string) ([]byte, error) {
	w.calls = append(w.calls, fmt.Sprintf("git %s %s", dir, strings.Join(args, " ")))
	if err := w.fault(w.failGit, args); err != nil {
		return nil, err
	}
	switch args[0] {
	case "status":
		if w.onStatus != nil {
			w.onStatus()
		}
		if dir == srcDir && w.dirty {
			return []byte(" M cmd/gt/main.go\n"), nil
		}
		return nil, nil
	case "ls-remote":
		url := args[1]
		if ans, ok := w.lsRemote[url]; ok {
			return []byte(ans), nil
		}
		main := w.mains[url]
		if next, ok := w.moveAfterLsRemote[url]; ok {
			w.mains[url] = next
			delete(w.moveAfterLsRemote, url)
		}
		return []byte(main + "\trefs/heads/main\n"), nil
	case "archive":
		commit := args[len(args)-1]
		if hook := w.onArchive[commit]; hook != nil {
			hook()
		}
		files, ok := w.commits[commit]
		if !ok {
			return nil, fmt.Errorf("archive: no commit %s", commit)
		}
		return tarOf(w.t, files), nil
	case "show":
		if args[1] == "-s" {
			return []byte("1000\n"), nil
		}
		commit, name, _ := strings.Cut(args[1], ":")
		body, ok := w.commits[commit][name]
		if !ok {
			return nil, fmt.Errorf("show: %s not in %s", name, commit)
		}
		return []byte(body), nil
	case "ls-tree":
		commit := args[len(args)-1]
		var names []string
		for name := range w.commits[commit] {
			names = append(names, name)
		}
		return []byte(strings.Join(names, "\n")), nil
	case "merge-base":
		return nil, nil
	case "rev-list":
		return []byte("2\n"), nil
	case "worktree":
		return nil, nil
	case "rev-parse":
		last := args[len(args)-1]
		switch {
		case args[1] == "--short":
			return []byte(args[2][:7] + "\n"), nil
		case last == "FETCH_HEAD^{commit}":
			return []byte(w.fetched[dir] + "\n"), nil
		case last == "HEAD^{commit}" && dir == srcDir:
			return []byte(w.head + "\n"), nil
		case last == "HEAD^{commit}":
			return []byte(w.fetched[dir] + "\n"), nil
		}
		commit := strings.TrimSuffix(last, "^{commit}")
		if r, ok := w.resolve[commit]; ok {
			commit = r
		}
		if _, ok := w.commits[commit]; !ok {
			return nil, fmt.Errorf("rev-parse: no commit %s", commit)
		}
		return []byte(commit + "\n"), nil
	}
	return nil, fmt.Errorf("fake git: unexpected verb %q", args[0])
}

func (w *world) goCmd(dir string, env []string, args ...string) ([]byte, error) {
	w.goCalls = append(w.goCalls, fmt.Sprintf("go %s %s", dir, strings.Join(args, " ")))
	w.goEnvs = append(w.goEnvs, env)
	w.goArgs = append(w.goArgs, append([]string(nil), args...))
	if err := w.fault(w.failGo, args); err != nil {
		return nil, err
	}
	for i, a := range args {
		if a == "-o" && i+1 < len(args) {
			if err := os.MkdirAll(filepath.Dir(args[i+1]), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(args[i+1], []byte("bin\n"), 0o644); err != nil {
				return nil, err
			}
		}
	}
	if w.onGo != nil {
		w.onGo(args)
	}
	return nil, nil
}

// breakOut makes the output directory a regular file, so every later step that
// writes into it fails. The steps before it have written what they need.
func (w *world) breakOut() {
	w.t.Helper()
	if err := os.RemoveAll(w.out); err != nil {
		w.t.Fatalf("breakOut: %v", err)
	}
	if err := os.WriteFile(w.out, []byte("not a directory\n"), 0o644); err != nil {
		w.t.Fatalf("breakOut: %v", err)
	}
}

// makeDirAt makes a directory at rel under the output, where a later step writes
// a file, so that step fails.
func (w *world) makeDirAt(rel string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Join(w.out, rel), 0o755); err != nil {
		w.t.Fatalf("makeDirAt %s: %v", rel, err)
	}
}

// envOfCall is the environment of the one go call whose argv names pkg, failing
// the test when no call or more than one names it.
func envOfCall(t *testing.T, w *world, pkg string) []string {
	t.Helper()
	var found []string
	n := 0
	for i, c := range w.goCalls {
		if strings.HasSuffix(c, " "+pkg) {
			found = w.goEnvs[i]
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d go calls build %s, want one\n%s", n, pkg, w.dump())
	}
	return found
}

// saw reports whether a run or git call contains substr.
func (w *world) saw(substr string) bool {
	for _, c := range w.calls {
		if strings.Contains(c, substr) {
			return true
		}
	}
	return false
}

func (w *world) dump() string {
	return strings.Join(w.calls, "\n") + "\n" + strings.Join(w.goCalls, "\n")
}

// TestContextFromPinsFetchesEverySourceByURL checks each source with no checkout
// is fetched by URL at its pin, the seeded rigs' mains are read by URL, and the
// gt binaries are built from the clean checkout at --rev. A dirty tree is
// refused before any build.
func TestContextFromPinsFetchesEverySourceByURL(t *testing.T) {
	t.Parallel()
	t.Run("fetches each source at its pin by URL", func(t *testing.T) {
		w := newWorld(t)
		out := t.TempDir()
		if _, err := Build(context.Background(), w.inputs(out), w.seams()); err != nil {
			t.Fatalf("Build: %v\n%s", err, w.dump())
		}
		for _, want := range []string{
			"fetch --depth 1 " + beadsURL + " " + bdPin,
			"fetch --depth 1 " + devopsURL + " " + devopsPin,
			"fetch --depth 1 " + beadsURL + " " + beadsPin,
			"ls-remote " + devopsURL + " refs/heads/main",
			"ls-remote " + beadsURL + " refs/heads/main",
			"fetch --unshallow " + beadsURL + " refs/heads/main",
		} {
			if !w.saw(want) {
				t.Errorf("no call %q\n%s", want, w.dump())
			}
		}
		// A read of another repository's main reaches the network, so it runs
		// with git told never to prompt: a missing credential fails the read
		// instead of waiting on a terminal.
		if len(w.gitEnvCalls) == 0 {
			t.Fatalf("no main was read by URL\n%s", w.dump())
		}
		for i, c := range w.gitEnvCalls {
			if !contains(w.gitEnvs[i], "GIT_TERMINAL_PROMPT=0") {
				t.Errorf("%s ran without GIT_TERMINAL_PROMPT=0: %v", c, w.gitEnvs[i])
			}
		}
	})

	t.Run("reads the build rig from the checkout at --rev and never fetches it", func(t *testing.T) {
		w := newWorld(t)
		out := t.TempDir()
		if _, err := Build(context.Background(), w.inputs(out), w.seams()); err != nil {
			t.Fatalf("Build: %v", err)
		}
		if !w.saw("git " + srcDir + " archive --format=tar " + gastownRev) {
			t.Errorf("the build rig's tree at --rev was not archived from the checkout\n%s", w.dump())
		}
		if !w.saw("git " + srcDir + " show " + gastownRev + ":deploy/polecat/go-floor.sh") {
			t.Errorf("go-floor.sh was not read from the checkout at --rev\n%s", w.dump())
		}
		for _, c := range w.calls {
			if strings.HasPrefix(c, "run ") && strings.Contains(c, " fetch ") &&
				!strings.Contains(c, beadsURL) && !strings.Contains(c, devopsURL) {
				t.Errorf("a fetch named a URL other than the pinned sources: %s", c)
			}
		}
		want := "go " + srcDir + " build -trimpath -ldflags=-s -w -o " + filepath.Join(out, "bin", "gt") + " ./cmd/gt"
		if !contains(w.goCalls, want) {
			t.Errorf("gt was not built from the checkout at --rev\nwant %q\n%s", want, w.dump())
		}
	})

	t.Run("refuses a dirty tree before any build", func(t *testing.T) {
		w := newWorld(t)
		w.dirty = true
		_, err := Build(context.Background(), w.inputs(t.TempDir()), w.seams())
		if err == nil || !strings.Contains(err.Error(), "uncommitted or untracked changes") {
			t.Fatalf("Build error = %v, want the dirty-tree refusal", err)
		}
		if len(w.goCalls) != 0 {
			t.Errorf("a dirty tree still ran a build: %v", w.goCalls)
		}
	})
}

// TestBuildStagesTheTestStandard checks the context holds the test engineering
// standard as the commit at --rev has it. Mutation: stage it from another
// commit, or drop the write, and this goes red.
func TestBuildStagesTheTestStandard(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const text = "# the test standard at this commit\n"
	w.commits[gastownRev]["docs/standards/test-engineering.md"] = text
	out := t.TempDir()
	if _, err := Build(context.Background(), w.inputs(out), w.seams()); err != nil {
		t.Fatalf("Build: %v\n%s", err, w.dump())
	}
	if !w.saw("git " + srcDir + " show " + gastownRev + ":docs/standards/test-engineering.md") {
		t.Errorf("the standard was not read from the checkout at --rev\n%s", w.dump())
	}
	if got, err := os.ReadFile(filepath.Join(out, "test-engineering.md")); err != nil || string(got) != text {
		t.Errorf("test-engineering.md = %q (%v), want %q", got, err, text)
	}
}

// TestPolecatImageCopiesTheTestStandard pins that the image carries the staged
// standard at /etc/gt/test-engineering.md, readable by the seat user.
// Mutation: drop the COPY or change its target or mode, and this goes red.
func TestPolecatImageCopiesTheTestStandard(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "polecat", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	const want = "COPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md"
	if !strings.Contains(string(data), "\n"+want+"\n") {
		t.Errorf("deploy/polecat/Dockerfile has no %q: the image must carry the standard at /etc/gt/test-engineering.md", want)
	}
}

// checkStandardDirMode returns an error naming why the Dockerfile text leaves
// /etc/gt unenterable: the chmod must follow the standard's COPY and precede USER.
func checkStandardDirMode(dockerfile string) error {
	text := "\n" + dockerfile + "\n"
	copyAt := strings.Index(text, "\nCOPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md\n")
	chmodAt := strings.Index(text, "\nRUN chmod 0755 /etc/gt\n")
	userAt := strings.Index(text, "\nUSER sandbox\n")
	switch {
	case copyAt < 0:
		return errors.New("no COPY --chmod=0644 of test-engineering.md to /etc/gt: the image must carry the standard")
	case chmodAt < 0:
		return errors.New("no RUN chmod 0755 /etc/gt: the COPY leaves /etc/gt at 0644, which the seat user cannot enter")
	case chmodAt < copyAt:
		return errors.New("RUN chmod 0755 /etc/gt runs before the COPY, which can set the mode of a directory that already exists")
	case chmodAt > userAt || userAt < 0:
		return errors.New("RUN chmod 0755 /etc/gt does not come before USER sandbox, where root can no longer set the mode")
	}
	return nil
}

// TestPolecatDockerfileMakesTheStandardDirEnterable runs checkStandardDirMode on
// the real Dockerfile: dropping or misplacing the RUN chmod turns it red.
func TestPolecatDockerfileMakesTheStandardDirEnterable(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "polecat", "Dockerfile"))
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	if err := checkStandardDirMode(string(data)); err != nil {
		t.Errorf("deploy/polecat/Dockerfile: %v", err)
	}
}

// TestStandardDirModeRefusesEachBadOutcome drives checkStandardDirMode with literal
// Dockerfile texts, one row per refusal branch.
func TestStandardDirModeRefusesEachBadOutcome(t *testing.T) {
	t.Parallel()
	const copyLine = "COPY --chmod=0644 test-engineering.md /etc/gt/test-engineering.md\n"
	const chmodLine = "RUN chmod 0755 /etc/gt\n"
	cases := []struct{ name, text, wantErr string }{
		{"no chmod line", copyLine + "USER sandbox\n", "no RUN chmod 0755 /etc/gt"},
		{"chmod before the COPY", chmodLine + copyLine + "USER sandbox\n", "runs before the COPY"},
		{"chmod after USER sandbox", copyLine + "USER sandbox\n" + chmodLine, "does not come before USER sandbox"},
		{"no COPY line", chmodLine + "USER sandbox\n", "no COPY --chmod=0644"},
		{"no USER line", copyLine + chmodLine, "does not come before USER sandbox"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkStandardDirMode(tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("checkStandardDirMode error = %v, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// TestContextHoldsThePayloadTheDockerfileCopies checks the context holds every
// path the polecat Dockerfile copies, bd.commit and the seed directory, and that
// its printed labels carry the gt commit, the bd commit and the Go floor, the
// highest go line numerically (1.10.0, not 1.9.0).
func TestContextHoldsThePayloadTheDockerfileCopies(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	out := t.TempDir()
	res, err := Build(context.Background(), w.inputs(out), w.seams())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, rel := range []string{
		"go-floor.sh",
		"bd.commit",
		filepath.Join("bin", "gt"),
		filepath.Join("bin", "bd"),
		filepath.Join("bin", "polecat-image"),
		filepath.Join("bin", "sweep-run"),
		filepath.Join("bin", "gt-gocacheprog"),
		filepath.Join("seed", "gastown", "go.mod"),
		filepath.Join("seed", "devops", "go.mod"),
		filepath.Join("seed", "beads", "go.mod"),
	} {
		if _, err := os.Stat(filepath.Join(out, rel)); err != nil {
			t.Errorf("the context has no %s: %v", rel, err)
		}
	}
	bdCommit, err := os.ReadFile(filepath.Join(out, "bd.commit"))
	if err != nil || strings.TrimSpace(string(bdCommit)) != bdPin {
		t.Errorf("bd.commit = %q (%v), want %s", bdCommit, err, bdPin)
	}
	for _, want := range []string{
		"context: " + out,
		"label: org.gastown.gt-commit=" + gastownRev,
		"label: org.gastown.bd-commit=" + bdPin,
		"label: go-floor=1.10.0",
	} {
		if !contains(res.Lines(), want) {
			t.Errorf("the printed lines lack %q\n%s", want, strings.Join(res.Lines(), "\n"))
		}
	}
	// The town binaries are cross-compiled for the image's platform by the
	// build's environment, not by the recipe.
	for _, pkg := range []string{"./cmd/gt", "./plugins/polecat-image", "./cmd/sweep-run", "./cmd/gt-gocacheprog"} {
		env := envOfCall(t, w, pkg)
		for _, want := range []string{"GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0"} {
			if !contains(env, want) {
				t.Errorf("%s is built without %s in its environment", pkg, want)
			}
		}
	}
	if res.GoFloor != "1.10.0" {
		t.Errorf("GoFloor = %q, want 1.10.0", res.GoFloor)
	}
}

// TestGTPinMatchesTheDaemonImageGtBuild compares the gt compile the context
// command runs with the one the daemon image runs, each recorded from its own
// production call. The daemon image stamps gt's rev on purpose (gt-yjzepk), and
// the two write to different directories, so the stamp and the output path are
// compared aside. The daemon image has not gained the -s -w strip flags the
// polecat binaries are linked with yet (gt-aermmg), so the ldflags are compared
// aside too, and the polecat side's strip flag is asserted here. The polecat
// half of this pin belongs here, not in the daemon image's own test: that
// package cannot import this one, so a comparison there can only name the
// shared argv helper, never this package's recorded call.
// Mutation: add a flag other than -ldflags to either flow's gt build, and this
// fails.
func TestGTPinMatchesTheDaemonImageGtBuild(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if _, err := Build(context.Background(), w.inputs(t.TempDir()), w.seams()); err != nil {
		t.Fatalf("Build: %v\n%s", err, w.dump())
	}
	polecat := goArgvOf(t, w, "./cmd/gt")

	var calls [][]string
	run := func(_ context.Context, _ string, _ []string, argv []string) error {
		calls = append(calls, append([]string(nil), argv...))
		for i, a := range argv {
			if a == "-o" && i+1 < len(argv) {
				if err := os.WriteFile(argv[i+1], []byte("bin\n"), 0o644); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// The daemon image's own gt build, from a clean worktree of its gt checkout
	// at the same commit, through the same bdbuild.Env.
	b := daemonimage.Builder{
		Run: run, Git: w.gitCmd,
		Out: t.TempDir(), GTSrc: "/fx/gt", BDSrc: "/fx/beads", BDCommit: bdPin,
		OMSrc: "/fx/om", OMCommit: devopsPin,
	}
	if _, err := b.BuildBinaries(context.Background(), gastownRev); err != nil {
		t.Fatalf("BuildBinaries: %v", err)
	}
	if len(calls) < 3 || calls[0][len(calls[0])-1] != "./cmd/gt" {
		t.Fatalf("the daemon image's first build is not gt: %v", calls)
	}
	daemon := withoutLdflagsArgv(calls[0][1:]) // drop the leading "go"
	if !reflect.DeepEqual(normalizeOut(withoutLdflagsArgv(polecat)), normalizeOut(daemon)) {
		t.Errorf("the context command builds gt with %q, the daemon image with %q", polecat, daemon)
	}
	if !contains(polecat, "-ldflags=-s -w") {
		t.Errorf("the context command builds gt with %q, which lacks the -s -w strip flags", polecat)
	}
}

// TestTheTownBinariesAreBuiltThroughGoBuildArgv checks the context command
// builds gt, polecat-image, sweep-run and gt-gocacheprog with
// bdbuild.GoBuildArgv and no other argv, so the shared flags cannot drift
// between this command and the daemon image. Mutation: give one binary its own
// argv, and this fails.
func TestTheTownBinariesAreBuiltThroughGoBuildArgv(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	out := t.TempDir()
	if _, err := Build(context.Background(), w.inputs(out), w.seams()); err != nil {
		t.Fatalf("Build: %v\n%s", err, w.dump())
	}
	for _, b := range []struct{ name, pkg string }{
		{"gt", "./cmd/gt"},
		{"polecat-image", "./plugins/polecat-image"},
		{"sweep-run", "./cmd/sweep-run"},
		{"gt-gocacheprog", "./cmd/gt-gocacheprog"},
	} {
		want := bdbuild.GoBuildArgv(filepath.Join(out, "bin", b.name), b.pkg)
		if got := goArgvOf(t, w, b.pkg); !reflect.DeepEqual(got, want) {
			t.Errorf("%s was built with %q, want GoBuildArgv %q", b.name, got, want)
		}
	}
}

// TestAFailedGocacheprogCompileFailsBuildNamingIt checks that a compile of the
// cache program that fails makes Build return an error naming the binary.
// Mutation: drop gt-gocacheprog from the build list, and no call fails and this
// goes red.
func TestAFailedGocacheprogCompileFailsBuildNamingIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.failGo = []string{"./cmd/gt-gocacheprog"}
	_, err := Build(context.Background(), w.inputs(t.TempDir()), w.seams())
	if err == nil || !strings.Contains(err.Error(), "cannot build gt-gocacheprog") {
		t.Fatalf("Build error = %v, want it to name the failed gt-gocacheprog compile", err)
	}
}

// goArgvOf returns the argv of the one go call that builds pkg, failing the test
// when no call or more than one does.
func goArgvOf(t *testing.T, w *world, pkg string) []string {
	t.Helper()
	var found []string
	n := 0
	for i, c := range w.goCalls {
		if strings.HasSuffix(c, " "+pkg) {
			found = w.goArgs[i]
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d go calls build %s, want one\n%s", n, pkg, w.dump())
	}
	return found
}

// withoutLdflagsArgv returns argv with any "-ldflags" and its value, and any
// "-ldflags=<value>", removed, so a test compares the rest of a build argv.
func withoutLdflagsArgv(argv []string) []string {
	var out []string
	for i := 0; i < len(argv); i++ {
		if argv[i] == "-ldflags" {
			i++
			continue
		}
		if strings.HasPrefix(argv[i], "-ldflags=") {
			continue
		}
		out = append(out, argv[i])
	}
	return out
}

// normalizeOut replaces each "-o" value with "<out>", so two builds writing to
// different directories compare equal.
func normalizeOut(argv []string) []string {
	out := append([]string(nil), argv...)
	for i, a := range out {
		if a == "-o" && i+1 < len(out) {
			out[i+1] = "<out>"
		}
	}
	return out
}

// TestNoEngineCommandIsIssued checks no recorded call names a container engine,
// and that a seeded pin behind main with a module gap is refused by the
// pin-drift guard before any build runs.
func TestNoEngineCommandIsIssued(t *testing.T) {
	t.Parallel()
	t.Run("a successful build issues no engine command", func(t *testing.T) {
		w := newWorld(t)
		if _, err := Build(context.Background(), w.inputs(t.TempDir()), w.seams()); err != nil {
			t.Fatalf("Build: %v", err)
		}
		assertNoEngine(t, w.calls, w.goCalls)
	})

	t.Run("a pin behind main with a module gap is refused before any build", func(t *testing.T) {
		w := newWorld(t)
		// devops' main now requires a module devopsPin does not.
		w.commits[devopsNew] = map[string]string{
			"go.mod": goMod("github.com/steveyegge/devops", "1.8.0", "example.invalid/dep v1.0.0", "example.invalid/new v1.0.0"),
		}
		w.mains[devopsURL] = devopsNew
		_, err := Build(context.Background(), w.inputs(t.TempDir()), w.seams())
		if err == nil || !strings.Contains(err.Error(), "lacks modules") || !strings.Contains(err.Error(), "example.invalid/new") {
			t.Fatalf("Build error = %v, want the module-gap refusal naming example.invalid/new", err)
		}
		if len(w.goCalls) != 0 {
			t.Errorf("a refused pin still ran a build: %v", w.goCalls)
		}
		assertNoEngine(t, w.calls, w.goCalls)
	})
}

// TestContextRefusesBadInputs checks each refusal the build makes before any
// build runs: an input that is malformed, a tree that is not at --rev, a seed
// URL that does not pair with the seed pins, a URL with a credential, and a main
// that moves between its read and its fetch.
func TestContextRefusesBadInputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(w *world, in *Inputs)
		want   string
	}{
		{"a rev that is not a full sha", func(_ *world, in *Inputs) { in.Rev = "abc123" }, "not a full 40-character sha"},
		{"an out that is not absolute", func(_ *world, in *Inputs) { in.Out = "relative/out" }, "is not absolute"},
		{"a seed pin that is not a full sha", func(_ *world, in *Inputs) {
			in.Seeds[1].Commit = "abc123"
		}, "is not a full 40-character sha"},
		{"a seeded rig with no URL", func(_ *world, in *Inputs) {
			delete(in.SeedURLs, "devops")
		}, "names no URL for seeded rig devops"},
		{"a URL for a rig seed-pins does not seed", func(_ *world, in *Inputs) {
			in.SeedURLs["om"] = "http://fx.invalid/om.git"
		}, "which seed-pins does not seed"},
		{"a URL for the build rig", func(_ *world, in *Inputs) {
			in.SeedURLs[BuildRig] = "http://fx.invalid/gastown.git"
		}, "the build rig, which is seeded from --rev"},
		{"a checkout whose HEAD is not --rev", func(w *world, _ *Inputs) {
			w.head = bdPin
		}, "not --rev"},
		{"a bd URL that carries a credential", func(_ *world, in *Inputs) {
			in.BD.URL = "http://user:secret@fx.invalid/beads.git"
		}, "carries a credential"},
		{"a main that moves between its read and its fetch", func(w *world, _ *Inputs) {
			// devops' main reads as devopsNew, which differs from its pin, so it
			// is fetched; the next ls-remote answer is replaced by beadsMain.
			w.mains[devopsURL] = devopsNew
			w.commits[devopsNew] = w.commits[devopsPin]
			w.moveAfterLsRemote[devopsURL] = beadsMain
		}, "moved from"},
		{"a rig name that is a path", func(_ *world, in *Inputs) {
			in.Seeds[1].Rig = "../devops"
		}, "not a plain rig name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			in := w.inputs(t.TempDir())
			tc.mutate(w, &in)
			_, err := Build(context.Background(), in, w.seams())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Build error = %v, want it to contain %q", err, tc.want)
			}
			if strings.Contains(fmt.Sprint(err), "secret") {
				t.Errorf("the refusal echoes a credential: %v", err)
			}
			if len(w.goCalls) != 0 {
				t.Errorf("a refused input still ran a build: %v", w.goCalls)
			}
		})
	}

	t.Run("a bd pin that resolves to another commit is refused once bd is built", func(t *testing.T) {
		w := newWorld(t)
		w.resolve[bdPin] = devopsNew
		w.commits[devopsNew] = w.commits[devopsPin]
		_, err := Build(context.Background(), w.inputs(t.TempDir()), w.seams())
		if err == nil || !strings.Contains(err.Error(), "not its pin") {
			t.Fatalf("Build error = %v, want the bd commit refusal", err)
		}
		if len(w.goCalls) != 1 || !strings.Contains(w.goCalls[0], "-o") {
			t.Errorf("want bd's compile as the only build before the refusal, got %v", w.goCalls)
		}
	})

	t.Run("an out directory that is not empty", func(t *testing.T) {
		w := newWorld(t)
		out := t.TempDir()
		if err := os.WriteFile(filepath.Join(out, "left-over"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Build(context.Background(), w.inputs(out), w.seams())
		if err == nil || !strings.Contains(err.Error(), "needs an empty directory") {
			t.Fatalf("Build error = %v, want the non-empty refusal", err)
		}
	})
}

// TestParseSeedURLs checks the seed-urls file: a line per rig, comments skipped,
// and a refusal for a malformed line or a rig named twice.
func TestParseSeedURLs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      string
		want    map[string]string
		wantErr string
	}{
		{"two rigs with a comment", "# c\ndevops http://a.invalid/d.git\n\nbeads http://a.invalid/b.git\n",
			map[string]string{"devops": "http://a.invalid/d.git", "beads": "http://a.invalid/b.git"}, ""},
		{"a line with no URL", "devops\n", nil, "want \"<rig> <url>\""},
		{"a rig named twice", "devops http://a.invalid/d.git\ndevops http://a.invalid/e.git\n", nil, "rig devops is named twice"},
		{"a URL holding the owner placeholder", "devops http://a.invalid/" + config.ForgeOwnerPlaceholder + "/d.git\n", nil, "nothing expanded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseSeedURLs([]byte(tc.in))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ParseSeedURLs error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSeedURLs: %v", err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("ParseSeedURLs = %v, want %v", got, tc.want)
			}
		})
	}
}

// assertNoEngine fails when a recorded call names a container engine, whether as
// the program run or as an argument.
func assertNoEngine(t *testing.T, calls, goCalls []string) {
	t.Helper()
	for _, c := range append(append([]string{}, calls...), goCalls...) {
		for _, e := range engines {
			if strings.Contains(" "+c+" ", " "+e+" ") {
				t.Errorf("a call names the engine %q: %s", e, c)
			}
		}
	}
	if len(calls) == 0 {
		t.Fatal("no call was recorded, so nothing proves the build ran")
	}
}

func contains(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}
