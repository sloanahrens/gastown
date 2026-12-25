package session

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/steveyegge/gastown/internal/diskmaint/registry"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/buildsrc"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
	"github.com/steveyegge/gastown/internal/sandbox"
)

const (
	openshellTestRig      = "gastown"
	openshellTestPolecat  = "sandbox-ace"
	openshellTestSession  = "gt-gastown-sandbox-ace"
	openshellTestBranch   = "polecat/sandbox-ace/gt-1+abc"
	openshellTestRepoURL  = "http://host.docker.internal:3000/owner/gastown.git"
	openshellTestGitEmail = "host-dev@example.test"
	openshellTestWorkDir  = "/sandbox/gt/gastown/polecats/sandbox-ace/gastown"

	openshellReadyReply        = `{"name":"gt-gastown-sandbox-ace","phase":"Ready","conditions":[{"type":"Ready","status":"True"}]}`
	openshellProvisioningReply = `{"name":"gt-gastown-sandbox-ace","phase":"Provisioning","conditions":[{"type":"Ready","status":"False"}]}`
)

// openshellTestTaskFile is the task text every shared test spawn carries, so a
// spawn built from openshellSpawn needs no per-test task (gt-bkmmqw).
const openshellTestTaskFile = "## Goal\n\nFinish the hooked bead (gt-bkmmqw).\n"

// openshellTestExcludePatterns stands in for rig.LocalExcludePatterns(): the
// session package does not import internal/rig, whose closure carries beads,
// and internal/polecat pins the caller's wiring of the real list.
var openshellTestExcludePatterns = []string{".runtime/", ".claude/", ".beads/"}

var openshellTestProfile = Profile{
	Name:      "polecat-default",
	Image:     "gastown-polecat:dev",
	Policy:    "deploy/polecat/policy.yaml",
	Providers: []string{"deepseek", "forgejo-polecat"},
	CPU:       "4",
	Memory:    "8Gi",
}

// openshellTown is a town whose polecat worktree carries the runtime files
// gt writes there, plus one file that must not be sent. The town's gt source
// checkout carries the profile's policy, as the gastown repo does.
func openshellTown(t *testing.T) (town, work string) {
	t.Helper()
	town = t.TempDir()
	work = filepath.Join(town, openshellTestRig, "polecats", openshellTestPolecat, openshellTestRig)
	writeOpenshellFile(t, filepath.Join(work, "CLAUDE.md"), "role context\n")
	writeOpenshellFile(t, filepath.Join(work, ".claude", "commands", "done.md"), "done\n")
	writeOpenshellFile(t, filepath.Join(work, ".claude", "settings.local.json"), "{}\n")
	claudeDir := filepath.Join(town, openshellTestRig, "polecats", ".claude")
	writeOpenshellFile(t, filepath.Join(claudeDir, "settings.json"), openshellHostSettings)
	writeOpenshellFile(t, filepath.Join(claudeDir, "system-prompt-"+openshellTestPolecat+".md"), "town at "+town+"/mayor\n")
	source := openshellTestPolicyRoot(town)
	writeOpenshellFile(t, filepath.Join(source, "cmd", "gt", "main.go"), "package main\n")
	writeOpenshellFile(t, filepath.Join(source, "deploy", "polecat", "policy.yaml"), "version: 1\n")
	return town, work
}

func writeOpenshellFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openshellSpawn(town, work string) SpawnSpec {
	return SpawnSpec{
		TownRoot:    town,
		Rig:         openshellTestRig,
		Polecat:     openshellTestPolecat,
		Session:     openshellTestSession,
		Branch:      openshellTestBranch,
		RepoURL:     openshellTestRepoURL,
		HostWorkDir: work,
		TaskFile:    []byte(openshellTestTaskFile),

		LocalExcludePatterns: openshellTestExcludePatterns,
		Env: map[string]string{
			"GT_TOWN_ROOT":         town,
			"GT_POLECAT_PATH":      work,
			"GT_BRANCH":            openshellTestBranch,
			"CLAUDE_CONFIG_DIR":    "/host/only/config",
			"ANTHROPIC_AUTH_TOKEN": "HOST-ONLY-VALUE",
		},
	}
}

// pushCall is one push from the rig's bare repo, with how many openshell
// calls had been made when it ran.
type pushCall struct {
	bare, workDir, branch string
	sandboxCalls          int
}

// openshellTestBackend is a backend whose openshell and git are recorded,
// not run. The skeleton is a placeholder: the renderer has its own tests.
func openshellTestBackend(town string, p Profile, fake *sandbox.Fake) (*openshellBackend, *[]pushCall) {
	pushes := &[]pushCall{}
	b := &openshellBackend{
		cli:      &sandbox.CLI{Gateway: p.Gateway, Run: fake.Runner()},
		townRoot: town,
		profile:  p,
		wait:     func(context.Context, time.Duration) error { return nil },
		render:   func(sandbox.SkeletonSpec) ([]byte, error) { return []byte("skeleton"), nil },
		push: func(bare, workDir, branch string) error {
			*pushes = append(*pushes, pushCall{bare: bare, workDir: workDir, branch: branch, sandboxCalls: len(fake.Calls())})
			return nil
		},
		imageGT: func(context.Context, string) (string, error) { return openshellTestGTCommit, nil },
		// The profile's image resolves to one reference for the label check and
		// the create; the pin's own tests set their own fake.
		imageRef: func(context.Context, string, bool) (resolvedImage, error) {
			return resolvedImage{Local: openshellTestImageDigest, Create: openshellTestImageDigest}, nil
		},
		// No docker in these tests. A profile with a cache volume sets its own runner.
		docker: func(context.Context, ...string) ([]byte, []byte, error) {
			return nil, []byte("docker is not configured for this test"), errors.New("no docker")
		},
		// No git either: a comparison these tests do not set up reads as drift,
		// which is what a mismatched image is expected to be.
		git: func(string, ...string) ([]byte, error) {
			return nil, errors.New("git is not configured for this test")
		},
		gitEmail:     func() string { return openshellTestGitEmail },
		renderPrompt: openshellPromptRender,
		installedGT:  func() string { return openshellTestGTCommit },
		policyRoot:   func(townRoot string) (string, error) { return openshellTestPolicyRoot(townRoot), nil },
		// A recorder is linked in production (internal/resourcesampler sets
		// session.SeatPeakRecorder), so the test backend links one that runs the
		// seat's read through the seam, as the linked one does. The peak row's
		// own tests set theirs.
		seatPeak: seatPeakRead(nil),
	}
	return b, pushes
}

// openshellPrepareFake is a fake for a Prepare that reaches the sandbox: it
// answers `gt version` with the matching commit, and replies with the rest of
// replies. A caller that needs a different exec reply sets it in replies.
func openshellPrepareFake(replies map[string]string) *sandbox.Fake {
	if replies == nil {
		replies = map[string]string{}
	}
	if _, ok := replies["exec"]; !ok {
		replies["exec"] = openshellTestVersionReply
	}
	return &sandbox.Fake{Reply: replies}
}

// sandboxExec is the argv of `openshell sandbox exec` for the test session.
func sandboxExec(args ...string) []string {
	return append([]string{"openshell", "sandbox", "exec", "-n", openshellTestSession, "--no-tty", "--no-login-shell", "--"}, args...)
}

// stageNames replaces the random staging directory in uploaded paths with a
// fixed name, so the argv can be compared exactly.
func stageNames(calls [][]string) [][]string {
	out := make([][]string, 0, len(calls))
	for _, c := range calls {
		n := make([]string, len(c))
		for i, a := range c {
			switch {
			case strings.HasSuffix(a, "/town-skel.tgz") && !strings.HasPrefix(a, "/sandbox"):
				a = "STAGE/town-skel.tgz"
			case strings.HasSuffix(a, "/polecat-runtime.tgz") && !strings.HasPrefix(a, "/sandbox"):
				a = "STAGE/polecat-runtime.tgz"
			case strings.HasSuffix(a, "/workspace.tgz") && !strings.HasPrefix(a, "/sandbox"):
				a = "STAGE/workspace.tgz"
			}
			n[i] = a
		}
		out = append(out, n)
	}
	return out
}

func TestOpenShellPrepareBuildsTheSandboxInOrder(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	wantPush := []pushCall{{bare: filepath.Join(town, openshellTestRig, ".repo.git"), workDir: work, branch: openshellTestBranch, sandboxCalls: 0}}
	if !reflect.DeepEqual(*pushes, wantPush) {
		t.Fatalf("pushes = %+v, want %+v (the branch must reach Forgejo before the sandbox exists)", *pushes, wantPush)
	}

	create := []string{
		"openshell", "sandbox", "create",
		"--name", openshellTestSession,
		"--from", openshellTestImageDigest,
		"--policy", filepath.Join(openshellTestPolicyRoot(town), "deploy/polecat/policy.yaml"),
		"--provider", "deepseek", "--provider", "forgejo-polecat",
		"--cpu", "4", "--memory", "8Gi",
		"--label", "polecat=sandbox-ace", "--label", "rig=gastown",
		"--env-from", "BD_ACTOR=GT_SANDBOX_ENV_BD_ACTOR",
		"--env-from", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=GT_SANDBOX_ENV_CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
		"--env-from", "DISABLE_AUTOUPDATER=GT_SANDBOX_ENV_DISABLE_AUTOUPDATER",
		"--env-from", "DO_NOT_TRACK=GT_SANDBOX_ENV_DO_NOT_TRACK",
		"--env-from", "GT_POLECAT=GT_SANDBOX_ENV_GT_POLECAT",
		"--env-from", "GT_RIG=GT_SANDBOX_ENV_GT_RIG",
		"--env-from", "GT_ROLE=GT_SANDBOX_ENV_GT_ROLE",
		"--env-from", "GT_ROOT=GT_SANDBOX_ENV_GT_ROOT",
		"--env-from", "GT_SESSION_BACKEND=GT_SANDBOX_ENV_GT_SESSION_BACKEND",
		"--env-from", "GT_TMUX_SOCKET=GT_SANDBOX_ENV_GT_TMUX_SOCKET",
		"--env-from", "GT_TOWN_ROOT=GT_SANDBOX_ENV_GT_TOWN_ROOT",
		"--detach", "--no-keep",
		"--", "sh", "-c", sandboxMainScript, "sh", openshellTestSession, "", "", "", "", "1800",
		openshellTestRig, openshellTestPolecat, "",
	}
	want := [][]string{
		create,
		{"openshell", "sandbox", "get", openshellTestSession, "--output", "json"},
		sandboxExec("gt", "version"),
		{"openshell", "sandbox", "upload", "--no-git-ignore", openshellTestSession, "STAGE/town-skel.tgz", "/sandbox/"},
		sandboxExec("tar", "xzf", "/sandbox/town-skel.tgz", "-C", "/sandbox"),
		{"openshell", "sandbox", "upload", "--no-git-ignore", openshellTestSession, "STAGE/polecat-runtime.tgz", "/sandbox/"},
		sandboxExec("tar", "xzf", "/sandbox/polecat-runtime.tgz", "-C", "/sandbox"),
		sandboxExec("sh", "-c", cloneScript, "sh", openshellTestBranch, openshellTestRepoURL, openshellTestWorkDir, strconv.Itoa(sandboxCloneDepth)),
		sandboxExec("sh", "-c", excludeScript, "sh", openshellTestWorkDir, strings.Join(openshellTestExcludePatterns, "\n")),
		{"openshell", "sandbox", "upload", "--no-git-ignore", openshellTestSession, "STAGE/workspace.tgz", "/sandbox/"},
		sandboxExec("tar", "xzf", "/sandbox/workspace.tgz", "-C", openshellTestWorkDir),
		sandboxExec("sh", "-c", redirectScript, "sh", openshellTestWorkDir, "../../../mayor/rig/.beads"),
		sandboxExec("ln", "-sfnT", openshellTestWorkDir, "/sandbox/gt/work"),
	}
	if got := stageNames(fake.Calls()); !reflect.DeepEqual(got, want) {
		t.Fatalf("openshell calls:\n got %q\nwant %q", got, want)
	}
	// The socket is asserted as the literal "gt": the value openshell hands the
	// sandbox is the contract, so a change to SandboxTmuxSocket has to fail here.
	if envs := fake.Envs(); len(envs) == 0 ||
		!slices.Contains(envs[0], "GT_SANDBOX_ENV_GT_ROLE="+openshellTestRig+"/polecats/"+openshellTestPolecat) ||
		!slices.Contains(envs[0], "GT_SANDBOX_ENV_GT_TMUX_SOCKET=gt") {
		t.Fatalf("create env = %q; the contract values must reach openshell's process environment, not its argv", envs)
	}

	rec, ok, err := ReadSandboxRecord(town, openshellTestSession)
	if err != nil || !ok {
		t.Fatalf("record: ok=%v err=%v; the record is what routes the session here", ok, err)
	}
	if rec.Profile != "polecat-default" || rec.Image != "gastown-polecat:dev" || rec.Rig != openshellTestRig || rec.Polecat != openshellTestPolecat {
		t.Fatalf("record = %+v", rec)
	}
}

