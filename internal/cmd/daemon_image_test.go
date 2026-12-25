package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/templates"
)

const (
	imageTestRev         = "0123456789abcdef0123456789abcdef01234567"
	imageTestBDCommit    = "fedcba9876543210fedcba9876543210fedcba98"
	imageTestOMCommit    = "00112233445566778899aabbccddeeff00112233"
	imageTestHMCommit    = "abcdef0123456789abcdef0123456789abcdef01"
	imageTestDevCommit   = "1234567890abcdef1234567890abcdef12345678"
	imageTestMangoCommit = "2233445566778899aabbccddeeff001122334455"
)

// imageTestOwner is the Forgejo owner every fixture pin URL names, and
// imageTestPinURL builds the URL from it: the pins file the command reads and
// the plan lines it prints use this one constant, so the input and the
// expectation cannot name different owners.
const imageTestOwner = "owner"

func imageTestPinURL(repo string) string {
	return "http://forgejo:3000/" + imageTestOwner + "/" + repo + ".git"
}

// imagePinsText is the pins file newImageFixture writes, one line per source.
func imagePinsText() string {
	return "bd " + imageTestPinURL("beads") + " " + imageTestBDCommit + "\n" +
		"om " + imageTestPinURL("organic-mechanic") + " " + imageTestOMCommit + "\n" +
		"hm " + imageTestPinURL("history-man") + " " + imageTestHMCommit + "\n" +
		"devops " + imageTestPinURL("devops") + " " + imageTestDevCommit + "\n"
}

// imageRig is a set of real directories for the command's paths and deps that
// fail the test if a build seam is used: a dry run and a refusal run nothing.
// Its fake git answers only the pin-drift guard's origin/main read, with the
// pin itself each checkout holds.
type imageRig struct {
	flags daemonImageFlags
	deps  daemonImageDeps
	out   *bytes.Buffer
	calls []string
	// root is the temporary directory the rig's paths sit under; the listing
	// golden writes it as a placeholder so the text does not depend on it.
	root string
}

// imageFixture is the directory tree and the pins file a family of cases reads,
// built once under one t.TempDir(). It holds no per-case state: a rig copies its
// flags and builds its own deps and output buffer.
type imageFixture struct {
	root  string
	flags daemonImageFlags
}

// newImageFixture builds the gt source, the source directories and the pins file
// under one t.TempDir().
func newImageFixture(t *testing.T) imageFixture {
	t.Helper()
	root := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gtSrc := mk("gt")
	if err := os.MkdirAll(filepath.Join(gtSrc, "deploy", "daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gtSrc, daemonimage.DockerfilePath), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gtSrc, "deploy", "daemon", daemonimage.KnownHostsName), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx := imageFixture{root: root, flags: daemonImageFlags{
		rev: imageTestRev, out: mk("out"), gtSrc: gtSrc, bdSrc: mk("beads"),
		omSrc: mk("om"), hmSrc: mk("hm"), devopsSrc: mk("devops"),
		mangoSrc: mk("mango"), mangoCommit: imageTestMangoCommit,
		pins: filepath.Join(root, "image-pins"),
	}}
	if err := os.WriteFile(fx.flags.pins, []byte(imagePinsText()), 0o600); err != nil {
		t.Fatal(err)
	}
	return fx
}

// newImageRig is a rig on a fixture of its own.
func newImageRig(t *testing.T) *imageRig {
	t.Helper()
	return newImageRigOn(t, newImageFixture(t))
}

// newImageRigOn is a rig on fx: its own deps and output buffer, and a copy of
// fx's flags. The fakes report through this case's t.
func newImageRigOn(t *testing.T, fx imageFixture) *imageRig {
	t.Helper()
	r := &imageRig{out: &bytes.Buffer{}, root: fx.root, flags: fx.flags}
	mainBySrc := map[string]string{
		r.flags.bdSrc: imageTestBDCommit, r.flags.omSrc: imageTestOMCommit,
		r.flags.hmSrc: imageTestHMCommit, r.flags.devopsSrc: imageTestDevCommit,
	}
	r.deps = daemonImageDeps{
		run: func(context.Context, string, []string, []string) error {
			t.Error("a build command ran")
			return nil
		},
		git: func(dir string, args ...string) ([]byte, error) {
			if len(args) == 3 && args[0] == "rev-parse" && args[1] == "--verify" && args[2] == "origin/main^{commit}" {
				if sha, ok := mainBySrc[dir]; ok {
					return []byte(sha + "\n"), nil
				}
			}
			t.Error("git ran")
			return nil, nil
		},
		fetch: func(context.Context, string) (io.ReadCloser, error) {
			t.Error("the network was reached")
			return nil, nil
		},
		environ:      []string{"PATH=/usr/bin"},
		evalSymlinks: filepath.EvalSymlinks,
		out:          r.out,
	}
	return r
}

// fakeImageBuilder records the steps in order and fails the one named.
type fakeImageBuilder struct {
	calls  *[]string
	failAt string
	bins   []string
	// gatewayPaths and gatewayBDCommit are what the gt-bd context stage
	// answers: the files it staged and the full bd commit.
	gatewayPaths    []string
	gatewayBDCommit string
}

func (f fakeImageBuilder) step(name string) error {
	*f.calls = append(*f.calls, name)
	if f.failAt == name {
		return errors.New(name + " failed")
	}
	return nil
}

func (f fakeImageBuilder) StageGatewayContext(_ context.Context, rev string) ([]string, string, error) {
	if err := f.step("gateway " + rev); err != nil {
		return nil, "", err
	}
	return f.gatewayPaths, f.gatewayBDCommit, nil
}

func (f fakeImageBuilder) BuildBinaries(_ context.Context, rev string) ([]string, error) {
	if err := f.step("binaries " + rev); err != nil {
		return nil, err
	}
	return []string{"/out/gt", "/out/bd", "/out/om", "/out/trackerd", "/out/trackerbackup", "/out/gt-wrap"}, nil
}

func (f fakeImageBuilder) BuildPlugins(_ context.Context, rev string) ([]string, error) {
	if err := f.step("plugins " + rev); err != nil {
		return nil, err
	}
	return []string{"/out/plugins/app-promote/app-promote", "/out/plugins/town-metrics/town-metrics"}, nil
}

func (f fakeImageBuilder) BuildTools(context.Context) ([]string, error) {
	if err := f.step("hm tools"); err != nil {
		return nil, err
	}
	return []string{"/out/hm", "/out/devops-reporter", "/out/release-reporter"}, nil
}

func (f fakeImageBuilder) BuildMango(context.Context) ([]string, error) {
	if err := f.step("mango"); err != nil {
		return nil, err
	}
	return []string{"/out/mango/mango", "/out/mango/mango.sha"}, nil
}

func (f fakeImageBuilder) FetchClaudeCLI(context.Context) (string, error) {
	if err := f.step("claude"); err != nil {
		return "", err
	}
	return "/out/claude", nil
}

func (f fakeImageBuilder) FetchClientTools(context.Context) ([]string, error) {
	if err := f.step("tools"); err != nil {
		return nil, err
	}
	return []string{"/out/openshell", "/out/docker", "/out/kubectl"}, nil
}

func (f fakeImageBuilder) BuildImage(_ context.Context, rev string, bins []string) (string, error) {
	if err := f.step("image " + rev + " " + strings.Join(bins, ",")); err != nil {
		return "", err
	}
	return daemonimage.ImageTag(rev), nil
}

