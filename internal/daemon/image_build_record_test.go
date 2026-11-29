package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/ci/imagelog"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/pincheck"
)

func TestImageBuildRecordCallsEachRigOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rigs []string
		want []string
	}{
		{name: "each given rig is collected once, in order", rigs: []string{"alpha", "beta"}, want: []string{"alpha", "beta"}},
		{name: "no rig given collects nothing", rigs: nil, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			collect := func(rig string) error {
				got = append(got, rig)
				return nil
			}
			d := &Daemon{}
			d.collectImageBuildRecords(tc.rigs, collect)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("collected %v, want %v", got, tc.want)
			}
		})
	}
}

func TestImageBuildRecordLogsEachRigFailureOnce(t *testing.T) {
	t.Parallel()
	errAlpha := errors.New("alpha runs unreadable")
	errGamma := errors.New("gamma registry refused")
	var got []string
	collect := func(rig string) error {
		got = append(got, rig)
		switch rig {
		case "alpha":
			return errAlpha
		case "gamma":
			return errGamma
		}
		return nil
	}
	var logs bytes.Buffer
	d := &Daemon{logger: log.New(&logs, "", 0)}
	d.collectImageBuildRecords([]string{"alpha", "beta", "gamma"}, collect)
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
		t.Fatalf("collected %v, want %v: a failed rig must not stop the next", got, want)
	}
	lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("logged %d lines %q, want one line per failed rig", len(lines), logs.String())
	}
	if want := "image build records: image rig alpha: alpha runs unreadable"; lines[0] != want {
		t.Fatalf("first line = %q, want %q", lines[0], want)
	}
	if want := "image build records: image rig gamma: gamma registry refused"; lines[1] != want {
		t.Fatalf("second line = %q, want %q", lines[1], want)
	}
	if strings.Contains(logs.String(), "beta") {
		t.Fatalf("logged %q, want no mention of beta, which succeeded", logs.String())
	}
}

func TestImageBuildRecordLogsRepeatedRigFailureOncePerHour(t *testing.T) {
	t.Parallel()
	fc := clockwork.NewFakeClockAt(time.Date(2026, time.November, 29, 5, 0, 0, 0, time.UTC))
	collect := func(string) error { return errors.New("alpha runs unreadable") }
	var logs bytes.Buffer
	d := &Daemon{logger: log.New(&logs, "", 0), clock: fc}
	d.collectImageBuildRecords([]string{"alpha"}, collect)
	fc.Advance(30 * time.Minute)
	d.collectImageBuildRecords([]string{"alpha"}, collect)
	fc.Advance(30 * time.Minute)
	d.collectImageBuildRecords([]string{"alpha"}, collect)
	lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("logged %d lines %q, want 2: the first failure, then the one an hour on", len(lines), logs.String())
	}
}

func TestImageBuildRecordHourlyLogIsKeyedByRig(t *testing.T) {
	t.Parallel()
	fc := clockwork.NewFakeClockAt(time.Date(2026, time.November, 29, 5, 0, 0, 0, time.UTC))
	errAlpha := errors.New("alpha runs unreadable")
	errBeta := errors.New("beta registry refused")
	collect := func(rig string) error {
		if rig == "alpha" {
			return errAlpha
		}
		return errBeta
	}
	var logs bytes.Buffer
	d := &Daemon{logger: log.New(&logs, "", 0), clock: fc}
	d.collectImageBuildRecords([]string{"alpha"}, collect)
	fc.Advance(10 * time.Minute)
	d.collectImageBuildRecords([]string{"alpha", "beta"}, collect)
	lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
	want := []string{
		"image build records: image rig alpha: alpha runs unreadable",
		"image build records: image rig beta: beta registry refused",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("logged %q, want %q: alpha's repeat is held back, beta's first failure is logged", lines, want)
	}
}