// With forgejo_per_seat on, the create request names the seat's own
// forgejo-seat-<polecat> in place of forgejo-polecat and keeps every other
// provider. Each seat on one profile gets its own, the profile's slice is never
// rewritten, and with the setting off the request is unchanged (gt-9x9wv8).
func TestCreateSpecPerSeatForgejoProvider(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := openshellTestProfile
	p.Providers = slices.Clone(openshellTestProfile.Providers)
	p.ForgejoPerSeat = true
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})
	for _, c := range []struct{ polecat, want string }{
		{"Furiosa", "forgejo-seat-furiosa"},
		{"nux", "forgejo-seat-nux"},
	} {
		spec := openshellSpawn(town, work)
		spec.Polecat = c.polecat
		cs, err := b.createSpec(spec, sandboxTracker{})
		if err != nil {
			t.Fatalf("createSpec(%s): %v", c.polecat, err)
		}
		if want := []string{"deepseek", c.want}; !slices.Equal(cs.Providers, want) {
			t.Fatalf("%s Providers = %v, want %v", c.polecat, cs.Providers, want)
		}
	}
	if want := []string{"deepseek", "forgejo-polecat"}; !slices.Equal(b.profile.Providers, want) {
		t.Fatalf("profile Providers = %v, want %v unchanged: a create must not rewrite the profile", b.profile.Providers, want)
	}
	off := openshellTestProfile
	off.Providers = slices.Clone(openshellTestProfile.Providers)
	bOff, _ := openshellTestBackend(town, off, &sandbox.Fake{})
	cs, err := bOff.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec with the setting off: %v", err)
	}
	if want := []string{"deepseek", "forgejo-polecat"}; !slices.Equal(cs.Providers, want) {
		t.Fatalf("Providers with the setting off = %v, want %v", cs.Providers, want)
	}
}

// A create the gateway refuses because the seat's provider does not exist
// returns that error and makes no second create: nothing retries with the
// profile's forgejo-polecat (gt-9x9wv8).
func TestOpenShellPreparePerSeatForgejoProviderRefusalIsNotRetried(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := openshellTestProfile
	p.Providers = slices.Clone(openshellTestProfile.Providers)
	p.ForgejoPerSeat = true
	refusal := errors.New("exit status 1")
	fake := openshellPrepareFake(nil)
	fake.Err = map[string]error{"create": refusal, "get": errors.New("exit status 1")}
	fake.Stderr = map[string]string{
		"create": `provider "forgejo-seat-sandbox-ace" not found`,
		"get":    `message: "sandbox not found"`,
	}
	b, _ := openshellTestBackend(town, p, fake)

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if !errors.Is(err, refusal) {
		t.Fatalf("err = %v, want the gateway's create refusal", err)
	}
	creates := 0
	for _, c := range fake.Calls() {
		if len(c) >= 3 && c[1] == "sandbox" && c[2] == "create" {
			creates++
		}
	}
	if creates != 1 {
		t.Fatalf("sandbox create calls = %d, want 1: a refused create is not retried", creates)
	}
}

// fakeImageRegistry is the host docker's image store for the pin's tests: the
// digest each reference resolves to, the gt label each image carries, and the
// references the label was read for.
type fakeImageRegistry struct {
	tags   map[string]string // reference -> digest
	labels map[string]string // digest -> gt commit label
	// retag runs once, after the first label read: the rebuild that moves the
	// tag between a Prepare's check and its create.
	retag     func()
	labelRefs []string
}

func (r *fakeImageRegistry) run(_ context.Context, args ...string) ([]byte, []byte, error) {
	if len(args) != 5 || args[0] != "image" || args[1] != "inspect" || args[2] != "--format" {
		return nil, []byte("unexpected docker call"), errors.New("unexpected docker call")
	}
	format, ref := args[3], args[4]
	digest, ok := r.tags[ref]
	switch {
	case ok:
	case imageIDPattern.MatchString(ref):
		digest = ref
	default:
		return nil, []byte("no such image: " + ref), errors.New("exit status 1")
	}
	if format == imageIDFormat {
		return []byte(digest + "\n"), nil, nil
	}
	r.labelRefs = append(r.labelRefs, ref)
	label := r.labels[digest]
	if r.retag != nil {
		retag := r.retag
		r.retag = nil
		retag()
	}
	return []byte(label + "\n"), nil, nil
}

// useFakeDocker points a backend's image resolution at the fake host docker for a
// docker-driver gateway, as dockerImageRef and imageGTFrom do in production, and at
// reg for a pulling gateway, which reads the registry only and never calls docker
// (gt-xzze6g).
func useFakeDocker(b *openshellBackend, docker *fakeImageRegistry, reg *pinRegistry) {
	b.docker = docker.run
	b.imageRef = func(ctx context.Context, image string, pull bool) (resolvedImage, error) {
		if pull {
			return pulledImage(ctx, registryInspector(&http.Client{Transport: reg}), image)
		}
		return imageRefFor(ctx, docker.run, image)
	}
	b.imageGT = func(ctx context.Context, image string) (string, error) { return imageGTFrom(ctx, docker.run, image) }
}

// The digests the pin's tests use. The checked digest is what a tag names when
// Prepare reads it; the rebuilt digest is what a rebuild moves the tag to before
// the create. Each is the sha256 of the manifest body the registry serves for
// it, as a registry names a manifest, so the digest and the body agree.
var (
	pinDigestChecked = pinDigestOf(pinManifest("checked"))
	pinDigestRebuilt = pinDigestOf(pinManifest("rebuilt"))
	pinConfigDigest  = pinDigestOf(pinConfigBody(openshellTestGTCommit))
)

// pinConfigBody is the image config blob the pin registry serves: the config a
// build records, whose label names the gt commit the image was built from.
func pinConfigBody(gtCommit string) string {
	return fmt.Sprintf(`{"architecture":"arm64","os":"linux","config":{"Labels":{%q:%q}}}`, gtCommitLabel, gtCommit)
}

// pinManifest is the manifest body the pin registry serves for one build. build
// names the build, so each build has a body of its own and a digest of its own.
func pinManifest(build string) string {
	return fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":%q,"size":2},"layers":[],"annotations":{"build":%q}}`, pinConfigDigest, build)
}

// pinDigestOf is the digest a registry names for body: the sha256 of its bytes.
func pinDigestOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// pinHost is the registry host the pulled profile's image names. The host is
// never dialled: the registry is the transport below.
const (
	pinHost = "registry.test:5000"
	pinRepo = "gastown-polecat"
	pinTag  = "dev"
)

// pinRegistry is the registry a pulling gateway's image comes from, served in
// process as an http.RoundTripper, so the registry client reaches a fake and no
// socket opens. It holds one repository tag, the digest the tag names, and the
// config blob the tag's manifest carries. The fields make it misbehave the ways
// a refusal test needs. retagTo moves the tag after the first manifest read: the
// rebuild that lands between Prepare's check and its create.
type pinRegistry struct {
	mu         sync.Mutex
	manifest   string // the manifest body the tag names now; its digest is the body's sha256
	retagTo    string // the manifest body the tag moves to after the first manifest read
	status     int    // when set, the manifest read answers with this status
	omitDigest bool   // the manifest reply carries no Docker-Content-Digest
	badDigest  string // when set, the manifest reply carries this digest instead
	down       bool   // the registry does not answer: every request fails to connect
	configBody string // when set, the config blob the manifest's config digest is served as
}

func (r *pinRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down {
		return nil, errors.New("dial tcp: connection refused")
	}
	reply := func(status int, header http.Header, body string) (*http.Response, error) {
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{
			StatusCode: status,
			Header:     header,
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}
	switch req.URL.Path {
	case "/v2/" + pinRepo + "/manifests/" + pinTag:
		if r.status != 0 {
			return reply(r.status, nil, "")
		}
		header := http.Header{"Content-Type": {"application/vnd.oci.image.manifest.v1+json"}}
		body := r.manifest
		switch {
		case r.omitDigest:
		case r.badDigest != "":
			header.Set("Docker-Content-Digest", r.badDigest)
		default:
			header.Set("Docker-Content-Digest", pinDigestOf(body))
		}
		if r.retagTo != "" {
			r.manifest, r.retagTo = r.retagTo, ""
		}
		return reply(http.StatusOK, header, body)
	}
	if strings.HasPrefix(req.URL.Path, "/v2/"+pinRepo+"/blobs/") {
		if r.configBody != "" {
			return reply(http.StatusOK, nil, r.configBody)
		}
		return reply(http.StatusOK, nil, pinConfigBody(openshellTestGTCommit))
	}
	return reply(http.StatusNotFound, nil, "")
}

// tagDigest is the digest the tag names now.
func (r *pinRegistry) tagDigest() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return pinDigestOf(r.manifest)
}

// pulledProfile is a kubernetes profile whose image is the pin registry's tag.
func pulledProfile() Profile {
	profile := openshellTestProfile
	profile.Image = pinHost + "/" + pinRepo + ":" + pinTag
	profile.Driver = config.SandboxDriverKubernetes
	return profile
}

// TestOpenShellPreparePinsTheImageDigestItChecked is gt-16oj9's case: the image
// is retagged between the label check and the create, and the sandbox is still
// created from the digest the check read. A docker driver never reads the
// registry, so the registry here is one that fails any read.
func TestOpenShellPreparePinsTheImageDigestItChecked(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	// The image the check approves carries the installed gt's commit; the one
	// the rebuild retags to carries another.
	reg := &fakeImageRegistry{
		tags:   map[string]string{openshellTestProfile.Image: pinDigestChecked},
		labels: map[string]string{pinDigestChecked: openshellTestGTCommit, pinDigestRebuilt: openshellTestDriftedGT},
	}
	reg.retag = func() { reg.tags[openshellTestProfile.Image] = pinDigestRebuilt }
	useFakeDocker(b, reg, &pinRegistry{down: true})

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if reg.tags[openshellTestProfile.Image] != pinDigestRebuilt {
		t.Fatal("the tag did not move; the test did not exercise a retag between the check and the create")
	}
	if want := []string{pinDigestChecked}; !reflect.DeepEqual(reg.labelRefs, want) {
		t.Fatalf("the gt label was read for %q, want %q: the check must read the digest", reg.labelRefs, want)
	}
	if from := createFrom(t, fake); from != pinDigestChecked {
		t.Fatalf("the create used --from %q, want the checked digest %q", from, pinDigestChecked)
	}
}

// TestOpenShellPreparePinsThePulledDigestItChecked is the pulling gateway's half
// of the pin (gt-jbuow): the registry is read for the tag, a rebuild moves the
// tag in the registry before the create, and the sandbox is still created from
// the manifest digest the read named, not from the tag.
func TestOpenShellPreparePinsThePulledDigestItChecked(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	profile := pulledProfile()
	b, _ := openshellTestBackend(town, profile, fake)
	reg := &pinRegistry{manifest: pinManifest("checked"), retagTo: pinManifest("rebuilt")}
	docker := &fakeImageRegistry{
		tags:   map[string]string{profile.Image: openshellTestImageDigest},
		labels: map[string]string{openshellTestImageDigest: openshellTestGTCommit},
	}
	useFakeDocker(b, docker, reg)

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got := reg.tagDigest(); got != pinDigestRebuilt {
		t.Fatalf("the registry tag names %q, want the rebuild %q: the test did not retag between the check and the create", got, pinDigestRebuilt)
	}
	if len(docker.labelRefs) != 0 {
		t.Fatalf("the host's docker was asked for the gt label of %q: a pulling gateway reads the registry only", docker.labelRefs)
	}
	if want := pinHost + "/" + pinRepo + "@" + pinDigestChecked; createFrom(t, fake) != want {
		t.Fatalf("the create used --from %q, want the checked manifest digest %q", createFrom(t, fake), want)
	}
}

// TestOpenShellPrepareRefusesAPulledImageWithoutAVerifiedPin is the fail-closed
// half of the pin (gt-jbuow): a registry that does not answer, answers with an
// error, answers with no digest, a malformed one, or a well-formed one its body
// does not hash to, or a reference that names no registry, refuses the spawn
// before anything is pushed or created. Each case is its own, so a refusal cannot
// pass for another.
func TestOpenShellPrepareRefusesAPulledImageWithoutAVerifiedPin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		configure func(*pinRegistry)
		image     string // a reference with no registry host, in place of the pin registry's
		wantErr   string
	}{
		{name: "a registry that does not answer", configure: func(r *pinRegistry) { r.down = true }, wantErr: "from registry " + pinHost},
		{name: "a registry that answers a server error", configure: func(r *pinRegistry) { r.status = http.StatusInternalServerError }, wantErr: "from registry " + pinHost},
		{name: "a reply with no digest", configure: func(r *pinRegistry) { r.omitDigest = true }, wantErr: "from registry " + pinHost},
		{name: "a reply with a malformed digest", configure: func(r *pinRegistry) { r.badDigest = "sha256:abc" }, wantErr: "from registry " + pinHost},
		{name: "a reply with a digest its body does not hash to", configure: func(r *pinRegistry) { r.badDigest = pinDigestOf(pinManifest("other")) }, wantErr: "from registry " + pinHost},
		{name: "a reference with no registry host", image: pinRepo + ":" + pinTag, wantErr: "names no registry host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
			profile := pulledProfile()
			if tt.image != "" {
				profile.Image = tt.image
			}
			b, pushes := openshellTestBackend(town, profile, fake)
			reg := &pinRegistry{manifest: pinManifest("checked")}
			if tt.configure != nil {
				tt.configure(reg)
			}
			useFakeDocker(b, &fakeImageRegistry{
				tags:   map[string]string{profile.Image: openshellTestImageDigest},
				labels: map[string]string{openshellTestImageDigest: openshellTestGTCommit},
			}, reg)

			if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Prepare = %v, want the spawn refused naming %q", err, tt.wantErr)
			}
			if len(*pushes) != 0 {
				t.Errorf("pushes = %+v, want none: the branch must not reach Forgejo", *pushes)
			}
			if calls := fake.Calls(); len(calls) != 0 {
				t.Errorf("openshell calls = %v, want none: a sandbox was created without a pinned digest", calls)
			}
		})
	}
}