// Without --apply the command prints the plan and runs nothing: no command, no
// git, no download, and the output directory holds no file afterwards.
func TestDaemonImageDryRunPrintsThePlanAndRunsNothing(t *testing.T) {
	t.Parallel()
	r := newImageRig(t)

	if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
		t.Fatalf("runDaemonImage: %v", err)
	}

	out := r.out.String()
	for _, want := range []string{
		"pins: " + r.flags.pins,
		"pin bd: " + imageTestPinURL("beads") + " at " + imageTestBDCommit,
		"pin om: " + imageTestPinURL("organic-mechanic") + " at " + imageTestOMCommit,
		"pin hm: " + imageTestPinURL("history-man") + " at " + imageTestHMCommit,
		"pin devops: " + imageTestPinURL("devops") + " at " + imageTestDevCommit,
		"build gt: go build -trimpath -ldflags -s -w",
		"-o " + filepath.Join(r.flags.out, "gt") + " ./cmd/gt",
		"build bd: go build -trimpath -ldflags -s -w",
		"./cmd/bd",
		"build om: go build -trimpath -ldflags -s -w -X main.version=" + imageTestOMCommit + " -o " + filepath.Join(r.flags.out, "om") + " ./cmd/om",
		"build trackerd: go build -trimpath -ldflags -s -w -o " + filepath.Join(r.flags.out, "trackerd") + " ./cmd/trackerd   (in tracker/ of a clean worktree of " + r.flags.gtSrc + " at " + imageTestRev + ")",
		"build trackerbackup: go build -trimpath -ldflags -s -w -o " + filepath.Join(r.flags.out, "trackerbackup") + " ./cmd/trackerbackup   (in tracker/ of a clean worktree",
		"build gt-wrap: go build -trimpath -ldflags -s -w -o " + filepath.Join(r.flags.out, "gt-wrap") + " ./cmd/gt-wrap   (clean worktree of " + r.flags.gtSrc + " at " + imageTestRev + ")",
		"build hm: go build -trimpath -ldflags -s -w -X " + daemon.HMVersionVar() + "=" + imageTestHMCommit + " -o " + filepath.Join(r.flags.out, "hm") + " .",
		"build devops-reporter: go build -trimpath -ldflags -s -w -o " + filepath.Join(r.flags.out, "devops-reporter") + " ./cmd/reporter",
		"build release-reporter: go build -trimpath -ldflags -s -w -o " + filepath.Join(r.flags.out, "release-reporter") + " ./cmd/release-reporter",
		"check release-reporter: go version -m " + filepath.Join(r.flags.out, "release-reporter"),
		"build mango: docker --context " + daemonimage.DockerContext + " run --rm --platform linux/arm64",
		"CGO_ENABLED=1 GOOS=linux go build -trimpath -buildvcs=false",
		"fetch claude: GET ",
		"image: docker --context " + daemonimage.DockerContext + " build -f " + filepath.Join(r.flags.gtSrc, daemonimage.DockerfilePath) + " -t gt-daemon:" + imageTestRev + " " + r.flags.out,
		"dry run: nothing was run",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	entries, err := os.ReadDir(r.flags.out)
	if err != nil || len(entries) != 0 {
		t.Errorf("--out holds %d entries after a dry run (err %v), want none", len(entries), err)
	}
}

// With --apply the steps run in order, the plugins and the claude CLI join the
// binaries the image is built from, a failing step stops the rest, and the tag
// is printed.
func TestDaemonImageApplyRunsTheStepsInOrder(t *testing.T) {
	t.Parallel()
	const plugins = "/out/plugins/app-promote/app-promote,/out/plugins/town-metrics/town-metrics"
	const hmTools = "/out/hm,/out/devops-reporter,/out/release-reporter"
	const mango = "/out/mango/mango,/out/mango/mango.sha"
	const image = "image " + imageTestRev + " /out/gt,/out/bd,/out/om,/out/trackerd,/out/trackerbackup,/out/gt-wrap," + plugins + "," + hmTools + "," + mango + ",/out/claude,/out/openshell,/out/docker,/out/kubectl"
	all := []string{"binaries " + imageTestRev, "plugins " + imageTestRev, "hm tools", "mango", "claude", "tools", image}
	for _, tc := range []struct {
		name      string
		failAt    string
		want      []string
		wantTag   bool
		wantError string
	}{
		{"all succeed", "", all, true, ""},
		{"the binaries fail", "binaries " + imageTestRev, all[:1], false, "failed"},
		{"the plugins fail", "plugins " + imageTestRev, all[:2], false, "plugins " + imageTestRev + " failed"},
		{"the hm tools fail", "hm tools", all[:3], false, "hm tools failed"},
		{"the mango build fails", "mango", all[:4], false, "mango failed"},
		{"the claude CLI fails", "claude", all[:5], false, "claude failed"},
		{"the client tools fail", "tools", all[:6], false, "tools failed"},
		{"the image build fails", image, all, false, image + " failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newImageRig(t)
			r.flags.apply = true
			var calls []string
			r.deps.builder = func(daemonimage.Builder) imageBuilder {
				return fakeImageBuilder{calls: &calls, failAt: tc.failAt}
			}

			err := runDaemonImage(context.Background(), r.flags, r.deps)

			if strings.Join(calls, "|") != strings.Join(tc.want, "|") {
				t.Errorf("steps = %v, want %v", calls, tc.want)
			}
			if tc.wantError == "" && err != nil {
				t.Fatalf("runDaemonImage: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantError)
			}
			if got := strings.Contains(r.out.String(), "gt-daemon:"+imageTestRev+"\n"); got != tc.wantTag {
				t.Errorf("tag printed = %v, want %v (output %q)", got, tc.wantTag, r.out.String())
			}
		})
	}
}

// TestDaemonImageContextOnly: without --apply the flag prints the context-only
// plan and runs nothing; with --apply it runs the binaries, the plugins, the
// tools, the claude CLI and the client tools, stops before the mango build and
// the image build, and its last line names the absolute context directory.
func TestDaemonImageContextOnly(t *testing.T) {
	t.Parallel()
	t.Run("dry run", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.contextOnly = true

		if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
			t.Fatalf("runDaemonImage: %v", err)
		}

		out := r.out.String()
		if !strings.Contains(out, "dry run: nothing was run") {
			t.Errorf("a dry run did not say so:\n%s", out)
		}
		if !strings.Contains(out, daemonimage.ContextLine(r.flags.out)+"\n") {
			t.Errorf("the plan does not name the context %q:\n%s", r.flags.out, out)
		}
		for _, unwanted := range []string{"build mango:", "image: "} {
			if strings.Contains(out, unwanted) {
				t.Errorf("the context-only plan holds %q, which needs the engine:\n%s", unwanted, out)
			}
		}
	})

	// A source with no checkout is fetched from its pin, so the command has no
	// origin/main to read for it before the build; the build fetches the source
	// and checks the pin against that source's tip, so no pin is reported
	// unchecked. Only the pins with a checkout are checked here.
	t.Run("a fetched source is not reported unchecked", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.apply = true
		r.flags.contextOnly = true
		r.flags.bdSrc = ""
		var calls []string
		r.deps.builder = func(daemonimage.Builder) imageBuilder {
			return fakeImageBuilder{calls: &calls}
		}

		if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
			t.Fatalf("runDaemonImage: %v", err)
		}

		if strings.Contains(r.out.String(), "unchecked") {
			t.Errorf("the apply path reported a pin unchecked:\n%s", r.out.String())
		}
		if strings.Contains(r.out.String(), "pin-drift guard: bd") {
			t.Errorf("the command read bd's origin/main although bd is fetched:\n%s", r.out.String())
		}
	})

	steps := strings.Join([]string{
		"binaries " + imageTestRev, "plugins " + imageTestRev, "hm tools", "claude", "tools",
	}, ",")
	for _, tc := range []struct {
		name      string
		failAt    string
		want      string
		wantError string
	}{
		{"all succeed", "", steps, ""},
		{"the binaries fail", "binaries " + imageTestRev, "binaries " + imageTestRev, "failed"},
		{"the plugins fail", "plugins " + imageTestRev, "binaries " + imageTestRev + ",plugins " + imageTestRev, "plugins " + imageTestRev + " failed"},
		{"the hm tools fail", "hm tools", "binaries " + imageTestRev + ",plugins " + imageTestRev + ",hm tools", "hm tools failed"},
		{"the claude CLI fails", "claude", "binaries " + imageTestRev + ",plugins " + imageTestRev + ",hm tools,claude", "claude failed"},
		{"the client tools fail", "tools", "binaries " + imageTestRev + ",plugins " + imageTestRev + ",hm tools,claude,tools", "tools failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newImageRig(t)
			r.flags.apply = true
			r.flags.contextOnly = true
			var calls []string
			r.deps.builder = func(daemonimage.Builder) imageBuilder {
				return fakeImageBuilder{calls: &calls, failAt: tc.failAt}
			}

			err := runDaemonImage(context.Background(), r.flags, r.deps)

			if strings.Join(calls, ",") != tc.want {
				t.Errorf("steps = %v, want %v", calls, tc.want)
			}
			for _, call := range calls {
				if strings.HasPrefix(call, "mango") || strings.HasPrefix(call, "image") {
					t.Errorf("a context-only build ran %q, which needs the engine", call)
				}
			}
			// The plan is printed before the steps run, and it ends with the
			// context line; the build's own print is the one after it, so a
			// finished build names the context twice and a failed one once.
			lines := strings.Split(strings.TrimRight(r.out.String(), "\n"), "\n")
			context := daemonimage.ContextLine(r.flags.out)
			printed := 0
			for _, line := range lines {
				if line == context {
					printed++
				}
			}
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("runDaemonImage: %v", err)
				}
				if got := lines[len(lines)-1]; got != context {
					t.Errorf("last line = %q, want %q", got, context)
				}
				if printed != 2 {
					t.Errorf("the context line printed %d times, want the plan's and the build's", printed)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantError)
			}
			if printed != 1 {
				t.Errorf("a failed build printed the context line %d times, want only the plan's", printed)
			}
		})
	}
}

