package session

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/buildpaths"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/diskmaint/registry"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/liveness"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
	"github.com/steveyegge/gastown/internal/sandbox"
	"github.com/steveyegge/gastown/internal/seattoken"
	"github.com/steveyegge/gastown/internal/tmux"
	"github.com/steveyegge/gastown/internal/version"
)

func init() { NewOpenShellBackend = newOpenShellBackend }

const (
	sandboxHome             = "/sandbox"         // the sandbox's root; uploads land here
	sandboxTownRoot         = "/sandbox/gt"      // the skeleton's town root inside the sandbox (SandboxTownRootPath)
	sandboxCommonWork       = "/sandbox/gt/work" // the link each seat's worktree sits behind; the seat starts here (gt-f80lq2)
	sandboxCacheDir         = "/tmp/gt-cache"    // the cache claim's mount point, outside /sandbox
	dockerCacheDir          = "/sandbox/.cache"  // the docker cache volume's mount point
	defaultControlPlaneHost = "host.docker.internal"
	skeletonArchive         = "town-skel.tgz"
	workspaceArchiveName    = "workspace.tgz"
	readyInterval           = 2 * time.Second
	readyPolls              = 150 // five minutes at readyInterval
	// unschedulableGiveUp is how long a pod the scheduler cannot place may stay
	// Unschedulable before the wait gives up on it, well inside readyPolls.
	unschedulableGiveUp = 90 * time.Second
)

// sandboxDroppedEnv are the host's credential and host-only variables and the
// Dolt endpoint keys every agent env carries: a sandbox seat reads its endpoint
// from its skeleton. An empty value in Prepared.Env drops the key (session.Prepared).
var sandboxDroppedEnv = append([]string{
	"CLAUDE_CONFIG_DIR", "TMPDIR", "GOTMPDIR", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN",
}, config.DoltEndpointEnvKeys...)

// cloneScript clones the polecat branch with the Forgejo token the provider
// put in the sandbox's environment, then fetches main into origin/main.
// `set-branches` without --add replaces the single-branch clone's refspec,
// which names the polecat branch, with main, so the clone never pins its own
// branch: once origin deletes that branch, a bare `git fetch origin` still
// works. Both fetches are shallow ($4 commits), which covers what gt done needs
// from history; when the fork point falls outside that depth, the script
// refetches in full. Arguments are positional, so no value is spliced into the
// script text.
const cloneScript = `H="http.extraHeader=Authorization: token $FORGEJO_TOKEN"; ` +
	`git -c "$H" clone --branch "$1" --single-branch --depth "$4" "$2" "$3" && cd "$3" && ` +
	`git remote set-branches origin main && git -c "$H" fetch --depth "$4" origin main && ` +
	`(git merge-base HEAD origin/main >/dev/null 2>&1 || ` +
	`(git -c "$H" fetch --unshallow origin && git merge-base HEAD origin/main >/dev/null 2>&1))`

// sandboxCloneDepth is the history a sandbox clone takes. A polecat branch
// forks a few hours behind main's tip at most (about a hundred landings a day),
// so this covers the fork point with room to spare; cloneScript refetches in
// full when it does not.
const sandboxCloneDepth = 1000

// redirectScript writes .beads/redirect in the clone. $1 is the worktree and
// $2 the redirect target.
const redirectScript = `mkdir -p "$1/.beads" && printf '%s\n' "$2" > "$1/.beads/redirect"`

// excludeScript appends the Gas Town local exclude patterns to the clone's
// .git/info/exclude, so a seat ignores .runtime/, .claude/ and .beads/ even
// where the repository's own .gitignore does not name them. $1 is the worktree
// and $2 the newline-joined patterns; the whole list arrives as one argument,
// so no pattern is spliced into the script text.
const excludeScript = `mkdir -p "$1/.git/info" && printf '%s\n' "$2" >> "$1/.git/info/exclude"`

// sandboxHolderSession names the tmux session the main process creates to
// start the server. It must never equal a polecat session id: the session
// start creates that one on this server, and tmux refuses a duplicate.
const sandboxHolderSession = "boot"

// sandboxMainScript is the sandbox's main process, created with --no-keep so
// the gateway deletes the sandbox when it exits. It starts the tmux server the
// host's exec'd commands talk to, waits for the host to start the agent's
// session on it, and exits once the session has been seen gone, or all its
// panes dead, on three polls in a row. A poll counts only on a positive
// answer: the panes were read and none is alive, or tmux's server answered and
// has no such session. A poll that reads a live pane resets that count. Each
// poll reads the dead flag, exit status and signal of the panes it lists, and
// the loop keeps the newest answer in $last so a later write can record how
// the agent's pane ended. When tmux cannot be asked at all the answer is
// unknown: the count is left as it is, so a transient failure never deletes a
// live sandbox. A tmux that stays unreachable for sandboxTmuxLostPolls polls
// in a row has lost the agent with it, and the script exits so the sandbox
// does not outlive it. It exits 1 when the session never appears, so a launch
// that failed after the sandbox was made also ends the sandbox.
//
// When the poll loop ends the script writes the sandboxEndedMarker file under
// the home and keeps the sandbox up for the hold, so the daemon can copy the
// seat's transcripts out before it deletes the sandbox. The loop ends on a
// gone session or on the unreachable limit, and the hold follows either way. A
// script that exits 1 writes no marker and holds nothing: the holder or the
// agent's session never started, or the marker could not be written, and a
// missing marker tells the daemon there is nothing to copy.
//
// Positional arguments: $1 the session name; $2 seconds to wait for the
// session (default sandboxSessionWaitSeconds); $3 the poll interval in seconds
// (2); $4 the sandbox home, where the tmux session starts and the marker is
// written (default sandboxHome); $5 the unreachable-poll limit (default
// sandboxTmuxLostPolls); $6 the hold in seconds (default
// sandboxEndedHoldDefault); $7 the seat's rig, $8 its polecat and $9 the bead
// it was slung, empty without one, none of which the script reads. Only $1 and
// $6 through $9 are set in production.
const sandboxMainScript = `S="$1"; W="${2:-` + sandboxSessionWaitSeconds + `}"; P="${3:-2}"; D="${4:-` + sandboxHome + `}"; U="${5:-` + sandboxTmuxLostPolls + `}"; H="${6:-` + sandboxEndedHoldDefault + `}"; T="tmux -L ` + SandboxTmuxSocket + `"; ` +
	`$T new-session -d -s ` + sandboxHolderSession + ` -c "$D" || exit 1; ` +
	`i=0; until $T has-session -t "=$S" 2>/dev/null; do i=$((i+1)); [ "$i" -gt "$W" ] && exit 1; sleep 1; done; ` +
	`gone=0; unk=0; while [ "$gone" -lt 3 ] && [ "$unk" -lt "$U" ]; do ` +
	`if out=$($T list-panes -t "=$S" -F '#{pane_dead} #{pane_dead_status} #{pane_dead_signal}' 2>/dev/null); then unk=0; last=$out; ` +
	`if printf '%s\n' "$out" | grep -q '^0 '; then gone=0; else gone=$((gone+1)); fi; ` +
	`elif $T list-sessions >/dev/null 2>&1; then unk=0; gone=$((gone+1)); ` +
	`else unk=$((unk+1)); fi; ` +
	`sleep "$P"; done; ` +
	`printf '%s %s\n' "$(date +%s)" "${last:-none}" > "$D/` + sandboxEndedMarker + `" || exit 1; sleep "$H"; exit 0`

// sandboxEndedMarker is the file the main script writes under the sandbox home
// once the agent's session has ended, holding the seconds it ended and the
// pane's last poll answer, or none when the poll never answered (gt-yck7hz,
// gt-s76jzi).
const sandboxEndedMarker = ".gt-agent-ended"

// sandboxEndedHoldDefault is the hold $6 defaults to when a caller leaves it
// unset. It must equal config.DefaultSandboxEndedHoldSeconds: the script's text
// is a constant, so the number is written here and a test pins the two together.
const sandboxEndedHoldDefault = "1800"

// sandboxTmuxLostPolls is how many polls in a row tmux may stay unreachable
// (about five minutes at the 2 s interval) before the main process exits.
const sandboxTmuxLostPolls = "150"

// sandboxSessionWaitSeconds is how long the main process waits for the agent's
// session to appear.
const sandboxSessionWaitSeconds = "900"

// sandboxMainArgs is the argv that runs sandboxMainScript as the sandbox's main
// process for spec's session, in the positions sandboxMainScript's comment
// lists. An empty value keeps its place as an empty argument.
func sandboxMainArgs(spec SpawnSpec, holdSeconds int) []string {
	return []string{
		"sh", "-c", sandboxMainScript, "sh", spec.Session, "", "", "", "",
		strconv.Itoa(holdSeconds), spec.Rig, spec.Polecat, spec.WorkBeadID,
	}
}

// openshellBackend hosts one polecat's session in an OpenShell sandbox named
// for the session. Its tmux client runs every command through
// `openshell sandbox exec`, so nudges, liveness and the rest reach the
// sandbox's own tmux server.
type openshellBackend struct {
	cli      *sandbox.CLI
	townRoot string
	profile  Profile
	wait     func(ctx context.Context, d time.Duration) error
	render   func(sandbox.SkeletonSpec) ([]byte, error)
	push     func(bareRepo, workDir, branch string) error
	tmux     *tmux.Tmux // the routed client for the session Prepare made
	// probe is the tmux surface existence and liveness read for a session;
	// nil means the routed client that runs inside the sandbox. Tests set it.
	probe func(session string) liveness.Probe
	// transcriptCap is the most a seat's transcript copy keeps; zero is
	// sandboxTranscriptCap. Tests set it.
	transcriptCap int64
	// now is the clock the transcript copies are pruned against; nil is time.Now.
	// Tests set it.
	now func() time.Time
	// archiveFS is the filesystem the transcript archive is pruned through; the zero
	// value is the real one. Tests set it to fail a call.
	archiveFS archiveFS
	// imageGT reads the gt commit an image was built from, and installedGT is
	// the commit of the gt running Prepare. Tests set both.
	imageGT func(ctx context.Context, image string) (string, error)
	// imageRef resolves image to the reference the create names and the local
	// image the label check reads, for a gateway that pulls its images from a
	// registry or one that runs them from the host's docker (gt-16oj9, gt-jbuow).
	// Tests set it.
	imageRef func(ctx context.Context, image string, pull bool) (resolvedImage, error)
	// docker runs the docker CLI for the profile's cache volume. Tests set it.
	docker dockerRun
	// git compares the image's gt commit with the installed one. Tests set it.
	git gitRun
	// policyRoot is the town's gt source checkout, the gastown rig's build
	// checkout: the repo a sandbox profile's policy path and the image
	// ancestry diff read. A polecat's worktree is the wrong base: only the gt
	// repo carries deploy/polecat/policy.yaml, for the town's other rigs too.
	policyRoot func(townRoot string) (string, error)
	// gitEmail reads the host's global git user.email, the address the sandbox's
	// commits carry (host polecats commit with it too); "" when it is unset.
	gitEmail func() string
	// renderPrompt renders the sandbox's system prompt bytes on the host; nil means the installed
	// renderer, read at the spawn (gt-uvwi6).
	renderPrompt config.SystemPromptRender
	// comments posts the spawn's prompt stamp on the work bead (gt-2lu00).
	// Tests set it.
	comments promptCommentStore
	// seatToken ensures a tracker-routed seat's token file and returns its host
	// path; the sandbox only ever reads the file (gt-p85pw.84). Tests set it.
	seatToken   func(ctx context.Context, seat intent.Seat) (string, error)
	installedGT func() string
	// phaseWatch is how long this session's gateway phase has been a terminal
	// failure. Nil is the process's watch (sandboxPhases); tests set one.
	phaseWatch *sandboxPhaseWatch
	// revoker ends the tracker tokens of a seat whose sandbox is gone. Nil is
	// the host's tracker revoker; tests set it.
	revoker seattoken.Revoker
	// seatPeak is the recorder a seat's end hands its peak read to. Nil is the
	// linked SeatPeakRecorder. Tests set it.
	seatPeak func(ctx context.Context, townRoot string, exec SeatPeakExec, rec SandboxRecord, endedAt time.Time) error
	// seatPeakTimeout bounds a seat's end read of its peak files; zero is
	// seatPeakTimeout. Tests set it.
	seatPeakTimeout time.Duration
	// warnf reports a warning. Nil writes to stderr; tests set it.
	warnf func(format string, args ...any)
}