// pinManifestFor is a manifest body naming configDigest, for the registries a
// refusal test builds with a config of its own.
func pinManifestFor(configDigest string) string {
	return fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"digest":%q,"size":2},"layers":[]}`, configDigest)
}

// TestOpenShellPrepareResolvesAPulledImageThroughTheRegistryOnly is gt-xzze6g's
// case: the daemon pod has the docker CLI and no engine, so a pulling gateway
// resolves the digest and reads the gt label from the registry, and the host's
// docker is never called. The docker runner here fails the test on any call.
func TestOpenShellPrepareResolvesAPulledImageThroughTheRegistryOnly(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	profile := pulledProfile()
	b, _ := openshellTestBackend(town, profile, fake)
	noDocker := func(_ context.Context, args ...string) ([]byte, []byte, error) {
		t.Errorf("the host's docker was called: %v", args)
		return nil, []byte("Cannot connect to the Docker daemon"), errors.New("exit status 1")
	}
	reg := &pinRegistry{manifest: pinManifest("checked")}
	b.docker = noDocker
	b.imageRef = func(ctx context.Context, image string, pull bool) (resolvedImage, error) {
		if !pull {
			t.Errorf("a kubernetes gateway was resolved as a docker one")
		}
		return pulledImage(ctx, registryInspector(&http.Client{Transport: reg}), image)
	}
	b.imageGT = func(_ context.Context, image string) (string, error) {
		t.Errorf("the docker label read ran for %s", image)
		return "", errors.New("unexpected")
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := pinHost + "/" + pinRepo + "@" + pinDigestChecked; createFrom(t, fake) != want {
		t.Fatalf("the create used --from %q, want the registry digest %q", createFrom(t, fake), want)
	}
}

// TestOpenShellPrepareRefusesAPulledImageTheRegistryCannotVouchFor: a registry
// that serves no gt label, holds no linux/arm64 entry or serves a config that does
// not hash to the digest its manifest names refuses the spawn before anything is
// pushed or created, naming the registry and the image.
func TestOpenShellPrepareRefusesAPulledImageTheRegistryCannotVouchFor(t *testing.T) {
	t.Parallel()
	labelless := `{"architecture":"arm64","os":"linux","config":{"Labels":{}}}`
	noArm := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":%q,"platform":{"os":"linux","architecture":"amd64"}}]}`, pinDigestChecked)
	tests := []struct {
		name    string
		reg     *pinRegistry
		wantErr string // "|" separates substrings the error must name
	}{
		{name: "a config with no gt label", reg: &pinRegistry{manifest: pinManifestFor(pinDigestOf(labelless)), configBody: labelless}, wantErr: "records no gt commit"},
		{name: "a manifest list with no linux/arm64 entry", reg: &pinRegistry{manifest: noArm}, wantErr: "linux/arm64"},
		{name: "a config blob that does not hash to its digest", reg: &pinRegistry{manifest: pinManifest("checked"), configBody: pinConfigBody(openshellTestDriftedGT)}, wantErr: "not the digest the manifest names"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
			profile := pulledProfile()
			b, pushes := openshellTestBackend(town, profile, fake)
			useFakeDocker(b, &fakeImageRegistry{}, tt.reg)

			_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
			if err == nil {
				t.Fatal("Prepare succeeded, want the spawn refused")
			}
			for _, want := range append(strings.Split(tt.wantErr, "|"), pinHost, profile.Image) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Prepare = %v, want it to name %q", err, want)
				}
			}
			if len(*pushes) != 0 {
				t.Errorf("pushes = %+v, want none", *pushes)
			}
			if calls := fake.Calls(); len(calls) != 0 {
				t.Errorf("openshell calls = %v, want none", calls)
			}
		})
	}
}

// TestOpenShellPrepareRefusesWhenTheDockerLabelReadFails: a docker-driver gateway
// whose host docker cannot read the image's label refuses the spawn before
// anything is pushed or created, naming the sandbox and the failure.
func TestOpenShellPrepareRefusesWhenTheDockerLabelReadFails(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)
	b.imageGT = func(context.Context, string) (string, error) {
		return "", errors.New("docker image inspect: Cannot connect to the Docker daemon")
	}
	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") || !strings.Contains(err.Error(), "sandbox ") {
		t.Fatalf("Prepare = %v, want the label read's failure named under the sandbox", err)
	}
	if len(*pushes) != 0 {
		t.Errorf("pushes = %+v, want none", *pushes)
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Errorf("openshell calls = %v, want none", calls)
	}
}

// createFrom is the image reference the recorded sandbox create named.
func createFrom(t *testing.T, fake *sandbox.Fake) string {
	t.Helper()
	var from string
	for _, call := range fake.Calls() {
		if !slices.Contains(call, "create") {
			continue
		}
		if i := slices.Index(call, "--from"); i >= 0 && i+1 < len(call) {
			from = call[i+1]
		}
	}
	return from
}

// TestOpenShellPrepareRefusesAnUnresolvableImage pins the failure branch of the
// pin: an image that will not resolve to a digest stops Prepare before the push
// and the create, so nothing is left behind.
func TestOpenShellPrepareRefusesAnUnresolvableImage(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)
	b.imageRef = func(context.Context, string, bool) (resolvedImage, error) {
		return resolvedImage{}, errors.New("no such image: gastown-polecat:dev")
	}
	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err == nil ||
		!strings.Contains(err.Error(), "no such image") {
		t.Fatalf("Prepare = %v, want the resolution's failure named", err)
	}
	if len(*pushes) != 0 {
		t.Errorf("pushes = %+v, want none: the branch must not reach Forgejo", *pushes)
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Errorf("openshell calls = %v, want none: a sandbox was created for an image that never resolved", calls)
	}
}

// The backend's commenter is the store a spawn's prompt stamp writes through:
// Prepare stamps the work bead the spec names (gt-2lu00).
func TestOpenShellPrepareStampsThePromptOnTheWorkBead(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	comments := &fakePromptComments{}
	b.comments = comments
	spec := openshellSpawn(town, work)
	spec.WorkBeadID = "gt-2lu00"
	if _, err := b.Prepare(context.Background(), spec); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(comments.calls) != 1 || comments.calls[0].id != spec.WorkBeadID {
		t.Fatalf("comments = %v, want exactly one on %s", comments.calls, spec.WorkBeadID)
	}
}

func TestOpenShellPrepareHandsBackTheSandboxEnv(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	// The host's Dolt endpoint keys reach every agent env (config.AgentEnv);
	// the sandbox drops them (its endpoint is the skeleton's .beads/metadata.json)
	// but keeps BEADS_DOLT_AUTO_START, since it still starts its own Dolt.
	spec := openshellSpawn(town, work)
	spec.Env["BEADS_DOLT_SERVER_HOST"] = "dolt.host"
	spec.Env["BEADS_DOLT_SERVER_PORT"] = "3307"
	spec.Env["BEADS_DOLT_PORT"] = "3307"
	spec.Env["BEADS_DOLT_AUTO_START"] = "0"

	prep, err := b.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if prep.WorkDir != "/sandbox/gt/work" {
		t.Fatalf("WorkDir = %q, want the common path /sandbox/gt/work", prep.WorkDir)
	}
	if !prep.OmitSecretPrefix {
		t.Fatal("OmitSecretPrefix = false; the provider, not settings/daemon.env, supplies the credentials")
	}
	// GT_TMUX_SOCKET is the literal "gt", not SandboxTmuxSocket: the value is
	// what the sandbox's tmux server is named, so the test must not track the
	// constant it is checking.
	for k, want := range map[string]string{
		"GT_TOWN_ROOT":         "/sandbox/gt",
		"GT_ROOT":              "/sandbox/gt",
		"GT_POLECAT_PATH":      openshellTestWorkDir,
		"GT_SESSION_BACKEND":   "openshell",
		"GT_TMUX_SOCKET":       "gt",
		"GT_BRANCH":            openshellTestBranch,
		"CLAUDE_CONFIG_DIR":    "",
		"ANTHROPIC_AUTH_TOKEN": "",
	} {
		if got := prep.Env[k]; got != want {
			t.Errorf("Env[%s] = an unexpected value, want %q", k, want)
		}
	}
	for _, k := range []string{"BEADS_DOLT_SERVER_HOST", "BEADS_DOLT_SERVER_PORT", "BEADS_DOLT_PORT"} {
		if v, ok := prep.Env[k]; !ok || v != "" {
			t.Errorf("Env[%s] present=%v value=%q, want present and empty so the host's endpoint does not reach the seat", k, ok, v)
		}
	}
	if got := prep.Env["BEADS_DOLT_AUTO_START"]; got != "0" {
		t.Errorf("Env[BEADS_DOLT_AUTO_START] = %q, want 0", got)
	}
	// The sandbox's Dolt endpoint is the skeleton's .beads/metadata.json, not
	// an env var: a non-empty BEADS_DOLT_ key here would override that file
	// (gt-lt6opj). BEADS_DOLT_AUTO_START is the one exception, kept above.
	for k, v := range prep.Env {
		if strings.HasPrefix(k, "BEADS_DOLT_") && k != "BEADS_DOLT_AUTO_START" && v != "" {
			t.Errorf("Env[%s] carries a non-empty BEADS_DOLT_ value; the sandbox env must carry none but BEADS_DOLT_AUTO_START", k)
		}
	}
	if b.Tmux() == nil {
		t.Fatal("Tmux() = nil after Prepare; the session's commands need the sandbox client")
	}
}