// TestDaemonImageGatewayContext: with --apply, --context-only and --gateway the
// command stages the gt-bd image's build context through the Builder and prints
// its listing -- the context directory, each staged file with its path, and the
// full bd commit under the label internal/ci/ctxlabels reads -- running none of
// the daemon build's steps. A failed stage returns its error and prints no
// listing.
func TestDaemonImageGatewayContext(t *testing.T) {
	t.Parallel()
	listing := func(r *imageRig, paths []string) []string {
		return []string{
			daemonimage.ContextLine(r.flags.out),
			"staged bd.real: " + paths[0],
			"staged bdgw: " + paths[1],
			"staged verbs.json: " + paths[2],
			"label: org.gastown.bd-commit=" + imageTestBDCommit,
		}
	}
	t.Run("stages and lists", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.apply, r.flags.contextOnly, r.flags.gateway = true, true, true
		paths := []string{
			filepath.Join(r.flags.out, "bd.real"),
			filepath.Join(r.flags.out, "bdgw"),
			filepath.Join(r.flags.out, "verbs.json"),
		}
		var calls []string
		r.deps.builder = func(daemonimage.Builder) imageBuilder {
			return fakeImageBuilder{calls: &calls, gatewayPaths: paths, gatewayBDCommit: imageTestBDCommit}
		}

		if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
			t.Fatalf("runDaemonImage: %v", err)
		}

		if want := "gateway " + imageTestRev; strings.Join(calls, "|") != want {
			t.Errorf("steps = %v, want only the gt-bd context stage %q", calls, want)
		}
		got := strings.Split(strings.TrimRight(r.out.String(), "\n"), "\n")
		want := listing(r, paths)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("listing =\n%s\nwant exactly:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("a failed stage returns the error and prints no listing", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.apply, r.flags.contextOnly, r.flags.gateway = true, true, true
		r.deps.builder = func(daemonimage.Builder) imageBuilder {
			return fakeImageBuilder{calls: &[]string{}, failAt: "gateway " + imageTestRev}
		}

		err := runDaemonImage(context.Background(), r.flags, r.deps)

		if err == nil || !strings.Contains(err.Error(), "gateway "+imageTestRev+" failed") {
			t.Fatalf("error = %v, want the stage's failure", err)
		}
		if out := r.out.String(); out != "" {
			t.Errorf("a failed stage printed a listing:\n%s", out)
		}
	})
	t.Run("a listing that cannot be written returns the error", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.apply, r.flags.contextOnly, r.flags.gateway = true, true, true
		paths := []string{
			filepath.Join(r.flags.out, "bd.real"),
			filepath.Join(r.flags.out, "bdgw"),
			filepath.Join(r.flags.out, "verbs.json"),
		}
		r.deps.builder = func(daemonimage.Builder) imageBuilder {
			return fakeImageBuilder{calls: &[]string{}, gatewayPaths: paths, gatewayBDCommit: imageTestBDCommit}
		}
		r.deps.out = failingWriter{}

		err := runDaemonImage(context.Background(), r.flags, r.deps)

		if err == nil || !strings.Contains(err.Error(), "printing the gt-bd build context listing") {
			t.Fatalf("error = %v, want the failed listing write", err)
		}
	})
}

// TestDaemonImageGatewayFlagRules: --gateway is refused unless --apply and
// --context-only are both set, each refusal names the flag or flags the run
// lacks and no flag it has, and nothing is built or printed.
func TestDaemonImageGatewayFlagRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		apply       bool
		contextOnly bool
		want        string
		absent      string
	}{
		{"--gateway alone", false, false, "--gateway is valid only with --apply and --context-only: ", ""},
		{"--gateway without --apply", false, true, "--gateway is valid only with --apply: ", "--context-only"},
		{"--gateway without --context-only", true, false, "--gateway is valid only with --context-only: ", "--apply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newImageRig(t)
			r.flags.apply, r.flags.contextOnly, r.flags.gateway = tc.apply, tc.contextOnly, true
			r.deps.builder = func(daemonimage.Builder) imageBuilder {
				t.Error("the builder was reached after a refused --gateway")
				return fakeImageBuilder{calls: &[]string{}}
			}

			err := runDaemonImage(context.Background(), r.flags, r.deps)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if tc.absent != "" && strings.Contains(err.Error(), tc.absent) {
				t.Errorf("the refusal names %s, which the run sets: %v", tc.absent, err)
			}
			if r.out.Len() != 0 {
				t.Errorf("a refused --gateway printed a plan:\n%s", r.out.String())
			}
		})
	}
	t.Run("the flag parses", func(t *testing.T) {
		t.Parallel()
		var got daemonImageFlags
		c := newDaemonImageCmd(func(_ context.Context, _ io.Writer, f daemonImageFlags) error {
			got = f
			return nil
		})
		c.SetArgs([]string{"--apply", "--context-only", "--gateway"})
		c.SilenceUsage, c.SilenceErrors = true, true
		if err := c.Execute(); err != nil {
			t.Fatalf("execute: %v", err)
		}
		if !got.gateway || !got.apply || !got.contextOnly {
			t.Errorf("flags = %+v, want --gateway, --apply and --context-only set", got)
		}
	})
}

// imageTreeSizes maps every path under root, relative to root, to its size.
func imageTreeSizes(root string) (map[string]int64, error) {
	sizes := map[string]int64{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sizes[rel] = info.Size()
		return nil
	})
	return sizes, err
}

// imageTreeReporter is the part of *testing.T the shared-fixture check reports
// through, so a row can drive the check with a recording reporter.
type imageTreeReporter interface {
	Errorf(format string, args ...any)
}

// checkImageTree lists root again and reports each path that differs from the
// before listing, and a listing that fails. It covers root and everything under
// it: the cases that keep their own t.TempDir are outside it by design.
func checkImageTree(rep imageTreeReporter, root string, before map[string]int64) {
	after, err := imageTreeSizes(root)
	if err != nil {
		rep.Errorf("list the fixture after the refusals: %v", err)
		return
	}
	for _, change := range imageTreeChanges(root, before, after) {
		rep.Errorf("a refusal wrote into the shared fixture: %s", change)
	}
}