func newOpenShellBackendAt(townRoot string, p Profile, pinFile string) (Backend, error) {
	return &openshellBackend{
		cli:         &sandbox.CLI{Gateway: p.Gateway},
		townRoot:    townRoot,
		profile:     p,
		wait:        waitFor,
		render:      sandbox.RenderSkeleton,
		push:        pushToForgejo,
		imageGT:     dockerImageGT,
		imageRef:    pinImageRef(pinFile, dockerImageRef),
		docker:      runDocker,
		git:         runGit,
		gitEmail:    hostGitEmail,
		installedGT: version.BuildCommit,
		policyRoot:  version.GetRepoRootForTown,
		comments:    beads.New(townRoot),
		seatToken:   hostSeatToken(townRoot),
	}, nil
}

// hostSeatToken is the production seat-token seam: seattoken's one file per
// seat under the town's runtime directory, issued through the admin credential
// settings/daemon.env holds (gt-p85pw.80). Neither the credential nor the token
// reaches a sandbox's environment; only the file's bytes go into the archive.
func hostSeatToken(townRoot string) func(context.Context, intent.Seat) (string, error) {
	return func(ctx context.Context, seat intent.Seat) (string, error) {
		issuer, err := seattoken.NewHostIssuer(townRoot)
		if err != nil {
			return "", err
		}
		return seattoken.New(townRoot).Ensure(ctx, seat, issuer)
	}
}

// gtCommitLabel is the image label `make polecat-image` sets to the commit its
// gt was built from.
const gtCommitLabel = "org.gastown.gt-commit"

// dockerRun runs the docker CLI with args and returns its stdout, its stderr
// and the run error. Tests supply their own, so the label read is tested
// without docker.
type dockerRun func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)

// dockerImageGT reads the gt commit label of image from the host's docker. An
// image without the label reads as "", which checkImageGT refuses.
func dockerImageGT(ctx context.Context, image string) (string, error) {
	return imageGTFrom(ctx, runDocker, image)
}

// runDocker is the real docker runner.
func runDocker(ctx context.Context, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, stderr.Bytes(), err
}

// imageGTFrom reads the gt commit label of image through run. Only stdout
// carries the label: a warning docker prints on stderr must not read as a
// commit (gt-pmxo9).
func imageGTFrom(ctx context.Context, run dockerRun, image string) (string, error) {
	format := `{{index .Config.Labels "` + gtCommitLabel + `"}}`
	out, stderr, err := run(ctx, "image", "inspect", "--format", format, image)
	if err != nil {
		return "", fmt.Errorf("docker image inspect %s: %w: %s", image, err, strings.TrimSpace(string(stderr)))
	}
	return strings.TrimSpace(string(out)), nil
}

// imageIDFormat prints the image's id: the content digest docker holds for a
// reference.
const imageIDFormat = `{{.Id}}`

// imageIDPattern is a digest an image id can be: sha256 and 64 lowercase hex
// digits.
var imageIDPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// registryHostPattern matches the registry host a pulled reference names: a host
// name or IPv4 address, or a bracketed IPv6 address, with an optional port. It
// keeps userinfo, spaces and a query out of the URL the registry is read from.
var registryHostPattern = regexp.MustCompile(`^(\[[0-9a-fA-F:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?$`)

// digestRefPattern matches a reference that already names its digest.
var digestRefPattern = regexp.MustCompile(`^[^@]+@sha256:[0-9a-f]{64}$`)

// driverPullsImage reports whether the gateway runs the image by pulling its
// reference from a registry rather than from the host's Docker daemon. An unset
// driver is the docker one (SandboxProfile.WithDefaults).
func driverPullsImage(driver string) bool { return driver == DriverKubernetes }

// resolvedImage is the image a Prepare checks and creates. Local is the id the
// host's docker holds for the profile's reference, which the gt label check
// reads. Create is the reference the sandbox create names: Local for a gateway
// that runs images from the host's daemon, the registry's manifest digest for
// one that pulls them (gt-jbuow).
//
// A pulling gateway's image is resolved through its registry alone, with no
// docker call (gt-xzze6g): Local is the digest of the image config the registry
// serves, Commit is the gt label read from that config, and CommitRead says the
// label was read, so Prepare checks it and does not ask the host's docker. Source
// then names the registry for the refusal when the config carries no label.
type resolvedImage struct {
	Local, Create string
	Commit        string
	CommitRead    bool
	Source        string
}

// imageInspector reads the image the registry at host holds for repo:ref on the
// sandbox's platform: its manifest digest and the labels of its config.
type imageInspector func(ctx context.Context, host, repo, ref string) (registry.ImageInfo, error)

// sandboxOS and sandboxArch are the platform a manifest list is resolved to: the
// sandbox pods run linux/arm64.
const (
	sandboxOS   = "linux"
	sandboxArch = "arm64"
)

// registryInspector is the imageInspector for the registry client, at the host
// the reference names. A nil client is registryHTTPClient's bounded default;
// tests inject one whose transport is a fake.
func registryInspector(client *http.Client) imageInspector {
	client = registryHTTPClient(client)
	return func(ctx context.Context, host, repo, ref string) (registry.ImageInfo, error) {
		c := &registry.Client{Base: registryBase(host), HTTP: client}
		return c.InspectImage(ctx, repo, ref, sandboxOS, sandboxArch)
	}
}

// registryHTTPTimeout bounds one registry request the spawn makes: a registry
// that stops answering ends the spawn with an error instead of holding it.
const registryHTTPTimeout = 30 * time.Second

// registryHTTPClient is client, or when none is given a client with an explicit
// timeout (the registry client's own default carries none).
func registryHTTPClient(client *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return &http.Client{Timeout: registryHTTPTimeout}
}

// registryBase is the base URL of the registry at host: https, except for a
// loopback host (localhost, 127.0.0.0/8, ::1), which docker also reads as a
// local registry and which is reached over plain HTTP. A registry on any other
// host is never reached over plaintext, so a pulled spawn cannot take its digest
// from a man in the middle.
func registryBase(host string) string {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.TrimSuffix(strings.TrimPrefix(name, "["), "]")
	if name == "localhost" {
		return "http://" + host
	}
	if ip := net.ParseIP(name); ip != nil && ip.IsLoopback() {
		return "http://" + host
	}
	return "https://" + host
}

// dockerImageRef resolves an image through the host's docker and, for a pulling
// gateway, the registry the image names: imageRefFor.
func dockerImageRef(ctx context.Context, image string, pull bool) (resolvedImage, error) {
	if pull {
		return pulledImage(ctx, registryInspector(nil), image)
	}
	return imageRefFor(ctx, runDocker, image)
}

// pulledImage resolves image for a gateway that pulls it, through the registry
// the reference names and nothing else: the host's docker is never asked, because
// the sandbox pulls by the registry's digest and the pod running the daemon has
// no engine (gt-xzze6g). The create names repository@manifest digest, the digest
// the registry holds for the tag; the gt commit comes from the label of the config
// blob the platform's manifest names. A registry that does not answer, holds no entry for
// the sandbox's platform, serves a config that does not hash to its digest, or
// serves a label-less one refuses the spawn, naming the registry and the image.
func pulledImage(ctx context.Context, inspect imageInspector, image string) (resolvedImage, error) {
	name, ref := image, ""
	if digestRefPattern.MatchString(image) {
		name, ref, _ = strings.Cut(image, "@")
	}
	host, repo, tag, err := splitImage(name)
	if err != nil {
		return resolvedImage{}, err
	}
	if ref == "" {
		ref = tag
	}
	info, err := inspect(ctx, host, repo, ref)
	if err != nil {
		return resolvedImage{}, fmt.Errorf("reading %s from registry %s: %w", image, host, err)
	}
	if !registry.ValidDigest(info.ManifestDigest) {
		return resolvedImage{}, fmt.Errorf("registry %s answered %q for %s, not a manifest digest", host, info.ManifestDigest, image)
	}
	create := host + "/" + repo + "@" + info.ManifestDigest
	if digestRefPattern.MatchString(image) {
		if info.ManifestDigest != ref {
			return resolvedImage{}, fmt.Errorf("registry %s answered manifest %s for %s", host, info.ManifestDigest, image)
		}
		create = image
	}
	return resolvedImage{
		Local:      info.ConfigDigest,
		Create:     create,
		Commit:     strings.TrimSpace(info.Labels[gtCommitLabel]),
		CommitRead: true,
		Source:     fmt.Sprintf("records no gt commit (label %s) in the config registry %s serves", gtCommitLabel, host),
	}, nil
}

// imageRefFor resolves image through the host's docker, for a gateway that runs
// images from the host's daemon: the local image id is both the image the label
// check reads and the reference the create names, content a retag cannot move,
// read here before the push and the create so a rebuild between Prepare's check
// and its create leaves the sandbox on the image that was read (gt-16oj9). A
// reference docker does not have fails here rather than after the push. A rebuild
// that lands between the two reads is caught after the create by checkSandboxGT,
// which refuses and deletes the sandbox (gt-zdilt). A reference that already
// names its digest is created as it stands.
//
// A gateway that pulls from a registry goes through pulledImage, which asks the
// registry only (gt-xzze6g).
func imageRefFor(ctx context.Context, run dockerRun, image string) (resolvedImage, error) {
	id, err := imageIDFrom(ctx, run, image)
	if err != nil {
		return resolvedImage{}, err
	}
	if digestRefPattern.MatchString(image) {
		return resolvedImage{Local: id, Create: image}, nil
	}
	return resolvedImage{Local: id, Create: id}, nil
}

// splitImage splits a pulled reference into the registry host it names and the
// repository and tag inside that registry. The first path element is a host
// when it holds a dot or a colon or is localhost, docker's own rule; a reference
// without one names no registry to ask, and is refused, as is a host that is not
// a host name. A reference with no tag
// names latest, as docker reads it.
func splitImage(image string) (host, repo, tag string, err error) {
	first, rest, ok := strings.Cut(image, "/")
	if !ok || !(strings.ContainsAny(first, ".:") || first == "localhost") {
		return "", "", "", fmt.Errorf("%s names no registry host to pin it by", image)
	}
	if !registryHostPattern.MatchString(first) {
		return "", "", "", fmt.Errorf("registry host %q of %s is not a host name", first, image)
	}
	repo, tag = rest, "latest"
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		repo, tag = rest[:i], rest[i+1:]
	}
	return first, repo, tag, nil
}

// imageIDFrom reads the content digest docker holds for image, refusing a reply
// that is not one.
func imageIDFrom(ctx context.Context, run dockerRun, image string) (string, error) {
	out, stderr, err := run(ctx, "image", "inspect", "--format", imageIDFormat, image)
	if err != nil {
		return "", fmt.Errorf("docker image inspect %s: %w: %s", image, err, strings.TrimSpace(string(stderr)))
	}
	id := strings.TrimSpace(string(out))
	if !imageIDPattern.MatchString(id) {
		return "", fmt.Errorf("docker image inspect %s printed %q, not an image digest", image, id)
	}
	return id, nil
}

// gitRun runs the git CLI in dir and returns its stdout. Tests supply their
// own, so no unit test runs git (internal/testpolicy keeps this package
// git-free).
type gitRun func(dir string, args ...string) ([]byte, error)

// gitRepoEnvVars name a repository other than the one a command runs in. A
// session started inside a worktree or a hook carries them, and a comparison
// that inherited them would read the caller's repository instead of the
// town's gt source checkout (gt-aq1d1).
var gitRepoEnvVars = map[string]bool{
	"GIT_DIR":                          true,
	"GIT_WORK_TREE":                    true,
	"GIT_INDEX_FILE":                   true,
	"GIT_COMMON_DIR":                   true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_NAMESPACE":                    true,
	"GIT_PREFIX":                       true,
}

// gitEnv is environ without the variables that pick a repository. Everything
// else passes through, so git keeps the caller's configuration.
func gitEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if gitRepoEnvVars[name] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// gitCommand is the git command runGit runs: dir in environ, with the
// repository-selecting variables removed. It stands apart from runGit so a
// test can read the command it builds without running git.
func gitCommand(environ []string, dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv(environ)
	return cmd
}

