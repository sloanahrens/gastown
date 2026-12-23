package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/diskmaint/registry"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
)

const (
	// devTagRunningCommit is the full commit the running gt was built from; its
	// first polecatDevTagSourceLen characters are the tag the images workflow
	// pushes the source image under.
	devTagRunningCommit = "0123456789abcdef0123456789abcdef01234567"
	// devTagOldCommit is the commit the dev tag carried before the roll.
	devTagOldCommit = "ffffffffffffffffffffffffffffffffffffffff"
	// devTagOtherCommit is a commit no test expects dev or the source to carry.
	devTagOtherCommit = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

// devTagRevision is the source tag the images workflow gives the running
// commit's source image: the commit's first 12 characters, written out so the
// tests fail if the step slices the commit to any other length.
const devTagRevision = "0123456789ab"

// devTagViewer is the viewer's login the source is read with in these tests.
var devTagViewer = registry.Credential{User: "viewer", Token: "devtag-viewer-token"}

// devTagRegistry is an in-memory registry for the polecat image repository. It
// holds each tag's manifest bytes and each blob, serves them the way the
// registry API does, and records every request the step makes.
type devTagRegistry struct {
	mu     sync.Mutex
	repo   string // the repository the fake serves
	tags   map[string][]byte
	blobs  map[string][]byte
	gets   []string
	puts   []string
	status int // when non-zero, every PUT answers it and stores nothing
	// onPut, when set, decides the bytes a PUT stores under its tag.
	onPut func(tag string, body []byte) []byte
	// uploads counts the blob uploads the fake completed.
	uploads int
	// uploadStatus, when set, is the status every blob upload answers, and nothing
	// is stored.
	uploadStatus int
	// want, when set, is the login every request must carry; any other request
	// answers 401 and is not served.
	want *registry.Credential
	// anonymousOnly, when set, refuses every request that carries a credential and
	// serves the rest: a registry that accepts anonymous uploads and is asked
	// without a login.
	anonymousOnly bool
}

// devTagAuthorized reports whether req carries the login want names.
func devTagAuthorized(req *http.Request, want registry.Credential) bool {
	user, token, ok := req.BasicAuth()
	return ok && user == want.User && token == want.Token
}

// devTagHost is the registry's host:port, the form image_registry carries. The
// fake answers in process, so nothing listens on it.
const devTagHost = "registry.test:5001"

// newDevTagRegistry returns an empty fake registry for the polecat image.
func newDevTagRegistry() *devTagRegistry {
	return newDevTagRegistryAt(imagevalues.PolecatImage)
}

// newDevTagRegistryAt returns an empty fake registry that serves repo.
func newDevTagRegistryAt(repo string) *devTagRegistry {
	return &devTagRegistry{repo: repo, tags: map[string][]byte{}, blobs: map[string][]byte{}}
}

// hasBlob reports whether the fake holds the blob digest.
func (r *devTagRegistry) hasBlob(digest string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.blobs[digest]
	return ok
}

// devTagTransport serves requests from handler in process: no listener, no
// network.
type devTagTransport http.HandlerFunc

// RoundTrip answers r with the handler's response.
func (h devTagTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	http.HandlerFunc(h).ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

// addImage stores an image labeled with commit under tag, with its config blob,
// and returns the manifest bytes it stored.
func (r *devTagRegistry) addImage(tag, commit string) []byte {
	manifest, config := devTagImageBytes(commit)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.blobs[devTagDigest(config)] = config
	r.tags[tag] = manifest
	return append([]byte(nil), manifest...)
}

// tagBytes is the manifest bytes a tag holds.
func (r *devTagRegistry) tagBytes(tag string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.tags[tag]...)
}

// requests returns the GETs and PUTs the registry answered, in order.
func (r *devTagRegistry) requests() (gets, puts []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.gets...), append([]string(nil), r.puts...)
}