// A profile that names a separate forgejo_host moves only the clone host: the
// sandbox still reaches Dolt at the control-plane host (gt-k42fg).
func TestOpenShellForgejoHostFallsBackToTheControlPlaneHost(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		p    Profile
		want string
	}{
		{"profile names a forgejo host", Profile{ControlPlaneHost: "dolt.internal", ForgejoHost: "forgejo.internal"}, "forgejo.internal"},
		{"profile names no forgejo host", Profile{ControlPlaneHost: "dolt.internal"}, "dolt.internal"},
		{"profile names neither", Profile{}, defaultControlPlaneHost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := &openshellBackend{profile: tt.p}
			if got := b.ForgejoHost(); got != tt.want {
				t.Fatalf("ForgejoHost() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Prepare gives the skeleton the control-plane host even when the profile names
// another Forgejo host: only the clone URL the session start derives moves
// (gt-k42fg).
func TestOpenShellPrepareKeepsDoltAtTheControlPlaneHost(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := openshellTestProfile
	p.ControlPlaneHost = "dolt.internal"
	p.ForgejoHost = "forgejo.internal"
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, p, fake)
	var skeleton sandbox.SkeletonSpec
	b.render = func(s sandbox.SkeletonSpec) ([]byte, error) {
		skeleton = s
		return []byte("skeleton"), nil
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if skeleton.ControlPlaneHost != "dolt.internal" {
		t.Errorf("skeleton ControlPlaneHost = %q, want the control-plane host dolt.internal", skeleton.ControlPlaneHost)
	}
}

func TestOpenShellPrepareWaitsForReadyBetweenPolls(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(nil)
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	run := b.cli.Run
	gets := 0
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if len(argv) > 2 && argv[2] == "get" {
			gets++
			if gets == 1 {
				return []byte(openshellProvisioningReply), nil, nil
			}
			return []byte(openshellReadyReply), nil, nil
		}
		return run(ctx, argv, stdin, env)
	}
	var waits []time.Duration
	b.wait = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if gets != 2 {
		t.Fatalf("sandbox get called %d times, want 2 (Provisioning, then Ready)", gets)
	}
	if want := []time.Duration{readyInterval}; !reflect.DeepEqual(waits, want) {
		t.Fatalf("waits = %v, want %v (one pause between the two polls)", waits, want)
	}
}

// openshellTestGTCommit is the commit the test image's gt and the installed gt
// both report; openshellTestDriftedGT is an older image's commit.
const (
	openshellTestGTCommit    = "e32fa546a4992ec40088a201296a535a03ddcdde"
	openshellTestDriftedGT   = "80c667f7d1a2b3c4d5e6f708192a3b4c5d6e7f80"
	openshellTestInstalledGT = "ac578ef4" // a short commit, as make build stamps it

	// openshellTestVersionReply is what the sandbox's `gt version` prints for
	// an image built from openshellTestGTCommit.
	openshellTestVersionReply = "gt version 1.2.1 (dev: main@" + openshellTestGTCommit + ")\n"

	// openshellTestImageDigest is what the profile's image resolves to: the
	// digest the label check and the create both name.
	openshellTestImageDigest = "sha256:3f7a1c5e9b2d4a6f8c0e1b3d5a7f9c2e4b6d8a0f1c3e5b7d9a2f4c6e8b0d1a3f"
)

// TestImageRefFor covers the docker path: a docker driver names the local content
// id for both the label check and the create, a reference that already names its
// digest is created as it stands, and a docker that cannot inspect the image
// refuses with the image and docker's reason.
func TestImageRefFor(t *testing.T) {
	t.Parallel()
	const localID = openshellTestImageDigest
	pinned := "localhost:5001/gastown-polecat@" + pinDigestChecked
	tests := []struct {
		name       string
		image      string
		fail       bool   // docker fails the inspect
		stderr     string // docker's reason when it fails
		wantCreate string
		wantErr    string // "|" separates substrings the error must name
	}{
		{name: "a docker driver names the local id", image: "gastown-polecat:dev", wantCreate: localID},
		{name: "a failed docker inspect names the image and docker's reason", image: "gastown-polecat:dev", fail: true, stderr: "Cannot connect to the Docker daemon\n", wantErr: "docker image inspect gastown-polecat:dev|Cannot connect to the Docker daemon"},
		{name: "a pinned reference is named as it stands", image: pinned, wantCreate: pinned},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := func(_ context.Context, args ...string) ([]byte, []byte, error) {
				if len(args) != 5 || args[2] != "--format" || args[3] != imageIDFormat {
					t.Fatalf("docker call = %v, want image inspect for the id", args)
				}
				if tt.fail {
					return nil, []byte(tt.stderr), errors.New("exit status 1")
				}
				return []byte(localID + "\n"), nil, nil
			}
			got, err := imageRefFor(context.Background(), run, tt.image)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("imageRefFor = %+v, want a refusal naming %q", got, tt.wantErr)
				}
				for _, want := range strings.Split(tt.wantErr, "|") {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("imageRefFor = %v, want it to name %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("imageRefFor: %v", err)
			}
			if want := (resolvedImage{Local: localID, Create: tt.wantCreate}); got != want {
				t.Errorf("imageRefFor = %+v, want %+v", got, want)
			}
		})
	}
}

// TestPulledImage covers a pulling gateway's references (gt-xzze6g): the manifest
// digest the registry holds for the tag names the create, the gt commit is read
// from the config the registry serves, and docker is not involved. A reference
// that names its digest is created as it stands. A reference that names no
// registry, a registry that refuses or answers without a manifest digest, one
// that serves no label, one that holds no linux/arm64 entry, and a config that
// does not hash to its digest are each refused, naming the registry and the image.
func TestPulledImage(t *testing.T) {
	t.Parallel()
	const pulled = "localhost:5001/gastown-polecat:dev"
	pinned := "localhost:5001/gastown-polecat@" + pinDigestChecked
	label := func(commit string) map[string]string { return map[string]string{gtCommitLabel: commit} }
	tests := []struct {
		name       string
		image      string
		info       registry.ImageInfo
		inspectErr error
		wantRef    string // the "host repo ref" the registry was asked
		wantCreate string
		wantCommit string
		wantErr    string // "|" separates substrings the error must name
	}{
		{name: "a pulled tag is named by the registry's digest", image: pulled, info: registry.ImageInfo{ManifestDigest: pinDigestChecked, ConfigDigest: pinConfigDigest, Labels: label("abc")}, wantRef: "localhost:5001 gastown-polecat dev", wantCreate: "localhost:5001/gastown-polecat@" + pinDigestChecked, wantCommit: "abc"},
		{name: "a nested repository keeps its path", image: "localhost:5001/team/gastown-polecat:dev", info: registry.ImageInfo{ManifestDigest: pinDigestChecked, Labels: label("abc")}, wantRef: "localhost:5001 team/gastown-polecat dev", wantCreate: "localhost:5001/team/gastown-polecat@" + pinDigestChecked, wantCommit: "abc"},
		{name: "a reference with no tag reads as latest", image: "localhost:5001/gastown-polecat", info: registry.ImageInfo{ManifestDigest: pinDigestChecked, Labels: label("abc")}, wantRef: "localhost:5001 gastown-polecat latest", wantCreate: "localhost:5001/gastown-polecat@" + pinDigestChecked, wantCommit: "abc"},
		{name: "a pinned reference is read by its digest and named as it stands", image: pinned, info: registry.ImageInfo{ManifestDigest: pinDigestChecked, Labels: label("abc")}, wantRef: "localhost:5001 gastown-polecat " + pinDigestChecked, wantCreate: pinned, wantCommit: "abc"},
		{name: "a pinned reference the registry answers another digest for is refused", image: pinned, info: registry.ImageInfo{ManifestDigest: pinDigestRebuilt, Labels: label("abc")}, wantRef: "localhost:5001 gastown-polecat " + pinDigestChecked, wantErr: "localhost:5001|" + pinned},
		{name: "a reference with no registry host is refused", image: "gastown-polecat:dev", wantErr: "names no registry host"},
		{name: "a registry host with userinfo is refused before any lookup", image: "registry.test@evil.example/gastown-polecat:dev", wantErr: "is not a host name"},
		{name: "a registry that does not answer refuses", image: pulled, inspectErr: errors.New("dial tcp: connection refused"), wantRef: "localhost:5001 gastown-polecat dev", wantErr: "registry localhost:5001|" + pulled + "|connection refused"},
		{name: "a reply with a malformed digest refuses", image: pulled, info: registry.ImageInfo{ManifestDigest: "sha256:abc", Labels: label("abc")}, wantRef: "localhost:5001 gastown-polecat dev", wantErr: "not a manifest digest|localhost:5001"},
		{name: "an image with no gt label is read as no commit, which the check refuses", image: pulled, info: registry.ImageInfo{ManifestDigest: pinDigestChecked}, wantRef: "localhost:5001 gastown-polecat dev", wantCreate: "localhost:5001/gastown-polecat@" + pinDigestChecked, wantCommit: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			inspect := func(_ context.Context, host, repo, ref string) (registry.ImageInfo, error) {
				asked = append(asked, host+" "+repo+" "+ref)
				return tt.info, tt.inspectErr
			}
			got, err := pulledImage(context.Background(), inspect, tt.image)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("pulledImage = %+v, want a refusal naming %q", got, tt.wantErr)
				}
				for _, want := range strings.Split(tt.wantErr, "|") {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("pulledImage = %v, want it to name %q", err, want)
					}
				}
			} else {
				if err != nil {
					t.Fatalf("pulledImage: %v", err)
				}
				if got.Create != tt.wantCreate || got.Commit != tt.wantCommit || !got.CommitRead || got.Local != tt.info.ConfigDigest {
					t.Errorf("pulledImage = %+v, want create %q, commit %q, read, local %q", got, tt.wantCreate, tt.wantCommit, tt.info.ConfigDigest)
				}
				if !strings.Contains(got.Source, "localhost:5001") {
					t.Errorf("Source = %q, want it to name the registry", got.Source)
				}
			}
			var want []string
			if tt.wantRef != "" {
				want = []string{tt.wantRef}
			}
			if !reflect.DeepEqual(asked, want) {
				t.Errorf("registry reads = %q, want %q", asked, want)
			}
		})
	}
}

// schemeTransport is an http.RoundTripper that runs f, so a test sees each
// request the registry client sends.
type schemeTransport func(*http.Request) (*http.Response, error)

func (f schemeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestRegistryInspectorReachesARegistryOverTLSUnlessLoopback is the scheme the
// pulled digest is read over (gt-jbuow): a registry on any other host is reached
// over https, and only a loopback host, which docker also reads as a local
// registry, over plain HTTP.
func TestRegistryInspectorReachesARegistryOverTLSUnlessLoopback(t *testing.T) {
	t.Parallel()
	tests := []struct{ host, wantScheme string }{
		{"registry.example.com:5000", "https"},
		{"registry.test:5000", "https"},
		{"localhost:5001", "http"},
		{"127.0.0.1:5000", "http"},
		{"[::1]:5000", "http"},
		{"[::1]", "http"},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			t.Parallel()
			var sent []string
			client := &http.Client{Transport: schemeTransport(func(req *http.Request) (*http.Response, error) {
				sent = append(sent, req.URL.Scheme+"://"+req.URL.Host)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Docker-Content-Digest": {pinDigestOf("{}")}},
					Body:       io.NopCloser(strings.NewReader("{}")),
					Request:    req,
				}, nil
			})}

			// The reply is not an image, so the read ends after the first request;
			// only where that request went is under test.
			_, _ = registryInspector(client)(context.Background(), tt.host, pinRepo, pinTag)
			if want := []string{tt.wantScheme + "://" + tt.host}; !reflect.DeepEqual(sent, want) {
				t.Errorf("requests went to %q, want %q", sent, want)
			}
		})
	}
}

func TestCheckImageGT(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, imageCommit, installed, wantErr string
	}{
		{name: "full image commit matches a short installed commit", imageCommit: openshellTestGTCommit, installed: openshellTestGTCommit[:9]},
		{name: "drifted image names both commits", imageCommit: openshellTestDriftedGT, installed: openshellTestInstalledGT, wantErr: openshellTestDriftedGT + "|" + openshellTestInstalledGT},
		{name: "image without the label is refused", imageCommit: "", installed: openshellTestGTCommit, wantErr: "records no gt commit"},
		{name: "installed gt with no commit is refused", imageCommit: openshellTestGTCommit, installed: "", wantErr: "records no build commit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := checkImageGT("gastown-polecat:dev", gtLabelSource, tt.imageCommit, tt.installed, nil)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("checkImageGT = %v, want accepted", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkImageGT accepted the image, want refusal naming %q", tt.wantErr)
			}
			for _, want := range strings.Split(tt.wantErr, "|") {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

// An image behind the installed gt by commits that change no path `make build`
// reads is not drift: the sandbox runs the same gt, so the check accepts it and
// a manual install at a docs-only HEAD does not force a rebuild (gt-v18z6).
func TestCheckImageGTAcceptsADocsOnlyGap(t *testing.T) {
	t.Parallel()
	const image, installed = openshellTestDriftedGT, openshellTestGTCommit
	tests := []struct {
		name      string
		paths     []string
		queryErr  error
		wantDrift bool
	}{
		{name: "documentation, test sources and testdata between are accepted",
			paths: []string{"docs/sandbox.md", "README.md", "internal/session/backend_openshell_test.go", "internal/session/testdata/fixture.json"}},
		{name: "a Go file between is drift",
			paths: []string{"docs/a.md", "internal/session/backend_openshell.go"}, wantDrift: true},
		{name: "the Dockerfile is drift", paths: []string{"Dockerfile"}, wantDrift: true},
		{name: "a deploy file is drift", paths: []string{"deploy/polecat/policy.yaml"}, wantDrift: true},
		{name: "a plugin file is drift", paths: []string{"plugins/polecat-image/main.go"}, wantDrift: true},
		{name: "markdown the binary embeds is drift",
			paths: []string{"internal/templates/polecat-CLAUDE.md"}, wantDrift: true},
		{name: "a comparison git cannot make is drift", queryErr: errors.New("exit status 1"), wantDrift: true},
		{name: "a comparison that lists nothing is drift", wantDrift: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var gotImage, gotInstalled string
			diff := func(imageCommit, installedCommit string) ([]string, error) {
				gotImage, gotInstalled = imageCommit, installedCommit
				return tt.paths, tt.queryErr
			}
			err := checkImageGT("gastown-polecat:dev", gtLabelSource, image, installed, diff)
			if gotImage != image || gotInstalled != installed {
				t.Fatalf("compared (%q, %q), want (%q, %q): the seam compares the image's commit against the installed one", gotImage, gotInstalled, image, installed)
			}
			if tt.wantDrift {
				if !errors.Is(err, ErrImageDrift) {
					t.Fatalf("checkImageGT = %v, want drift", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("checkImageGT = %v, want the docs-only gap accepted", err)
			}
		})
	}
}

func TestImagePathsBetween(t *testing.T) {
	t.Parallel()
	const from, to, root = "aaaaaaaa1111", "bbbbbbbb2222", "/town/gastown"
	tests := []struct {
		name        string
		notAncestor bool
		diffOut     string
		diffErr     error
		want        []string
		wantCalls   []string
		wantErr     bool
	}{
		{
			name:    "an ancestor lists the paths whose content differs",
			diffOut: "docs/a.md\n\ninternal/session/x_test.go\n",
			want:    []string{"docs/a.md", "internal/session/x_test.go"},
			wantCalls: []string{
				root + " merge-base --is-ancestor " + from + " " + to,
				root + " diff --name-only --no-renames " + from + " " + to,
			},
		},
		{
			name:        "a commit off the installed line is refused without a diff",
			notAncestor: true,
			wantCalls:   []string{root + " merge-base --is-ancestor " + from + " " + to},
			wantErr:     true,
		},
		{
			name:    "an unreadable diff is an error, not an empty change",
			diffErr: errors.New("exit status 128"),
			wantCalls: []string{
				root + " merge-base --is-ancestor " + from + " " + to,
				root + " diff --name-only --no-renames " + from + " " + to,
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			run := func(dir string, args ...string) ([]byte, error) {
				calls = append(calls, dir+" "+strings.Join(args, " "))
				switch args[0] {
				case "merge-base":
					if tt.notAncestor {
						return nil, errors.New("exit status 1")
					}
					return nil, nil
				case "diff":
					if tt.diffErr != nil {
						return nil, tt.diffErr
					}
					return []byte(tt.diffOut), nil
				}
				t.Fatalf("unexpected git %q", args)
				return nil, nil
			}
			got, err := imagePathsBetween(run, root, from, to)
			if (err != nil) != tt.wantErr {
				t.Fatalf("imagePathsBetween = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.notAncestor != errors.Is(err, errNotAncestor) {
				t.Fatalf("err = %v, want errNotAncestor=%v: an ancestry refusal is drift git judged, every other failure is not", err, tt.notAncestor)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("paths = %q, want %q", got, tt.want)
			}
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("git calls = %q, want %q", calls, tt.wantCalls)
			}
		})
	}
}

// The image's commit is written by the image, in a docker label and in its
// `gt version` output, so a value git would read as an option is refused
// before git's argv (gt-aq1d1).
func TestImagePathsBetweenRefusesValuesThatAreNotCommitIDs(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, from, to, wantErr string }{
		{
			name:    "an image label that reads as an option",
			from:    "--output=/tmp/hijacked",
			to:      openshellTestGTCommit,
			wantErr: `the image's gt commit "--output=/tmp/hijacked"`,
		},
		{
			name:    "a revision expression from the sandbox's gt",
			from:    openshellTestDriftedGT,
			to:      "HEAD^{tree}",
			wantErr: `the installed gt's commit "HEAD^{tree}"`,
		},
		{
			name:    "an abbreviation below the comparison's minimum",
			from:    "abc12",
			to:      openshellTestGTCommit,
			wantErr: "the image's gt commit",
		},
		{
			name:    "an id longer than a commit id",
			from:    openshellTestGTCommit + "00",
			to:      openshellTestGTCommit,
			wantErr: "the image's gt commit",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ran := false
			run := func(string, ...string) ([]byte, error) {
				ran = true
				return nil, nil
			}
			_, err := imagePathsBetween(run, "/town/gastown", tt.from, tt.to)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("imagePathsBetween = %v, want a refusal naming %q", err, tt.wantErr)
			}
			if ran {
				t.Fatal("git ran with a value that is not a commit id")
			}
		})
	}
}