// runGit is the real git runner for the town's gt source checkout.
func runGit(dir string, args ...string) ([]byte, error) {
	return gitCommand(os.Environ(), dir, args...).Output()
}

// gtImageDiff reports the paths changed between an image's gt commit and the
// installed gt's. An error means the two could not be compared, which the
// caller reads as drift.
type gtImageDiff func(imageCommit, installed string) ([]string, error)

// commitIDPattern is a commit id git can take as a revision: 40 hex digits, or
// an abbreviation down to the 7 two ids need to be told apart
// (version.SameCommit). The image's commit is written by the image, in a docker
// label and in its `gt version` output, so a value git would read as an option
// never reaches its argv (gt-aq1d1).
var commitIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// errNotAncestor is imagePathsBetween's refusal for two commits that are not on
// one line of history: git judged the image drifted, so the refusal still names
// the rebuild. Any other failure means git could not run the comparison at all,
// and the refusal reports that reason instead (gt-aq1d1).
var errNotAncestor = errors.New("the image's gt commit is not an ancestor of the installed gt's commit")

// imagePathsBetween lists the paths whose content differs between from and to,
// through run. A pair that is not in an ancestor relationship is an error
// wrapping errNotAncestor: a commit off the installed line is not the installed
// gt missing a few commits, so it is rebuilt like any drifted one. --no-renames
// puts both sides of a rename in the list, so a source file renamed to a
// documentation path still reads as a build change.
func imagePathsBetween(run gitRun, root, from, to string) ([]string, error) {
	if !commitIDPattern.MatchString(from) {
		return nil, fmt.Errorf("the image's gt commit %q is not a commit id", from)
	}
	if !commitIDPattern.MatchString(to) {
		return nil, fmt.Errorf("the installed gt's commit %q is not a commit id", to)
	}
	if _, err := run(root, "merge-base", "--is-ancestor", from, to); err != nil {
		return nil, fmt.Errorf("%w: %s is not an ancestor of %s: %v", errNotAncestor, from, to, err)
	}
	out, err := run(root, "diff", "--name-only", "--no-renames", from, to)
	if err != nil {
		return nil, fmt.Errorf("listing the paths changed between %s and %s: %w", from, to, err)
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		if p := strings.TrimSpace(line); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// imageDiff answers the ancestry rule from the town's gt source checkout, the
// repository the image's gt commit was built from.
func (b *openshellBackend) imageDiff(imageCommit, installed string) ([]string, error) {
	root, err := b.policyRoot(b.townRoot)
	if err != nil {
		return nil, err
	}
	return imagePathsBetween(b.git, root, imageCommit, installed)
}

// ancestryWithoutBuildChange reports whether the installed gt could be the
// image's gt plus commits that change no path `make build` reads
// (buildpaths.AffectsBuild), so the sandbox runs the same gt in every way it
// can observe. An empty listing for two commits that differ reports false with
// no error, and the caller refuses the image as drift. A comparison git could
// not make reports false with its reason, so the caller names that reason
// instead of sending the operator to rebuild an image git never judged
// (gt-aq1d1).
func ancestryWithoutBuildChange(diff gtImageDiff, imageCommit, installed string) (bool, error) {
	if diff == nil {
		return false, nil
	}
	paths, err := diff(imageCommit, installed)
	if err != nil {
		return false, err
	}
	if len(paths) == 0 {
		return false, nil
	}
	for _, p := range paths {
		if buildpaths.AffectsBuild(p) {
			return false, nil
		}
	}
	return true, nil
}

// checkImageGT refuses a sandbox image whose gt is not the installed gt's
// commit, so a drifted image fails rather than becoming a settings warning
// inside a sandbox (gt-pmxo9). An image only non-build commits behind is not
// drift: a manual install at a docs-only HEAD leaves the image's gt the same
// binary, and refusing it would force a full rebuild (gt-v18z6). source says
// where imageCommit was read, so a missing commit names the place to fix. A
// comparison git could not make is refused with its own reason, because the
// rebuild instruction would misdirect an operator whose checkout is the fault
// (gt-aq1d1).
func checkImageGT(image, source, imageCommit, installed string, diff gtImageDiff) error {
	switch {
	case installed == "":
		return fmt.Errorf("sandbox image %s: the installed gt records no build commit, so its gt cannot be checked; rebuild gt with make build", image)
	case imageCommit == "":
		return fmt.Errorf("sandbox image %s %s, so its gt cannot be checked; rebuild it with make polecat-image", image, source)
	case version.SameCommit(imageCommit, installed):
		return nil
	}
	ok, err := ancestryWithoutBuildChange(diff, imageCommit, installed)
	switch {
	case ok:
		return nil
	case err != nil && !errors.Is(err, errNotAncestor):
		// runGit keeps git's stderr out of its error, so the reason holds no
		// command output.
		return &imageDriftError{msg: fmt.Sprintf("sandbox image %s carries gt commit %s, but the installed gt is commit %s, and the two could not be compared: %v; check the town's gt source checkout, then spawn again", image, imageCommit, installed, err)}
	}
	return &imageDriftError{msg: fmt.Sprintf("sandbox image %s carries gt commit %s, but the installed gt is commit %s; rebuild the image with make polecat-image", image, imageCommit, installed)}
}

// ErrImageDrift identifies a sandbox image whose gt is not the installed gt's
// commit. It is a precondition of the sandbox seat, cleared by rebuilding the
// image, not a fault of the work a caller was starting: an automatic dispatcher
// defers the work instead of failing it.
var ErrImageDrift = errors.New("sandbox image gt differs from the installed gt")

// imageDriftError is checkImageGT's refusal. Its message is the operator's
// instruction to rebuild; errors.Is matches ErrImageDrift.
type imageDriftError struct{ msg string }

func (e *imageDriftError) Error() string { return e.msg }

func (e *imageDriftError) Is(target error) bool { return target == ErrImageDrift }

// ErrCacheVolume identifies a per-rig cache volume that is missing and could
// not be created. Like ErrImageDrift it is a precondition of the sandbox seat,
// not a fault of the work being started: an automatic dispatcher defers the
// work instead of failing it.
var ErrCacheVolume = errors.New("sandbox cache volume is missing and cannot be created")

// ErrSandboxUnplaceable identifies a sandbox whose pod the scheduler held
// Unschedulable past unschedulableGiveUp. Like ErrCacheVolume it is a
// precondition of the sandbox seat, not a fault of the work being started: the
// placement is released, and an automatic dispatcher defers the bead to the
// next tick instead of failing it.
var ErrSandboxUnplaceable = errors.New("sandbox pod cannot be placed: the scheduler has no node with room for it")

// gtLabelSource is where the host's docker read the image's commit.
const gtLabelSource = "records no gt commit (label " + gtCommitLabel + ")"

// sandboxVersionSource is where the sandbox's own gt read its commit.
const sandboxVersionSource = "reports no gt commit in its gt version"

// sandboxVersionArgv is the in-sandbox probe for the image's gt commit: the
// sandbox's own gt names the commit its binary was built from.
var sandboxVersionArgv = []string{"gt", "version"}

// parseGTVersionCommit reads the commit out of `gt version`'s output: the last
// parenthesised group is "<build>: <branch>@<commit>" or "<build>: <commit>".
// Output in any other shape names no commit and reads as "".
func parseGTVersionCommit(out string) string {
	open := strings.LastIndex(out, "(")
	if open < 0 {
		return ""
	}
	group := out[open+1:]
	if end := strings.Index(group, ")"); end >= 0 {
		group = group[:end]
	}
	_, field, ok := strings.Cut(group, ":")
	if !ok {
		return ""
	}
	field = strings.TrimSpace(field)
	if _, commit, ok := strings.Cut(field, "@"); ok {
		return strings.TrimSpace(commit)
	}
	return field
}

// waitFor blocks for d or until ctx is done.
func waitFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// pushToForgejo pushes branch from the rig's bare repo to origin (Forgejo).
// workDir is the seat's host worktree, where a rejected push moves a superseded
// host branch to origin's tip.
func pushToForgejo(bareRepo, workDir, branch string) error {
	return pushOrAcceptRemoteAhead(git.NewGitWithDir(bareRepo, ""), workDir, branch)
}

// pushGit is the part of *git.Git the push step uses.
type pushGit interface {
	Push(remote, branch string, force bool) error
	FetchBranchWithTimeout(remote, branch string, timeout time.Duration) error
	Rev(ref string) (string, error)
	IsAncestor(ancestor, descendant string) (bool, error)
	MergeBase(a, b string) (string, error)
	CommitsAhead(base, branch string) (int, error)
	Cherry(upstream, head string) (string, error)
	UpdateRef(ref, commit string) error
	RefExists(ref string) (bool, error)
	PushRemoteBranchExists(remote, branch string) (bool, error)
}

// The production push step hands in *git.Git, so this fails the build if its
// methods drift from pushGit.
var _ pushGit = (*git.Git)(nil)

// remoteRefreshTimeout bounds the fetch that follows a rejected push.
const remoteRefreshTimeout = 2 * time.Minute

// isNonFastForwardRejection reports whether git refused the push because the
// remote branch holds commits the local one lacks. Git names that refusal with
// a "[rejected]" ref line. A remote hook refusal reads "[remote rejected]", and
// an auth or network failure has no ref line, so neither is a rejection.
func isNonFastForwardRejection(err error) bool {
	return strings.Contains(err.Error(), "[rejected]")
}

// pushOrAcceptRemoteAhead pushes branch to origin. A sandbox pushes its commits
// straight to Forgejo, so a seat that is started again finds the host branch
// behind its remote counterpart and the push is rejected non-fast-forward.
// After the fetch, the rejected branch is classified (branchRelation): an equal
// or behind remote counts as pushed, since the clone inside the sandbox fetches
// what origin holds ahead of the host. A local head that is ahead means the
// refusal is stale, so the plain push runs again, and a retry origin refuses
// again is classified the same way, once. A diverged branch whose local commits
// are all on origin by patch identity counts as pushed; any other diverged
// branch is refused with the divergence named, and nothing is forced (gt-gii34,
// gt-mqxa26). Every accepted outcome records the host head as the published tip
// at refs/gt/published/<branch> so a later push can tell a superseded host tip
// from a lost one; a failed record is reported on stderr, never failing the
// push (gt-iiwpry). A diverged host branch whose published tip origin has since
// replaced is moved to origin's tip in workDir, the old tip kept at a backup ref
// (gt-bcizpl). A push that recreates a deleted published branch is still made
// for the sandbox clone and warns naming the branch and head (gt-gjbcu2).
func pushOrAcceptRemoteAhead(g pushGit, workDir, branch string) error {
	return pushOrAcceptRemoteAheadTo(g, workDir, branch, os.Stderr)
}

// pushOrAcceptRemoteAheadTo is pushOrAcceptRemoteAhead with the writer its
// lines are reported to, so a test reads them instead of replacing the
// process's os.Stderr.
func pushOrAcceptRemoteAheadTo(g pushGit, workDir, branch string, warn io.Writer) error {
	head, recreated := deletedBranchCheck(g, branch, warn)
	if err := pushAfterRefusal(g, hostWorktree(workDir), branch, g.Push("origin", branch, false), true, warn); err != nil {
		return err
	}
	if recreated {
		fmt.Fprintf(warn, "branch %s: origin had no branch before the push and %s records it published; the push recreated the deleted remote branch at %s\n", branch, publishedRef(branch), shortSHA(head))
	}
	if err := markPublished(g, branch); err != nil {
		// markPublished names the branch already; report the cause it wraps so
		// the line names the branch once.
		cause := err
		if inner := errors.Unwrap(err); inner != nil {
			cause = inner
		}
		fmt.Fprintf(warn, "branch %s: recording the published tip failed: %v\n",
			branch, cause)
	}
	return nil
}

// hostWorktree is the git handle for the seat's host worktree, or nil when
// workDir is empty so the push falls through to the divergence refusal as
// before. The handle runs git in workDir itself: a host worktree is not a bare
// repo, so naming it with --git-dir would be read as a missing repository.
func hostWorktree(workDir string) hostBranchGit {
	if workDir == "" {
		return nil
	}
	return git.NewGit(workDir)
}

// pushAfterRefusal classifies a push origin refused, pushErr, against the head
// origin holds now. host is the seat's host worktree, or nil when the push has
// none. mayRetry allows one plain retry when the local head is ahead; the
// classification of a refused retry runs with mayRetry false, so a local head
// that is still ahead is refused rather than pushed a third time (gt-mqr7w1).
func pushAfterRefusal(g pushGit, host hostBranchGit, branch string, pushErr error, mayRetry bool, warn io.Writer) error {
	if pushErr == nil {
		return nil
	}
	if !isNonFastForwardRejection(pushErr) {
		return pushErr
	}
	if err := g.FetchBranchWithTimeout("origin", branch, remoteRefreshTimeout); err != nil {
		return pushErr
	}
	local, err := g.Rev("refs/heads/" + branch)
	if err != nil {
		return pushErr
	}
	remote, err := g.Rev("refs/remotes/origin/" + branch)
	if err != nil {
		return pushErr
	}
	rel, err := classifyBranchRelation(local, remote, g.IsAncestor)
	if err != nil {
		return pushErr
	}
	switch rel {
	case relationEqual, relationBehind:
		return nil
	case relationAhead:
		if !mayRetry {
			return fmt.Errorf("branch %s is ahead of origin, and origin refused its plain push again; nothing is forced: %s", branch, refusalLine(pushErr.Error()))
		}
		return pushAfterRefusal(g, host, branch, g.Push("origin", branch, false), false, warn)
	}
	// A sandbox rebases and pushes its branch, so the host can hold commits that
	// origin has under other shas. Origin is the truth for a sandbox seat: the
	// clone inside it fetches origin, never the host branch. When every commit the
	// local head holds is on origin by patch identity, the work is already there
	// and nothing is pushed again (gt-mqxa26). Only a clean cherry counts: an
	// error, or no output for a diverged pair, is not a match, and the divergence
	// is refused below.
	if out, err := g.Cherry(remote, local); err == nil && strings.TrimSpace(out) != "" && git.CountCherryUnmergedCommits(out) == 0 {
		fmt.Fprintf(os.Stderr, "branch %s: local %s, origin %s: local commits are on origin by patch identity; nothing to push\n", branch, local, remote)
		return nil
	}
	// A seat restarted after its rework rebased and pushed the branch: the host
	// tip that was published is not on origin's history any more, so origin holds
	// the branch's successor and moving the host branch to it loses no host-only
	// commit (gt-bcizpl). A host head past the published tip, a missing published
	// ref, a dirty worktree or a failed move falls through to the refusal below.
	if host != nil && hostTipSuperseded(g, branch, local) {
		if err := fastForwardHost(host, branch, local, remote); err == nil {
			fmt.Fprintf(warn, "branch %s: host %s was published and origin's %s replaced it; the host branch was moved to origin's tip, the old tip kept at %s\n",
				branch, shortSHA(local), shortSHA(remote), supersededRef(branch, local))
			return nil
		}
	}
	d, err := divergenceOf(g, branch, local, remote)
	if err != nil {
		return fmt.Errorf("branch %s diverged from origin, and its divergence could not be read (%v); nothing is forced: %s", branch, err, refusalLine(pushErr.Error()))
	}
	return divergedRefusal(d, pushErr)
}

// divergenceOf reads the merge-base of a diverged branch and the commits each
// side holds that the other lacks.
func divergenceOf(g pushGit, branch, local, remote string) (divergence, error) {
	base, err := g.MergeBase(local, remote)
	if err != nil {
		return divergence{}, err
	}
	localOnly, err := g.CommitsAhead(remote, local)
	if err != nil {
		return divergence{}, err
	}
	remoteOnly, err := g.CommitsAhead(local, remote)
	if err != nil {
		return divergence{}, err
	}
	return divergence{Branch: branch, Local: local, Remote: remote, MergeBase: base, LocalOnly: localOnly, RemoteOnly: remoteOnly}, nil
}

// publishedRef is the ref that records branch's last published tip on Forgejo.
func publishedRef(branch string) string {
	return "refs/gt/published/" + branch
}

// publishedGit is the part of *git.Git markPublished uses.
type publishedGit interface {
	Rev(ref string) (string, error)
	UpdateRef(ref, commit string) error
}

// The production caller hands in *git.Git.
var _ publishedGit = (*git.Git)(nil)

// markPublished records branch's head as the tip the host last published to
// Forgejo, so a later push can tell a superseded host tip from a lost one.
func markPublished(g publishedGit, branch string) error {
	head, err := g.Rev("refs/heads/" + branch)
	if err == nil {
		err = g.UpdateRef(publishedRef(branch), head)
	}
	if err != nil {
		return fmt.Errorf("branch %s: mark published tip: %w", branch, err)
	}
	return nil
}

// deletedBranchCheck reports the host head to warn about when branch was
// published and origin no longer holds it, so the push recreates a deleted
// remote branch. It reads the published marker at refs/gt/published/<branch>,
// then origin, then the host head. A marker that is absent prints nothing; a
// failed read of the marker, of origin or of the host head writes one warning
// line naming the branch and error and never stops the push (gt-gjbcu2).
func deletedBranchCheck(g pushGit, branch string, warn io.Writer) (string, bool) {
	published, err := g.RefExists(publishedRef(branch))
	if err != nil {
		fmt.Fprintf(warn, "branch %s: could not check whether the remote branch was deleted: reading %s failed: %v\n", branch, publishedRef(branch), err)
		return "", false
	}
	if !published {
		return "", false
	}
	exists, err := g.PushRemoteBranchExists("origin", branch)
	if err != nil {
		fmt.Fprintf(warn, "branch %s: could not check whether the remote branch was deleted: reading origin failed: %v\n", branch, err)
		return "", false
	}
	if exists {
		return "", false
	}
	head, err := g.Rev("refs/heads/" + branch)
	if err != nil {
		fmt.Fprintf(warn, "branch %s: could not read the host head for the deleted-branch warning: %v\n", branch, err)
		return "", false
	}
	return head, true
}

// supersedeGit is the part of *git.Git hostTipSuperseded reads.
type supersedeGit interface {
	Rev(ref string) (string, error)
	IsAncestor(ancestor, descendant string) (bool, error)
}

// hostTipSuperseded reports whether the host head local of branch was published
// to Forgejo once: the published ref is local or a descendant of it, so a remote
// rewritten since loses no host-only commit (gt-bcizpl). False on a missing ref,
// a failed read, or local past the published tip.
func hostTipSuperseded(g supersedeGit, branch, local string) bool {
	published, err := g.Rev(publishedRef(branch))
	if err != nil {
		return false
	}
	if published == local {
		return true
	}
	ok, err := g.IsAncestor(local, published)
	return err == nil && ok
}

// hostBranchGit is the part of *git.Git fastForwardHost moves a host branch with.
type hostBranchGit interface {
	Rev(ref string) (string, error)
	UpdateRef(ref, commit string) error
	HasUncommittedChanges() (bool, error)
	ResetHard(ref string) error
}

// The production caller hands in *git.Git.
var _ hostBranchGit = (*git.Git)(nil)

// shortSHA is the first 12 hex digits of sha, the length a line naming a commit
// prints it at.
func shortSHA(sha string) string { return sha[:min(12, len(sha))] }

// supersededRef is the ref a superseded host tip is kept at.
func supersededRef(branch, local string) string {
	return "refs/gt/superseded/" + branch + "/" + shortSHA(local)
}

// fastForwardHost moves branch in the host worktree from local to remote, the tip
// Forgejo holds, keeping local at refs/gt/superseded/<branch>/<local[:12]> first
// and never pushing. A worktree that is dirty or cannot be read is refused before
// anything moves; a diverged host branch is reconciled to origin, never forced
// over it (gt-bcizpl).
func fastForwardHost(h hostBranchGit, branch, local, remote string) error {
	dirty, err := h.HasUncommittedChanges()
	if err != nil || dirty {
		return fmt.Errorf("branch %s: the host worktree has uncommitted changes or could not be read, so it is not reset to origin's tip %s", branch, remote)
	}
	backup := supersededRef(branch, local)
	if err := h.UpdateRef(backup, local); err != nil {
		return fmt.Errorf("branch %s: back up the superseded host tip %s at %s: %w", branch, local, backup, err)
	}
	if err := h.ResetHard(remote); err != nil {
		return fmt.Errorf("branch %s: reset the host worktree to origin's tip %s: %w", branch, remote, err)
	}
	head, err := h.Rev("refs/heads/" + branch)
	if err != nil || head != remote {
		return fmt.Errorf("branch %s: the host head reads %q after the reset, want origin's tip %s", branch, head, remote)
	}
	return nil
}

func (b *openshellBackend) Name() string     { return BackendOpenShell }
func (b *openshellBackend) Tmux() *tmux.Tmux { return b.tmux }

// pushFailed is Prepare's failed push: git's reason, however many lines it
// prints, joined on one line as refusalLine joins it. Unwrap is the cause.
type pushFailed struct {
	branch string
	cause  error
}

func (e *pushFailed) Error() string {
	return "pushing " + e.branch + " to forgejo: " + refusalLine(e.cause.Error())
}
func (e *pushFailed) Unwrap() error { return e.cause }

// Prepare makes the sandbox for spec.Session and fills it: the branch goes to
// Forgejo, the sandbox is created and ready, the town skeleton and the
// runtime files are extracted, the clone is made and the record is written.
// Any failure after the create deletes the sandbox again.
func (b *openshellBackend) Prepare(ctx context.Context, spec SpawnSpec) (*Prepared, error) {
	rel, err := sandboxRel(spec)
	if err != nil {
		return nil, err
	}
	if spec.Rig == "" || spec.Polecat == "" || spec.Branch == "" || spec.RepoURL == "" {
		return nil, fmt.Errorf("sandbox %s: spec needs rig, polecat, branch and repo URL", spec.Session)
	}
	// A detached worktree's branch reads as HEAD, and a push of HEAD in the
	// rig's bare repo pushes that repo's own HEAD, the default branch
	// (gt-i6watn). Refused here, before anything is pushed or created.
	if spec.Branch == "HEAD" {
		return nil, fmt.Errorf("sandbox %s: branch is HEAD: the seat's worktree is on no branch, so there is nothing to push", spec.Session)
	}
	// The record's workspace id, resolved before anything is pushed or
	// created: a workspace map this town cannot read leaves nothing behind
	// (plan row M5).
	workspaceID, err := sandboxRecordWorkspace(b.townRoot, spec.Rig)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
	}
	// Resolved before anything is pushed or created: a tracker-routed rig's seat
	// has its token file by the time the runtime archive stages it, and a route
	// that cannot be read or a token that cannot be issued leaves nothing behind
	// (gt-p85pw.84).
	tracker, err := b.trackerFor(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
	}
	// Built before anything is pushed or created, so a bad profile touches nothing.
	create, err := b.createSpec(spec, tracker)
	if err != nil {
		return nil, err
	}
	// Resolved once, so the label check and the create name the same image even
	// if a rebuild retags the profile's reference between them (gt-16oj9). A
	// pulling gateway's create names the registry digest read here (gt-jbuow).
	image, err := b.imageRef(ctx, b.profile.Image, driverPullsImage(b.profile.Driver))
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
	}
	create.Image = image.Create
	// The image's gt must be the installed gt's commit. Checked before the push
	// and the create, so a drifted image leaves nothing behind (gt-pmxo9). A
	// docker-driver gateway reads the host docker's image for the reference. A
	// pulling gateway's label comes from the config the registry serves for the
	// digest the create names, read in imageRef with no docker call (gt-xzze6g),
	// so the check and the create see the same artifact. The second check, once
	// the sandbox is Ready, still reads what the gateway pulled and rolls the
	// sandbox back on a drift (gt-zdilt), which catches a tag that moved after the
	// read.
	imageCommit, source := image.Commit, image.Source
	if !image.CommitRead {
		source = gtLabelSource
		imageCommit, err = b.imageGT(ctx, image.Local)
		if err != nil {
			return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
		}
	}
	if err := checkImageGT(b.profile.Image, source, imageCommit, b.installedGT(), b.imageDiff); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
	}

	// Before the push and the create, as the image check is: a missing cache
	// volume that cannot be made leaves nothing behind (gt-td6pl). A kubernetes
	// gateway has no docker volumes, so it does none of this.
	if b.usesDockerVolumes() {
		if err := ensureCacheVolume(ctx, b.docker, cacheVolumeName(b.profile.CacheVolume, spec.Rig)); err != nil {
			return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
		}
	}

	// Also before anything is pushed or created: the agent command names these
	// files, so a polecat whose settings are missing or cannot be rendered for
	// the sandbox must stop here.
	runtime, err := buildRuntimeArchiveLogging(spec, b.gitEmail(), os.Stderr, b.promptRenderer(), b.comments, tracker)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", spec.Session, err)
	}

	// An ended sandbox holding the name keeps commits origin lacks: they are
	// pushed from inside it before the host push and the replace (gt-sqpy5w).
	if err := b.pushEndedSeat(spec.Session); err != nil {
		return nil, err
	}

	// The clone inside the sandbox fetches the branch, so it must exist on
	// Forgejo before the sandbox is created.
	if err := spec.Trace.Phase("push", func() error {
		return b.push(filepath.Join(spec.TownRoot, spec.Rig, ".repo.git"), spec.HostWorkDir, spec.Branch)
	}); err != nil {
		return nil, &pushFailed{branch: spec.Branch, cause: err}
	}

	stage, err := b.stageDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)

	skeleton, err := b.render(sandbox.SkeletonSpec{
		TownRoot:         spec.TownRoot,
		Rig:              spec.Rig,
		ControlPlaneHost: b.controlPlaneHost(),
		SandboxRepoURL:   spec.RepoURL,
	})
	if err != nil {
		return nil, fmt.Errorf("rendering town skeleton: %w", err)
	}
	var staged stagedArchives
	staged.skeleton = filepath.Join(stage, skeletonArchive)
	if err := os.WriteFile(staged.skeleton, skeleton, 0o600); err != nil {
		return nil, err
	}
	staged.runtime = filepath.Join(stage, runtimeArchiveName)
	if err := os.WriteFile(staged.runtime, runtime, 0o600); err != nil {
		return nil, err
	}
	workspace, err := buildWorkspaceArchive(spec.HostWorkDir)
	if err != nil {
		return nil, fmt.Errorf("archiving runtime files: %w", err)
	}
	if workspace != nil {
		staged.workspace = filepath.Join(stage, workspaceArchiveName)
		if err := os.WriteFile(staged.workspace, workspace, 0o600); err != nil {
			return nil, err
		}
	}

	if err := spec.Trace.Phase("create", func() error { return b.createOrReplaceEndedSeat(ctx, create) }); err != nil {
		return nil, fmt.Errorf("creating sandbox %s: %w", spec.Session, err)
	}
	// The sandbox is new: a listing or an answer the sling read before it
	// existed must not say it is absent or stale.
	routing.forget(spec.Session)

	// The claim holds the seat name from the create until the record is written
	// (gt-5j8bcy). A claim refused before its lock was taken may be another
	// writer's, so only this spawn's sandbox goes; a claim whose write failed
	// under the lock still holds it, and keeps it through the rollback's revoke.
	claim, err := writeSandboxClaim(b.townRoot, spec.Session, b.profile.Gateway)
	if err != nil {
		cause := fmt.Errorf("sandbox %s: %w", spec.Session, err)
		if errors.Is(err, errClaimNotTaken) {
			return nil, b.refuseUnclaimed(spec, cause, spec.Trace)
		}
		return nil, b.rollback(spec, cause, spec.Trace, claim)
	}

	workDir := path.Join(sandboxTownRoot, rel)
	if err := b.populate(ctx, spec, workDir, redirectTarget(rel), workspaceID, staged); err != nil {
		return nil, b.rollback(spec, err, spec.Trace, claim)
	}
	// populate writes the record last, so the claim goes once it stands. A
	// removal that fails is a warning: the sandbox and its record are in place.
	if err := claim.Remove(); err != nil {
		b.warn("sandbox %s: removing its claim after the record was written: %v", spec.Session, err)
	}

	b.tmux = tmux.NewTmuxWithExecPrefix(SandboxTmuxSocket, SandboxExecPrefix(b.profile.Gateway, spec.Session)).Routed()
	// The agent starts in the link: its shell and every go command see the
	// logical path, which Go takes from $PWD. The env and the record keep the
	// real worktree, which the host side names.
	return &Prepared{WorkDir: sandboxCommonWork, Env: b.agentEnv(spec, workDir, tracker), OmitSecretPrefix: true}, nil
}