// imageTreeChanges names, as absolute paths under root and in path order, each
// path that was created, removed or resized between two listings of the tree.
func imageTreeChanges(root string, before, after map[string]int64) []string {
	var changes []string
	for _, rel := range slices.Sorted(maps.Keys(after)) {
		was, ok := before[rel]
		switch {
		case !ok:
			changes = append(changes, fmt.Sprintf("created %s", filepath.Join(root, rel)))
		case was != after[rel]:
			changes = append(changes, fmt.Sprintf("resized %s from %d to %d bytes", filepath.Join(root, rel), was, after[rel]))
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[rel]; !ok {
			changes = append(changes, fmt.Sprintf("removed %s", filepath.Join(root, rel)))
		}
	}
	return changes
}

// Every refusal comes before any step runs (the rig's deps fail the test if one
// does), with --apply as well as without. Each row removes one thing; a test
// fails if any one refusal is removed. The rows share one fixture: a refusal
// writes nothing, and the cleanup fails the test, naming each path, if one did.
func TestDaemonImageRefusesBeforeAnything(t *testing.T) {
	t.Parallel()
	fx := newImageFixture(t)
	before, err := imageTreeSizes(fx.root)
	if err != nil {
		t.Fatalf("list the fixture: %v", err)
	}
	t.Cleanup(func() { checkImageTree(t, fx.root, before) })
	canon := func(t *testing.T) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "gastown", "mayor", "rig")
		if err := os.MkdirAll(filepath.Join(p, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, f *daemonImageFlags)
		want string
	}{
		{"no --rev", func(_ *testing.T, f *daemonImageFlags) { f.rev = "" }, "--rev is required"},
		{"no --out", func(_ *testing.T, f *daemonImageFlags) { f.out = "" }, "--out is required"},
		{"no --gt-src", func(_ *testing.T, f *daemonImageFlags) { f.gtSrc = "" }, "--gt-src is required"},
		{"no --mango-src", func(_ *testing.T, f *daemonImageFlags) { f.mangoSrc = "" }, "--mango-src is required"},
		{"no --mango-commit", func(_ *testing.T, f *daemonImageFlags) { f.mangoCommit = "" }, "--mango-commit is required"},
		{"no --pins", func(_ *testing.T, f *daemonImageFlags) { f.pins = "" }, "--pins is required"},
		{"a relative --out", func(_ *testing.T, f *daemonImageFlags) { f.out = "out" }, "--out \"out\" is not absolute"},
		{"a relative --gt-src", func(_ *testing.T, f *daemonImageFlags) { f.gtSrc = "gt" }, "--gt-src \"gt\" is not absolute"},
		{"a relative --bd-src", func(_ *testing.T, f *daemonImageFlags) { f.bdSrc = "beads" }, "--bd-src \"beads\" is not absolute"},
		{"a relative --om-src", func(_ *testing.T, f *daemonImageFlags) { f.omSrc = "om" }, "--om-src \"om\" is not absolute"},
		{"a relative --hm-src", func(_ *testing.T, f *daemonImageFlags) { f.hmSrc = "hm" }, "--hm-src \"hm\" is not absolute"},
		{"a relative --devops-src", func(_ *testing.T, f *daemonImageFlags) { f.devopsSrc = "devops" }, "--devops-src \"devops\" is not absolute"},
		{"a relative --mango-src", func(_ *testing.T, f *daemonImageFlags) { f.mangoSrc = "mango" }, "--mango-src \"mango\" is not absolute"},
		{"a relative --pins", func(_ *testing.T, f *daemonImageFlags) { f.pins = "image-pins" }, "--pins \"image-pins\" is not absolute"},
		{"a missing pins file", func(t *testing.T, f *daemonImageFlags) {
			f.pins = filepath.Join(t.TempDir(), "absent")
		}, "is not an existing file"},
		{"a directory for --pins", func(t *testing.T, f *daemonImageFlags) { f.pins = t.TempDir() }, "is not an existing file"},
		{"a pins file the parser refuses", func(t *testing.T, f *daemonImageFlags) {
			p := filepath.Join(t.TempDir(), "image-pins")
			if err := os.WriteFile(p, []byte("bd "+imageTestPinURL("beads")+" short\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.pins = p
		}, "line 1"},
		{"a rev that is not hex", func(_ *testing.T, f *daemonImageFlags) { f.rev = "main" }, "is not a 7+ character hex commit"},
		{"a missing directory", func(t *testing.T, f *daemonImageFlags) { f.bdSrc = filepath.Join(t.TempDir(), "absent") }, "cannot be resolved"},
		{"a file for --out", func(t *testing.T, f *daemonImageFlags) {
			p := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			f.out = p
		}, "is not an existing directory"},
		{"the canonical clone as --out", func(t *testing.T, f *daemonImageFlags) { f.out = canon(t) }, "canonical clone"},
		{"the canonical clone as --gt-src", func(t *testing.T, f *daemonImageFlags) { f.gtSrc = canon(t) }, "canonical clone"},
		{"the canonical clone as --bd-src", func(t *testing.T, f *daemonImageFlags) { f.bdSrc = canon(t) }, "canonical clone"},
		{"the canonical clone as --om-src", func(t *testing.T, f *daemonImageFlags) { f.omSrc = canon(t) }, "canonical clone"},
		{"the canonical clone as --hm-src", func(t *testing.T, f *daemonImageFlags) { f.hmSrc = canon(t) }, "canonical clone"},
		{"the canonical clone as --devops-src", func(t *testing.T, f *daemonImageFlags) { f.devopsSrc = canon(t) }, "canonical clone"},
		{"the canonical clone as --mango-src", func(t *testing.T, f *daemonImageFlags) { f.mangoSrc = canon(t) }, "canonical clone"},
		{"a directory inside the canonical clone", func(t *testing.T, f *daemonImageFlags) { f.omSrc = filepath.Join(canon(t), "sub") }, "canonical clone"},
		{"a symlink to the canonical clone", func(t *testing.T, f *daemonImageFlags) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(canon(t), link); err != nil {
				t.Fatalf("symlink: %v", err)
			}
			f.gtSrc = link
		}, "canonical clone"},
	} {
		for _, apply := range []bool{false, true} {
			name := tc.name + " dry"
			if apply {
				name = tc.name + " apply"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newImageRigOn(t, fx)
				r.flags.apply = apply
				tc.edit(t, &r.flags)
				r.deps.builder = func(daemonimage.Builder) imageBuilder {
					t.Error("the builder was reached after a refusal")
					return fakeImageBuilder{calls: &[]string{}}
				}

				err := runDaemonImage(context.Background(), r.flags, r.deps)

				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.want)
				}
				if r.out.Len() != 0 {
					t.Errorf("a refusal printed a plan:\n%s", r.out.String())
				}
			})
		}
	}
}

// TestImageTreeChangesNamesEachChange pins the cleanup's check: a listing that
// matches reports nothing, and each created, resized or removed path is named.
func TestImageTreeChangesNamesEachChange(t *testing.T) {
	t.Parallel()
	const root = "/fixture"
	for _, tc := range []struct {
		name          string
		before, after map[string]int64
		want          []string
	}{
		{"unchanged", map[string]int64{".": 4096, "out": 4096}, map[string]int64{".": 4096, "out": 4096}, nil},
		{"created under out", map[string]int64{".": 4096, "out": 4096}, map[string]int64{".": 4096, "out": 4096, "out/gt": 0},
			[]string{"created " + root + "/out/gt"}},
		{"resized", map[string]int64{"image-pins": 10}, map[string]int64{"image-pins": 12},
			[]string{"resized " + root + "/image-pins from 10 to 12 bytes"}},
		{"removed", map[string]int64{"gt": 4096, "gt/Dockerfile": 3}, map[string]int64{"gt": 4096},
			[]string{"removed " + root + "/gt/Dockerfile"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := imageTreeChanges(root, tc.before, tc.after)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("changes = %q, want %q", got, tc.want)
			}
		})
	}
}