// The comparison runs git in the town's gt source checkout, and a session
// started inside a worktree or a hook carries GIT_DIR and its siblings, which
// would point git at that repository instead (gt-aq1d1).
func TestGitCommandDropsTheCallersRepositoryEnvironment(t *testing.T) {
	t.Parallel()
	repoVars := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_NAMESPACE", "GIT_PREFIX",
	}
	environ := []string{"GT_SESSION_TEST_KEPT=kept", "PATH=/usr/bin"}
	for _, name := range repoVars {
		environ = append(environ, name+"=/elsewhere/"+name)
	}

	cmd := gitCommand(environ, "/town/gastown", "diff", "--name-only", "a", "b")

	if want := []string{"git", "diff", "--name-only", "a", "b"}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("args = %q, want %q", cmd.Args, want)
	}
	if cmd.Dir != "/town/gastown" {
		t.Fatalf("dir = %q, want the comparison's checkout", cmd.Dir)
	}
	kept := false
	for _, entry := range cmd.Env {
		name, value, _ := strings.Cut(entry, "=")
		if slices.Contains(repoVars, name) {
			t.Errorf("env carries %s=%s, which points git at another repository", name, value)
		}
		if name == "GT_SESSION_TEST_KEPT" {
			kept = value == "kept"
		}
	}
	if !kept {
		t.Fatalf("env dropped GT_SESSION_TEST_KEPT, want the caller's other variables passed through")
	}
}

// A comparison git could not make is refused with its own reason: the gt
// source checkout is the operator's fix, so a rebuild instruction would send
// them to the wrong place (gt-aq1d1).
func TestCheckImageGTNamesAComparisonGitCouldNotMake(t *testing.T) {
	t.Parallel()
	const image, installed = openshellTestDriftedGT, openshellTestGTCommit
	diff := func(string, string) ([]string, error) {
		return nil, errors.New("no gt source checkout")
	}

	err := checkImageGT("gastown-polecat:dev", gtLabelSource, image, installed, diff)
	if !errors.Is(err, ErrImageDrift) {
		t.Fatalf("checkImageGT = %v, want drift: the image is refused either way", err)
	}
	if !strings.Contains(err.Error(), "no gt source checkout") {
		t.Fatalf("err = %v, want the comparison's own reason named", err)
	}
	if strings.Contains(err.Error(), "rebuild the image") {
		t.Fatalf("err = %v, want no rebuild instruction: git never judged the image", err)
	}
}

// Commits off one line of history are drift git judged, so the refusal keeps
// the rebuild instruction (gt-aq1d1).
func TestCheckImageGTKeepsTheRebuildForCommitsOffOneLine(t *testing.T) {
	t.Parallel()
	const image, installed = openshellTestDriftedGT, openshellTestGTCommit
	notAncestor := func(imageCommit, installedCommit string) ([]string, error) {
		run := func(string, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
		return imagePathsBetween(run, "/town/gastown", imageCommit, installedCommit)
	}

	err := checkImageGT("gastown-polecat:dev", gtLabelSource, image, installed, notAncestor)
	if !errors.Is(err, ErrImageDrift) {
		t.Fatalf("checkImageGT = %v, want drift", err)
	}
	if !strings.Contains(err.Error(), "rebuild the image with make polecat-image") {
		t.Fatalf("err = %v, want the rebuild instruction for an image git judged drifted", err)
	}
}

func TestImageGTFrom(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		stdout  string
		stderr  string
		runErr  error
		want    string
		wantErr string
	}{
		{name: "label is read from stdout", stdout: openshellTestGTCommit + "\n", want: openshellTestGTCommit},
		{name: "an unlabelled image reads as no commit", stdout: "\n", want: ""},
		{
			name:    "a failing inspect names the image and its stderr",
			stderr:  "Error response from daemon: No such image: gastown-polecat:dev\n",
			runErr:  errors.New("exit status 1"),
			wantErr: "gastown-polecat:dev|exit status 1|No such image",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var argv []string
			run := func(_ context.Context, args ...string) ([]byte, []byte, error) {
				argv = args
				return []byte(tt.stdout), []byte(tt.stderr), tt.runErr
			}
			got, err := imageGTFrom(context.Background(), run, "gastown-polecat:dev")
			wantArgv := []string{"image", "inspect", "--format", `{{index .Config.Labels "` + gtCommitLabel + `"}}`, "gastown-polecat:dev"}
			if !reflect.DeepEqual(argv, wantArgv) {
				t.Fatalf("argv = %q, want %q", argv, wantArgv)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("imageGTFrom = %v, want the label", err)
				}
				if got != tt.want {
					t.Fatalf("imageGTFrom = %q, want %q", got, tt.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("imageGTFrom = %q, nil, want a failure naming %q", got, tt.wantErr)
			}
			for _, want := range strings.Split(tt.wantErr, "|") {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

func TestParseGTVersionCommit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, out, want string
	}{
		{name: "branch and commit", out: "gt version 1.2.1 (dev: main@e32fa54)\n", want: "e32fa54"},
		{name: "commit without a branch", out: "gt version 1.2.1 (dev: e32fa54)\n", want: "e32fa54"},
		{name: "no commit named", out: "gt version 1.2.1 (dev)\n", want: ""},
		{name: "unexpected output names no commit", out: "Error: sandbox not found\n", want: ""},
		{name: "empty output names no commit", out: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := parseGTVersionCommit(tt.out); got != tt.want {
				t.Fatalf("parseGTVersionCommit(%q) = %q, want %q", tt.out, got, tt.want)
			}
		})
	}
}

func TestOpenShellPrepareRefusesADriftedImageBeforeAnySandbox(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{}
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)
	b.imageGT = func(context.Context, string) (string, error) { return openshellTestDriftedGT, nil }

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), openshellTestDriftedGT) || !strings.Contains(err.Error(), openshellTestGTCommit) {
		t.Fatalf("err = %v, want the refusal to name the image's commit and the installed commit", err)
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("calls = %q, want none: the refusal comes before the sandbox", fake.Calls())
	}
	if len(*pushes) != 0 {
		t.Fatalf("pushes = %v, want none: the refusal comes before the push", *pushes)
	}
}

// TestOpenShellPrepareRefusesADriftedSandboxImage is gt-zdilt's case: the host
// docker's label says one commit, and the image the gateway actually ran says
// another. The sandbox's own gt decides, and the refused sandbox is deleted.
func TestOpenShellPrepareRefusesADriftedSandboxImage(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{Reply: map[string]string{
		"get":  openshellReadyReply,
		"exec": "gt version 1.2.1 (dev: main@" + openshellTestDriftedGT + ")\n",
	}}
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), openshellTestDriftedGT) || !strings.Contains(err.Error(), openshellTestGTCommit) {
		t.Fatalf("err = %v, want the refusal to name the sandbox's commit and the installed commit", err)
	}
	calls := fake.Calls()
	for _, c := range calls {
		if len(c) > 2 && c[2] == "upload" {
			t.Fatalf("calls = %q, want no upload: the refusal comes before the sandbox is filled", calls)
		}
	}
	last := calls[len(calls)-1]
	want := []string{"openshell", "sandbox", "delete", openshellTestSession}
	if !reflect.DeepEqual(last, want) {
		t.Fatalf("last call = %q, want %q (rollback)", last, want)
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("a refused sandbox left a record behind")
	}
}

// TestOpenShellPrepareRefusesAPulledSandboxThatDiffersFromTheCheckedImage
// drives the pin's accepted gap end to end. The label is read from the host's
// image, and the create names the registry digest read alongside it; a rebuild
// that republishes the tag between that read and the pod's pull leaves the pod
// running another image. The sandbox's own gt is what refuses it, and the
// sandbox is deleted (gt-zdilt), so the gap costs a refused spawn rather than an
// unverified sandbox (gt-16oj9, gt-jbuow).
func TestOpenShellPrepareRefusesAPulledSandboxThatDiffersFromTheCheckedImage(t *testing.T) {
	t.Parallel()
	local := openshellTestImageDigest
	town, work := openshellTown(t)
	fake := &sandbox.Fake{Reply: map[string]string{
		"get":  openshellReadyReply,
		"exec": "gt version 1.2.1 (dev: main@" + openshellTestDriftedGT + ")\n",
	}}
	// Built here and published with crane: the host's docker holds the tag and
	// the label, and the registry the tag names holds the checked digest.
	profile := pulledProfile()
	b, _ := openshellTestBackend(town, profile, fake)
	reg := &fakeImageRegistry{
		tags:   map[string]string{profile.Image: local},
		labels: map[string]string{local: openshellTestGTCommit},
	}
	useFakeDocker(b, reg, &pinRegistry{manifest: pinManifest("checked")})

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), openshellTestDriftedGT) || !strings.Contains(err.Error(), openshellTestGTCommit) {
		t.Fatalf("Prepare = %v, want the sandbox's own commit and the installed commit named", err)
	}
	// The create named the pinned digest, and the sandbox's own gt refused it.
	if want := pinHost + "/" + pinRepo + "@" + pinDigestChecked; createFrom(t, fake) != want {
		t.Fatalf("the create used --from %q, want the pinned digest %q", createFrom(t, fake), want)
	}
	calls := fake.Calls()
	last := calls[len(calls)-1]
	want := []string{"openshell", "sandbox", "delete", openshellTestSession}
	if !reflect.DeepEqual(last, want) {
		t.Fatalf("last call = %q, want %q (rollback)", last, want)
	}
}

// Both image checks accept an image whose gt is only non-build commits behind
// the installed one: Prepare's host label check and the sandbox's own gt
// version check read the same seam, so a docs-only install spawns without a
// rebuild (gt-v18z6).
func TestOpenShellPrepareAcceptsAnImageOnlyDocsBehind(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{
		"get":  openshellReadyReply,
		"exec": "gt version 1.2.1 (dev: main@" + openshellTestDriftedGT + ")\n",
	})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	b.imageGT = func(context.Context, string) (string, error) { return openshellTestDriftedGT, nil }
	b.git = func(string, ...string) ([]byte, error) { return []byte("docs/sandbox.md\nREADME.md\n"), nil }

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v, want the docs-only gap accepted", err)
	}
}

// The in-sandbox check reads the sandbox's own gt, not the host label, so it
// takes the ancestry rule too: an image the gateway runs that is only docs
// behind the installed gt is not rolled back (gt-v18z6).
func TestOpenShellCheckSandboxGTAcceptsAnImageOnlyDocsBehind(t *testing.T) {
	t.Parallel()
	town, _ := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{
		"exec": "gt version 1.2.1 (dev: main@" + openshellTestDriftedGT + ")\n",
	})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	b.git = func(string, ...string) ([]byte, error) { return []byte("docs/sandbox.md\n"), nil }

	if err := b.checkSandboxGT(context.Background(), openshellTestSession); err != nil {
		t.Fatalf("checkSandboxGT = %v, want the docs-only gap accepted", err)
	}
}

// The comparison runs in the town's gt source checkout. When that checkout
// cannot be located the commits cannot be compared, and the image is refused
// rather than accepted on no evidence (gt-v18z6).
func TestOpenShellCheckSandboxGTRefusesWhenTheSourceCheckoutIsUnknown(t *testing.T) {
	t.Parallel()
	town, _ := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{
		"exec": "gt version 1.2.1 (dev: main@" + openshellTestDriftedGT + ")\n",
	})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	b.policyRoot = func(string) (string, error) { return "", errors.New("no gt source checkout") }

	err := b.checkSandboxGT(context.Background(), openshellTestSession)
	if !errors.Is(err, ErrImageDrift) {
		t.Fatalf("checkSandboxGT = %v, want drift when the comparison cannot be made", err)
	}
	if !strings.Contains(err.Error(), "no gt source checkout") {
		t.Fatalf("err = %v, want the missing checkout named: it is what the operator fixes", err)
	}
	if strings.Contains(err.Error(), "rebuild the image") {
		t.Fatalf("err = %v, want no rebuild instruction: no image was compared", err)
	}
}

// A create the gateway refuses asks whether the name is held, and a name no
// sandbox holds leaves the create's own failure standing: nothing is deleted and
// no further create runs (gt-vgm971).
func TestOpenShellPrepareCreateFailureWithTheNameFreeMakesNoFurtherCalls(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{
		Err:    map[string]error{"create": errors.New("gateway unreachable")},
		Stderr: map[string]string{"get": `Error:   × code: 'Some requested entity was not found', message: "sandbox not found"`},
	}
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "creating sandbox") {
		t.Fatalf("err = %v, want creating sandbox", err)
	}
	// The first get is the replace path's question whether the name is held; the
	// second is the wrapper's, which marks the create failure when it is. Neither
	// is a delete, so nothing is removed.
	calls := fake.Calls()
	if len(calls) != 3 || calls[0][2] != "create" || calls[1][2] != "get" || calls[2][2] != "get" {
		t.Fatalf("calls = %q, want the create and two questions whether the name is held", calls)
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("a failed Prepare left a sandbox record behind")
	}
}