func TestImageBuildRecordLogsNilCollectorAndRunsNoRig(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	d := &Daemon{logger: log.New(&logs, "", 0)}
	d.collectImageBuildRecords([]string{"alpha"}, nil)
	lines := strings.Split(strings.TrimSuffix(logs.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "no collector") {
		t.Fatalf("logged %q, want one line saying there is no collector", logs.String())
	}
}

// TestImageBuildRecordRecordsAPassImageRuns: a due pass records the finished
// images run of the rig it resolved, through that rig's viewer client (gt-m4duk5).
func TestImageBuildRecordRecordsAPassImageRuns(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	const runID int64 = 42
	fx.api.runs = []forgejo.ActionRun{{
		ID: runID, Status: "success", WorkflowID: pairReadyImagesWorkflow,
		CommitSHA: pairGreen, Started: "2026-11-29T05:00:00Z",
	}}
	fx.api.jobs = map[int64][]forgejo.ActionRunJob{runID: {{ID: 7, RunID: runID}}}
	rec := &Daemon{config: &Config{TownRoot: fx.town}, logger: log.New(io.Discard, "", 0)}
	fx.check.record = func(rigs []pairReadyRig) { rec.recordImageBuilds(context.Background(), rigs) }
	fx.run(pairT0)
	fx.check.waitRecording()
	ledger, err := imagelog.NewLedger(fx.town)
	if err != nil {
		t.Fatal(err)
	}
	if seen, _, err := ledger.Seen(runID); err != nil || !seen {
		t.Fatalf("ledger holds run %d = %v, %v; want seen: the pass recorded nothing", runID, seen, err)
	}
}

// TestImageBuildRecordFailureLeavesThePairItemsUnchanged: a failed recording is
// logged by the recorder and leaves the pass's items and own log unchanged (gt-m4duk5).
func TestImageBuildRecordFailureLeavesThePairItemsUnchanged(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	var logs bytes.Buffer
	rec := &Daemon{config: &Config{TownRoot: fx.town}, logger: log.New(&logs, "", 0)}
	fx.check.record = func(rigs []pairReadyRig) {
		failing := slices.Clone(rigs)
		for i := range failing {
			failing[i].API = &fakePairAPI{runErr: errors.New("the run list is unreadable")}
		}
		rec.recordImageBuilds(context.Background(), failing)
	}
	fx.run(pairT0)
	fx.check.waitRecording()
	items := fx.check.observed()
	if len(items) != 1 || items[0].Kind != attention.KindDeployPairReady || items[0].Key != "deploy-pair-ready:gastown:"+pairGreen12 {
		t.Fatalf("items after a failed recording = %v, want the pass's one pair-ready item", items)
	}
	if len(fx.logs) != 0 {
		t.Fatalf("the pair check logged %q, want nothing: a recording failure is not the check's", fx.logs)
	}
	if want := "image build records: image rig gastown: imagelog: list runs of town/gastown: the run list is unreadable\n"; logs.String() != want {
		t.Fatalf("recorder logged %q, want %q", logs.String(), want)
	}
}

// TestImageBuildRecordRunsBesideThePass: a due pass returns while its recording
// is still held, a second due pass starts no second recording and logs that it
// skipped one, and a pass after the recorder returns records again (gt-m4duk5).
// Reaching synctest.Wait at all proves the pass returned while it was held.
func TestImageBuildRecordRunsBesideThePass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fx := newPairFixture(t)
		release := make(chan struct{})
		var calls atomic.Int32
		fx.check.record = func([]pairReadyRig) {
			calls.Add(1)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		}
		fx.run(pairT0)
		synctest.Wait()
		if got := calls.Load(); got != 1 {
			t.Fatalf("recordings after one due pass = %d, want 1", got)
		}
		fx.run(pairT0.Add(pairReadyInterval))
		synctest.Wait()
		if got := calls.Load(); got != 1 {
			t.Fatalf("recordings after a second due pass = %d, want 1: one recording at a time", got)
		}
		if want := "deploy pair check: image build recording still running, skipped this pass"; !slices.Contains(fx.logs, want) {
			t.Fatalf("check logged %q, want %q", fx.logs, want)
		}
		close(release)
		synctest.Wait()
		fx.run(pairT0.Add(2 * pairReadyInterval))
		synctest.Wait()
		if got := calls.Load(); got != 2 {
			t.Fatalf("recordings after the held one returned = %d, want 2", got)
		}
	})
}