// serve answers the manifest and blob reads and the manifest PUTs the step uses.
func (r *devTagRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.want != nil && !devTagAuthorized(req, *r.want) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.anonymousOnly && req.Header.Get("Authorization") != "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	prefix := "/v2/" + r.repo + "/"
	path, ok := strings.CutPrefix(req.URL.Path, prefix)
	if !ok {
		http.NotFound(w, req)
		return
	}
	switch {
	case req.Method == http.MethodHead && strings.HasPrefix(path, "blobs/"):
		if _, found := r.blobs[strings.TrimPrefix(path, "blobs/")]; !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	case req.Method == http.MethodPost && path == "blobs/uploads/":
		// The fake never mounts: every upload opens a session the bytes go to.
		w.Header().Set("Location", prefix+"blobs/uploads/session")
		w.WriteHeader(http.StatusAccepted)
	case req.Method == http.MethodPut && path == "blobs/uploads/session":
		if r.uploadStatus != 0 {
			w.WriteHeader(r.uploadStatus)
			return
		}
		body, _ := io.ReadAll(req.Body)
		digest := req.URL.Query().Get("digest")
		if devTagDigest(body) != digest {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.blobs[digest] = body
		r.uploads++
		w.WriteHeader(http.StatusCreated)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "manifests/"):
		r.gets = append(r.gets, req.URL.Path)
		body, found := r.tags[strings.TrimPrefix(path, "manifests/")]
		if !found {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", devTagDigest(body))
		_, _ = w.Write(body)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "blobs/"):
		r.gets = append(r.gets, req.URL.Path)
		body, found := r.blobs[strings.TrimPrefix(path, "blobs/")]
		if !found {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(body)
	case req.Method == http.MethodPut && strings.HasPrefix(path, "manifests/"):
		tag := strings.TrimPrefix(path, "manifests/")
		r.puts = append(r.puts, tag)
		if r.status != 0 {
			w.WriteHeader(r.status)
			return
		}
		body, _ := io.ReadAll(req.Body)
		if r.onPut != nil {
			body = r.onPut(tag, body)
		}
		r.tags[tag] = body
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "unexpected request", http.StatusTeapot)
	}
}

// devTagImageBytes builds an image manifest whose config is labeled with commit,
// and returns the manifest bytes and the config blob it names.
func devTagImageBytes(commit string) (manifest, config []byte) {
	config = []byte(`{"config":{"Labels":{"` + imagevalues.CommitLabel + `":"` + commit + `"}}}`)
	manifest, _ = json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": devTagDigest(config), "size": len(config)},
		"layers":        []any{},
	})
	return manifest, config
}

// devTagDigest is the sha256 digest of body in the registry's form.
func devTagDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// devTagNotifier records the escalations the step files; the other notifier
// calls are never made by the step and so panic if one is.
type devTagNotifier struct {
	notify.Notifier
	mu          sync.Mutex
	escalations []notify.Escalation
}

// Escalate records the escalation.
func (n *devTagNotifier) Escalate(_ context.Context, e notify.Escalation) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.escalations = append(n.escalations, e)
	return nil
}

// got returns the escalations filed so far.
func (n *devTagNotifier) got() []notify.Escalation {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]notify.Escalation(nil), n.escalations...)
}

// devTagDaemon is a daemon whose runner image registry is reg, whose running
// commit is devTagRunningCommit, whose viewer login is devTagViewer, and whose
// escalations and log are captured.
func devTagDaemon(t *testing.T, reg *devTagRegistry) (*Daemon, *devTagNotifier, *bytes.Buffer) {
	t.Helper()
	d, _, _, logs := newTierSweepDaemon(t, time.Now(), "gastown")
	d.patrolConfig.Patrols.TierSweep.Runner = &config.TierSweepRunnerConfig{ImageRegistry: devTagHost}
	// The CI source is the same fake here, so these tests keep one registry; the
	// tests in polecat_image_devtag_source_test.go split the two.
	d.patrolConfig.PolecatImageSourceSetting = devTagHost + "/" + imagevalues.PolecatImage
	d.polecatDevTagSeams.runningCommit = func() string { return devTagRunningCommit }
	d.polecatDevTagSeams.viewerCredential = func() (registry.Credential, error) { return devTagViewer, nil }
	d.polecatDevTagSeams.http = &http.Client{Transport: devTagTransport(reg.serve)}
	// No dev tag in these tests descends from the running commit, so the copy
	// goes ahead; the descendant test replaces this.
	d.polecatDevTagSeams.ancestor = func(string, string) (bool, error) { return false, nil }
	n := &devTagNotifier{}
	d.notifier = n
	return d, n, logs
}