func TestOpenShellPrepareCloneFailureDeletesTheSandbox(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.ContainsFunc(argv, func(a string) bool { return a == cloneScript }) {
			return nil, []byte("fatal: unable to access the repository"), errors.New("exit status 128")
		}
		return run(ctx, argv, stdin, env)
	}

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "cloning "+openshellTestBranch) {
		t.Fatalf("err = %v, want the clone failure", err)
	}
	last := fake.Calls()[len(fake.Calls())-1]
	want := []string{"openshell", "sandbox", "delete", openshellTestSession}
	if !reflect.DeepEqual(last, want) {
		t.Fatalf("last call = %q, want %q (rollback)", last, want)
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("a failed Prepare left a sandbox record behind")
	}
}

// A clone that succeeds but whose exclude step fails stops the create with an
// error naming the exclude step, so a seat is never started with .runtime/,
// .claude/ and .beads/ left visible to git add -A.
func TestOpenShellPrepareExcludeFailureNamesTheStep(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.ContainsFunc(argv, func(a string) bool { return a == excludeScript }) {
			return nil, []byte("mkdir: cannot create directory"), errors.New("exit status 1")
		}
		return run(ctx, argv, stdin, env)
	}

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "writing local exclude patterns") {
		t.Fatalf("err = %v, want the exclude failure named", err)
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("a failed Prepare left a sandbox record behind")
	}
}

// A spec that names no exclude patterns is refused before the clone: writing an
// empty exclude file would leave .runtime/, .claude/ and .beads/ committable.
func TestOpenShellPrepareRefusesASpecWithNoExcludePatterns(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	spec := openshellSpawn(town, work)
	spec.LocalExcludePatterns = nil

	_, err := b.Prepare(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "writing local exclude patterns") {
		t.Fatalf("err = %v, want the missing-patterns refusal", err)
	}
	if slices.ContainsFunc(fake.Calls(), func(argv []string) bool {
		return slices.ContainsFunc(argv, func(a string) bool { return a == cloneScript || a == excludeScript })
	}) {
		t.Fatal("the clone or the exclude step ran with no exclude patterns")
	}
}

func TestOpenShellPrepareRefusesAWorktreeOutsideTheTown(t *testing.T) {
	t.Parallel()
	town, _ := openshellTown(t)
	fake := &sandbox.Fake{}
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)

	spec := openshellSpawn(town, t.TempDir())
	if _, err := b.Prepare(context.Background(), spec); err == nil {
		t.Fatal("Prepare accepted a worktree outside the town")
	}
	if len(*pushes) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("pushes = %d, openshell calls = %d; a bad spec must touch nothing", len(*pushes), len(fake.Calls()))
	}
}

// dockerRecorder is a dockerRun that records its argv and runs no docker. The
// volume is present unless absent is set; create fails with createErr.
type dockerRecorder struct {
	absent    bool
	createErr error
	calls     [][]string
}

func (d *dockerRecorder) run(_ context.Context, args ...string) ([]byte, []byte, error) {
	d.calls = append(d.calls, args)
	switch args[1] {
	case "inspect":
		if d.absent {
			return nil, []byte("Error: No such volume: gt-cache-gastown"), errors.New("exit status 1")
		}
	case "create":
		if d.createErr != nil {
			return nil, []byte("Cannot connect to the Docker daemon"), d.createErr
		}
	}
	return nil, nil, nil
}

var openshellTestCacheCreate = []string{"volume", "create", "--label", "openshell.ai/sandbox-attachable=true", "--label", "openshell.ai/sandbox-attachable-workspace=default", "gt-cache-gastown"}

func openshellCachedProfile() Profile {
	p := openshellTestProfile
	p.CacheVolume = "gt-cache-{rig}"
	return p
}

func TestEnsureCacheVolumeCreatesAMissingVolume(t *testing.T) {
	t.Parallel()
	d := &dockerRecorder{absent: true}
	if err := ensureCacheVolume(context.Background(), d.run, "gt-cache-gastown"); err != nil {
		t.Fatalf("ensureCacheVolume: %v", err)
	}
	want := [][]string{{"volume", "inspect", "gt-cache-gastown"}, openshellTestCacheCreate}
	if !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("docker calls = %q, want %q", d.calls, want)
	}
}

func TestEnsureCacheVolumeLeavesAPresentVolumeAlone(t *testing.T) {
	t.Parallel()
	d := &dockerRecorder{}
	if err := ensureCacheVolume(context.Background(), d.run, "gt-cache-gastown"); err != nil {
		t.Fatalf("ensureCacheVolume: %v", err)
	}
	want := [][]string{{"volume", "inspect", "gt-cache-gastown"}}
	if !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("docker calls = %q, want %q: a present volume is not recreated", d.calls, want)
	}
}

func TestEnsureCacheVolumeFailureMatchesErrCacheVolume(t *testing.T) {
	t.Parallel()
	d := &dockerRecorder{absent: true, createErr: errors.New("exit status 1")}
	err := ensureCacheVolume(context.Background(), d.run, "gt-cache-gastown")
	if !errors.Is(err, ErrCacheVolume) {
		t.Fatalf("err = %v, want ErrCacheVolume", err)
	}
	if !strings.Contains(err.Error(), "Cannot connect to the Docker daemon") {
		t.Errorf("err = %v, want docker's stderr in it", err)
	}
}

// A failed inspect that is not docker's "no such volume" answer, a daemon that
// is down for one, must not read as an absent volume: no create is attempted.
func TestEnsureCacheVolumeInspectErrorIsNotAbsent(t *testing.T) {
	t.Parallel()
	var calls [][]string
	run := func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, args)
		return nil, []byte("Cannot connect to the Docker daemon"), errors.New("exit status 1")
	}
	err := ensureCacheVolume(context.Background(), run, "gt-cache-gastown")
	if !errors.Is(err, ErrCacheVolume) {
		t.Fatalf("err = %v, want ErrCacheVolume", err)
	}
	if want := [][]string{{"volume", "inspect", "gt-cache-gastown"}}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("docker calls = %q, want %q: an unreadable volume is not created", calls, want)
	}
}

// A rig name reaches docker's argv through {rig}: a name docker would not take,
// or one that reads as a flag, stops before any docker call.
func TestEnsureCacheVolumeRefusesAnInvalidName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "-v", "--rm", "gt cache", "gt-cache-a/b", "gt-cache-a;b", "gt-cache-a\nb"} {
		d := &dockerRecorder{absent: true}
		err := ensureCacheVolume(context.Background(), d.run, name)
		if err == nil {
			t.Errorf("name %q: want an error", name)
		}
		if errors.Is(err, ErrCacheVolume) {
			t.Errorf("name %q: err = %v; a bad name is not a defer-able precondition", name, err)
		}
		if len(d.calls) != 0 {
			t.Errorf("name %q: docker calls = %q, want none", name, d.calls)
		}
	}
}

func TestEnsureCacheVolumeRefusesANilRunner(t *testing.T) {
	t.Parallel()
	if err := ensureCacheVolume(context.Background(), nil, "gt-cache-gastown"); err == nil {
		t.Fatal("want an error, not a nil-func panic")
	}
}

// The volume is ensured before the sandbox create: both docker calls happen
// while the sandbox has made no calls.
func TestOpenShellPrepareEnsuresTheCacheVolumeBeforeTheCreate(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellCachedProfile(), fake)
	d := &dockerRecorder{absent: true}
	var sandboxCalls []int
	b.docker = func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		sandboxCalls = append(sandboxCalls, len(fake.Calls()))
		return d.run(ctx, args...)
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if want := [][]string{{"volume", "inspect", "gt-cache-gastown"}, openshellTestCacheCreate}; !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("docker calls = %q, want %q", d.calls, want)
	}
	if want := []int{0, 0}; !reflect.DeepEqual(sandboxCalls, want) {
		t.Fatalf("sandbox calls before each docker call = %v, want %v: the volume exists before the create", sandboxCalls, want)
	}
}

// A volume that cannot be made stops Prepare before the push and the sandbox,
// and the error keeps ErrCacheVolume for the dispatcher.
func TestOpenShellPrepareStopsWhenTheCacheVolumeCannotBeMade(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{}
	b, pushes := openshellTestBackend(town, openshellCachedProfile(), fake)
	b.docker = (&dockerRecorder{absent: true, createErr: errors.New("exit status 1")}).run

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if !errors.Is(err, ErrCacheVolume) {
		t.Fatalf("err = %v, want ErrCacheVolume", err)
	}
	if len(*pushes) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("pushes = %d, sandbox calls = %d; a missing volume must touch nothing", len(*pushes), len(fake.Calls()))
	}
}

func TestOpenShellPrepareMakesNoDockerCallWithoutACacheVolume(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	d := &dockerRecorder{absent: true}
	b.docker = d.run

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(d.calls) != 0 {
		t.Fatalf("docker calls = %q, want none for a profile with no cache volume", d.calls)
	}
}

// A kubernetes profile has no docker volumes: Prepare makes no docker call and
// the create carries no docker.mounts config, even if the profile names a
// volume (Validate refuses that, but the backend does not rely on it).
func TestOpenShellKubernetesProfileDoesNoDockerVolumeWork(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	p := openshellCachedProfile()
	p.Driver = DriverKubernetes
	b, _ := openshellTestBackend(town, p, fake)
	d := &dockerRecorder{absent: true}
	b.docker = d.run

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(d.calls) != 0 {
		t.Fatalf("docker calls = %q, want none for a kubernetes profile", d.calls)
	}
	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	if cs.DriverConfigJSON != "" {
		t.Fatalf("DriverConfigJSON = %s, want none for a kubernetes profile", cs.DriverConfigJSON)
	}
}

// A kubernetes profile's placement and resources reach the create call as
// driver config, nested as the gateway's KubernetesPodDriverConfig reads it:
// node selector, tolerations, priority and runtime class under pod, requests
// and limits under containers.agent.resources.
func TestOpenShellKubernetesDriverConfig(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:          "polecat-default",
		Image:         "img",
		Policy:        openshellTestProfile.Policy,
		Driver:        DriverKubernetes,
		NodeSelector:  map[string]string{"gt.dev/pool": "sandbox"},
		Tolerations:   []config.SandboxToleration{{Key: "gt.dev/sandbox", Operator: "Equal", Value: "true", Effect: "NoSchedule"}},
		PriorityClass: "gt-sandbox",
		RuntimeClass:  "gvisor",
		Requests:      &config.SandboxResources{CPU: "1", Memory: "2Gi"},
		Limits:        &config.SandboxResources{CPU: "2", Memory: "4Gi"},
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	want := `{"kubernetes":{"containers":{"agent":{"resources":{"limits":{"cpu":"2","memory":"4Gi"},"requests":{"cpu":"1","memory":"2Gi"}}}},"pod":{"node_selector":{"gt.dev/pool":"sandbox"},"priority_class_name":"gt-sandbox","runtime_class_name":"gvisor","tolerations":[{"key":"gt.dev/sandbox","operator":"Equal","value":"true","effect":"NoSchedule"}]}}}`
	if cs.DriverConfigJSON != want {
		t.Fatalf("DriverConfigJSON = %s, want %s", cs.DriverConfigJSON, want)
	}
}

// A kubernetes profile sends only the sections it sets: a node selector alone
// is the one-key pod the gateway's CLI help shows, and resources alone carry
// no empty pod object.
func TestOpenShellKubernetesDriverConfigSendsOnlyWhatIsSet(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		mutate func(*Profile)
		want   string
	}{
		{
			name:   "node selector alone",
			mutate: func(p *Profile) { p.NodeSelector = map[string]string{"gt.dev/pool": "sandbox"} },
			want:   `{"kubernetes":{"pod":{"node_selector":{"gt.dev/pool":"sandbox"}}}}`,
		},
		{
			name:   "limits alone",
			mutate: func(p *Profile) { p.Limits = &config.SandboxResources{Memory: "4Gi"} },
			want:   `{"kubernetes":{"containers":{"agent":{"resources":{"limits":{"memory":"4Gi"}}}}}}`,
		},
		{
			name:   "empty resources are not sent",
			mutate: func(p *Profile) { p.Requests = &config.SandboxResources{} },
			want:   "",
		},
		{
			name:   "a cache claim alone mounts the shared claim outside sandbox",
			mutate: func(p *Profile) { p.KubernetesCacheClaim = "gt-shared-cache" },
			want:   `{"kubernetes":{"containers":{"agent":{"volume_mounts":[{"name":"gt-cache","mount_path":"/tmp/gt-cache","read_only":false}]}},"volumes":[{"name":"gt-cache","persistent_volume_claim":{"claim_name":"gt-shared-cache","read_only":false}}]}}`,
		},
		{
			name: "a cache claim with limits sends both",
			mutate: func(p *Profile) {
				p.KubernetesCacheClaim = "gt-shared-cache"
				p.Limits = &config.SandboxResources{Memory: "4Gi"}
			},
			want: `{"kubernetes":{"containers":{"agent":{"resources":{"limits":{"memory":"4Gi"}},"volume_mounts":[{"name":"gt-cache","mount_path":"/tmp/gt-cache","read_only":false}]}},"volumes":[{"name":"gt-cache","persistent_volume_claim":{"claim_name":"gt-shared-cache","read_only":false}}]}}`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			p := Profile{Name: "polecat-default", Image: "img", Policy: openshellTestProfile.Policy, Driver: DriverKubernetes}
			c.mutate(&p)
			b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

			cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
			if err != nil {
				t.Fatalf("createSpec: %v", err)
			}
			if cs.DriverConfigJSON != c.want {
				t.Fatalf("DriverConfigJSON = %s, want %q", cs.DriverConfigJSON, c.want)
			}
		})
	}
}