// TestImageBuildRecordPanicIsLoggedAndRecordsAgain: a recorder that panics is
// logged by the check, the pass's items stay unchanged, and the next due pass
// records again (gt-m4duk5).
func TestImageBuildRecordPanicIsLoggedAndRecordsAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fx := newPairFixture(t)
		var calls atomic.Int32
		fx.check.record = func([]pairReadyRig) {
			if calls.Add(1) == 1 {
				panic("boom")
			}
		}
		fx.run(pairT0)
		fx.check.waitRecording()
		items := fx.check.observed()
		if len(items) != 1 || items[0].Kind != attention.KindDeployPairReady || items[0].Key != "deploy-pair-ready:gastown:"+pairGreen12 {
			t.Fatalf("items after a panicking recording = %v, want the pass's one pair-ready item", items)
		}
		if want := []string{"deploy pair check: image build recording panicked: boom"}; !slices.Equal(fx.logs, want) {
			t.Fatalf("check logged %q, want %q", fx.logs, want)
		}
		fx.run(pairT0.Add(pairReadyInterval))
		fx.check.waitRecording()
		if got := calls.Load(); got != 2 {
			t.Fatalf("recordings after a panic = %d, want 2: the next due pass must record again", got)
		}
	})
}

// TestImageBuildRecordWiredByThePairCheckStep: the heartbeat step hands the
// check its recorder, so a due pass records the images runs (gt-m4duk5).
func TestImageBuildRecordWiredByThePairCheckStep(t *testing.T) {
	t.Parallel()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, clock: clockwork.NewFakeClockAt(pairT0), logger: log.New(io.Discard, "", 0)}
	d.pairReady.next = pairT0.Add(time.Hour) // not due: no production rigs are resolved
	d.checkPairReady()
	if d.pairReady.record == nil {
		t.Fatal("checkPairReady did not wire the check's image build recorder")
	}
}

// TestImageBuildRecordLogsUnopenableLedger: an unopenable ledger is logged (gt-m4duk5).
func TestImageBuildRecordLogsUnopenableLedger(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	d := &Daemon{config: &Config{}, logger: log.New(&logs, "", 0)}
	d.recordImageBuilds(context.Background(), nil)
	if want := "image build records: imagelog: town root is empty\n"; logs.String() != want {
		t.Fatalf("logged %q, want %q", logs.String(), want)
	}
}

// TestImageBuildRecordSkipsARigThatDidNotResolve: a rig with Err set or with no
// API is not collected, and the resolved rig beside it is (gt-m4duk5). Each
// unresolved rig holds a run, so collecting it would show in the ledger.
func TestImageBuildRecordSkipsARigThatDidNotResolve(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	const resolvedRun, unresolvedRun int64 = 42, 43
	rigs := []pairReadyRig{
		{Rig: "alpha", Owner: pairOwner, Repo: pairRepo, API: imageRunsFake(unresolvedRun), Err: errors.New("alpha did not resolve")},
		{Rig: "beta", Owner: pairOwner, Repo: pairRepo},
		{Rig: "gastown", Owner: pairOwner, Repo: pairRepo, API: imageRunsFake(resolvedRun)},
	}
	rec := &Daemon{config: &Config{TownRoot: fx.town}, logger: log.New(io.Discard, "", 0)}
	rec.recordImageBuilds(context.Background(), rigs)
	ledger, err := imagelog.NewLedger(fx.town)
	if err != nil {
		t.Fatal(err)
	}
	if seen, _, err := ledger.Seen(resolvedRun); err != nil || !seen {
		t.Fatalf("ledger holds run %d = %v, %v; want seen: the resolved rig was not collected", resolvedRun, seen, err)
	}
	if seen, _, err := ledger.Seen(unresolvedRun); err != nil || seen {
		t.Fatalf("ledger holds run %d = %v, %v; want unseen: a rig that did not resolve was collected", unresolvedRun, seen, err)
	}
}