// TestPolecatImageDevTagCopiesRunningCommit: a dev tag behind the running commit
// is moved to the source tag at that commit, the label reads back as the running
// commit, and the step logs one line naming the move.
func TestPolecatImageDevTagCopiesRunningCommit(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	source := reg.tagBytes(devTagRevision)
	d, n, logs := devTagDaemon(t, reg)

	d.publishPolecatDevTag()

	if got := reg.tagBytes("dev"); !bytes.Equal(got, source) {
		t.Fatalf("dev tag was not moved to the running commit's image")
	}
	if _, puts := reg.requests(); len(puts) != 1 || puts[0] != "dev" {
		t.Fatalf("PUTs = %v, want one PUT of dev", puts)
	}
	if got := n.got(); len(got) != 0 {
		t.Fatalf("escalations = %+v, want none", got)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	var moved []string
	for _, line := range lines {
		if strings.Contains(line, "polecat image:") {
			moved = append(moved, line)
		}
	}
	if len(moved) != 1 || !strings.Contains(moved[0], "gt commit "+devTagRunningCommit) || !strings.Contains(moved[0], "label reads back "+devTagRunningCommit) {
		t.Fatalf("log lines naming the move = %q, want one line naming the running commit and its label read back", moved)
	}
}

// TestPolecatImageDevTagCreatesMissingDevTag: a registry with no dev tag yet gets
// one, at the running commit, and nothing is put back because there was nothing
// before it.
func TestPolecatImageDevTagCreatesMissingDevTag(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	source := reg.addImage(devTagRevision, devTagRunningCommit)
	d, n, _ := devTagDaemon(t, reg)

	d.publishPolecatDevTag()

	if got := reg.tagBytes("dev"); !bytes.Equal(got, source) {
		t.Fatalf("dev tag was not created at the running commit's image")
	}
	if _, puts := reg.requests(); len(puts) != 1 {
		t.Fatalf("PUTs = %v, want the one copy", puts)
	}
	if got := n.got(); len(got) != 0 {
		t.Fatalf("escalations = %+v, want none", got)
	}
}

// TestPolecatImageDevTagSkipsWhenLabelAgrees: a dev tag that already carries the
// running commit is left alone: no write, no read of the source, no log line,
// no escalation.
func TestPolecatImageDevTagSkipsWhenLabelAgrees(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagRunningCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	before := reg.tagBytes("dev")
	d, n, logs := devTagDaemon(t, reg)

	d.publishPolecatDevTag()

	if _, puts := reg.requests(); len(puts) != 0 {
		t.Fatalf("PUTs = %v, want none when dev already carries the running commit", puts)
	}
	if got := reg.tagBytes("dev"); !bytes.Equal(got, before) {
		t.Fatalf("dev tag changed although its label already agreed")
	}
	if got := n.got(); len(got) != 0 {
		t.Fatalf("escalations = %+v, want none", got)
	}
	if logs.Len() != 0 {
		t.Fatalf("log = %q, want no line beyond the check", logs.String())
	}
}

// TestPolecatImageDevTagSourceIsRunningCommitTag: the source is the tag named by
// the running commit, never dev. A source whose label is another commit is
// refused: nothing is written and dev is left as it was.
func TestPolecatImageDevTagSourceIsRunningCommitTag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		sourceLbl  string
		wantCopied bool
	}{
		{name: "source at the running commit is copied", sourceLbl: devTagRunningCommit, wantCopied: true},
		{name: "source at another commit is refused", sourceLbl: devTagOtherCommit, wantCopied: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := newDevTagRegistry()
			reg.addImage("dev", devTagOldCommit)
			reg.addImage(devTagRevision, tc.sourceLbl)
			old := reg.tagBytes("dev")
			d, n, _ := devTagDaemon(t, reg)

			d.publishPolecatDevTag()

			gets, puts := reg.requests()
			if !containsString(gets, "/v2/"+imagevalues.PolecatImage+"/manifests/"+devTagRevision) {
				t.Fatalf("GETs = %v, want the source read by its commit tag %s", gets, devTagRevision)
			}
			if tc.wantCopied {
				if len(puts) != 1 || !bytes.Equal(reg.tagBytes("dev"), reg.tagBytes(devTagRevision)) {
					t.Fatalf("PUTs = %v, want dev copied from the source", puts)
				}
				return
			}
			if len(puts) != 0 || !bytes.Equal(reg.tagBytes("dev"), old) {
				t.Fatalf("PUTs = %v, want no write and dev untouched when the source carries another commit", puts)
			}
			if got := n.got(); len(got) != 1 || !strings.Contains(got[0].Reason, devTagOtherCommit) {
				t.Fatalf("escalations = %+v, want one naming the source's commit", got)
			}
		})
	}
}