// A cache claim makes the driver config's volume_mounts non-empty, and that
// replaces the gateway's default workspace mount at /sandbox. The claim is
// mounted at /tmp/gt-cache instead: a mount under /sandbox replaces the
// sandbox's workspace PVC, and the gateway refuses a workspace volume named in
// the driver config. The claim is the only mount and the only volume.
func TestKubernetesDriverConfigMountsTheCacheClaimOutsideSandbox(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:                 "polecat-default",
		Image:                "img",
		Policy:               openshellTestProfile.Policy,
		Driver:               DriverKubernetes,
		KubernetesCacheClaim: "gt-shared-cache",
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	want := `{"kubernetes":{"containers":{"agent":{"volume_mounts":[{"name":"gt-cache","mount_path":"/tmp/gt-cache","read_only":false}]}},"volumes":[{"name":"gt-cache","persistent_volume_claim":{"claim_name":"gt-shared-cache","read_only":false}}]}}`
	if cs.DriverConfigJSON != want {
		t.Fatalf("DriverConfigJSON = %s, want %s", cs.DriverConfigJSON, want)
	}
}

// A kubernetes profile that names the shared cache claim points Go's build and
// module caches into the two directories the seed Job fills, so a sandbox
// compiles against the entries the seed wrote rather than whatever the image's
// own defaults point at (gt-nposw).
func TestContractGoCacheSetWhenClaimNamed(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:                 "polecat-default",
		Image:                "img",
		Policy:               openshellTestProfile.Policy,
		Driver:               DriverKubernetes,
		KubernetesCacheClaim: "gt-shared-cache",
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	for k, want := range map[string]string{
		"GOCACHE":    "/tmp/gt-cache/gocache",
		"GOMODCACHE": "/tmp/gt-cache/gomodcache",
		"GONOSUMDB":  "gt.local",
	} {
		if got := cs.Env[k]; got != want {
			t.Errorf("Env[%s] = an unexpected value, want %q", k, want)
		}
	}
}

// A kubernetes profile with no cache claim mounts nothing at sandboxCacheDir,
// so the contract names neither cache and Go keeps the image's defaults
// (gt-nposw).
func TestContractGoCacheAbsentWithoutClaim(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:   "polecat-default",
		Image:  "img",
		Policy: openshellTestProfile.Policy,
		Driver: DriverKubernetes,
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GONOSUMDB"} {
		if got, ok := cs.Env[k]; ok {
			t.Errorf("Env[%s] = %q, want no key: only a kubernetes profile with a cache claim has a directory to point at", k, got)
		}
	}
}

// A profile that is not the kubernetes driver has no claim mount, even when it
// carries a claim name: an unset driver is docker, so both get neither key
// (gt-nposw).
func TestContractGoCacheAbsentOnOtherDriver(t *testing.T) {
	t.Parallel()
	for _, driver := range []string{"", DriverDocker} {
		t.Run("driver="+driver, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			p := Profile{
				Name:                 "polecat-default",
				Image:                "img",
				Policy:               openshellTestProfile.Policy,
				Driver:               driver,
				KubernetesCacheClaim: "gt-shared-cache",
			}
			b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

			cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
			if err != nil {
				t.Fatalf("createSpec: %v", err)
			}
			for _, k := range []string{"GOCACHE", "GOMODCACHE", "GONOSUMDB"} {
				if got, ok := cs.Env[k]; ok {
					t.Errorf("Env[%s] = %q, want no key: a %q driver mounts no claim", k, got, driver)
				}
			}
		})
	}
}

// Each cache is the claim mount followed by exactly the seed Job's directory
// name, so a seed that renames a directory moves the contract with it and the
// sandbox never compiles against a directory the seed does not fill (gt-nposw).
// The check reads the relation back from the value rather than rebuilding it,
// so a wrong join in production cannot pass as its own expectation.
func TestContractGoCacheUsesSeedDirConstants(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:                 "polecat-default",
		Image:                "img",
		Policy:               openshellTestProfile.Policy,
		Driver:               DriverKubernetes,
		KubernetesCacheClaim: "gt-shared-cache",
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	for k, dir := range map[string]string{
		"GOCACHE":    cachevol.SeedBuildCacheDir,
		"GOMODCACHE": cachevol.SeedModuleCacheDir,
	} {
		rel, ok := strings.CutPrefix(cs.Env[k], sandboxCacheDir+"/")
		if !ok || rel != dir {
			t.Errorf("Env[%s] is not under %s and the seed's %q", k, sandboxCacheDir, dir)
		}
	}
}

// A profile with no cache claim keeps today's driver config byte for byte: no
// volume_mounts and no volumes, so the gateway's own workspace mount stands.
func TestKubernetesDriverConfigWithoutACacheClaimIsUnchanged(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:          "polecat-default",
		Image:         "img",
		Policy:        openshellTestProfile.Policy,
		Driver:        DriverKubernetes,
		NodeSelector:  map[string]string{"gt.dev/pool": "sandbox"},
		Tolerations:   []config.SandboxToleration{{Key: "gt.dev/sandbox", Operator: "Equal", Value: "true", Effect: "NoSchedule"}},
		PriorityClass: "gt-sandbox",
		RuntimeClass:  "gvisor",
		Requests:      &config.SandboxResources{CPU: "1", Memory: "2Gi"},
		Limits:        &config.SandboxResources{CPU: "2", Memory: "4Gi"},
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	want := `{"kubernetes":{"containers":{"agent":{"resources":{"limits":{"cpu":"2","memory":"4Gi"},"requests":{"cpu":"1","memory":"2Gi"}}}},"pod":{"node_selector":{"gt.dev/pool":"sandbox"},"priority_class_name":"gt-sandbox","runtime_class_name":"gvisor","tolerations":[{"key":"gt.dev/sandbox","operator":"Equal","value":"true","effect":"NoSchedule"}]}}}`
	if cs.DriverConfigJSON != want {
		t.Fatalf("DriverConfigJSON = %s, want %s", cs.DriverConfigJSON, want)
	}
}

// Resource limits and a cache claim land in one agent container: the sizing is
// not dropped when the claim's mount joins the container.
func TestKubernetesDriverConfigCacheClaimSurvivesResourceLimits(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	p := Profile{
		Name:                 "polecat-default",
		Image:                "img",
		Policy:               openshellTestProfile.Policy,
		Driver:               DriverKubernetes,
		KubernetesCacheClaim: "gt-shared-cache",
		Limits:               &config.SandboxResources{CPU: "2", Memory: "4Gi"},
	}
	b, _ := openshellTestBackend(town, p, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	want := `{"kubernetes":{"containers":{"agent":{"resources":{"limits":{"cpu":"2","memory":"4Gi"}},"volume_mounts":[{"name":"gt-cache","mount_path":"/tmp/gt-cache","read_only":false}]}},"volumes":[{"name":"gt-cache","persistent_volume_claim":{"claim_name":"gt-shared-cache","read_only":false}}]}}`
	if cs.DriverConfigJSON != want {
		t.Fatalf("DriverConfigJSON = %s, want %s", cs.DriverConfigJSON, want)
	}
}

// A driver that is neither docker nor kubernetes gets no docker volume work
// either: the backend names the docker driver instead of treating every other
// value as docker.
func TestOpenShellUnknownDriverDoesNoDockerVolumeWork(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	p := openshellCachedProfile()
	p.Driver = "podman"
	b, _ := openshellTestBackend(town, p, fake)
	d := &dockerRecorder{absent: true}
	b.docker = d.run

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(d.calls) != 0 {
		t.Fatalf("docker calls = %q, want none for an unknown driver", d.calls)
	}
	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	if cs.DriverConfigJSON != "" {
		t.Fatalf("DriverConfigJSON = %s, want none for an unknown driver", cs.DriverConfigJSON)
	}
}

// A docker profile, named or defaulted, keeps the volume ensure and the mount.
func TestOpenShellDockerDriverKeepsTheCacheVolumeWork(t *testing.T) {
	t.Parallel()
	for _, driver := range []string{"", "docker"} {
		t.Run("driver="+driver, func(t *testing.T) {
			t.Parallel()
			town, work := openshellTown(t)
			fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
			p := openshellCachedProfile()
			p.Driver = driver
			b, _ := openshellTestBackend(town, p, fake)
			d := &dockerRecorder{absent: true}
			b.docker = d.run

			if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if want := [][]string{{"volume", "inspect", "gt-cache-gastown"}, openshellTestCacheCreate}; !reflect.DeepEqual(d.calls, want) {
				t.Fatalf("docker calls = %q, want %q", d.calls, want)
			}
			cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
			if err != nil {
				t.Fatalf("createSpec: %v", err)
			}
			if !strings.Contains(cs.DriverConfigJSON, `"source":"gt-cache-gastown"`) {
				t.Fatalf("DriverConfigJSON = %s, want the cache mount", cs.DriverConfigJSON)
			}
		})
	}
}

func TestOpenShellCreateMountsTheCacheVolume(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	b, _ := openshellTestBackend(town, Profile{Name: "polecat-default", Image: "img", Policy: openshellTestProfile.Policy, CacheVolume: "gt-cache-{rig}"}, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	want := `{"docker":{"mounts":[{"read_only":false,"source":"gt-cache-gastown","target":"/sandbox/.cache","type":"volume"}]}}`
	if cs.DriverConfigJSON != want {
		t.Fatalf("DriverConfigJSON = %s, want %s", cs.DriverConfigJSON, want)
	}
}

func TestBuildWorkspaceArchiveSendsOnlyTheRuntimeFiles(t *testing.T) {
	t.Parallel()
	_, work := openshellTown(t)

	raw, err := buildWorkspaceArchive(work)
	if err != nil {
		t.Fatalf("buildWorkspaceArchive: %v", err)
	}
	var names []string
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	if want := []string{"CLAUDE.md", ".claude/commands/done.md"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("archive entries = %q, want %q", names, want)
	}

	empty, err := buildWorkspaceArchive(t.TempDir())
	if err != nil || empty != nil {
		t.Fatalf("empty worktree: archive=%d bytes, err=%v; want nil, nil", len(empty), err)
	}
}

func TestRedirectTargetPointsAtTheRigBeads(t *testing.T) {
	t.Parallel()
	// The host worktree's .beads/redirect says the same thing.
	if got := redirectTarget("gastown/polecats/sandbox-ace/gastown"); got != "../../../mayor/rig/.beads" {
		t.Fatalf("redirectTarget = %q", got)
	}
}

func TestOpenShellPrepareDropsHostOnlyEnv(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	prep, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, k := range sandboxDroppedEnv {
		if v, ok := prep.Env[k]; !ok || v != "" {
			t.Errorf("Env[%s] present=%v, want present and empty so the host value is dropped", k, ok)
		}
	}
	for k, v := range prep.Env {
		if strings.Contains(v, "HOST-ONLY-VALUE") || strings.Contains(v, "/host/only/config") {
			t.Errorf("Env[%s] carries a host-only value", k)
		}
	}
}

func TestOpenShellPrepareStopsWhenThePushFails(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	b.push = func(string, string, string) error { return errors.New("forgejo unreachable") }

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "pushing "+openshellTestBranch) {
		t.Fatalf("err = %v, want the push failure", err)
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("openshell calls = %q; a failed push must leave no sandbox behind", fake.Calls())
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("a failed push left a sandbox record behind")
	}
}

func TestOpenShellPrepareNamesAMissingReadyCondition(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{Reply: map[string]string{"get": `{"name":"x","phase":"Provisioning"}`}}
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	b.wait = func(context.Context, time.Duration) error { return nil }

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), `reported no Ready condition after 150 polls (phase "Provisioning")`) {
		t.Fatalf("err = %v, want the missing-condition timeout", err)
	}
}

func TestOpenShellPrepareTimesOutWhenNeverReady(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{Reply: map[string]string{"get": openshellProvisioningReply}}
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	waits := 0
	b.wait = func(context.Context, time.Duration) error {
		waits++
		return nil
	}

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), `not Ready after 150 polls (phase "Provisioning")`) {
		t.Fatalf("err = %v, want the readiness timeout", err)
	}
	gets := 0
	for _, c := range fake.Calls() {
		if len(c) > 2 && c[2] == "get" {
			gets++
		}
	}
	if gets != readyPolls || waits != readyPolls-1 {
		t.Fatalf("gets = %d, waits = %d; want %d polls with %d pauses between them", gets, waits, readyPolls, readyPolls-1)
	}
	last := fake.Calls()[len(fake.Calls())-1]
	if want := []string{"openshell", "sandbox", "delete", openshellTestSession}; !reflect.DeepEqual(last, want) {
		t.Fatalf("last call = %q, want %q (rollback)", last, want)
	}
}

func TestOpenShellPrepareCancelDuringReadyWaitRollsBack(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := &sandbox.Fake{Reply: map[string]string{"get": openshellProvisioningReply}}
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	b.wait = func(context.Context, time.Duration) error {
		return context.Canceled
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := b.Prepare(ctx, openshellSpawn(town, work))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	last := fake.Calls()[len(fake.Calls())-1]
	if want := []string{"openshell", "sandbox", "delete", openshellTestSession}; !reflect.DeepEqual(last, want) {
		t.Fatalf("last call = %q, want %q (rollback despite the canceled spawn)", last, want)
	}
}

func TestOpenShellPrepareRollbackRemovesTheRecord(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	// A record left by an earlier partial write for this session.
	if err := WriteSandboxRecord(town, SandboxRecord{Session: openshellTestSession, Rig: openshellTestRig, Polecat: openshellTestPolecat, Profile: "polecat-default"}); err != nil {
		t.Fatal(err)
	}
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.ContainsFunc(argv, func(a string) bool { return a == cloneScript }) {
			return nil, []byte("fatal"), errors.New("exit status 128")
		}
		return run(ctx, argv, stdin, env)
	}

	if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err == nil {
		t.Fatal("Prepare succeeded with a failing clone")
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("rollback left the sandbox record behind; routing would point at a deleted sandbox")
	}
}