// daemonModePlan is the plan a daemon build prints, recorded from the command
// before --gateway was added; the rig's temporary root is written "<tmp>". The
// hm line carries daemon.HMVersionVar()'s symbol, spliced in from the daemon
// package so the expectation names no path of its own (gt-d6j2mo).
var daemonModePlan = strings.ReplaceAll(`pins: <tmp>/image-pins
pin bd: http://forgejo:3000/owner/beads.git at fedcba9876543210fedcba9876543210fedcba98
pin om: http://forgejo:3000/owner/organic-mechanic.git at 00112233445566778899aabbccddeeff00112233
pin hm: http://forgejo:3000/owner/history-man.git at abcdef0123456789abcdef0123456789abcdef01
pin devops: http://forgejo:3000/owner/devops.git at 1234567890abcdef1234567890abcdef12345678
build gt: go build -trimpath -ldflags -s -w -X github.com/steveyegge/gastown/internal/cmd.Version=012345678 -X github.com/steveyegge/gastown/internal/cmd.Commit=012345678 -o <tmp>/out/gt ./cmd/gt   (clean worktree of <tmp>/gt at 0123456789abcdef0123456789abcdef01234567)
build bd: go build -trimpath -ldflags -s -w -X main.Build=short_sha_read_in_worktree -X main.Commit=fedcba9876543210fedcba9876543210fedcba98 -o <tmp>/out/bd ./cmd/bd   (clean worktree of <tmp>/beads at fedcba9876543210fedcba9876543210fedcba98)
build om: go build -trimpath -ldflags -s -w -X main.version=00112233445566778899aabbccddeeff00112233 -o <tmp>/out/om ./cmd/om   (clean worktree of <tmp>/om at 00112233445566778899aabbccddeeff00112233)
build gt-wrap: go build -trimpath -ldflags -s -w -o <tmp>/out/gt-wrap ./cmd/gt-wrap   (clean worktree of <tmp>/gt at 0123456789abcdef0123456789abcdef01234567)
build trackerd: go build -trimpath -ldflags -s -w -o <tmp>/out/trackerd ./cmd/trackerd   (in tracker/ of a clean worktree of <tmp>/gt at 0123456789abcdef0123456789abcdef01234567)
build trackerbackup: go build -trimpath -ldflags -s -w -o <tmp>/out/trackerbackup ./cmd/trackerbackup   (in tracker/ of a clean worktree of <tmp>/gt at 0123456789abcdef0123456789abcdef01234567)
build app-promote: go build -trimpath -ldflags -s -w -o <tmp>/out/plugins/app-promote/app-promote ./plugins/app-promote   (clean worktree of <tmp>/gt at 0123456789abcdef0123456789abcdef01234567)
build town-metrics: go build -trimpath -ldflags -s -w -o <tmp>/out/plugins/town-metrics/town-metrics ./plugins/town-metrics   (clean worktree of <tmp>/gt at 0123456789abcdef0123456789abcdef01234567)
build hm: go build -trimpath -ldflags -s -w -X {{HMVersionVar}}=abcdef0123456789abcdef0123456789abcdef01 -o <tmp>/out/hm ./cmd/hm   (clean worktree of <tmp>/hm at abcdef0123456789abcdef0123456789abcdef01)
build devops-reporter: go build -trimpath -ldflags -s -w -o <tmp>/out/devops-reporter ./cmd/reporter   (clean worktree of <tmp>/devops at 1234567890abcdef1234567890abcdef12345678)
build release-reporter: go build -trimpath -ldflags -s -w -o <tmp>/out/release-reporter ./cmd/release-reporter   (clean worktree of <tmp>/devops at 1234567890abcdef1234567890abcdef12345678)
build cloudcheck: go build -trimpath -ldflags -s -w -o <tmp>/out/cloudcheck ./cmd/cloudcheck   (clean worktree of <tmp>/devops at 1234567890abcdef1234567890abcdef12345678)
check release-reporter: go version -m <tmp>/out/release-reporter   (refused unless vMAJOR.MINOR.PATCH[-pre])
stage cloud-check.apps: git show 1234567890abcdef1234567890abcdef12345678:ops/cloud-check.apps -> <tmp>/out/cloud-check.apps
stage devops-plugins: git ls-tree -r 1234567890abcdef1234567890abcdef12345678 -- ops/plugins/, then git show each file -> <tmp>/out/devops-plugins
build mango: docker --context desktop-linux run --rm --platform linux/arm64 -v mango_worktree:/src -v mango_stage:/out -w /src/go-api golang:1.27-bookworm sh -c apt-get update && apt-get install -y --no-install-recommends gcc g++ && CGO_ENABLED=1 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-w -s" -o /out/mango ./cmd/mango   (clean worktree of <tmp>/mango at 2233445566778899aabbccddeeff001122334455)
fetch claude: GET http://forgejo:3000/api/packages/bot-registry/generic/claude-cli/2.1.314/claude -> <tmp>/out/claude   (sha256 a66c0a8f5d0c87a439953d797985192bbcbaefbce2e0d7b2eaa8df30ef0f3ef2)
fetch openshell: GET http://forgejo:3000/api/packages/bot-registry/generic/openshell/v0.1.12/openshell-aarch64-unknown-linux-musl.tar.gz -> <tmp>/out/openshell   (sha256 8eb74835466f39ca82d053462441680704b858410eacc42a9d5d9b735ea9f6bd)
fetch docker: GET http://forgejo:3000/api/packages/bot-registry/generic/docker/29.8.2/docker-29.8.2.tgz -> <tmp>/out/docker   (sha256 76a624e4a8e5da654d1150e808175125efb5a6f1b6aa1cbd9caee18f51047a50)
fetch kubectl: GET http://forgejo:3000/api/packages/bot-registry/generic/kubectl/v1.37.0/kubectl -> <tmp>/out/kubectl   (sha256 922df28df248cc00a9e025f947704f1d1482de64ece54cfe57e61f19eaf1eef3)
image: docker --context desktop-linux build -f <tmp>/gt/deploy/daemon/Dockerfile -t gt-daemon:0123456789abcdef0123456789abcdef01234567 <tmp>/out
`, "{{HMVersionVar}}", daemon.HMVersionVar())

// The daemon mode's listings after the plan: the dry run's footer, or the tag
// the apply prints.
const daemonImageDryRunFooter = "dry run: nothing was run. Pass --apply to build.\n"

var (
	daemonModeDryRunListing = daemonModePlan + daemonImageDryRunFooter
	daemonModeApplyListing  = daemonModePlan + "gt-daemon:" + imageTestRev + "\n"
)

// TestDaemonImageDaemonModeUnchanged latches what the daemon mode prints and
// what it exits with: the dry-run listing, the apply listing, and a failed
// step's error, byte for byte as recorded before --gateway existed. The temp
// root the rig builds in is written as a placeholder.
func TestDaemonImageDaemonModeUnchanged(t *testing.T) {
	t.Parallel()
	t.Run("dry run", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)

		if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
			t.Fatalf("runDaemonImage: %v", err)
		}

		got := strings.ReplaceAll(r.out.String(), r.root, "<tmp>")
		if got != daemonModeDryRunListing {
			t.Fatalf("the daemon dry-run listing changed. got:\n%s\nwant:\n%s", got, daemonModeDryRunListing)
		}
	})
	t.Run("apply", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.apply = true
		var calls []string
		r.deps.builder = func(daemonimage.Builder) imageBuilder {
			return fakeImageBuilder{calls: &calls}
		}

		err := runDaemonImage(context.Background(), r.flags, r.deps)

		if err != nil {
			t.Fatalf("runDaemonImage: %v", err)
		}
		got := strings.ReplaceAll(r.out.String(), r.root, "<tmp>")
		if got != daemonModeApplyListing {
			t.Fatalf("the daemon apply listing changed. got:\n%s\nwant:\n%s", got, daemonModeApplyListing)
		}
	})
	t.Run("a failed step exits non-zero", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.apply = true
		var calls []string
		r.deps.builder = func(daemonimage.Builder) imageBuilder {
			return fakeImageBuilder{calls: &calls, failAt: "binaries " + imageTestRev}
		}

		err := runDaemonImage(context.Background(), r.flags, r.deps)

		if err == nil {
			t.Fatal("a failed build step returned no error, so the command would exit 0")
		}
		got := strings.ReplaceAll(r.out.String(), r.root, "<tmp>")
		if got != daemonModePlan {
			t.Fatalf("a failed step printed:\n%s\nwant the plan alone:\n%s", got, daemonModePlan)
		}
	})
}