// TestPolecatImageDevTagEscalatesFailedCopy: a copy the registry refuses files
// one escalation naming the registry and both commits, and dev keeps the tag it
// had.
func TestPolecatImageDevTagEscalatesFailedCopy(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	reg.status = http.StatusInternalServerError
	old := reg.tagBytes("dev")
	d, n, logs := devTagDaemon(t, reg)

	d.publishPolecatDevTag()

	got := n.got()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want exactly one", got)
	}
	for _, want := range []string{devTagHost, devTagRunningCommit, devTagOldCommit} {
		if !strings.Contains(got[0].Reason, want) {
			t.Fatalf("escalation reason %q does not name %s", got[0].Reason, want)
		}
	}
	if !bytes.Equal(reg.tagBytes("dev"), old) {
		t.Fatalf("dev tag changed although the copy was refused")
	}
	if strings.Contains(logs.String(), "moved to gt commit") {
		t.Fatalf("log = %q, want no move line for a refused copy", logs.String())
	}
}

// TestPublishPolecatDevTagDropIsLoudInTheFeed: a one-shot copy and its escalation both failing still leave one dropped feed line.
func TestPublishPolecatDevTagDropIsLoudInTheFeed(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	reg.status = http.StatusInternalServerError
	d, _, _ := devTagDaemon(t, reg)
	rec := notifyfake.New()
	rec.Fail(notifyfake.KindEscalate, errors.New("gt escalate: exit status 1 (bd: database not found)"))
	d.notifier = rec
	// Drive the fake clock so a reintroduced retry ends on its call count, not a hang.
	d.clock = clockwork.NewFakeClockAt(time.Now())
	runOnClock(t, d.clock.(*clockwork.FakeClock), time.Second, d.publishPolecatDevTag)
	calls := rec.Escalations()
	if len(calls) != 1 {
		t.Fatalf("Escalate calls = %d, want exactly one", len(calls))
	}
	all, err := events.Read(d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	var dropped []map[string]any
	for _, e := range all {
		if e.Type == events.TypeEscalationDropped {
			dropped = append(dropped, e.Payload)
		}
	}
	if len(dropped) != 1 {
		t.Fatalf("escalation_dropped lines = %v, want exactly one", dropped)
	}
	if dropped[0]["source"] != polecatDevTagSource || dropped[0]["error"] != calls[0].Err.Error() ||
		dropped[0]["title"] != escalationTitle(polecatDevTagSource, calls[0].Escalation.Reason) {
		t.Fatalf("escalation_dropped = %v, want source %q, error %v, title of %q",
			dropped[0], polecatDevTagSource, calls[0].Err, calls[0].Escalation.Reason)
	}
}

// TestPolecatImageDevTagRestoresOnLabelMismatch: when the dev tag does not read
// back as the source after the write, the earlier tag is put back and the step
// escalates once, naming both commits.
func TestPolecatImageDevTagRestoresOnLabelMismatch(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	source := reg.addImage(devTagRevision, devTagRunningCommit)
	old := reg.tagBytes("dev")
	// The registry stores another image than the one sent for the first PUT:
	// the scratch tag holds that image, so its config blob is served too.
	wrong := reg.addImage("scratch", devTagOtherCommit)
	reg.onPut = func(tag string, body []byte) []byte {
		if tag == "dev" && bytes.Equal(body, source) {
			return wrong
		}
		return body
	}
	d, n, _ := devTagDaemon(t, reg)

	d.publishPolecatDevTag()

	got := n.got()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want exactly one", got)
	}
	for _, want := range []string{devTagHost, devTagRunningCommit, devTagOldCommit} {
		if !strings.Contains(got[0].Reason, want) {
			t.Fatalf("escalation reason %q does not name %s", got[0].Reason, want)
		}
	}
	if !bytes.Equal(reg.tagBytes("dev"), old) {
		t.Fatalf("dev tag was not put back after the copy did not read back")
	}
	if _, puts := reg.requests(); len(puts) != 2 {
		t.Fatalf("PUTs = %v, want the copy and then the restore", puts)
	}
}