// The common work path is the seat's start directory: every seat links its
// worktree at /sandbox/gt/work, so Go's cache key holds that path and not the
// seat's name (gt-f80lq2). The link command runs in a sandbox rooted in a temp
// dir, so the test resolves the path the seat's shell starts in, not only the
// argv populate issued.
func TestSandboxCommonWorkLinksTheWorktree(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	// The sandbox file system: the worktree the link points at, and the link's
	// parent, as populate creates them in the container. Resolved here so the
	// expected paths are not spelled through a link in the temp root.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolving the temp root: %v", err)
	}
	sandboxPath := func(p string) string { return filepath.Join(root, p) }
	if err := os.MkdirAll(sandboxPath(openshellTestWorkDir), 0o755); err != nil {
		t.Fatalf("creating the worktree: %v", err)
	}
	// Run the link command populate issues in that file system, so the test
	// resolves where the seat's shell lands, not just which argv it sent.
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if i := slices.Index(argv, "ln"); i >= 0 {
			var paths []string
			for _, a := range argv[i+1:] {
				if !strings.HasPrefix(a, "-") {
					paths = append(paths, a)
				}
			}
			if len(paths) != 2 {
				return nil, nil, fmt.Errorf("ln argv %q does not name a source and a destination", argv[i:])
			}
			dst := sandboxPath(paths[1])
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return nil, nil, err
			}
			if err := os.Symlink(sandboxPath(paths[0]), dst); err != nil {
				return nil, nil, err
			}
		}
		return run(ctx, argv, stdin, env)
	}

	prep, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// The link is the last exec of populate, right after the redirect: the
	// record is written on the host once the exec has succeeded. -T is pinned
	// with the argv: without it, a real directory at the destination makes the
	// command link inside it and exit 0 (gt-0b1ly9).
	calls := stageNames(fake.Calls())
	if len(calls) < 2 {
		t.Fatalf("openshell calls = %q; want the redirect and the link at the end", calls)
	}
	got := calls[len(calls)-2:]
	want := [][]string{
		sandboxExec("sh", "-c", redirectScript, "sh", openshellTestWorkDir, "../../../mayor/rig/.beads"),
		sandboxExec("ln", "-sfnT", openshellTestWorkDir, "/sandbox/gt/work"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("last two calls:\n got %q\nwant %q", got, want)
	}
	// The seat's shell starts in the link, so resolving it must reach the
	// worktree the seat's environment names: not the link itself, and not some
	// other directory the seat's tools would not treat as its own.
	resolved, err := filepath.EvalSymlinks(sandboxPath(sandboxCommonWork))
	if err != nil {
		t.Fatalf("resolving %s: %v", sandboxCommonWork, err)
	}
	if wantPath := sandboxPath(prep.Env["GT_POLECAT_PATH"]); resolved != wantPath {
		t.Fatalf("%s resolves to %q, want the worktree GT_POLECAT_PATH names, %q", sandboxCommonWork, resolved, wantPath)
	}
}

func TestSandboxCommonWorkLinksTheWorktreeFailureNamesThePath(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)
	run := b.cli.Run
	b.cli.Run = func(ctx context.Context, argv []string, stdin []byte, env []string) ([]byte, []byte, error) {
		if slices.Contains(argv, "ln") {
			return nil, []byte("ln: failed"), errors.New("exit status 1")
		}
		return run(ctx, argv, stdin, env)
	}

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "/sandbox/gt/work") {
		t.Fatalf("err = %v, want the link failure naming /sandbox/gt/work", err)
	}
	last := fake.Calls()[len(fake.Calls())-1]
	if want := []string{"openshell", "sandbox", "delete", openshellTestSession}; !reflect.DeepEqual(last, want) {
		t.Fatalf("last call = %q, want %q (rollback)", last, want)
	}
	if _, ok, _ := ReadSandboxRecord(town, openshellTestSession); ok {
		t.Fatal("a failed link left a sandbox record behind")
	}
}

func TestSandboxCommonWorkIsTheStartDirectory(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, _ := openshellTestBackend(town, openshellTestProfile, fake)

	prep, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if prep.WorkDir != "/sandbox/gt/work" {
		t.Fatalf("WorkDir = %q, want the common path /sandbox/gt/work", prep.WorkDir)
	}
	// The host side and the record name the real worktree.
	if got := prep.Env["GT_POLECAT_PATH"]; got != openshellTestWorkDir {
		t.Fatalf("GT_POLECAT_PATH = %q, want the real worktree %q", got, openshellTestWorkDir)
	}
	rec, ok, err := ReadSandboxRecord(town, openshellTestSession)
	if err != nil || !ok {
		t.Fatalf("record: ok=%v err=%v", ok, err)
	}
	if rec.WorkDir != openshellTestWorkDir {
		t.Fatalf("record WorkDir = %q, want the real worktree %q", rec.WorkDir, openshellTestWorkDir)
	}
}

// openshellTestPolicyRoot is where the tests' town keeps the gt source checkout,
// the repo a profile's policy path is relative to. The polecat's worktree is a
// different rig's repo and does not hold the policy.
// openshellTestPolicyRoot is the gastown rig's build checkout, where
// GetRepoRootForTown finds the gt source.
func openshellTestPolicyRoot(townRoot string) string {
	return filepath.Join(townRoot, buildsrc.BaseDirRel(), "gastown")
}

// The profile's policy is the town's copy in the gt source checkout, whichever
// rig the polecat works in: a worktree without deploy/polecat/policy.yaml (every
// rig but gastown) still gets the sandbox, and the create names the town's
// file.
func TestOpenShellPolicyComesFromTheTownCopyNotTheWorktree(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	if _, err := os.Stat(filepath.Join(work, "deploy", "polecat", "policy.yaml")); err == nil {
		t.Fatalf("the test worktree %s has a policy; it must lack one to prove the town copy is used", work)
	}
	b, _ := openshellTestBackend(town, openshellTestProfile, &sandbox.Fake{})

	cs, err := b.createSpec(openshellSpawn(town, work), sandboxTracker{})
	if err != nil {
		t.Fatalf("createSpec: %v", err)
	}
	if want := filepath.Join(openshellTestPolicyRoot(town), "deploy", "polecat", "policy.yaml"); cs.PolicyPath != want {
		t.Fatalf("PolicyPath = %q, want the town copy %q", cs.PolicyPath, want)
	}
}

// A town whose gt source checkout lacks the policy file is refused before
// anything is pushed or created, and the error names the checkout.
func TestOpenShellPrepareRefusesAPolicyMissingFromTheCheckout(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	if err := os.Remove(filepath.Join(openshellTestPolicyRoot(town), "deploy", "polecat", "policy.yaml")); err != nil {
		t.Fatal(err)
	}
	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), openshellTestPolicyRoot(town)) {
		t.Fatalf("Prepare with the policy missing = %v; want an error naming the checkout %s", err, openshellTestPolicyRoot(town))
	}
	if len(*pushes) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("pushes = %d, openshell calls = %d; a missing policy must touch nothing", len(*pushes), len(fake.Calls()))
	}
}

// A policy path that is empty, absolute or climbs out of the source checkout is
// refused before anything is pushed or created; a town with no gt source
// checkout is an error naming the policy, not a path into the worktree.
func TestOpenShellPolicyPathStaysInTheSourceCheckout(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	for _, policy := range []string{"", "/etc/policy.yaml", "../../../other/policy.yaml", ".."} {
		t.Run(policy, func(t *testing.T) {
			t.Parallel()
			fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
			p := openshellTestProfile
			p.Policy = policy
			b, pushes := openshellTestBackend(town, p, fake)

			if _, err := b.Prepare(context.Background(), openshellSpawn(town, work)); err == nil {
				t.Fatalf("Prepare accepted policy %q", policy)
			}
			if len(*pushes) != 0 || len(fake.Calls()) != 0 {
				t.Fatalf("pushes = %d, openshell calls = %d; a bad policy must touch nothing", len(*pushes), len(fake.Calls()))
			}
		})
	}
	root := openshellTestPolicyRoot(town)
	if got, err := confinedPath(root, "deploy/polecat/policy.yaml"); err != nil || got != filepath.Join(root, "deploy/polecat/policy.yaml") {
		t.Fatalf("confinedPath = %q, %v; want the policy under the source checkout", got, err)
	}

	fake := openshellPrepareFake(map[string]string{"get": openshellReadyReply})
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)
	b.policyRoot = func(string) (string, error) { return "", errors.New("no gt source checkout") }
	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil || !strings.Contains(err.Error(), "deploy/polecat/policy.yaml") || !strings.Contains(err.Error(), "no gt source checkout") {
		t.Fatalf("Prepare without a source checkout = %v; want an error naming the policy and the cause", err)
	}
	if len(*pushes) != 0 || len(fake.Calls()) != 0 {
		t.Fatalf("pushes = %d, openshell calls = %d; a missing source checkout must touch nothing", len(*pushes), len(fake.Calls()))
	}
}

func TestOpenShellStageDirIsPrivate(t *testing.T) {
	t.Parallel()
	town, _ := openshellTown(t)
	b, _ := openshellTestBackend(town, openshellTestProfile, &sandbox.Fake{})

	stage, err := b.stageDir()
	if err != nil {
		t.Fatalf("stageDir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(stage) })
	info, err := os.Stat(stage)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("stage dir mode = %o, want 0700 (it holds the skeleton)", mode)
	}
}

func TestOpenShellStageDirRemovesOnlyStaleStageDirs(t *testing.T) {
	t.Parallel()
	town, _ := openshellTown(t)
	b, _ := openshellTestBackend(town, openshellTestProfile, &sandbox.Fake{})
	runtimeDir := filepath.Join(town, ".runtime")
	oldStage := filepath.Join(runtimeDir, "openshell-prepare-stale")
	recentStage := filepath.Join(runtimeDir, "openshell-prepare-recent")
	oldOther := filepath.Join(runtimeDir, "other-scratch")
	for _, p := range []string{oldStage, recentStage, oldOther} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(oldStage, "config"), []byte("skeleton"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{oldStage, oldOther} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	stage, err := b.stageDir()
	if err != nil {
		t.Fatalf("stageDir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(stage) })
	if _, err := os.Stat(oldStage); !os.IsNotExist(err) {
		t.Fatalf("stale stage dir still present (stat err = %v), want it removed", err)
	}
	for _, kept := range []string{recentStage, oldOther} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s removed, want it kept: %v", filepath.Base(kept), err)
		}
	}
}

// The main process holds the tmux server under a fixed name; the session start
// creates the polecat's session on the same server, and tmux refuses a
// duplicate (found on a live sandbox, gt-t1798).
func TestOpenShellMainScriptHolderIsNotThePolecatSession(t *testing.T) {
	t.Parallel()
	// Every session name the town builds carries a rig or role prefix and a
	// hyphen, so the bare holder name cannot collide with any of them. Check
	// the guarantee against each shape, not only the fixture id.
	for _, sess := range []string{
		openshellTestSession,
		PolecatSessionName(DefaultPrefix, openshellTestPolecat),
		PolecatSessionName("bd", "furiosa"),
		CrewSessionName(DefaultPrefix, "operator"),
		OverseerSessionName(),
	} {
		if sandboxHolderSession == sess {
			t.Fatalf("holder session %q equals the polecat session %q", sandboxHolderSession, sess)
		}
	}
	if !strings.Contains(sandboxMainScript, "-s "+sandboxHolderSession+" ") {
		t.Fatalf("main script %q does not create the holder session %q", sandboxMainScript, sandboxHolderSession)
	}
	if strings.Contains(sandboxMainScript, `new-session -d -s "$1"`) || strings.Contains(sandboxMainScript, `new-session -d -s "$S"`) {
		t.Fatalf("main script %q creates the polecat's session as the holder; the host's session start creates that one", sandboxMainScript)
	}
}

// A commit mismatch is ErrImageDrift, which the dispatcher defers on. A missing
// commit is a plain refusal, not drift, so the dispatcher labels the bead instead.
func TestCheckImageGTClassifiesDrift(t *testing.T) {
	t.Parallel()
	err := checkImageGT("gastown-polecat:dev", gtLabelSource, "aaaaaaa1111", "bbbbbbb2222", nil)
	if !errors.Is(err, ErrImageDrift) {
		t.Fatalf("a differing commit = %v, want ErrImageDrift", err)
	}
	if want := "sandbox image gastown-polecat:dev carries gt commit aaaaaaa1111, but the installed gt is commit bbbbbbb2222; rebuild the image with make polecat-image"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if err := checkImageGT("gastown-polecat:dev", gtLabelSource, "", "bbbbbbb2222", nil); errors.Is(err, ErrImageDrift) {
		t.Errorf("a missing image commit = %v, must not be ErrImageDrift", err)
	}
	if err := checkImageGT("gastown-polecat:dev", gtLabelSource, "bbbbbbb2222", "bbbbbbb2222", nil); err != nil {
		t.Errorf("a matching commit = %v, want nil", err)
	}
}

// The registry client the spawn builds when none is injected carries an explicit
// timeout, so a registry that stops answering ends the spawn with an error, and
// an injected client is used as given (gt-jbuow).
func TestRegistryHTTPClientIsBoundedWhenNoneIsGiven(t *testing.T) {
	t.Parallel()
	if got := registryHTTPClient(nil).Timeout; got != registryHTTPTimeout || got <= 0 {
		t.Errorf("the default registry client has timeout %v, want %v", got, registryHTTPTimeout)
	}
	injected := &http.Client{}
	if registryHTTPClient(injected) != injected {
		t.Error("an injected registry client was replaced")
	}
}