// imageRunsFake answers one images run of the pair's green commit, with its job,
// as a viewer API does.
func imageRunsFake(runID int64) *fakePairAPI {
	return &fakePairAPI{
		runs: []forgejo.ActionRun{{
			ID: runID, Status: "success", WorkflowID: pairReadyImagesWorkflow,
			CommitSHA: pairGreen, Started: "2026-11-29T05:00:00Z",
		}},
		jobs: map[int64][]forgejo.ActionRunJob{runID: {{ID: 7, RunID: runID}}},
	}
}

// sizesRegistry answers the manifest ImageSizes asks for, recording the repo
// and ref it asked; it reads no blob.
type sizesRegistry struct{ body, repo, ref string }

func (r *sizesRegistry) Manifest(_ context.Context, repo, ref string) ([]byte, string, error) {
	r.repo, r.ref = repo, ref
	return []byte(r.body), "", nil
}

func (*sizesRegistry) BlobExists(context.Context, string, string) (bool, error) {
	return false, errors.New("the size reader reads no blob")
}

// TestImageBuildSizesSizesTheImageAtItsDigest: the reader sizes an image at its
// digest in the rig's registry, and the manifest's figures come back (gt-idxad0).
func TestImageBuildSizesSizesTheImageAtItsDigest(t *testing.T) {
	t.Parallel()
	reg := imagevalues.Registry{Scheme: "https", Host: "forgejo.test:3000", Owner: "bot-registry"}
	digest := "sha256:" + strings.Repeat("c", 64)
	first := "sha256:" + strings.Repeat("a", 64)
	second := "sha256:" + strings.Repeat("b", 64)
	read := &sizesRegistry{
		body: `{"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[` +
			`{"digest":"` + first + `","size":100},{"digest":"` + second + `","size":250}]}`,
	}
	reader := imageBuildSizes{reg: reg, read: read}
	got, err := reader.Sizes(context.Background(), "mango", digest, nil)
	if err != nil {
		t.Fatalf("Sizes: %v", err)
	}
	if wantRepo, wantRef := "forgejo.test:3000/bot-registry/mango", digest; read.repo != wantRepo || read.ref != wantRef {
		t.Fatalf("read %q at %q, want %q at %q", read.repo, read.ref, wantRepo, wantRef)
	}
	if !slices.Equal(got.Layers, []string{first, second}) || got.Size != 350 || got.NewBytes != 350 {
		t.Fatalf("Sizes = %+v, want size 350, new 350, layers %v", got, []string{first, second})
	}
}

// TestImageBuildSizesReadsAPlainRegistryOverHTTPOnly: the reader lists the
// rig's own host in PlainHosts only when the registry's scheme is http (gt-idxad0).
func TestImageBuildSizesReadsAPlainRegistryOverHTTPOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		scheme string
		want   []string
	}{
		{name: "an http registry reads its own host over plain http", scheme: "http", want: []string{"forgejo.test:3000"}},
		{name: "an https registry lists no plain host", scheme: "https", want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := imagevalues.Registry{Scheme: tc.scheme, Host: "forgejo.test:3000", Owner: "bot-registry"}
			built := imageBuildImageReader(reg)
			reader, ok := built.(imageBuildSizes)
			if !ok {
				t.Fatalf("imageBuildImageReader returned %T, want imageBuildSizes", built)
			}
			read, ok := reader.read.(pincheck.HTTP)
			if !ok {
				t.Fatalf("the reader reads through %T, want pincheck.HTTP", reader.read)
			}
			if !slices.Equal(read.PlainHosts, tc.want) {
				t.Fatalf("PlainHosts = %q, want %q", read.PlainHosts, tc.want)
			}
		})
	}
}