// TestPolecatImageDevTagRefusesNonFullRunningCommit: a running commit that is not
// a full commit names no source tag, so the step files one escalation that names
// the commit's length and touches the registry not at all. The 9-character gt
// stamp and the 12-character source tag are both refused on that ground.
func TestPolecatImageDevTagRefusesNonFullRunningCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		running string
		length  int
	}{
		{name: "empty running commit", running: "", length: 0},
		{name: "9-character gt stamp", running: devTagRunningCommit[:9], length: 9},
		{name: "12-character source tag", running: devTagRevision, length: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := newDevTagRegistry()
			reg.addImage("dev", devTagOldCommit)
			reg.addImage(devTagRevision, devTagRunningCommit)
			d, n, _ := devTagDaemon(t, reg)
			d.polecatDevTagSeams.runningCommit = func() string { return tc.running }

			d.publishPolecatDevTag()

			if gets, puts := reg.requests(); len(gets)+len(puts) != 0 {
				t.Fatalf("registry requests gets=%v puts=%v, want none", gets, puts)
			}
			got := n.got()
			if len(got) != 1 {
				t.Fatalf("escalations = %+v, want exactly one", got)
			}
			if want := fmt.Sprintf("is %d characters, not a full 40-character commit", tc.length); !strings.Contains(got[0].Reason, want) {
				t.Fatalf("escalation = %q, want it to name the length: %q", got[0].Reason, want)
			}
		})
	}
}

// TestPolecatImageDevTagOffWithoutRegistry: a daemon with no image_registry has
// no registry to move, so the step makes no request and files nothing.
func TestPolecatImageDevTagOffWithoutRegistry(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	d, n, _ := devTagDaemon(t, reg)
	d.patrolConfig.Patrols.TierSweep.Runner.ImageRegistry = ""

	d.publishPolecatDevTag()

	if gets, puts := reg.requests(); len(gets)+len(puts) != 0 {
		t.Fatalf("registry requests gets=%v puts=%v, want none without image_registry", gets, puts)
	}
	if got := n.got(); len(got) != 0 {
		t.Fatalf("escalations = %+v, want none", got)
	}
}

// TestPolecatImageDevTagRunsBesideTheLoop: Run starts the copy and goes on to its
// supervisor loop while the copy is still parked on the registry. The daemon
// context ends the run, so Run returns with the copy in flight. A start that
// waited for the copy would park Run inside it and fail the bound.
func TestPolecatImageDevTagRunsBesideTheLoop(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	d, _, _ := devTagDaemon(t, reg)
	d.config = DefaultConfig(d.config.TownRoot)
	if err := os.MkdirAll(filepath.Join(d.config.TownRoot, "daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	d.polecatDevTagSeams.http = &http.Client{Transport: devTagTransport(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		reg.serve(w, r)
	})}
	d.getenv = ownerEnv(nil)
	d.hostname = fixtureHostname("fixture-host")
	d.clock = clockwork.NewFakeClockAt(time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC))
	d.ownerProbe = unreachableProbe(t)
	d.disabledPatrols = map[string]bool{
		"landing_infra":    true,
		"reconciler":       true,
		"resource_sampler": true,
		"spec_dispatch":    true,
		// Run starts the sweep smoke launch for an active tier_sweep (gt-r2497d): a
		// real git in the rig's .repo.git and a record written into the town, in a
		// goroutine nothing waits for. The test is about the dev tag copy.
		"tier_sweep": true,
	}
	d.seams.heartbeatWork = func(*Daemon, *State, bool) {}
	d.seams.cleanupLegacySockets = func(string) (int, int) { return 0, 0 }
	useGitfake(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx, d.cancel = ctx, cancel

	bounded, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- d.Run() }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("Run returned before the dev tag copy started: %v", err)
	case <-bounded.Done():
		t.Fatal("Run never started the dev tag copy")
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want a clean shutdown with the copy still in flight", err)
		}
	case <-bounded.Done():
		t.Fatal("Run did not return: the supervisor loop is not serving while the dev tag copy is in flight")
	}
}