// The docker build argv names the explicit context and the process environment
// that reaches docker has neither DOCKER_CONTEXT nor DOCKER_HOST, whatever the
// command's own environment holds: the operator's shell cannot swap the engine.
func TestDaemonImageDockerBuildIgnoresTheShellsDockerEnvironment(t *testing.T) {
	t.Parallel()
	r := newImageRig(t)
	for _, name := range []string{"gt", "bd", "om", "trackerd", "trackerbackup", "gt-wrap", "claude", "hm", "devops-reporter", "release-reporter", "cloudcheck", "cloud-check.apps", "openshell", "docker", "kubectl"} {
		if err := os.WriteFile(filepath.Join(r.flags.out, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(r.flags.out, "mango"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mango", "mango.sha"} {
		if err := os.WriteFile(filepath.Join(r.flags.out, "mango", name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pluginBinary := func(name string) string {
		dir := filepath.Join(r.flags.out, "plugins", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var gotArgv, gotEnv []string
	r.deps.run = func(_ context.Context, _ string, env, argv []string) error {
		gotArgv, gotEnv = argv, env
		return nil
	}
	r.deps.environ = []string{"PATH=/usr/bin", "DOCKER_CONTEXT=other", "DOCKER_HOST=tcp://elsewhere:2375", "HOME=/home/x"}
	pins, err := readImagePins(r.flags.pins, ownerIs(config.DefaultForgeOwner))
	if err != nil {
		t.Fatalf("readImagePins: %v", err)
	}
	b := newDaemonImageBuilder(r.flags, r.deps, pins)

	tag, err := b.BuildImage(context.Background(), imageTestRev, []string{
		filepath.Join(r.flags.out, "gt"), filepath.Join(r.flags.out, "bd"),
		filepath.Join(r.flags.out, "om"), filepath.Join(r.flags.out, "trackerd"), filepath.Join(r.flags.out, "trackerbackup"),
		filepath.Join(r.flags.out, "gt-wrap"),
		filepath.Join(r.flags.out, "claude"),
		filepath.Join(r.flags.out, "hm"), filepath.Join(r.flags.out, "devops-reporter"), filepath.Join(r.flags.out, "release-reporter"),
		filepath.Join(r.flags.out, "cloudcheck"), filepath.Join(r.flags.out, "cloud-check.apps"),
		filepath.Join(r.flags.out, "openshell"), filepath.Join(r.flags.out, "docker"), filepath.Join(r.flags.out, "kubectl"),
		pluginBinary("app-promote"), pluginBinary("town-metrics"),
		filepath.Join(r.flags.out, "mango", "mango"), filepath.Join(r.flags.out, "mango", "mango.sha"),
	})
	if err != nil {
		t.Fatalf("BuildImage: %v", err)
	}

	if tag != "gt-daemon:"+imageTestRev {
		t.Errorf("tag = %q", tag)
	}
	if len(gotArgv) < 3 || gotArgv[0] != "docker" || gotArgv[1] != "--context" || gotArgv[2] != daemonimage.DockerContext {
		t.Errorf("docker argv = %v, want it to start docker --context %s", gotArgv, daemonimage.DockerContext)
	}
	for _, kv := range gotEnv {
		if strings.HasPrefix(kv, "DOCKER_CONTEXT=") || strings.HasPrefix(kv, "DOCKER_HOST=") {
			t.Errorf("docker ran with %s from the shell", strings.SplitN(kv, "=", 2)[0])
		}
	}
}

// TestDaemonImageBuilderTakesHMsStampSymbolFromTheDaemon: the Builder the command
// builds with carries the symbol daemon.HMVersionVar names, the one the rebuild
// job stamps, so a production image build stamps hm and BuildTools refuses an
// empty symbol. The two are compared, never spelled, so the expectation cannot
// drift from the daemon's (gt-d6j2mo).
func TestDaemonImageBuilderTakesHMsStampSymbolFromTheDaemon(t *testing.T) {
	t.Parallel()
	r := newImageRig(t)
	pins, err := readImagePins(r.flags.pins, ownerIs(config.DefaultForgeOwner))
	if err != nil {
		t.Fatalf("readImagePins: %v", err)
	}
	b := newDaemonImageBuilder(r.flags, r.deps, pins)
	if got, want := b.HMVersionVar, daemon.HMVersionVar(); got != want {
		t.Fatalf("builder HMVersionVar = %q, want daemon.HMVersionVar() = %q", got, want)
	}
}

// The command parses its flags and hands them over, with --apply off by default.
func TestDaemonImageFlagsAreWired(t *testing.T) {
	t.Parallel()
	var got daemonImageFlags
	c := newDaemonImageCmd(func(_ context.Context, _ io.Writer, f daemonImageFlags) error {
		got = f
		return nil
	})
	var _ *cobra.Command = c
	c.SetArgs([]string{"--rev", "abc1234", "--out", "/o", "--gt-src", "/g", "--bd-src", "/b", "--om-src", "/m", "--hm-src", "/h", "--devops-src", "/d", "--mango-src", "/mg", "--mango-commit", "aabbccdd", "--pins", "/p", "--forge-owner", "acme", "--town-root", "/t"})
	c.SilenceUsage, c.SilenceErrors = true, true
	if err := c.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	want := daemonImageFlags{rev: "abc1234", out: "/o", gtSrc: "/g", bdSrc: "/b", omSrc: "/m", hmSrc: "/h", devopsSrc: "/d", mangoSrc: "/mg", mangoCommit: "aabbccdd", pins: "/p", forgeOwner: "acme", townRoot: "/t"}
	if got != want {
		t.Errorf("flags = %+v, want %+v (apply off by default)", got, want)
	}
	c2 := newDaemonImageCmd(func(_ context.Context, _ io.Writer, f daemonImageFlags) error { got = f; return nil })
	c2.SetArgs([]string{"--apply"})
	c2.SilenceUsage, c2.SilenceErrors = true, true
	if err := c2.Execute(); err != nil || !got.apply {
		t.Errorf("--apply: err %v, apply %v, want it set", err, got.apply)
	}
}

// TestDaemonImageUpstreamDownloads: --upstream-downloads is off by default, the
// Builder carries it, and a dry run with it prints the publisher URLs.
func TestDaemonImageUpstreamDownloads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"off by default", []string{"--pins", "/p"}, false},
		{"set by the flag", []string{"--pins", "/p", "--upstream-downloads"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var f daemonImageFlags
			c := newDaemonImageCmd(func(_ context.Context, _ io.Writer, got daemonImageFlags) error { f = got; return nil })
			c.SetArgs(tc.args)
			c.SilenceUsage, c.SilenceErrors = true, true
			if err := c.Execute(); err != nil {
				t.Fatalf("execute: %v", err)
			}
			if f.upstreamDownloads != tc.want {
				t.Errorf("parsed --upstream-downloads = %v, want %v", f.upstreamDownloads, tc.want)
			}
			b := newDaemonImageBuilder(daemonImageFlags{upstreamDownloads: f.upstreamDownloads}, daemonImageDeps{}, nil)
			if b.UpstreamDownloads != tc.want {
				t.Errorf("builder UpstreamDownloads = %v, want %v", b.UpstreamDownloads, tc.want)
			}
		})
	}
	t.Run("dry run prints the upstream URLs", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.upstreamDownloads = true
		if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
			t.Fatalf("runDaemonImage: %v", err)
		}
		out := r.out.String()
		type pair struct{ upstream, registry string }
		pairs := []pair{{fmt.Sprintf(templates.ClaudeCLIUpstreamURLFormat, templates.ClaudeCLIVersion), fmt.Sprintf(templates.ClaudeCLIURLFormat, templates.ClaudeCLIVersion)}}
		for _, pin := range templates.DaemonClientTools {
			pairs = append(pairs, pair{pin.UpstreamURL, pin.URL})
		}
		for _, p := range pairs {
			if !strings.Contains(out, p.upstream) {
				t.Errorf("dry run does not print upstream URL %q:\n%s", p.upstream, out)
			}
			if strings.Contains(out, p.registry) {
				t.Errorf("dry run still prints registry URL %q:\n%s", p.registry, out)
			}
		}
	})
}

// With --pins the command hands the Builder the four commits from the file: om
// is built at its pinned commit, never at its checkout's HEAD, and the three
// commit flags it replaced are unknown flags.
func TestDaemonImagePinsFlag(t *testing.T) {
	t.Parallel()
	r := newImageRig(t)
	r.flags.apply = true
	var built daemonimage.Builder
	r.deps.builder = func(b daemonimage.Builder) imageBuilder {
		built = b
		return fakeImageBuilder{calls: &[]string{}}
	}

	if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
		t.Fatalf("runDaemonImage: %v", err)
	}

	for _, tc := range []struct{ name, got, want string }{
		{"bd", built.BDCommit, imageTestBDCommit},
		{"om", built.OMCommit, imageTestOMCommit},
		{"hm", built.HMCommit, imageTestHMCommit},
		{"devops", built.DevopsCommit, imageTestDevCommit},
	} {
		if tc.got != tc.want {
			t.Errorf("%s commit = %q, want the pin %q", tc.name, tc.got, tc.want)
		}
	}
	omLine := ""
	for _, line := range strings.Split(r.out.String(), "\n") {
		if strings.HasPrefix(line, "build om: ") {
			omLine = line
		}
	}
	if !strings.Contains(omLine, "at "+imageTestOMCommit) {
		t.Errorf("plan om line = %q, want it to build at the pinned commit %s", omLine, imageTestOMCommit)
	}
	for _, flag := range []string{"--bd-commit", "--hm-commit", "--devops-commit"} {
		c := newDaemonImageCmd(func(context.Context, io.Writer, daemonImageFlags) error { return nil })
		c.SetArgs([]string{flag, imageTestBDCommit})
		c.SilenceUsage, c.SilenceErrors = true, true
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("%s: err %v, want the flag to be unknown", flag, err)
		}
	}
}

// A pin the guard cannot place against main stops --apply before the plan is
// printed or a build step runs: the pin-drift guard's error names the pin, and
// the builder is never reached. git exits 1 for a stale pin, and with another
// status when it cannot answer, such as for a commit it does not have.
func TestDaemonImageRefusesAStalePinBeforeBuilding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		exit    error
		wantErr string
	}{
		{name: "stale pin", exit: fakeExit(1), wantErr: "not an ancestor of main"},
		{name: "unanswerable ancestry check", exit: fakeExit(128), wantErr: "cannot test whether it is an ancestor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newImageRig(t)
			r.flags.apply = true
			bySrc := map[string]string{
				r.flags.bdSrc: imageTestBDCommit, r.flags.omSrc: imageTestOMCommit,
				r.flags.hmSrc: imageTestHMCommit, r.flags.devopsSrc: imageTestDevCommit,
			}
			otherMain := strings.Repeat("9", 40)
			r.deps.git = func(dir string, args ...string) ([]byte, error) {
				if len(args) == 3 && args[0] == "rev-parse" && args[1] == "--verify" && args[2] == "origin/main^{commit}" {
					if dir == r.flags.bdSrc {
						return []byte(otherMain + "\n"), nil
					}
					return []byte(bySrc[dir] + "\n"), nil
				}
				if dir == r.flags.bdSrc && len(args) > 0 && args[0] == "merge-base" {
					return nil, tc.exit
				}
				return nil, errors.New("unexpected git call")
			}
			r.deps.builder = func(daemonimage.Builder) imageBuilder {
				t.Error("the builder was reached after a refused pin")
				return fakeImageBuilder{calls: &[]string{}}
			}

			err := runDaemonImage(context.Background(), r.flags, r.deps)

			if err == nil || !strings.Contains(err.Error(), "pin-drift guard:") || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runDaemonImage error = %v, want the pin-drift guard's refusal containing %q", err, tc.wantErr)
			}
			if out := r.out.String(); out != "" {
				t.Errorf("a refused pin printed a plan:\n%s", out)
			}
		})
	}
}