// TestImageBuildRecordSizesARunsPushedImages: a pair check pass records its
// resolved rig's successful images run with the size of each image the run's
// log names, read through the rig's registry (gt-l3msvj).
func TestImageBuildRecordSizesARunsPushedImages(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	const runID int64 = 42
	daemonDigest := "sha256:" + strings.Repeat("d", 64)
	polecatDigest := "sha256:" + strings.Repeat("e", 64)
	daemonLayer := "sha256:" + strings.Repeat("a", 64)
	polecatLayer := "sha256:" + strings.Repeat("b", 64)
	fx.api.runs = []forgejo.ActionRun{{
		ID: runID, Status: "success", WorkflowID: pairReadyImagesWorkflow,
		CommitSHA: pairGreen, Started: "2026-11-29T05:00:00Z",
	}}
	fx.api.jobs = map[int64][]forgejo.ActionRunJob{runID: {{ID: 7, RunID: runID}}}
	fx.api.logs = map[int64]string{7: "IMAGE daemon green " + daemonDigest + "\nIMAGE polecat green " + polecatDigest + "\n"}
	manifests := map[string]string{
		"/v2/" + pairOwner + "/" + imagevalues.DaemonImage + "/manifests/" + daemonDigest:   `{"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"digest":"` + daemonLayer + `","size":120}]}`,
		"/v2/" + pairOwner + "/" + imagevalues.PolecatImage + "/manifests/" + polecatDigest: `{"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"digest":"` + polecatLayer + `","size":100}]}`,
	}
	//testpolicy:allow no-network — the rig's registry read is the subject: the fake registry answers in-process on loopback, and the daemon sizes its manifests through the production reader
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := manifests[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	registry := imagevalues.Registry{Scheme: "http", Host: strings.TrimPrefix(srv.URL, "http://"), Owner: pairOwner}
	rec := &Daemon{config: &Config{TownRoot: fx.town}, logger: log.New(io.Discard, "", 0)}
	fx.check.record = func(rigs []pairReadyRig) {
		sized := slices.Clone(rigs)
		for i := range sized {
			sized[i].Images = registry
		}
		rec.recordImageBuilds(context.Background(), sized)
	}
	fx.run(pairT0)
	fx.check.waitRecording()
	data, err := os.ReadFile(filepath.Join(constants.TownRuntimePath(fx.town), "imagebuilds", "runs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 1 {
		t.Fatalf("ledger holds %d lines %q, want one record", n, data)
	}
	var got struct {
		Images []struct {
			Name     string `json:"name"`
			Size     *int64 `json:"size"`
			NewBytes *int64 `json:"new_bytes"`
		} `json:"images"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Images) != 2 ||
		got.Images[0].Name != imagevalues.DaemonImage || got.Images[0].Size == nil || *got.Images[0].Size != 120 || got.Images[0].NewBytes == nil || *got.Images[0].NewBytes != 120 ||
		got.Images[1].Name != imagevalues.PolecatImage || got.Images[1].Size == nil || *got.Images[1].Size != 100 || got.Images[1].NewBytes == nil || *got.Images[1].NewBytes != 100 {
		t.Fatalf("recorded images %+v, want %s sized 120 and %s sized 100, all of it new", got.Images, imagevalues.DaemonImage, imagevalues.PolecatImage)
	}
}

// TestImageBuildRecordCarriesTheRigsRegistry: a rig resolved from its settings
// carries its registry as the image build recorder reads it, so the collector
// sizes each pushed image through the rig's own registry (gt-l3msvj).
func TestImageBuildRecordCarriesTheRigsRegistry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeViewerTokenFile(t, dir, "FORGEJO_USER=viewer-bot\nFORGEJO_TOKEN=viewer-token-never-logged\n")
	got := pairReadyRigFrom("gastown", &config.ForgejoConfig{RemoteURL: "https://forgejo.example.com/town/gastown.git", RegistryOwner: "bot-registry"}, nil, dir, nil)
	if got.Err != nil {
		t.Fatalf("pairReadyRigFrom: %v", got.Err)
	}
	want := imagevalues.Registry{Scheme: "https", Host: "forgejo.example.com", Owner: "bot-registry"}
	if got.Images != want {
		t.Fatalf("Images = %+v, want %+v: the recorder would size through the wrong registry", got.Images, want)
	}
}