// TestPatrolGuardPolecatDevTagSurvivesAPanic: a panic at the running-commit seam
// ends the pass, not the daemon: the goroutine's guard records it as
// patrol:polecat_dev_tag. The pass keeps no running flag, so none is cleared. The
// seam fires before any registry request, so the bubble sees no I/O.
func TestPatrolGuardPolecatDevTagSurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reg := newDevTagRegistry()
		reg.addImage("dev", devTagOldCommit)
		reg.addImage(devTagRevision, devTagRunningCommit)
		d, _, _ := devTagDaemon(t, reg)
		d.polecatDevTagSeams.runningCommit = func() string { panic("running boom") }

		d.startPolecatDevTag()
		synctest.Wait()

		recs := d.heartbeatPanics.since(time.Time{})
		if len(recs) != 1 || recs[0].step != "patrol:polecat_dev_tag" || recs[0].value != "running boom" {
			t.Errorf("heartbeat panics = %+v, want one patrol:polecat_dev_tag record for the running-commit panic", recs)
		}
	})
}

// TestPolecatImageDevTagLeavesDescendantAlone: a dev tag at a descendant of the
// running commit is newer than this build, so the copy does not move it back. The
// step logs the decision and writes nothing.
func TestPolecatImageDevTagLeavesDescendantAlone(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOtherCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	d, n, logs := devTagDaemon(t, reg)
	d.polecatDevTagSeams.ancestor = func(ancestor, descendant string) (bool, error) {
		return ancestor == devTagRunningCommit && descendant == devTagOtherCommit, nil
	}

	d.publishPolecatDevTag()

	if _, puts := reg.requests(); len(puts) != 0 {
		t.Fatalf("PUTs = %v, want none for a dev tag at a descendant", puts)
	}
	if got := n.got(); len(got) != 0 {
		t.Fatalf("escalations = %+v, want none", got)
	}
	if !strings.Contains(logs.String(), "left alone") {
		t.Fatalf("log = %q, want a line saying the descendant dev tag was left alone", logs.String())
	}
}

// TestPolecatImageDevTagEscalatesUnknownAncestry: when the repository cannot say
// whether dev's commit descends from the running commit, the step does not guess.
// It files one escalation naming the registry and both commits, and dev keeps its
// tag.
func TestPolecatImageDevTagEscalatesUnknownAncestry(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	before := reg.tagBytes("dev")
	d, n, _ := devTagDaemon(t, reg)
	d.polecatDevTagSeams.ancestor = func(string, string) (bool, error) {
		return false, errors.New("the gastown repository cannot answer for commit " + devTagOldCommit)
	}

	d.publishPolecatDevTag()

	if _, puts := reg.requests(); len(puts) != 0 {
		t.Fatalf("PUTs = %v, want none when the ancestry is unknown", puts)
	}
	if got := reg.tagBytes("dev"); !bytes.Equal(got, before) {
		t.Fatalf("dev tag changed although the ancestry is unknown")
	}
	got := n.got()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want exactly one", got)
	}
	for _, want := range []string{devTagHost, devTagOldCommit, devTagRunningCommit} {
		if !strings.Contains(got[0].Reason, want) {
			t.Fatalf("escalation reason %q does not name %s", got[0].Reason, want)
		}
	}
}