// A dry run names the pins file and each pin, and runs nothing, writes nothing
// and reaches no network: the rig's seams fail the test if they are used.
func TestDaemonImagePlanNamesThePins(t *testing.T) {
	t.Parallel()
	r := newImageRig(t)
	r.deps.git = func(string, ...string) ([]byte, error) {
		t.Error("a dry run ran git")
		return nil, nil
	}

	if err := runDaemonImage(context.Background(), r.flags, r.deps); err != nil {
		t.Fatalf("runDaemonImage: %v", err)
	}

	out := r.out.String()
	for _, want := range []string{
		"pins: " + r.flags.pins,
		"pin bd: " + imageTestPinURL("beads") + " at " + imageTestBDCommit,
		"pin om: " + imageTestPinURL("organic-mechanic") + " at " + imageTestOMCommit,
		"pin hm: " + imageTestPinURL("history-man") + " at " + imageTestHMCommit,
		"pin devops: " + imageTestPinURL("devops") + " at " + imageTestDevCommit,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	entries, err := os.ReadDir(r.flags.out)
	if err != nil || len(entries) != 0 {
		t.Errorf("--out holds %d entries after a dry run (err %v), want none", len(entries), err)
	}
}

// TestDaemonImageOwnerIsFlagThenTownThenDefault: the pins' {owner} expands to
// --forge-owner when it is set, else to --town-root's forge.owner, else to the
// setting's default; a named town with no town.json refuses before anything runs
// (gt-ucigk3).
func TestDaemonImageOwnerIsFlagThenTownThenDefault(t *testing.T) {
	t.Parallel()
	gastownTown := imageTestTown(t, `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z","forge":{"owner":"gastown"}}`)
	tests := []struct {
		name       string
		forgeOwner string
		townRoot   string
		want       string
		wantErr    string
	}{
		{"the flag wins over the town", "acme", gastownTown, "acme", ""},
		{"the town wins over the default", "", gastownTown, "gastown", ""},
		{"neither gives the default", "", "", config.DefaultForgeOwner, ""},
		{"a named town with no town.json is refused", "", imageTestTown(t, ""), "", "forge owner"},
		{"a flag that is not an owner name is refused", "org/team", "", "", "forge owner"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newImageRig(t)
			placeholder := strings.ReplaceAll(imagePinsText(), "/"+imageTestOwner+"/", "/"+config.ForgeOwnerPlaceholder+"/")
			if err := os.WriteFile(r.flags.pins, []byte(placeholder), 0o600); err != nil {
				t.Fatal(err)
			}
			r.flags.forgeOwner, r.flags.townRoot = tt.forgeOwner, tt.townRoot

			err := runDaemonImage(context.Background(), r.flags, r.deps)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("runDaemonImage = %v, want a refusal naming %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("runDaemonImage: %v", err)
			}
			if want := "pin bd: http://forgejo:3000/" + tt.want + "/beads.git at "; !strings.Contains(r.out.String(), want) {
				t.Errorf("output lacks %q:\n%s", want, r.out.String())
			}
		})
	}
}

// imageTestTown is a town root whose mayor/town.json holds townJSON; an empty
// townJSON writes no town.json at all.
func imageTestTown(t *testing.T, townJSON string) string {
	t.Helper()
	root := t.TempDir()
	if townJSON == "" {
		return root
	}
	path := filepath.Join(root, "mayor", "town.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(townJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestDaemonImageReadsTheTownOnlyForAPlaceholder: the town's forge.owner is read
// only when the pins file holds {owner} and --forge-owner does not name it. The
// town root here names no town.json, so a read of it refuses: a row that
// succeeds did not read the town (gt-ucigk3).
func TestDaemonImageReadsTheTownOnlyForAPlaceholder(t *testing.T) {
	t.Parallel()
	missingTown := imageTestTown(t, "")
	tests := []struct {
		name        string
		placeholder bool
		forgeOwner  string
		want        string // the owner the pin URLs must name, when no error is wanted
		wantErr     string
	}{
		{"no placeholder reads no town", false, "", imageTestOwner, ""},
		{"a placeholder with the flag reads no town", true, "acme", "acme", ""},
		{"a placeholder with no flag reads the town", true, "", "", "forge owner"},
		{"a bad flag is refused even with no placeholder", false, "org/team", "", "forge owner"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newImageRig(t)
			body := imagePinsText()
			if tt.placeholder {
				body = strings.ReplaceAll(body, "/"+imageTestOwner+"/", "/"+config.ForgeOwnerPlaceholder+"/")
			}
			if err := os.WriteFile(r.flags.pins, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			r.flags.forgeOwner, r.flags.townRoot = tt.forgeOwner, missingTown

			err := runDaemonImage(context.Background(), r.flags, r.deps)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("runDaemonImage = %v, want a refusal naming %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("runDaemonImage: %v", err)
			}
			if want := "pin bd: http://forgejo:3000/" + tt.want + "/beads.git at "; !strings.Contains(r.out.String(), want) {
				t.Errorf("output lacks %q:\n%s", want, r.out.String())
			}
		})
	}
}

// ownerIs is the owner resolver a test hands readImagePins: it names owner and
// reads no town.
func ownerIs(owner string) func() (string, error) {
	return func() (string, error) { return owner, nil }
}

// TestOwnerPlaceholderExpandsInEachGoReader: readImagePins expands the pins
// file's {owner} with the setting's default, so the URLs are the ones the file
// named before the placeholder; the parser refuses a placeholder nothing
// expanded (gt-ucigk3).
func TestOwnerPlaceholderExpandsInEachGoReader(t *testing.T) {
	t.Parallel()
	body := ""
	for name, repo := range map[string]string{"bd": "beads", "om": "organic-mechanic", "hm": "history-man", "devops": "devops"} {
		body += name + " http://forgejo:3000/" + config.ForgeOwnerPlaceholder + "/" + repo + ".git " + imageTestBDCommit + "\n"
	}
	path := filepath.Join(t.TempDir(), "image-pins")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	pins, err := readImagePins(path, ownerIs(config.DefaultForgeOwner))
	if err != nil {
		t.Fatalf("readImagePins: %v", err)
	}
	for _, pin := range pins {
		if want := "http://forgejo:3000/" + config.DefaultForgeOwner + "/"; !strings.HasPrefix(pin.URL, want) {
			t.Errorf("%s pin URL = %q, want it under %s", pin.Name, pin.URL, want)
		}
	}
	if _, err := daemonimage.ParsePins([]byte(body)); err == nil {
		t.Error("ParsePins accepted a URL holding the unexpanded placeholder")
	}
	if _, err := readImagePins(path, ownerIs("")); err == nil {
		t.Error("readImagePins accepted an empty owner")
	}
}

// A pins file that cannot be read is refused when it is read, not treated as
// an empty pin set.
func TestReadImagePinsRefusesAnUnreadableFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "absent")
	if _, err := readImagePins(path, ownerIs(config.DefaultForgeOwner)); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("readImagePins = %v, want an error naming the unreadable file", err)
	}
}