// createOrReplaceEndedSeat creates the sandbox. A failed create whose name the
// gateway still holds is wrapped with ErrSandboxNameHeld (gt-kv0axf), so the
// caller can tell the seat name is held; the create's own error text stands.
func (b *openshellBackend) createOrReplaceEndedSeat(ctx context.Context, create sandbox.CreateSpec) error {
	if err := b.replaceEndedSeat(ctx, create); err != nil {
		return b.markNameHeld(ctx, create.Name, err)
	}
	return nil
}

// replaceEndedSeat creates the sandbox, and a create the gateway
// refuses because the seat name is held by a sandbox whose seat has ended
// deletes that sandbox and creates once more (gt-vgm971). A finished seat's
// sandbox stays up, with its ended marker set, for the profile's hold until the
// daemon's record patrol deletes it, and a rework sling of the same seat inside
// that window must not fail. The gateway answers whether the name is taken: the
// create error's text is not read for it. Nothing is deleted, and the create's
// own error stands, when no sandbox holds the name or the one that does is live.
func (b *openshellBackend) replaceEndedSeat(ctx context.Context, create sandbox.CreateSpec) error {
	createErr := b.cli.Create(ctx, create)
	if createErr == nil {
		return nil
	}
	exists, err := b.cli.Exists(ctx, create.Name)
	if err != nil {
		return fmt.Errorf("%w; asking the gateway whether an ended sandbox holds the name: %v", createErr, err)
	}
	if !exists {
		return createErr
	}
	rec, ok, err := ReadSandboxRecord(b.townRoot, create.Name)
	if err != nil {
		return fmt.Errorf("%w; reading the record of the sandbox holding the name: %v", createErr, err)
	}
	if !ok {
		// A spawn killed between its create and its record leaves a claim
		// naming this session and gateway and no record (gt-5dw70j). The next
		// spawn takes that claim when its lock is free, so the sandbox is the
		// remains of its own seat: delete it, drop the claim, and create once
		// more. With no record no agent ran there, so no transcript is copied
		// and no seat token ends. A missing, held or foreign claim may belong
		// to a live writer, so the sandbox is left alone (gt-kp3uz1).
		claim, taken, err := takeDeadClaim(b.townRoot, create.Name, b.profile.Gateway)
		if err != nil {
			return fmt.Errorf("%w; taking the claim of the recordless sandbox holding the name: %v", createErr, err)
		}
		if !taken {
			return fmt.Errorf("%w; the gateway has a sandbox of that name but no record of it, so its seat is unknown and its sandbox is left alone", createErr)
		}
		if err := b.deleteSandbox(create.Name); err != nil {
			return errors.Join(fmt.Errorf("%w; deleting the recordless sandbox holding the name: %v", createErr, err), claim.Unlock())
		}
		if err := claim.Remove(); err != nil {
			return fmt.Errorf("%w; removing the claim of the recordless sandbox holding the name: %v", createErr, err)
		}
		return b.cli.Create(ctx, create)
	}
	// The record's gateway is the one the patrol deletes through. A record that
	// names another gateway describes a sandbox elsewhere, and deleting through
	// it could delete a different sandbox that shares the name.
	if rec.Gateway != b.profile.Gateway {
		return fmt.Errorf("%w; the record of the sandbox holding the name names gateway %q, not this spawn's %q, so it is left alone", createErr, rec.Gateway, b.profile.Gateway)
	}
	// The ended marker is asked of create.Name, and the copy and the delete below
	// act on the record's session. A record that names another sandbox would have
	// those act on a sandbox the marker never read, so it is refused first.
	if rec.Session != create.Name {
		return fmt.Errorf("%w; the record of the sandbox holding the name names sandbox %q, not %q, so it is left alone", createErr, rec.Session, create.Name)
	}
	ended, err := sandboxEndedMarkerPresentWith(b.cli, create.Name)
	if err != nil {
		return fmt.Errorf("%w; asking the sandbox holding the name for its ended marker: %v", createErr, err)
	}
	if !ended {
		return createErr
	}
	// The old seat's transcripts are saved before the delete, and a copy or a
	// delete that fails stops the spawn: the sandbox is left for the patrol
	// rather than deleted with the transcript it held unrecovered.
	if err := b.deleteSeatSandbox(rec, seatSandboxDelete{stopOnCopyFailure: true}); err != nil {
		var deleteFailed *sandboxDeleteFailed
		if errors.As(err, &deleteFailed) {
			return fmt.Errorf("%w; deleting the ended sandbox holding the name: %v", createErr, deleteFailed.err)
		}
		return fmt.Errorf("%w; %v", createErr, err)
	}
	// The seat token is not ended: Prepare's trackerFor already ensured this
	// seat's token for the new sandbox, and ending it here would revoke the
	// token the new sandbox is about to use (gt-p85pw.84).
	if err := CleanupSandboxWithRecord(nil, b.townRoot, create.Name, rec); err != nil {
		return fmt.Errorf("%w; removing the record of the ended sandbox holding the name: %v", createErr, err)
	}
	return b.cli.Create(ctx, create)
}