// TestPolecatImageDevTagReachesRegistryOverHTTPForBareHost: the step reaches the
// registry over http for a bare host:port setting. The validator refuses a
// setting with a scheme, so the step has no https branch (gt-vv9ir0).
func TestPolecatImageDevTagReachesRegistryOverHTTPForBareHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setting string
		scheme  string
	}{
		{name: "bare host:port over http", setting: devTagHost, scheme: "http"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := newDevTagRegistry()
			reg.addImage("dev", devTagOldCommit)
			reg.addImage(devTagRevision, devTagRunningCommit)
			d, n, _ := devTagDaemon(t, reg)
			d.patrolConfig.Patrols.TierSweep.Runner.ImageRegistry = tc.setting
			var mu sync.Mutex
			var schemes []string
			d.polecatDevTagSeams.http = &http.Client{Transport: devTagTransport(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				schemes = append(schemes, r.URL.Scheme)
				mu.Unlock()
				reg.serve(w, r)
			})}

			d.publishPolecatDevTag()

			mu.Lock()
			defer mu.Unlock()
			if len(schemes) == 0 {
				t.Fatal("the step made no registry request")
			}
			for _, s := range schemes {
				if s != tc.scheme {
					t.Fatalf("registry request scheme = %q, want %q", s, tc.scheme)
				}
			}
			if got := n.got(); len(got) != 0 {
				t.Fatalf("escalations = %+v, want none", got)
			}
		})
	}
}

// ancestryFailsGit is the gastown repository for a test that holds every commit
// but cannot answer the ancestry question, as a repository that cannot be read
// does not.
type ancestryFailsGit struct{ daemonGit }

// HasObject says every commit is held.
func (ancestryFailsGit) HasObject(string) (bool, error) { return true, nil }

// IsAncestor fails the way a repository that cannot be read does.
func (ancestryFailsGit) IsAncestor(string, string) (bool, error) {
	return false, errors.New("git: cannot read the repository")
}

// assertRefusedDevTag checks one refused copy: no write, one escalation naming the
// registry and both commits, and dev still holds the tag it held before.
func assertRefusedDevTag(t *testing.T, reg *devTagRegistry, n *devTagNotifier, before []byte) {
	t.Helper()
	if _, puts := reg.requests(); len(puts) != 0 {
		t.Fatalf("PUTs = %v, want none for a refused copy", puts)
	}
	if got := reg.tagBytes("dev"); !bytes.Equal(got, before) {
		t.Fatalf("dev tag changed although the copy was refused")
	}
	got := n.got()
	if len(got) != 1 {
		t.Fatalf("escalations = %+v, want exactly one", got)
	}
	for _, want := range []string{devTagHost, devTagOldCommit, devTagRunningCommit} {
		if !strings.Contains(got[0].Reason, want) {
			t.Fatalf("escalation reason %q does not name %s", got[0].Reason, want)
		}
	}
}

// TestPolecatImageDevTagEscalatesUnheldCommit: the ancestry check reads the gastown
// repository, and a repository that does not hold the running commit or dev's
// commit cannot say whether dev descends from the running commit. The step files one
// escalation and leaves dev.
func TestPolecatImageDevTagEscalatesUnheldCommit(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	before := reg.tagBytes("dev")
	d, n, _ := devTagDaemon(t, reg)
	d.polecatDevTagSeams.ancestor = nil
	useGitfake(t, d)

	d.publishPolecatDevTag()

	assertRefusedDevTag(t, reg, n, before)
}

// TestPolecatImageDevTagEscalatesUnreadableRepository: a repository that holds
// the commits but cannot answer whether one descends from the other files one
// escalation and leaves dev.
func TestPolecatImageDevTagEscalatesUnreadableRepository(t *testing.T) {
	t.Parallel()
	reg := newDevTagRegistry()
	reg.addImage("dev", devTagOldCommit)
	reg.addImage(devTagRevision, devTagRunningCommit)
	before := reg.tagBytes("dev")
	d, n, _ := devTagDaemon(t, reg)
	d.polecatDevTagSeams.ancestor = nil
	useGitfake(t, d)
	open := d.openGitFn
	d.openGitFn = func(dir string) daemonGit { return ancestryFailsGit{open(dir)} }

	d.publishPolecatDevTag()

	assertRefusedDevTag(t, reg, n, before)
}

// containsString reports whether want is one of values.
func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