// TestOnlyFetchedPinsAreURLValidated: ParsePins validates every pin URL at parse
// (the gt-gg9hv.31 contract), and a build validates the URL of only the pins it
// fetches. A named checkout's pin URL is not the plan's to check, while a fetched
// pin with a malformed URL is refused before any fetch runs.
func TestOnlyFetchedPinsAreURLValidated(t *testing.T) {
	t.Parallel()
	const credentialURL = "http://user:s3cret@forgejo:3000/" + imageTestOwner + "/beads.git"
	pins := func(bdURL string) []daemonimage.Pin {
		return []daemonimage.Pin{
			{Name: "bd", URL: bdURL, Commit: imageTestBDCommit},
			{Name: "om", URL: imageTestPinURL("organic-mechanic"), Commit: imageTestOMCommit},
			{Name: "hm", URL: imageTestPinURL("history-man"), Commit: imageTestHMCommit},
			{Name: "devops", URL: imageTestPinURL("devops"), Commit: imageTestDevCommit},
		}
	}

	t.Run("a named checkout's pin URL is not checked", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		b := newDaemonImageBuilder(r.flags, r.deps, pins(credentialURL))

		if _, err := b.Plan(imageTestRev); err != nil {
			t.Fatalf("Plan with a named checkout and a malformed pin URL = %v, want no error", err)
		}
	})

	t.Run("a fetched pin's malformed URL is refused before any fetch", func(t *testing.T) {
		t.Parallel()
		r := newImageRig(t)
		r.flags.bdSrc = ""
		b := newDaemonImageBuilder(r.flags, r.deps, pins(credentialURL))

		if _, err := b.Plan(imageTestRev); err == nil || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("Plan with a fetched malformed pin URL = %v, want the credential refusal", err)
		}
	})

	t.Run("ParsePins still refuses a malformed pin URL at parse", func(t *testing.T) {
		t.Parallel()
		text := strings.Replace(imagePinsText(), imageTestPinURL("beads"), credentialURL, 1)
		_, err := daemonimage.ParsePins([]byte(text))
		if err == nil || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("ParsePins = %v, want the credential refusal", err)
		}
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "@") {
			t.Errorf("the refusal echoes the URL: %v", err)
		}
	})
}

// TestFetchProcedureHasOneCopy: the fetch steps (init, the depth-1 pin fetch, the
// detached checkout and the depth-41 main fetch for the drift check) are written
// once, in docs/daemon-container.md; the command's help and flag usage point
// there and do not repeat them.
func TestFetchProcedureHasOneCopy(t *testing.T) {
	t.Parallel()
	c := newDaemonImageCmd(func(context.Context, io.Writer, daemonImageFlags) error { return nil })
	guide := c.Long
	c.Flags().VisitAll(func(f *pflag.Flag) { guide += "\n" + f.Usage })

	for _, step := range []string{"git init", "git fetch", "FETCH_HEAD", "--depth", "detached checkout"} {
		if strings.Contains(guide, step) {
			t.Errorf("the command's help or a flag usage repeats the fetch step %q", step)
		}
	}
	if !strings.Contains(guide, "docs/daemon-container.md") {
		t.Error("the command's help does not point to docs/daemon-container.md for the fetch procedure")
	}

	body, err := os.ReadFile(filepath.Join("..", "..", "docs", "daemon-container.md"))
	if err != nil {
		t.Fatalf("reading docs/daemon-container.md: %v", err)
	}
	doc := string(body)
	for _, step := range []string{"git init", "git fetch --depth 1 <url> <commit>", "FETCH_HEAD", "git fetch --depth 41 <url> main:refs/remotes/origin/main"} {
		if !strings.Contains(doc, step) {
			t.Errorf("docs/daemon-container.md lacks the fetch step %q", step)
		}
	}
}

// A pin with no --*-src checkout is an error, never a guess at a directory.
func TestPinsMainOfRefusesAPinWithNoCheckout(t *testing.T) {
	t.Parallel()
	f := daemonImageFlags{omSrc: "/om", hmSrc: "/hm", devopsSrc: "/devops"}
	for _, pin := range []daemonimage.Pin{{Name: "bd"}, {Name: "tracker"}} {
		if _, err := pinsMainOf(f)(pin); err == nil || !strings.Contains(err.Error(), "no source checkout named") {
			t.Errorf("pinsMainOf(%s) = %v, want the no-checkout refusal", pin.Name, err)
		}
	}
}

// doerFunc is an HTTP client that is a function.
type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

// The fetcher returns the body of a 200 and an error for any other status, a
// client that fails and a URL that cannot be a request. No network is reached:
// the client is a fake.
func TestImageFetcher(t *testing.T) {
	t.Parallel()
	respond := func(code int, body string) doerFunc {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}

	body, err := imageFetcher(respond(http.StatusOK, "payload"))(context.Background(), "https://example.invalid/ok")
	if err != nil {
		t.Fatalf("200: %v", err)
	}
	got, _ := io.ReadAll(body)
	_ = body.Close()
	if string(got) != "payload" {
		t.Errorf("body = %q", got)
	}
	if _, err := imageFetcher(respond(http.StatusNotFound, "no"))(context.Background(), "https://example.invalid/absent"); err == nil || !strings.Contains(err.Error(), "Not Found") {
		t.Errorf("404 = %v, want an error naming the status", err)
	}
	failing := doerFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })
	if _, err := imageFetcher(failing)(context.Background(), "https://example.invalid/x"); err == nil {
		t.Error("a failing client was not an error")
	}
	if _, err := imageFetcher(respond(http.StatusOK, ""))(context.Background(), "https://bad host/"); err == nil {
		t.Error("a URL that cannot be a request was not an error")
	}
}

// recordingReporter is an imageTreeReporter that keeps what it is told.
type recordingReporter struct{ lines []string }

func (r *recordingReporter) Errorf(format string, args ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

// TestCheckImageTree drives the shared-fixture alarm itself: a file created
// after the listing is reported by its path, an unchanged tree reports nothing,
// and a root that cannot be listed reports the failure.
func TestCheckImageTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
		root  func(root string) string
		want  string // a substring every report must hold; "" means no report
	}{
		{"a created file is named", func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "stray"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, func(root string) string { return root }, "created " + "%s" + "/stray"},
		{"an unchanged tree reports nothing", func(*testing.T, string) {}, func(root string) string { return root }, ""},
		{"a root that does not exist reports the listing", func(*testing.T, string) {},
			func(root string) string { return filepath.Join(root, "missing") }, "list the fixture after the refusals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			before, err := imageTreeSizes(root)
			if err != nil {
				t.Fatal(err)
			}
			tc.setup(t, root)
			var rep recordingReporter
			checkImageTree(&rep, tc.root(root), before)
			want := strings.ReplaceAll(tc.want, "%s", root)
			switch {
			case want == "" && len(rep.lines) != 0:
				t.Fatalf("reported %q, want nothing", rep.lines)
			case want != "" && !strings.Contains(strings.Join(rep.lines, "\n"), want):
				t.Fatalf("reported %q, want a line holding %q", rep.lines, want)
			}
		})
	}
}