// stagedArchives are the host files Prepare uploads. workspace is empty when
// the worktree has no runtime files to send.
type stagedArchives struct {
	skeleton, runtime, workspace string
}

// populate runs everything between the create and the record: wait for
// Ready, extract the skeleton, clone, extract the runtime files, write the
// redirect, and record the sandbox so the tmux router sends its commands here.
func (b *openshellBackend) populate(ctx context.Context, spec SpawnSpec, workDir, redirect, workspaceID string, files stagedArchives) error {
	var cond string
	err := spec.Trace.Phase("ready", func() error {
		var err error
		cond, err = b.awaitReady(ctx, spec.Session)
		return err
	})
	spec.Trace.Note(cond)
	if err != nil {
		return err
	}
	// The sandbox's own gt is the one that will run; Prepare's label check only
	// saw the host docker's image for the same reference (gt-zdilt).
	if err := spec.Trace.Phase("gt check", func() error { return b.checkSandboxGT(ctx, spec.Session) }); err != nil {
		return err
	}
	if err := spec.Trace.Phase("skeleton and env", func() error {
		if err := b.cli.Upload(ctx, spec.Session, files.skeleton, sandboxHome+"/"); err != nil {
			return fmt.Errorf("uploading town skeleton: %w", err)
		}
		if err := b.run(ctx, spec.Session, "tar", "xzf", path.Join(sandboxHome, skeletonArchive), "-C", sandboxHome); err != nil {
			return fmt.Errorf("extracting town skeleton: %w", err)
		}
		if err := b.cli.Upload(ctx, spec.Session, files.runtime, sandboxHome+"/"); err != nil {
			return fmt.Errorf("uploading polecat settings: %w", err)
		}
		if err := b.run(ctx, spec.Session, "tar", "xzf", path.Join(sandboxHome, runtimeArchiveName), "-C", sandboxHome); err != nil {
			return fmt.Errorf("extracting polecat settings: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := spec.Trace.Phase("clone", func() error {
		// Refuse an unwired spec before the clone: an empty list would write an
		// empty exclude file, leaving the runtime paths committable, which is
		// the failure this step exists to prevent.
		if len(spec.LocalExcludePatterns) == 0 {
			return fmt.Errorf("writing local exclude patterns: the spawn spec lists none")
		}
		if err := b.run(ctx, spec.Session, "sh", "-c", cloneScript, "sh", spec.Branch, spec.RepoURL, workDir, strconv.Itoa(sandboxCloneDepth)); err != nil {
			return fmt.Errorf("cloning %s: %w", spec.Branch, err)
		}
		if err := b.run(ctx, spec.Session, "sh", "-c", excludeScript, "sh", workDir, strings.Join(spec.LocalExcludePatterns, "\n")); err != nil {
			return fmt.Errorf("writing local exclude patterns: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	return spec.Trace.Phase("workspace and record", func() error {
		if files.workspace != "" {
			if err := b.cli.Upload(ctx, spec.Session, files.workspace, sandboxHome+"/"); err != nil {
				return fmt.Errorf("uploading runtime files: %w", err)
			}
			if err := b.run(ctx, spec.Session, "tar", "xzf", path.Join(sandboxHome, workspaceArchiveName), "-C", workDir); err != nil {
				return fmt.Errorf("extracting runtime files: %w", err)
			}
		}
		if err := b.run(ctx, spec.Session, "sh", "-c", redirectScript, "sh", workDir, redirect); err != nil {
			return fmt.Errorf("writing beads redirect: %w", err)
		}
		// The seat starts in the common path, so Go's cache key holds it and
		// not the seat's name. Linked before the record, which is the last thing
		// populate writes, so a failed link rolls back with no record behind.
		// -T: without it, a real directory already at the destination makes ln
		// link inside it and exit 0, leaving the seat somewhere that is not its
		// worktree (gt-0b1ly9).
		if err := b.run(ctx, spec.Session, "ln", "-sfnT", workDir, sandboxCommonWork); err != nil {
			return fmt.Errorf("linking %s to %s: %w", sandboxCommonWork, workDir, err)
		}
		// Any outbox copy here is an earlier run's; a vanished sandbox must not
		// leave it read as this run's (gt-45ld75).
		if plainPathName(spec.Rig) && plainPathName(spec.Polecat) {
			if err := os.RemoveAll(SandboxOutboxCopyDir(b.townRoot, spec.Rig, spec.Polecat)); err != nil {
				return fmt.Errorf("sandbox %s: clearing its outbox copy from an earlier run failed: %w", spec.Session, err)
			}
		}
		return WriteSandboxRecord(b.townRoot, SandboxRecord{
			Session:   spec.Session,
			Rig:       spec.Rig,
			Polecat:   spec.Polecat,
			Workspace: workspaceID,
			Gateway:   b.profile.Gateway,
			Profile:   b.profile.Name,
			Image:     b.profile.Image,
			CreatedAt: time.Now().UTC(),
			Branch:    spec.Branch,
			WorkDir:   workDir,
			WorkBead:  spec.WorkBeadID,
			TaskAt:    spec.TaskAt,
		})
	})
}

// sandboxUnschedulableError is the placement failure awaitReady returns when the
// scheduler has held the sandbox's pod Unschedulable past unschedulableGiveUp.
// Prepare's rollback then deletes the pod and releases its seat, and the error
// reaches the sling that started the session, which rolls its hook back.
type sandboxUnschedulableError struct {
	Sandbox, Message string
	Waited           time.Duration
}

func (e *sandboxUnschedulableError) Error() string {
	return fmt.Sprintf("sandbox %s unschedulable for %s, giving up its placement: %s", e.Sandbox, e.Waited.Round(time.Second), e.Message)
}

func (e *sandboxUnschedulableError) Is(target error) bool { return target == ErrSandboxUnplaceable }

// awaitReady polls the sandbox until its Ready condition is True. The pause
// between polls goes through b.wait, so a test records it instead of sleeping.
// A pod the scheduler has held Unschedulable for unschedulableGiveUp ends the
// wait early with a sandboxUnschedulableError; a pod that is scheduled but not
// yet Ready keeps the readyPolls bound. It returns the Ready condition's reason
// and message from the last poll that was not Ready, as readyCondition words
// them: empty when the first poll was Ready, so only a wait that polled again
// carries one.
func (b *openshellBackend) awaitReady(ctx context.Context, name string) (string, error) {
	var unsched unschedulableWait
	var cond string
	for polls := 1; ; polls++ {
		st, err := b.cli.Get(ctx, name)
		if err != nil {
			return cond, fmt.Errorf("waiting for sandbox %s: %w", name, err)
		}
		if st.Ready {
			return cond, nil
		}
		cond = readyCondition(st)
		if waited, stuck := b.unschedulableFor(name, st, &unsched); stuck {
			return cond, &sandboxUnschedulableError{Sandbox: name, Message: st.UnschedulableMsg, Waited: waited}
		}
		if polls == readyPolls {
			if !st.ReadyKnown {
				return cond, fmt.Errorf("sandbox %s reported no Ready condition after %d polls (phase %q)%s", name, readyPolls, st.Phase, withCondition(cond))
			}
			return cond, fmt.Errorf("sandbox %s not Ready after %d polls (phase %q)%s", name, readyPolls, st.Phase, withCondition(cond))
		}
		if err := b.wait(ctx, readyInterval); err != nil {
			return cond, err
		}
	}
}

// readyCondition is the Ready condition's reason and message as one phrase for
// the wait's errors and the sling trace, "" when the gateway gave neither.
func readyCondition(st sandbox.Status) string {
	switch {
	case st.ReadyReason != "" && st.ReadyMessage != "":
		return st.ReadyReason + ": " + st.ReadyMessage
	case st.ReadyReason != "":
		return st.ReadyReason
	default:
		return st.ReadyMessage
	}
}

// withCondition appends a readyCondition phrase to an error, and adds nothing
// when there is none, so an error with no condition keeps its text.
func withCondition(cond string) string {
	if cond == "" {
		return ""
	}
	return ", Ready condition: " + cond
}

// unschedulableWait is what one readiness wait carries from poll to poll.
type unschedulableWait struct {
	since  time.Time // this host's clock at the first poll that saw the pod Unschedulable
	warned bool      // the unreadable-time warning has been logged
}

// unschedulableFor reports how long the pod behind st has been Unschedulable and
// whether that has reached unschedulableGiveUp. The clock starts at the first
// poll that reads the pod Unschedulable with a readable transition time, and it
// is read on this host's clock, so the gateway's timestamp never sets the start:
// clock skew between the two cannot shorten the bound. A pod that is not
// Unschedulable restarts the clock. One whose transition time cannot be read
// keeps the readiness bound and is warned about once per wait, so an unreadable
// condition never shortens the wait.
func (b *openshellBackend) unschedulableFor(name string, st sandbox.Status, w *unschedulableWait) (time.Duration, bool) {
	if !st.Unschedulable {
		w.since = time.Time{}
		return 0, false
	}
	if st.UnschedulableSince.IsZero() {
		if !w.warned {
			w.warned = true
			b.warn("sandbox %s: its PodScheduled condition is Unschedulable with no readable transition time; keeping the readiness wait", name)
		}
		return 0, false
	}
	now := b.clock()
	if w.since.IsZero() {
		w.since = now
	}
	waited := now.Sub(w.since)
	if waited < unschedulableGiveUp {
		return waited, false
	}
	b.warn("sandbox %s: PodScheduled has read Unschedulable since %s on the gateway; giving up its placement after %s", name, st.UnschedulableSince.Format(time.RFC3339), waited.Round(time.Second))
	return waited, true
}

// run executes argv inside the sandbox and discards its output.
func (b *openshellBackend) run(ctx context.Context, name string, argv ...string) error {
	_, _, err := b.cli.Exec(ctx, name, nil, argv, nil)
	return err
}

// checkSandboxGT refuses a sandbox whose own gt is not the installed gt's
// commit. Prepare's label check reads the host docker's image for the
// profile's reference; the gateway can run a different image for that
// reference, so the gt inside the sandbox is what this check trusts
// (gt-zdilt). A refusal here rolls the sandbox back like any failed populate.
func (b *openshellBackend) checkSandboxGT(ctx context.Context, name string) error {
	out, _, err := b.cli.Exec(ctx, name, nil, sandboxVersionArgv, nil)
	if err != nil {
		return fmt.Errorf("reading the gt version in sandbox %s: %w", name, err)
	}
	return checkImageGT(b.profile.Image, sandboxVersionSource, parseGTVersionCommit(string(out)), b.installedGT(), b.imageDiff)
}

// rollback deletes the sandbox after a failed populate and removes its record,
// which populate may have written before it failed. The sandbox being gone, the
// seat's tracker token ends with it; the seat comes from the spec, because the
// record is the last thing populate writes and a failed populate often has not
// written one. The cleanup runs on its own context, so a canceled spawn still
// cleans up (gt-p85pw.86). The claim goes with the sandbox when the delete
// succeeded; when the delete failed the sandbox may still be there, so the claim
// file that names it is only unlocked. A nil claim is one this spawn holds no
// lock on. The claim is released after the seat's token is revoked, so no other
// writer takes the name while the token is live (gt-5j8bcy).
func (b *openshellBackend) rollback(spec SpawnSpec, cause error, trace *SandboxTrace, claim *sandboxClaim) error {
	var deleteErr error
	err := trace.Phase("teardown", func() error {
		// A sandbox that a failed populate never finished creating is already
		// gone, which is the state the rollback is after, so not-found is
		// success here as it is in Delete.
		deleteErr = b.deleteSandbox(spec.Session)
		// The record goes with the sandbox, but a failure to remove it is not a
		// failed rollback: the sandbox is already deleted, a record that
		// survives is removed by the patrol scan, and a seat-end line that
		// cannot be written is metering lost. Both are warned like a failed
		// token revoke, never reported as the rollback failing (gt-pe98l).
		if removeErr := RemoveSandboxRecord(b.townRoot, spec.Session); removeErr != nil {
			b.warn("sandbox %s: removing its record while rolling back: %v", spec.Session, removeErr)
		}
		return deleteErr
	})
	if deleteErr == nil {
		b.revokeSeat(SandboxRecord{Session: spec.Session, Rig: spec.Rig, Polecat: spec.Polecat})
	}
	var claimErr error
	if claim != nil {
		if deleteErr == nil {
			claimErr = claim.Remove()
		} else {
			claimErr = claim.Unlock()
		}
	}
	if rollbackErr := errors.Join(err, claimErr); rollbackErr != nil {
		return fmt.Errorf("%w (rolling back sandbox %s: %v)", cause, spec.Session, rollbackErr)
	}
	return cause
}

// refuseUnclaimed tears down the sandbox this spawn created when its claim was
// refused before the lock was taken, so another writer may own the seat name.
// Only the sandbox on this spawn's own gateway is deleted: no record is removed,
// no seat token is revoked, and the claim and lock files are left to the writer
// that holds them (om 379aab005f7e).
//
// The delete stays. This spawn's create returned success on this gateway
// immediately before, and a gateway holds one sandbox per name, so the sandbox
// there is this spawn's: another holder on this gateway could only have one if
// ours had been removed in that instant. Left alone it would have neither claim
// nor record and would block the name. Returns cause, naming a failed delete
// beside it; a nil trace times nothing.
func (b *openshellBackend) refuseUnclaimed(spec SpawnSpec, cause error, trace *SandboxTrace) error {
	deleteErr := trace.Phase("teardown", func() error { return b.deleteSandbox(spec.Session) })
	if deleteErr != nil {
		return fmt.Errorf("%w (tearing down unclaimed sandbox %s: %v)", cause, spec.Session, deleteErr)
	}
	return cause
}

// forgejoPolecatProvider is what a per-seat profile replaces in the create
// request; forgejoSeatProviderPrefix begins the seat's own forgejo-seat-<polecat> (gt-9x9wv8).
const (
	forgejoPolecatProvider    = "forgejo-polecat"
	forgejoSeatProviderPrefix = "forgejo-seat-"
)

// createProviders is the create request's provider list: with ForgejoPerSeat
// on, forgejo-polecat becomes this seat's forgejo-seat-<polecat>, in place and
// without touching the profile's slice; otherwise it is the profile's list
// (gt-9x9wv8).
func (b *openshellBackend) createProviders(polecat string) []string {
	if !b.profile.ForgejoPerSeat {
		return b.profile.Providers
	}
	seat := forgejoSeatProviderPrefix + strings.ToLower(polecat)
	providers := make([]string, 0, len(b.profile.Providers))
	for _, p := range b.profile.Providers {
		if p == forgejoPolecatProvider {
			p = seat
		}
		providers = append(providers, p)
	}
	return providers
}

// createSpec is the `sandbox create` for spec: the profile's image, policy,
// providers and sizing, the identity labels, the env contract, and the
// main process that keeps the tmux server alive.
func (b *openshellBackend) createSpec(spec SpawnSpec, tracker sandboxTracker) (sandbox.CreateSpec, error) {
	root, err := b.policyRoot(spec.TownRoot)
	if err != nil {
		return sandbox.CreateSpec{}, fmt.Errorf("sandbox %s: locating the policy %q: %w", spec.Session, b.profile.Policy, err)
	}
	policy, err := confinedPath(root, b.profile.Policy)
	if err != nil {
		return sandbox.CreateSpec{}, err
	}
	if _, err := os.Stat(policy); err != nil {
		return sandbox.CreateSpec{}, fmt.Errorf("sandbox %s: the policy is missing from the gt source checkout %s: %w", spec.Session, root, err)
	}
	cs := sandbox.CreateSpec{
		Name:       spec.Session,
		Image:      b.profile.Image,
		PolicyPath: policy,
		Providers:  b.createProviders(spec.Polecat),
		CPU:        b.profile.CPU,
		Memory:     b.profile.Memory,
		Labels:     map[string]string{"rig": spec.Rig, "polecat": spec.Polecat},
		Env:        b.contract(spec, tracker),
		Command:    sandboxMainArgs(spec, b.endedHold()),
		NoKeep:     true,
	}
	if b.usesDockerVolumes() {
		cfg, err := cacheDriverConfig(b.profile.CacheVolume, spec.Rig)
		if err != nil {
			return cs, err
		}
		cs.DriverConfigJSON = cfg
	}
	if b.profile.Driver == DriverKubernetes {
		cfg, err := kubernetesDriverConfig(b.profile)
		if err != nil {
			return cs, err
		}
		cs.DriverConfigJSON = cfg
	}
	return cs, nil
}

// endedHold is how long the sandbox stays up after the agent's session ends:
// the profile's EndedHoldSeconds, or the config default when the profile leaves
// it zero. A zero is never a valid hold (config refuses one below three patrol
// intervals), so it can only mean the profile was not converted from settings.
func (b *openshellBackend) endedHold() int {
	if b.profile.EndedHoldSeconds > 0 {
		return b.profile.EndedHoldSeconds
	}
	return config.DefaultSandboxEndedHoldSeconds
}

// usesDockerVolumes reports whether this seat mounts a docker cache volume:
// the profile names one and its gateway runs the docker driver. An unknown
// driver gets no volume work: Validate refuses it, and a docker call against
// a gateway we cannot name is the wrong default.
func (b *openshellBackend) usesDockerVolumes() bool {
	if b.profile.CacheVolume == "" {
		return false
	}
	switch b.profile.Driver {
	case "", DriverDocker:
		return true
	default:
		return false
	}
}

// contract is the environment the sandbox carries for the gt and bd it runs:
// the in-sandbox town root, the identity of this polecat, and, for a rig the
// town routes to the tracker, that tracker's endpoint. The sandbox's Dolt
// endpoint is not here: the town skeleton's .beads/metadata.json carries it. A
// kubernetes profile that names the shared cache claim also points Go's two
// caches into it. A Dolt rig's contract is otherwise unchanged.
func (b *openshellBackend) contract(spec SpawnSpec, tracker sandboxTracker) map[string]string {
	identity := spec.Rig + "/polecats/" + spec.Polecat
	env := map[string]string{
		"GT_TOWN_ROOT":       sandboxTownRoot,
		"GT_ROOT":            sandboxTownRoot,
		"GT_RIG":             spec.Rig,
		"GT_POLECAT":         spec.Polecat,
		"GT_ROLE":            identity,
		"BD_ACTOR":           identity,
		"GT_SESSION_BACKEND": BackendOpenShell,
		// The sandbox's tmux server is on SandboxTmuxSocket. Without this a gt run
		// in the sandbox derives its socket from the town path (/sandbox/gt), asks
		// a server that is not there, and its tmux reads (the Stop hook's pane
		// scan, among others) fail.
		"GT_TMUX_SOCKET":      SandboxTmuxSocket,
		"DO_NOT_TRACK":        "1",
		"DISABLE_AUTOUPDATER": "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	}
	if b.profile.Driver == DriverKubernetes && b.profile.KubernetesCacheClaim != "" {
		// The same claim the driver config mounts at sandboxCacheDir. Go's
		// caches go in the two directories the seed Job writes, so a sandbox
		// compiles against the entries the seed put there (gt-nposw). Without
		// the claim there is nothing to point at, and Go keeps the image's
		// defaults.
		env["GOCACHE"] = path.Join(sandboxCacheDir, cachevol.SeedBuildCacheDir)
		env["GOMODCACHE"] = path.Join(sandboxCacheDir, cachevol.SeedModuleCacheDir)
		// The seeded gt.local modules have no public checksum record. Without
		// this Go asks sum.golang.org for a version go.sum does not yet pin and
		// gets a 404. go.sum still pins every module by hash.
		env["GONOSUMDB"] = "gt.local"
	}
	if tracker.on() {
		// The token itself is a file the runtime archive stages, never a value
		// here: the whole contract reaches the gateway's process environment.
		env["TRACKER_URL"] = tracker.URL
		env["TRACKER_ALLOW_HTTP_HOST"] = tracker.AllowHTTPHost
		env["TRACKER_TOKEN_FILE"] = SandboxTrackerTokenFile
	}
	return env
}

// agentEnv is the environment override the agent's startup command gets
// inside the sandbox: the host's spawn env with the sandbox contract laid
// over it and the host-only keys dropped.
func (b *openshellBackend) agentEnv(spec SpawnSpec, workDir string, tracker sandboxTracker) map[string]string {
	env := maps.Clone(spec.Env)
	if env == nil {
		env = map[string]string{}
	}
	for _, k := range sandboxDroppedEnv {
		env[k] = ""
	}
	maps.Copy(env, b.contract(spec, tracker))
	env["GT_POLECAT_PATH"] = workDir
	return env
}

// ForgejoHost is the host a sandbox reaches Forgejo at; the session start
// derives the sandbox clone URL from it. A profile that names no forgejo_host
// falls back to the control-plane host, so existing configs clone from where
// they always did.
func (b *openshellBackend) ForgejoHost() string {
	if b.profile.ForgejoHost != "" {
		return b.profile.ForgejoHost
	}
	return b.controlPlaneHost()
}

func (b *openshellBackend) controlPlaneHost() string {
	if b.profile.ControlPlaneHost != "" {
		return b.profile.ControlPlaneHost
	}
	return defaultControlPlaneHost
}

// SandboxTrackerTokenFile is the path a tracker-routed sandbox reads its seat
// token from, the value TRACKER_TOKEN_FILE carries (gt-874y8).
const SandboxTrackerTokenFile = sandboxHome + "/" + runtimeTrackerToken

// sandboxTracker is the tracker a sandbox's rig is routed to, as the sandbox
// reaches it: the town tracker's port on the control-plane host, that host as
// the one host plain http may carry a seat token to, and the seat's token,
// which the runtime archive stages as its file. The zero value is a Dolt rig:
// the contract names no tracker and the archive stages no token file.
type sandboxTracker struct {
	URL           string
	AllowHTTPHost string
	token         []byte
}

// on reports whether this seat is on the tracker.
func (t sandboxTracker) on() bool { return t.URL != "" }

// trackerFor resolves the tracker a sandbox's rig is routed to and makes sure
// the seat has a token to stage. A rig the route table does not name, or names
// with the Dolt backend, gets the zero value and its contract is unchanged.
//
// It runs before anything is pushed or created, so an unreadable route table,
// an unresolvable endpoint or an issuer failure leaves no sandbox behind. The
// token travels as the archive's file and nowhere else: no environment value,
// no settings file and no error carries it.
func (b *openshellBackend) trackerFor(ctx context.Context, spec SpawnSpec) (sandboxTracker, error) {
	on, err := b.rigOnTracker(spec.TownRoot, spec.Rig)
	if err != nil || !on {
		return sandboxTracker{}, err
	}
	endpoint, err := config.ResolveTrackerEndpoint(spec.TownRoot)
	if err != nil {
		return sandboxTracker{}, fmt.Errorf("resolving the tracker endpoint: %w", err)
	}
	if b.seatToken == nil {
		return sandboxTracker{}, errors.New("the seat's tracker token: no issuer is installed")
	}
	path, err := b.seatToken(ctx, intent.Seat{Rig: spec.Rig, Role: "polecats", Name: spec.Polecat})
	if err != nil {
		// seattoken names the seat and never the token; the wrap adds that this
		// is the file the sandbox would have carried.
		return sandboxTracker{}, fmt.Errorf("the seat's tracker token: %w", err)
	}
	token, err := os.ReadFile(path)
	if err != nil {
		return sandboxTracker{}, fmt.Errorf("the seat's tracker token: %w", err)
	}
	// A token file can end in a newline (seattoken writes one); the sandbox
	// stages the token itself, so a reader that takes the file's bytes as its
	// bearer value gets the token and not the newline after it (gt-psyvw).
	token = bytes.TrimSpace(token)
	if len(token) == 0 {
		return sandboxTracker{}, fmt.Errorf("the seat's tracker token: %s holds no token", path)
	}
	host := b.controlPlaneHost()
	return sandboxTracker{
		URL:           config.TrackerEndpoint{Host: host, Port: endpoint.Port}.URL(),
		AllowHTTPHost: host,
		token:         token,
	}, nil
}

// rigOnTracker reports whether the town's route table puts rig on the tracker.
// A rig the table does not name is on Dolt, as internal/beads/backend opens it.
// A table that cannot be read, or a route naming a backend that is neither, is
// an error: a tracker rig must never get a Dolt contract because its route
// could not be read.
func (b *openshellBackend) rigOnTracker(townRoot, rig string) (bool, error) {
	routes, err := beads.LoadRoutes(filepath.Join(townRoot, ".beads"))
	if err != nil {
		return false, fmt.Errorf("reading the town routes: %w", err)
	}
	for _, r := range routes {
		// A route's path is the rig's store under the town root, <rig>/..., the
		// same first segment beads.GetPrefixForRig matches the rig name on.
		if first, _, _ := strings.Cut(r.Path, "/"); first != rig {
			continue
		}
		switch name := r.BackendName(); name {
		case beads.BackendDolt:
			return false, nil
		case beads.BackendTracker:
			return true, nil
		default:
			return false, fmt.Errorf("route %s for rig %s names the backend %q, which is neither %q nor %q", r.Prefix, rig, name, beads.BackendDolt, beads.BackendTracker)
		}
	}
	return false, nil
}

// stageDir makes a scratch directory for the archives this Prepare uploads.
// It lives under the town's .runtime so nothing leaves the town tree. The
// skeleton carries config, so the directory is private whatever the stdlib
// default is: it is chmodded to 0700 explicitly.
func (b *openshellBackend) stageDir() (string, error) {
	dir := filepath.Join(b.townRoot, ".runtime")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// A killed Prepare leaves its scratch directory behind; drop the ones
	// older than a day, which no live Prepare can be. Best effort: a list or
	// remove failure must not stop this Prepare.
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "openshell-prepare-") {
				continue
			}
			info, err := e.Info()
			if err != nil || time.Since(info.ModTime()) <= 24*time.Hour {
				continue
			}
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	stage, err := os.MkdirTemp(dir, "openshell-prepare-")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(stage, 0o700); err != nil {
		os.RemoveAll(stage)
		return "", err
	}
	return stage, nil
}

// confinedPath joins rel onto dir. rel must be a relative path that stays
// inside dir: an absolute path or one that climbs out with .. is refused.
func confinedPath(dir, rel string) (string, error) {
	clean := filepath.Clean(rel)
	if rel == "" || filepath.IsAbs(rel) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("policy path %q must be relative to the gt source checkout and stay inside it", rel)
	}
	return filepath.Join(dir, clean), nil
}

// CheckPolicyFiles refuses a gt source checkout that lacks a sandbox profile's
// policy file. Each profile's policy resolves under checkout the way createSpec
// resolves it, and a missing or unreadable file is named by its profile and
// path. Profiles are checked in name order, so the first refusal is stable. A
// town with no profiles has no policy to check.
func CheckPolicyFiles(checkout string, profiles map[string]config.SandboxProfile) error {
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		policy, err := confinedPath(checkout, profiles[name].Policy)
		if err != nil {
			return fmt.Errorf("sandbox profile %s: %w", name, err)
		}
		if _, err := os.Stat(policy); err != nil {
			return fmt.Errorf("sandbox profile %s: the policy %s is missing from the gt source checkout %s: %w", name, policy, checkout, err)
		}
	}
	return nil
}

// sandboxRel is the host worktree's path under the town root. The sandbox
// keeps the town's layout under /sandbox/gt, so the same relative path is the
// in-sandbox one.
func sandboxRel(spec SpawnSpec) (string, error) {
	rel, err := filepath.Rel(spec.TownRoot, spec.HostWorkDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("sandbox %s: worktree %s is outside town %s", spec.Session, spec.HostWorkDir, spec.TownRoot)
	}
	rel = filepath.ToSlash(rel)
	if !strings.Contains(rel, "/") {
		return "", fmt.Errorf("sandbox %s: worktree %s is not inside a rig", spec.Session, spec.HostWorkDir)
	}
	return rel, nil
}

// redirectTarget is the rig's shared beads, relative to the worktree. For
// gastown/polecats/<name>/gastown it is ../../../mayor/rig/.beads, the same
// string the host worktree's .beads/redirect carries.
func redirectTarget(rel string) string {
	return strings.Repeat("../", strings.Count(rel, "/")) + constants.RigLegacyBeadsRelPath()
}

// cacheVolumeName is the rig's cache volume. {rig} in the profile's name
// expands to the rig.
func cacheVolumeName(volume, rig string) string {
	return strings.ReplaceAll(volume, "{rig}", rig)
}

// cacheVolumePattern is the names docker accepts for a volume. The first
// character is never "-", so a name cannot read as a docker flag.
var cacheVolumePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ensureCacheVolume creates volume when docker does not have it, labeled the
// way the gateway attaches it. An existing volume is left alone. Only docker's
// "no such volume" answer to the inspect means the volume is absent; any other
// inspect failure, such as a daemon that is down, is ErrCacheVolume with no
// create attempted. A name docker would not accept, or a nil run, is a plain
// error: retrying the work cannot fix either. A volume that cannot be made is
// ErrCacheVolume.
func ensureCacheVolume(ctx context.Context, run dockerRun, volume string) error {
	if run == nil {
		return errors.New("sandbox cache volume: no docker runner configured")
	}
	if !cacheVolumePattern.MatchString(volume) {
		return fmt.Errorf("sandbox cache volume name %q is not a valid docker volume name", volume)
	}
	_, stderr, err := run(ctx, "volume", "inspect", volume)
	if err == nil {
		return nil
	}
	if !strings.Contains(strings.ToLower(string(stderr)), "no such volume") {
		return fmt.Errorf("%w: docker volume inspect %s: %v: %s", ErrCacheVolume, volume, err, strings.TrimSpace(string(stderr)))
	}
	_, stderr, err = run(ctx, "volume", "create",
		"--label", "openshell.ai/sandbox-attachable=true",
		"--label", "openshell.ai/sandbox-attachable-workspace=default",
		volume)
	if err != nil {
		return fmt.Errorf("%w: docker volume create %s: %v: %s", ErrCacheVolume, volume, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// kubernetesDriverConfigJSON is the create call's driver config document: the
// kubernetes driver's config under its driver name. These types are the shape's
// one definition, so a field the gateway reads is renamed here or not at all;
// the gateway's names match crates/openshell-driver-kubernetes/src/driver.rs.
type kubernetesDriverConfigJSON struct {
	Kubernetes kubernetesPodDriverConfig `json:"kubernetes"`
}

// kubernetesPodDriverConfig is placement under pod, and the agent container's
// sizing under containers.agent.resources and its mounts under
// containers.agent.volume_mounts.
type kubernetesPodDriverConfig struct {
	// Containers precedes Pod and Volumes follows them so the marshaled keys stay
	// alphabetical, the order the golden tests pin.
	Containers *kubernetesContainers `json:"containers,omitempty"`
	Pod        *kubernetesPod        `json:"pod,omitempty"`
	Volumes    []kubernetesVolume    `json:"volumes,omitempty"`
}

// kubernetesVolume is one volume of the sandbox pod: the shared claim the agent
// mounts as its cache (gt-zl804).
type kubernetesVolume struct {
	Name                  string                `json:"name"`
	PersistentVolumeClaim kubernetesClaimSource `json:"persistent_volume_claim"`
}

// kubernetesClaimSource names the PersistentVolumeClaim a volume uses.
type kubernetesClaimSource struct {
	ClaimName string `json:"claim_name"`
	ReadOnly  bool   `json:"read_only"`
}

// kubernetesCacheVolumeName is the fixed name of the cache volume in the pod.
const kubernetesCacheVolumeName = "gt-cache"

// kubernetesVolumeMount mounts one of the pod's volumes into a container.
type kubernetesVolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
	ReadOnly  bool   `json:"read_only"`
}

// kubernetesContainers sizes the agent container by name; agent is the only
// container gt configures.
type kubernetesContainers struct {
	Agent kubernetesContainer `json:"agent"`
}

type kubernetesContainer struct {
	Resources    *kubernetesResources    `json:"resources,omitempty"`
	VolumeMounts []kubernetesVolumeMount `json:"volume_mounts,omitempty"`
}

// kubernetesResources carries the container's limits and requests, limits first
// for the same alphabetical order.
type kubernetesResources struct {
	Limits   *config.SandboxResources `json:"limits,omitempty"`
	Requests *config.SandboxResources `json:"requests,omitempty"`
}

// kubernetesPod places the sandbox pod.
type kubernetesPod struct {
	NodeSelector      map[string]string          `json:"node_selector,omitempty"`
	PriorityClassName string                     `json:"priority_class_name,omitempty"`
	RuntimeClassName  string                     `json:"runtime_class_name,omitempty"`
	Tolerations       []config.SandboxToleration `json:"tolerations,omitempty"`
}

// kubernetesDriverConfig is the driver config that places the sandbox pod and
// sizes its agent container. A profile that sets none of the fields returns "":
// the gateway's pod defaults stand, and an empty object is not sent.
func kubernetesDriverConfig(p Profile) (string, error) {
	var cfg kubernetesDriverConfigJSON
	if len(p.NodeSelector) > 0 || len(p.Tolerations) > 0 || p.PriorityClass != "" || p.RuntimeClass != "" {
		cfg.Kubernetes.Pod = &kubernetesPod{
			NodeSelector:      p.NodeSelector,
			PriorityClassName: p.PriorityClass,
			RuntimeClassName:  p.RuntimeClass,
			Tolerations:       p.Tolerations,
		}
	}
	var resources kubernetesResources
	if p.Requests != nil && *p.Requests != (config.SandboxResources{}) {
		resources.Requests = p.Requests
	}
	if p.Limits != nil && *p.Limits != (config.SandboxResources{}) {
		resources.Limits = p.Limits
	}
	agent := kubernetesContainer{}
	if resources != (kubernetesResources{}) {
		agent.Resources = &resources
	}
	if p.KubernetesCacheClaim != "" {
		cfg.Kubernetes.Volumes = []kubernetesVolume{{
			Name:                  kubernetesCacheVolumeName,
			PersistentVolumeClaim: kubernetesClaimSource{ClaimName: p.KubernetesCacheClaim},
		}}
		// The claim is mounted outside /sandbox: a mount under /sandbox replaces
		// the sandbox's workspace PVC, and the gateway refuses the workspace
		// volume the driver config used to name (gt-kih5p).
		agent.VolumeMounts = []kubernetesVolumeMount{{Name: kubernetesCacheVolumeName, MountPath: sandboxCacheDir}}
	}
	if agent.Resources != nil || agent.VolumeMounts != nil {
		cfg.Kubernetes.Containers = &kubernetesContainers{Agent: agent}
	}
	if cfg.Kubernetes.Pod == nil && cfg.Kubernetes.Containers == nil && cfg.Kubernetes.Volumes == nil {
		return "", nil
	}
	cfgJSON, err := json.Marshal(cfg)
	return string(cfgJSON), err
}

// cacheDriverConfig is the driver config that mounts the cache volume at
// /sandbox/.cache. {rig} in the volume name expands to the rig.
func cacheDriverConfig(volume, rig string) (string, error) {
	mount := map[string]any{
		"type":      "volume",
		"source":    cacheVolumeName(volume, rig),
		"target":    dockerCacheDir,
		"read_only": false,
	}
	cfg, err := json.Marshal(map[string]any{"docker": map[string]any{"mounts": []any{mount}}})
	return string(cfg), err
}

// buildWorkspaceArchive packs the runtime files gt writes into the host
// worktree that the agent in the sandbox reads: CLAUDE.md and the slash
// commands under .claude/commands. Nothing else in the worktree is sent. It
// returns nil when there is nothing to send.
func buildWorkspaceArchive(worktree string) ([]byte, error) {
	rels := []string{"CLAUDE.md"}
	cmds, err := os.ReadDir(filepath.Join(worktree, ".claude", "commands"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range cmds {
		if e.Type().IsRegular() {
			rels = append(rels, path.Join(".claude", "commands", e.Name()))
		}
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	n := 0
	for _, rel := range rels {
		data, err := os.ReadFile(filepath.Join(worktree, filepath.FromSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := tw.WriteHeader(&tar.Header{Name: rel, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
		n++
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// hostGitEmail is the host's global git identity email, "" when unset or
// unreadable. git runs with only HOME and PATH, so neither a repository's nor an
// ambient GIT_* setting decides the answer.
func hostGitEmail() string {
	return gitEmailFrom(func(name string, args ...string) ([]byte, error) {
		cmd := exec.Command(name, args...) //nolint:gosec // G204: fixed command
		cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
		return cmd.Output()
	})
}

// gitEmailFrom asks run for `git config --global user.email` and returns the
// trimmed answer, "" when git fails.
func gitEmailFrom(run func(name string, args ...string) ([]byte, error)) string {
	out, err := run("git", "config", "--global", "user.email")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// promptRenderer is the renderer the sandbox's system prompt is rendered with: the backend's own, or
// the installed one.
func (b *openshellBackend) promptRenderer() config.SystemPromptRender {
	if b.renderPrompt != nil {
		return b.renderPrompt
	}
	return config.SystemPromptRenderer
}

// SeatPeakExec is the sandbox exec seam a seat's end read runs through: the
// method set of *sandbox.CLI's Exec. It is an interface so the recorder linked
// in from internal/resourcesampler names no concrete type of this package.
type SeatPeakExec interface {
	Exec(ctx context.Context, name string, env map[string]string, argv []string, stdin []byte) (stdout, stderr []byte, err error)
}

// SeatPeakRecorder records a seat's peak row as its end comes: it reads the
// seat's cgroup peak files through the exec seam, builds the row and appends it
// to the town's bead-peaks.jsonl. internal/resourcesampler sets it from its
// init, because that package reads the sandbox registry through this one and so
// cannot be called back from here. Nil means no recorder is linked, and a
// seat's end that completes warns that its peak row is not written.
var SeatPeakRecorder func(ctx context.Context, townRoot string, exec SeatPeakExec, rec SandboxRecord, endedAt time.Time) error

// seatPeakTimeout bounds a seat's end read of its cgroup peak files, and so how
// long the end waits for the row before the delete. The read prints three small
// files, so one that takes longer is a wedged gateway call, and the row is best
// effort: the end waits half a second for it, not the two seconds that held
// every end whose read hung (gt-wi50nw, gt-b3yb24).
const seatPeakTimeout = 500 * time.Millisecond

// recordSeatPeak runs the recorder over a seat that is ending, before the
// gateway deletes the sandbox the read addresses, under the seatPeakBound the
// recorder's exec is bounded by. It is best effort by design: a read that fails
// or outlasts the bound, and a row the recorder refuses or cannot append, write
// no row; the seat's end completes either way (gt-wi50nw).
//
// It returns why the seat's peak row is not written, "" when a row may have
// been written or there was none to lose, and warns nothing itself: a delete
// that fails keeps the record and its sandbox, so the next attempt reads the
// peak again, and only an end that completes has lost the row for good
// (gt-b3yb24).
func (b *openshellBackend) recordSeatPeak(rec SandboxRecord) string {
	recorder := b.seatPeak
	if recorder == nil {
		recorder = SeatPeakRecorder
	}
	if recorder == nil {
		return "no seat peak recorder is linked, so its seat's peak row is not written"
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.seatPeakBound())
	defer cancel()
	err := recorder(ctx, b.townRoot, b.cli, rec, b.clock())
	switch {
	case err == nil:
		return ""
	case isSandboxNotFound(err):
		// A sandbox that is already gone has no peak files to read, as it has
		// no transcripts to copy: there is no row to lose.
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("its seat's peak row is not written: the read did not answer within %s", b.seatPeakBound())
	default:
		return fmt.Sprintf("its seat's peak row is not written: %v", err)
	}
}

// seatPeakBound is how long a seat's end read may take: the test's when one is
// set, else seatPeakTimeout.
func (b *openshellBackend) seatPeakBound() time.Duration {
	if b.seatPeakTimeout > 0 {
		return b.seatPeakTimeout
	}
	return seatPeakTimeout
}
