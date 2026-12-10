package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/bdskew"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/git/gitfake"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/update"
)

const (
	pairRunning = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pairGreen   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	pairOther   = "cccccccccccccccccccccccccccccccccccccccc"
	pairGreen12 = "bbbbbbbbbbbb"
	pairOther12 = "cccccccccccc"
	pairUser    = "viewer-bot"
	pairToken   = "viewer-token-never-logged"
	pairOwner   = "town"
	pairRepo    = "gastown"
)

// pairT0 is the first read's time; the check is due every pairReadyInterval
// after it. The clock is a value the test passes, so no test waits on a timer.
var pairT0 = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// digestOf is the digest a registry reports for body.
func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// pairGapRun, pairGapJob and pairGapLog are the ids and the clean log the fake
// answers the input-list-gap listing with.
const (
	pairGapRun = int64(90001)
	pairGapJob = int64(90002)
	pairGapLog = "pin-drift guard: rig devops pin 123456789abc is 3 commits behind main, within the bounds\n"
)

// fakePairAPI is the viewer's Forgejo read: the branches a refs listing answers
// from, the commit counts a comparison returns (keyed "base...head"), and the
// images workflow runs with their jobs and logs. A comparison with no entry is
// an error, so a test that drops one exercises that refusal.
type fakePairAPI struct {
	branches  []forgejo.Branch
	branchErr error
	// repoErr fails the repository read a 404 from the refs listing is checked
	// with, so a test drives an unreadable repository.
	repoErr error
	// refsQueries records the prefix of each refs listing, so a test can count
	// the listing's calls and see which namespace it asked for.
	refsQueries []string
	// repoReads counts the repository reads the 404 check makes, so a test can
	// see that a listing which answers is believed without one.
	repoReads int
	compares  map[string]int
	// compareCalls counts the comparisons made, so a test can assert the check
	// judged a commit without asking Forgejo.
	compareCalls int
	// runs is what a run listing returns, filtered by the commit and workflow
	// the filter names. runErr fails every run listing, and the listing an
	// ignored filter returns is modelled by filling runs with another commit's.
	runs   []forgejo.ActionRun
	runErr error
	// ignoreFilter makes the run listing answer runs.runs as they are: a
	// server that honours none of the filter's fields. nilList answers no list
	// and no error, which no Forgejo does and every caller must still survive.
	ignoreFilter bool
	nilList      bool
	// jobs and logs answer by run id and job id, as the API does. jobsErr and
	// logErr fail those reads.
	jobs    map[int64][]forgejo.ActionRunJob
	jobsErr error
	logs    map[int64]string
	logErr  error
	// runsQueries records the filter each run listing was asked with, and
	// jobReads counts the job list and log reads made.
	runsQueries []forgejo.RunFilter
	jobReads    int
	// gapClean answers the input-list-gap listing with one clean images build,
	// uncounted and before any other branch.
	gapClean bool
}

// ListRefs answers the refs under prefix in one call, as Forgejo does: only the
// branches whose names start with it.
func (f *fakePairAPI) ListRefs(_ context.Context, _, _, prefix string) ([]forgejo.Ref, error) {
	f.refsQueries = append(f.refsQueries, prefix)
	if f.branchErr != nil {
		return nil, f.branchErr
	}
	var out []forgejo.Ref
	for _, b := range f.branches {
		if strings.HasPrefix(b.Name, prefix) {
			out = append(out, forgejo.Ref{Name: b.Name, SHA: b.Commit.ID})
		}
	}
	return out, nil
}

// Repository answers the repository read a 404 from the refs listing is
// checked with. repoErr is that read's failure.
func (f *fakePairAPI) Repository(_ context.Context, owner, repo string) (*forgejo.Repository, error) {
	f.repoReads++
	if f.repoErr != nil {
		return nil, f.repoErr
	}
	return &forgejo.Repository{FullName: owner + "/" + repo}, nil
}

func (f *fakePairAPI) CompareCommits(_ context.Context, _, _, base, head string) (*forgejo.CompareInfo, error) {
	f.compareCalls++
	total, ok := f.compares[base+"..."+head]
	if !ok {
		return nil, fmt.Errorf("no comparison fixture for %s...%s", base, head)
	}
	return &forgejo.CompareInfo{TotalCommits: total}, nil
}

func (f *fakePairAPI) ListRuns(_ context.Context, _, _ string, filter forgejo.RunFilter) (*forgejo.RunList, error) {
	if f.gapClean && filter.HeadSHA == "" && filter.Limit == 1 && slices.Equal(filter.Status, []string{deployRunSucceeded}) {
		return &forgejo.RunList{Runs: []forgejo.ActionRun{{
			ID: pairGapRun, Status: deployRunSucceeded, WorkflowID: pairReadyImagesWorkflow, CommitSHA: strings.Repeat("e", 40),
		}}}, nil
	}
	f.runsQueries = append(f.runsQueries, filter)
	if f.runErr != nil {
		return nil, f.runErr
	}
	if f.nilList {
		return nil, nil
	}
	out := forgejo.RunList{}
	for _, run := range f.runs {
		if !f.ignoreFilter && filter.HeadSHA != "" && run.CommitSHA != filter.HeadSHA {
			continue
		}
		if !f.ignoreFilter && filter.WorkflowID != "" && run.WorkflowID != filter.WorkflowID {
			continue
		}
		out.Runs = append(out.Runs, run)
	}
	return &out, nil
}

func (f *fakePairAPI) ListRunJobs(_ context.Context, _, _ string, runID int64) ([]forgejo.ActionRunJob, error) {
	if f.gapClean && runID == pairGapRun {
		return []forgejo.ActionRunJob{{ID: pairGapJob}}, nil
	}
	f.jobReads++
	if f.jobsErr != nil {
		return nil, f.jobsErr
	}
	return f.jobs[runID], nil
}

func (f *fakePairAPI) JobLogs(_ context.Context, _, _ string, jobID int64) (string, error) {
	if f.gapClean && jobID == pairGapJob {
		return pairGapLog, nil
	}
	f.jobReads++
	if f.logErr != nil {
		return "", f.logErr
	}
	return f.logs[jobID], nil
}

// fakePairRegistry is the registry a test fills with the tags it holds, keyed
// "image@tag". err makes the reads fail: every read, or only the reads of
// failImage when it is set.
type fakePairRegistry struct {
	digests   map[string]string
	err       error
	failImage string
}

func (f *fakePairRegistry) TagDigest(_ context.Context, image, tag string) (string, bool, error) {
	if f.err != nil && (f.failImage == "" || f.failImage == image) {
		return "", false, f.err
	}
	d, ok := f.digests[image+"@"+tag]
	return d, ok, nil
}

// pairBranch is a green branch fixture whose name carries sha's stamp.
func pairBranch(sha string) forgejo.Branch {
	b := forgejo.Branch{Name: "green/" + sha[:12]}
	b.Commit.ID = sha
	return b
}

// pairFixture is one rig's check: a town whose values file names the running
// commit, a viewer API and a registry. Its logs are what the check said.
type pairFixture struct {
	town string
	api  *fakePairAPI
	// apiOverride, when set, is the rig's API instead of the fake: the
	// production client, so a test can drive the wiring a rig resolves to.
	apiOverride pairReadyAPI
	reg         pairReadyRegistry
	// git is the rig's bare clone. The default holds no commits, so every commit
	// is missing and the check falls back to the API's comparisons; its diff reads
	// an empty range, so the build-path check answers unknown and raises as before.
	git pairReadyGit
	// pins reads the green commit's image-pins file for the skew guard. The
	// default names a bd pin whose level the fixture's default skew reads agree
	// with, so a test that is not about the guard rolls as before.
	pins    pairReadyPinsRead
	rigErr  error
	rigsErr error
	check   pairReadyCheck
	logs    []string
	daemon  string
	polecat string
}

// newPairFixture is the case that raises: running at pairRunning, green at
// pairGreen three commits ahead of it, and both images at the green stamp.
func newPairFixture(t *testing.T) *pairFixture {
	t.Helper()
	fx := &pairFixture{
		town:    t.TempDir(),
		daemon:  digestOf([]byte("daemon manifest")),
		polecat: digestOf([]byte("polecat manifest")),
	}
	world := gitfake.New()
	bare := t.TempDir()
	world.InitBare(t, bare)
	fx.git = pairEmptyRange{world.Open(bare)}
	fx.api = &fakePairAPI{
		branches: []forgejo.Branch{pairBranch(pairGreen)},
		compares: map[string]int{
			pairGreen + "..." + pairRunning: 0,
			pairRunning + "..." + pairGreen: 3,
		},
		gapClean: true,
	}
	fx.reg = &fakePairRegistry{digests: map[string]string{
		imagevalues.DaemonImage + "@" + pairGreen12:  fx.daemon,
		imagevalues.PolecatImage + "@" + pairGreen12: fx.polecat,
	}}
	fx.pins = func(string) (string, error) { return pairImagePins(pairBdPin), nil }
	fx.check.skew = pairAgreeingSkewReads(pairSchemaLevel)
	fx.writeRunning(t, pairRunning)
	return fx
}

// writeRunning writes the values file the running commit is read from.
func (fx *pairFixture) writeRunning(t *testing.T, commit string) {
	t.Helper()
	reg := imagevalues.Registry{Scheme: "https", Host: "registry.test:5000", Owner: "town"}
	v := imagevalues.Values{
		Daemon:  reg.Ref(imagevalues.DaemonImage, digestOf([]byte("running daemon"))),
		Polecat: reg.Ref(imagevalues.PolecatImage, digestOf([]byte("running polecat"))),
		Commit:  commit,
	}
	require.NoError(t, imagevalues.Write(imagevalues.PathIn(filepath.Join(fx.town, "gastown")), v))
}

// writeRunningRaw writes the values file with commitLine as its commit line, so
// a test can write a commit imagevalues.Write would refuse.
func (fx *pairFixture) writeRunningRaw(t *testing.T, commitLine string) {
	t.Helper()
	reg := imagevalues.Registry{Scheme: "https", Host: "registry.test:5000", Owner: "town"}
	body := fmt.Sprintf("daemon: %s\npolecat: %s\ncommit: %s\n",
		reg.Ref(imagevalues.DaemonImage, digestOf([]byte("running daemon"))),
		reg.Ref(imagevalues.PolecatImage, digestOf([]byte("running polecat"))),
		commitLine)
	require.NoError(t, os.WriteFile(imagevalues.PathIn(filepath.Join(fx.town, "gastown")), []byte(body), 0o600))
}

// run makes the check at now, with the fixture's one rig.
func (fx *pairFixture) run(now time.Time) {
	rigs := func() ([]pairReadyRig, error) {
		if fx.rigsErr != nil {
			return nil, fx.rigsErr
		}
		api := pairReadyAPI(fx.api)
		if fx.apiOverride != nil {
			api = fx.apiOverride
		}
		return []pairReadyRig{{
			Rig: "gastown", Owner: pairOwner, Repo: pairRepo,
			API: api, Registry: fx.reg, Git: fx.git, Pins: fx.pins, Err: fx.rigErr,
		}}, nil
	}
	logf := func(format string, args ...any) { fx.logs = append(fx.logs, fmt.Sprintf(format, args...)) }
	fx.check.run(context.Background(), fx.town, now, rigs, logf)
}

// TestPairFakeGapCleanAnswersTheGapListingOnly: the pair fixture's fake answers
// the input-list-gap listing with one clean images build, uncounted, so
// inputGapItems raises nothing and clears a held item while runsQueries and
// jobReads stay empty; runErr does not change it, while a HeadSHA or Limit 3
// listing is answered from runs as before.
func TestPairFakeGapCleanAnswersTheGapListingOnly(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	for _, tt := range []struct {
		name string
		fail bool // every run branch fails; the gap listing must not reach them
	}{
		{name: "the gap listing answers a clean build and is not counted"},
		{name: "the gap listing answers despite runErr", fail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			if tt.fail {
				fx.api.runErr, fx.api.nilList, fx.api.ignoreFilter = errors.New("boom"), true, true
			}
			r := pairReadyRig{Rig: "gastown", Owner: pairOwner, Repo: pairRepo, API: fx.api}
			if items := inputGapItems(context.Background(), r, []attention.Item{held}); len(items) != 0 {
				t.Errorf("inputGapItems = %+v, want none: the fake's clean build clears the held item", items)
			}
			if len(fx.api.runsQueries) != 0 || fx.api.jobReads != 0 {
				t.Errorf("runsQueries = %+v, jobReads = %d, want both empty", fx.api.runsQueries, fx.api.jobReads)
			}
		})
	}
	fx := newPairFixture(t)
	fx.api.runs = []forgejo.ActionRun{{ID: 7, Status: deployRunSucceeded, WorkflowID: pairReadyImagesWorkflow, CommitSHA: pairGreen}}
	for _, filter := range []forgejo.RunFilter{
		{WorkflowID: pairReadyImagesWorkflow, HeadSHA: pairGreen, Limit: pairReadyRunLimit},
		{WorkflowID: pairReadyImagesWorkflow, Status: []string{deployRunSucceeded}, Limit: goListDegradedBuilds},
	} {
		list, err := fx.api.ListRuns(context.Background(), pairOwner, pairRepo, filter)
		if err != nil || list == nil || len(list.Runs) != 1 || list.Runs[0].ID != 7 {
			t.Errorf("listing %+v = %+v, %v, want the fixture's run 7 from runs", filter, list, err)
		}
	}
	if len(fx.api.runsQueries) != 2 {
		t.Errorf("runsQueries = %+v, want the two listings recorded", fx.api.runsQueries)
	}
}

// TestPairReadyRaisesOneItemForBothImages: both images published for a green
// commit newer than the running one raise one item, which names the stamp, both
// digests and how many commits it is ahead.
func TestPairReadyRaisesOneItemForBothImages(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1)
	it := items[0]
	assert.Equal(t, attention.KindDeployPairReady, it.Kind)
	assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, it.Key)
	assert.Equal(t, "gastown", it.Rig)
	assert.Equal(t, pairGreen, it.SHA)
	assert.Contains(t, it.Summary, "green/"+pairGreen12)
	assert.Contains(t, it.Summary, fx.daemon)
	assert.Contains(t, it.Summary, fx.polecat)
	assert.Contains(t, it.Summary, "3 commits ahead")
	assert.Empty(t, fx.logs)
}

// TestPairReadyRaisesNoReadyItemForTheBuildTheDaemonRuns: a partial roll leaves
// the values file naming the old commit, so through the file the green commit
// the daemon already runs reads as newer. Judged against the commit the daemon
// runs, that green is the running one, and a pair-ready item for it would
// advertise a roll that is already done (gt-4mx0vs).
func TestPairReadyRaisesNoReadyItemForTheBuildTheDaemonRuns(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	// The values file names pairRunning; the daemon was rendered from the green
	// commit, which the file still does not name.
	fx.check.runningCommit = func() (string, error) { return pairGreen, nil }

	fx.run(pairT0)

	assert.Empty(t, fx.check.observed())
	assert.Empty(t, fx.logs)
}

// TestPairReadyUsesTheValuesFileWhenTheDaemonCommitIsUnknown: a daemon whose own
// commit is not a full sha has Daemon.runningCommit fall back to the values file.
func TestPairReadyUsesTheValuesFileWhenTheDaemonCommitIsUnknown(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	d := &Daemon{
		config:            &Config{TownRoot: fx.town},
		fullBuildCommitFn: func() (string, error) { return "fe633c9e", nil },
	}
	fx.check.runningCommit = d.runningCommit
	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "the check raised %d items, want one judged against the values file", len(items))
	assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
	assert.Contains(t, items[0].Summary, "3 commits ahead of the running commit "+pairRunning[:12])
	assert.Empty(t, fx.logs)
}

// TestCheckPairReadyWiresTheDaemonRunningCommit: the heartbeat step hands the check
// the daemon's running-commit reader, so a green is judged against the running build.
func TestCheckPairReadyWiresTheDaemonRunningCommit(t *testing.T) {
	t.Parallel()
	d := &Daemon{
		config:            &Config{TownRoot: t.TempDir()}, // no values file: only the daemon's own commit answers
		fullBuildCommitFn: func() (string, error) { return pairGreen, nil },
		clock:             clockwork.NewFakeClockAt(pairT0),
		logger:            log.New(io.Discard, "", 0),
	}
	d.pairReady.next = pairT0.Add(time.Hour) // not due: no production rigs are resolved

	d.checkPairReady()

	require.NotNil(t, d.pairReady.runningCommit, "checkPairReady did not wire the check to the daemon's running commit")
	got, err := d.pairReady.runningCommit()
	require.NoError(t, err)
	assert.Equal(t, pairGreen, got, "the check's reader does not answer the daemon's running commit")
}

// pairCloneHistory is a rig's bare clone as a gitfake repository, holding three
// commits on main, oldest first. The check judges green commits against it and
// never fetches into it.
func pairCloneHistory(t *testing.T) (pairReadyGit, []string) {
	t.Helper()
	world := gitfake.New()
	bare := t.TempDir()
	world.InitBare(t, bare)
	var commits []string
	for i, msg := range []string{"first", "second", "third"} {
		commits = append(commits, world.Commit(t, bare, "main", msg, map[string]string{"f": strconv.Itoa(i)}))
	}
	return world.Open(bare).(pairReadyGit), commits
}

// newPairCloneFixture is the raising case with clone as the rig's bare clone:
// running and green are the commits the test names, and both images are published
// at green's stamp. The Forgejo comparisons are empty, so a comparison that
// reaches Forgejo fails the read and the test sees it.
func newPairCloneFixture(t *testing.T, clone pairReadyGit, running, green string) *pairFixture {
	t.Helper()
	fx := newPairFixture(t)
	fx.git = clone
	fx.writeRunning(t, running)
	fx.api.branches = []forgejo.Branch{pairBranch(green)}
	fx.api.compares = map[string]int{}
	fx.reg = &fakePairRegistry{digests: map[string]string{
		imagevalues.DaemonImage + "@" + green[:12]:  fx.daemon,
		imagevalues.PolecatImage + "@" + green[:12]: fx.polecat,
	}}
	return fx
}

// TestPairReadyOlderGreenIsSkippedWithoutForgejo: a green commit that is an
// ancestor of the running one is not newer. The clone says so with no
// comparison made.
func TestPairReadyOlderGreenIsSkippedWithoutForgejo(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fx := newPairCloneFixture(t, clone, c[2], c[0])
	fx.run(pairT0)

	assert.Empty(t, fx.check.observed(), "an older green commit raised an item")
	assert.Zero(t, fx.api.compareCalls, "an older green commit was compared with Forgejo")
}

// TestPairReadyNewerGreenIsJudgedFromTheClone: a green commit ahead of the running
// one is newer by the clone alone. The item is raised, and no comparison is made.
func TestPairReadyNewerGreenIsJudgedFromTheClone(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fx := newPairCloneFixture(t, clone, c[0], c[2])
	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "a newer green commit raised %d items, want one", len(items))
	assert.Equal(t, attention.KindDeployPairReady, items[0].Kind)
	assert.Contains(t, items[0].Summary, "newer than the running commit "+c[0][:12]+", judged from the local clone")
	assert.NotContains(t, items[0].Summary, "read from Forgejo")
	assert.Zero(t, fx.api.compareCalls, "a newer green commit was compared with Forgejo")
}

// TestPairReadyMissingCommitFallsBackToForgejoAndSaysSo: a commit the clone lacks
// is judged by the Forgejo comparisons, and the item names the commit the clone
// did not hold.
func TestPairReadyMissingCommitFallsBackToForgejoAndSaysSo(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	cases := []struct {
		name     string
		running  string
		green    string
		compares map[string]int
		ahead    string
		note     string
	}{
		{
			name: "green missing", running: c[0], green: pairGreen,
			compares: map[string]int{pairGreen + "..." + c[0]: 0, c[0] + "..." + pairGreen: 3},
			ahead:    "3 commits ahead of the running commit " + c[0][:12],
			note:     "; the comparison was read from Forgejo, since commit " + pairGreen12 + " is not in the local clone",
		},
		{
			name: "running missing", running: pairRunning, green: c[2],
			compares: map[string]int{c[2] + "..." + pairRunning: 0, pairRunning + "..." + c[2]: 2},
			ahead:    "2 commits ahead of the running commit " + pairRunning[:12],
			note:     "; the comparison was read from Forgejo, since commit " + pairRunning[:12] + " is not in the local clone",
		},
	}
	for _, tc := range cases {
		fx := newPairCloneFixture(t, clone, tc.running, tc.green)
		fx.api.compares = tc.compares
		fx.run(pairT0)

		items := fx.check.observed()
		require.Len(t, items, 1, "%s: the check raised %d items, want one", tc.name, len(items))
		assert.Equal(t, attention.KindDeployPairReady, items[0].Kind, tc.name)
		assert.Contains(t, items[0].Summary, tc.ahead, tc.name)
		assert.Contains(t, items[0].Summary, tc.note, "%s: the item does not say the comparison came from Forgejo", tc.name)
		assert.Equal(t, 2, fx.api.compareCalls, "%s: the fallback made %d comparisons, want 2", tc.name, fx.api.compareCalls)
	}
}

// pairCloneStub is a clone whose reads fail, so the check must not read it as
// no pair.
type pairCloneStub struct {
	hasErr error
	ancErr error
}

func (s pairCloneStub) HasObject(string) (bool, error) {
	return s.hasErr == nil, s.hasErr
}

func (s pairCloneStub) IsAncestor(string, string) (bool, error) {
	return false, s.ancErr
}

// TestPairReadyUnreadableCloneRaisesTheUnreadableItem: a clone the check cannot
// read raises the check's unreadable item and no pair, and falls back to no
// Forgejo comparison.
func TestPairReadyUnreadableCloneRaisesTheUnreadableItem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		clone pairCloneStub
		want  string
	}{
		{"object read fails", pairCloneStub{hasErr: errors.New("not a git repository")}, "reading the local clone"},
		{"ancestry read fails", pairCloneStub{ancErr: errors.New("exit status 128")}, "judging green/" + pairGreen12 + " against the running commit"},
	}
	for _, tc := range cases {
		fx := newPairCloneFixture(t, tc.clone, pairRunning, pairGreen)
		fx.run(pairT0)

		items := fx.check.observed()
		require.Len(t, items, 1, "%s: the check raised %d items, want the unreadable item only", tc.name, len(items))
		assert.Equal(t, attention.KindDeployPairUnreadable, items[0].Kind, tc.name)
		assert.Contains(t, items[0].Summary, tc.want, tc.name)
		assert.Zero(t, fx.api.compareCalls, "%s: an unreadable clone fell back to Forgejo", tc.name)
	}
}

// TestPairReadyUnreadableSkewRaisesNoReadyItem: a published pair whose bd pin's
// schema level cannot be read raises the medium-severity unreadable item for the
// commit, and no pair-ready item, so the update patrol has nothing to roll. The
// item names the commit, the read that failed and that no roll starts until the
// level can be read.
func TestPairReadyUnreadableSkewRaisesNoReadyItem(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.check.skew = &pairReadySkewReads{
		LevelAt:  func(context.Context, string) (int, error) { return 0, errors.New("the clone cannot read that commit") },
		Database: func(context.Context) (int, error) { return pairSchemaLevel, nil },
	}

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "an unreadable level raised %v; want the unreadable item only", pairSkewItemKinds(items))
	it := items[0]
	assert.Equal(t, attention.KindDeployPairUnreadable, it.Kind)
	assert.Equal(t, "deploy-pair-unreadable:skew:gastown:"+pairGreen12, it.Key)
	assert.Equal(t, attention.SeverityMedium, it.Severity)
	assert.Equal(t, pairGreen, it.SHA)
	assert.Contains(t, it.Summary, "green/"+pairGreen12, "the item does not name the commit")
	assert.Contains(t, it.Summary, "the clone cannot read that commit", "the item does not name the read that failed")
	assert.Contains(t, it.Summary, "no roll starts", "the item does not say that no roll starts")
}

// TestPairReadyImagesAnswerForAnUnreadableCommit: the tier sweep asks the pair
// check whether a commit's images are published before it re-runs the build. A
// commit the check could not read answers neither failed nor published, which
// the sweep reads as unanswered and never as a success (gt-ogt6jh, gt-opkfch).
// A published pair whose bd pin's schema level cannot be read is one such
// commit: the pass holds the unreadable item in place of the pair-ready item, so
// the images are unmeasured (gt-5f0kue, gt-gyeeni).
func TestPairReadyImagesAnswerForAnUnreadableCommit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		arm  func(*pairFixture)
	}{
		{
			name: "the bd pin's schema level cannot be read",
			arm: func(fx *pairFixture) {
				fx.check.skew = &pairReadySkewReads{
					LevelAt:  func(context.Context, string) (int, error) { return 0, errors.New("the clone cannot read that commit") },
					Database: func(context.Context) (int, error) { return pairSchemaLevel, nil },
				}
			},
		},
		{
			name: "the images registry cannot be read",
			arm:  func(fx *pairFixture) { fx.reg = &fakePairRegistry{err: errors.New("registry unreachable")} },
		},
		{
			name: "the comparison with the running commit cannot be read",
			arm:  func(fx *pairFixture) { fx.api.compares = nil },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			tc.arm(fx)
			fx.run(pairT0)

			items := fx.check.observed()
			require.Len(t, items, 1, "the unreadable read raised %v; want the check's unreadable item", pairSkewItemKinds(items))
			require.Equal(t, attention.KindDeployPairUnreadable, items[0].Kind, "the fixture did not drive an unreadable read")

			failed, published := fx.check.imagesAnswerFor("gastown", pairGreen)
			assert.False(t, failed, "a commit the check could not read answered failed")
			assert.False(t, published, "a commit the check could not read answered published, so the sweep would read it as a success")
		})
	}
}

// pairBdTree is the listing git prints for bd's migrations directory at a commit
// whose migrations run from 0001 to last: bd's three non-migration files beside
// them, as the pinned bd commit holds them.
func pairBdTree(last int) []string {
	names := []string{"README.md", "ignored", "nondeterminism-allowlist.txt"}
	for n := 1; n <= last; n++ {
		names = append(names, fmt.Sprintf("%04d_migration.up.sql", n))
	}
	return names
}

// pairTreeRun is the git seam under the production lister: ls-tree prints names
// under the migrations directory, NUL-terminated as bdskew reads them. Any other
// git call fails the test.
func pairTreeRun(t *testing.T, names []string) func(context.Context, string, ...string) ([]byte, error) {
	t.Helper()
	var out strings.Builder
	for _, name := range names {
		out.WriteString(bdskew.MigrationsDir + "/" + name + "\x00")
	}
	return func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if !assert.Contains(t, args, "ls-tree", "the lister asked git for something other than a listing: %v", args) {
			return nil, errors.New("not a listing")
		}
		return []byte(out.String()), nil
	}
}

// TestPairReadyReadsTheLevelOfARealBdTree: the level of the real bd tree, read
// through the pass, is 67 with bd's three non-migration files beside it, so the
// pair at a database of 67 raises the ready item and no unreadable item. Making
// bdskew read README.md as a migration turns it red, since the file then has no
// leading number. Changing the pass to ignore the level turns it red too.
func TestPairReadyReadsTheLevelOfARealBdTree(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.check.skew = pairReadySkewReadsAt(fx.town, pairTreeRun(t, pairBdTree(67)), func(context.Context) (pairReadySchemaStore, error) {
		return fakeSkewStore{level: 67}, nil
	})

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "a real bd tree at level 67 against a database at 67 raised %v; want the ready item only", pairSkewItemKinds(items))
	assert.Equal(t, attention.KindDeployPairReady, items[0].Kind)
}

// TestPairReadyReadsTheLevelOfARealBdTreeRefusesAnUnnumberedSQLName: the same bd
// tree with one more .up.sql name that has no migration number is refused, so
// the pass raises the unreadable item naming that file and no ready item.
func TestPairReadyReadsTheLevelOfARealBdTreeRefusesAnUnnumberedSQLName(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	names := append(pairBdTree(67), "x.up.sql")
	fx.check.skew = pairReadySkewReadsAt(fx.town, pairTreeRun(t, names), func(context.Context) (pairReadySchemaStore, error) {
		return fakeSkewStore{level: 67}, nil
	})

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "a bd tree with an unnumbered .up.sql name raised %v; want the unreadable item only", pairSkewItemKinds(items))
	assert.Equal(t, attention.KindDeployPairUnreadable, items[0].Kind)
	assert.Contains(t, items[0].Summary, "x.up.sql", "the item does not name the entry it refused")
}

// pairReadyTownDaemon is a daemon over town whose git seam records every
// directory it opens.
func pairReadyTownDaemon(town string) (*Daemon, map[string]daemonGit) {
	f := gitfake.New()
	opened := map[string]daemonGit{}
	d := &Daemon{config: &Config{TownRoot: town}}
	d.openGitFn = func(dir string) daemonGit {
		g := f.Open(dir).(daemonGit)
		opened[dir] = g
		return g
	}
	return d, opened
}

// TestPairReadyRigReadsTheRigBareClone: the production rig resolver reads the
// rig's bare clone at the one name for it, so the judge reads the daemon's own
// repository rather than one opened somewhere else.
func TestPairReadyRigReadsTheRigBareClone(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	require.NoError(t, os.MkdirAll(constants.RigBareRepoPath(filepath.Join(town, "gastown")), 0o755))
	d, opened := pairReadyTownDaemon(town)

	got := d.pairReadyRig("gastown", town, nil)

	bare := constants.RigBareRepoPath(filepath.Join(town, "gastown"))
	require.NotNil(t, got.Git, "the rig's bare clone was not opened")
	assert.Equal(t, opened[bare], got.Git, "the rig does not read its bare clone")
}

// TestPairReadyRigWithoutABareCloneHasNoClone: a rig the daemon keeps no clone
// for resolves with no clone, so the check compares through the API instead of
// calling every green unreadable.
func TestPairReadyRigWithoutABareCloneHasNoClone(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	d, opened := pairReadyTownDaemon(town)

	got := d.pairReadyRig("gastown", town, nil)

	bare := constants.RigBareRepoPath(filepath.Join(town, "gastown"))
	assert.Nil(t, got.Git, "a rig with no bare clone resolved to one")
	_, openedClone := opened[bare]
	assert.False(t, openedClone, "a rig with no bare clone had its clone opened")
}

// TestPairReadyJudgesThroughForgejoWithNoClone: a rig with no local clone is
// judged by the Forgejo comparison, and the item says the comparison was read
// there.
func TestPairReadyJudgesThroughForgejoWithNoClone(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.git = nil

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "the check raised %d items, want one", len(items))
	assert.Equal(t, attention.KindDeployPairReady, items[0].Kind)
	assert.Contains(t, items[0].Summary, "3 commits ahead of the running commit")
	assert.Contains(t, items[0].Summary, pairReadyNoCloneNote, "the item does not say it was compared with Forgejo")
	assert.Equal(t, 2, fx.api.compareCalls, "the fallback made %d comparisons, want 2", fx.api.compareCalls)
}

// TestPairReadyNoCloneComparisonFailureRaisesTheUnreadableItem: a rig with no
// clone whose Forgejo comparison fails is unreadable, not read as no pair.
func TestPairReadyNoCloneComparisonFailureRaisesTheUnreadableItem(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.git = nil
	fx.api.compares = nil // no comparison fixture: every comparison fails

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "the check raised %d items, want the unreadable item only", len(items))
	assert.Equal(t, attention.KindDeployPairUnreadable, items[0].Kind)
	assert.Contains(t, items[0].Summary, "comparing green/"+pairGreen12+" with the running commit")
	assert.Equal(t, 1, fx.api.compareCalls, "a failed comparison was made %d times, want one", fx.api.compareCalls)
}

// TestPairReadyOneImageAloneRaisesNothing: a green commit with only one of its
// two images in the registry is not a pair, so nothing is raised and nothing is
// logged as a failure.
func TestPairReadyOneImageAloneRaisesNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		missing string
	}{
		{name: "daemon image alone", missing: imagevalues.PolecatImage},
		{name: "polecat image alone", missing: imagevalues.DaemonImage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			delete(fx.reg.(*fakePairRegistry).digests, tc.missing+"@"+pairGreen12)
			// The clone dates green at the read, since this case is about the
			// images alone and not about an unaged ref.
			fx.git = pairDatedClone{fx.git, pairT0}

			fx.run(pairT0)

			assert.Empty(t, fx.check.observed())
			assert.Empty(t, fx.logs)
		})
	}
}

// TestPairReadyClearsWhenRunningReachesTheGreenSha: once the running commit is
// the green commit, the item clears on the next read.
func TestPairReadyClearsWhenRunningReachesTheGreenSha(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)

	fx.writeRunning(t, pairGreen)
	fx.run(pairT0.Add(pairReadyInterval))

	assert.Empty(t, fx.check.observed())
}

// TestPairReadyOlderOrEqualGreenRaisesNothing: a green commit that is the
// running one, that the running one is ahead of, or that no commit separates
// from it is not newer, so the check raises nothing for it.
func TestPairReadyOlderOrEqualGreenRaisesNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		running string
		compare map[string]int
	}{
		{
			name:    "green is the running commit",
			running: pairGreen,
		},
		{
			name:    "running is ahead of green",
			running: pairRunning,
			compare: map[string]int{
				pairGreen + "..." + pairRunning: 2,
				pairRunning + "..." + pairGreen: 0,
			},
		},
		{
			// Both sides have commits the other lacks: the green commit is on a
			// branch that split from running, so it is not newer than running.
			name:    "green diverged from running",
			running: pairRunning,
			compare: map[string]int{
				pairGreen + "..." + pairRunning: 2,
				pairRunning + "..." + pairGreen: 3,
			},
		},
		{
			name:    "no commit separates green from running",
			running: pairRunning,
			compare: map[string]int{
				pairGreen + "..." + pairRunning: 0,
				pairRunning + "..." + pairGreen: 0,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.writeRunning(t, tc.running)
			if tc.compare != nil {
				fx.api.compares = tc.compare
			}

			fx.run(pairT0)

			assert.Empty(t, fx.check.observed())
			assert.Empty(t, fx.logs)
		})
	}
}

// TestPairReadyFailedReadAlarmsTheQueue: every way a read can fail keeps the
// pair the rig held (an unanswered read is not an absent pair), logs why, and
// raises the check's own unreadable item. A failed read that only logged would
// leave a broken check reading in the queue exactly like a town with no pair.
func TestPairReadyFailedReadAlarmsTheQueue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		apply   func(t *testing.T, fx *pairFixture)
		wantKey string
		want    string // what the unreadable item's summary says failed
	}{
		{
			name: "the registry read fails",
			apply: func(_ *testing.T, fx *pairFixture) {
				fx.reg = &fakePairRegistry{err: errors.New("the registry answered HTTP 503")}
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "HTTP 503",
		},
		{
			name: "the branch listing fails",
			apply: func(_ *testing.T, fx *pairFixture) {
				fx.api.branchErr = errors.New("forgejo answered 500")
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "forgejo answered 500",
		},
		{
			name: "a comparison fails",
			apply: func(_ *testing.T, fx *pairFixture) {
				delete(fx.api.compares, pairRunning+"..."+pairGreen)
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "green/" + pairGreen12,
		},
		{
			name: "the comparison that says green is newer fails",
			apply: func(_ *testing.T, fx *pairFixture) {
				delete(fx.api.compares, pairGreen+"..."+pairRunning)
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "green/" + pairGreen12,
		},
		{
			name: "the polecat image read fails",
			apply: func(_ *testing.T, fx *pairFixture) {
				fx.reg = &fakePairRegistry{
					digests:   fx.reg.(*fakePairRegistry).digests,
					err:       errors.New("the registry answered HTTP 503"),
					failImage: imagevalues.PolecatImage,
				}
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "HTTP 503",
		},
		{
			name: "the values file does not parse",
			apply: func(t *testing.T, fx *pairFixture) {
				path := imagevalues.PathIn(filepath.Join(fx.town, "gastown"))
				require.NoError(t, os.WriteFile(path, []byte("commit: [unclosed\n"), 0o600))
			},
			wantKey: "deploy-pair-unreadable:town:running-commit",
			want:    "values file",
		},
		{
			name: "the commit line is not a full commit",
			apply: func(t *testing.T, fx *pairFixture) {
				fx.writeRunningRaw(t, pairGreen12)
			},
			wantKey: "deploy-pair-unreadable:town:running-commit",
			want:    "not a full 40-character lowercase commit",
		},
		{
			name: "a green branch names another commit",
			apply: func(_ *testing.T, fx *pairFixture) {
				fx.api.branches[0].Commit.ID = pairOther
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "which its name does not carry",
		},
		{
			name: "the rig cannot be resolved",
			apply: func(_ *testing.T, fx *pairFixture) {
				fx.rigErr = errors.New("rig gastown names no merge_queue.forgejo remote_url")
			},
			wantKey: "deploy-pair-unreadable:rig:gastown",
			want:    "names no merge_queue.forgejo remote_url",
		},
		{
			name: "the values file is gone",
			apply: func(t *testing.T, fx *pairFixture) {
				require.NoError(t, os.Remove(imagevalues.PathIn(filepath.Join(fx.town, "gastown"))))
			},
			wantKey: "deploy-pair-unreadable:town:running-commit",
			want:    "no values file",
		},
		{
			name: "the image rigs cannot be named",
			apply: func(_ *testing.T, fx *pairFixture) {
				fx.rigsErr = errors.New("image rig ghost is not a known rig")
			},
			wantKey: "deploy-pair-unreadable:town:rigs",
			want:    "is not a known rig",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.run(pairT0)
			require.Len(t, fx.check.observed(), 1)

			tc.apply(t, fx)
			fx.logs = nil
			fx.run(pairT0.Add(pairReadyInterval))

			items := fx.check.observed()
			require.Len(t, items, 2, "a failed read must keep the pair and raise its own item")
			assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key, "a failed read cleared the pair the rig held")
			unreadable := items[1]
			assert.Equal(t, tc.wantKey, unreadable.Key)
			assert.Equal(t, attention.KindDeployPairUnreadable, unreadable.Kind)
			assert.Equal(t, attention.SeverityLow, unreadable.Severity)
			assert.Contains(t, unreadable.Summary, tc.want, "the unreadable item does not say what failed")
			assert.NotContains(t, unreadable.Summary, pairToken)
			assert.NotEmpty(t, fx.logs, "a failed read was not logged")
		})
	}
}

// TestPairReadyFailedReadsForgetWhatItHeld: a read that keeps failing stops
// vouching for the pair it last raised. Before the bound the pair is kept and
// the unreadable item explains why it is not being judged; at the bound the
// stale pair is dropped, so an item that is never confirmed does not outlive
// the check that raised it.
func TestPairReadyFailedReadsForgetWhatItHeld(t *testing.T) {
	t.Parallel()
	t.Run("a rig's failed reads", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 1)
		fx.reg = &fakePairRegistry{err: errors.New("the registry answered HTTP 503")}

		for i := 1; i < pairReadyForgetAfter; i++ {
			fx.run(pairT0.Add(time.Duration(i) * pairReadyInterval))
			items := fx.check.observed()
			require.Len(t, items, 2, "the pair was dropped before the failure bound")
			assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
		}

		fx.run(pairT0.Add(pairReadyForgetAfter * pairReadyInterval))
		items := fx.check.observed()
		require.Len(t, items, 1, "a stale pair outlived the failure bound")
		assert.Equal(t, "deploy-pair-unreadable:rig:gastown", items[0].Key)
	})

	t.Run("the town's failed reads", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 1)
		require.NoError(t, os.Remove(imagevalues.PathIn(filepath.Join(fx.town, "gastown"))))

		for i := 1; i < pairReadyForgetAfter; i++ {
			fx.run(pairT0.Add(time.Duration(i) * pairReadyInterval))
			assert.Len(t, fx.check.observed(), 2, "the pair was dropped before the failure bound")
		}

		fx.run(pairT0.Add(pairReadyForgetAfter * pairReadyInterval))
		items := fx.check.observed()
		require.Len(t, items, 1, "a stale pair outlived the failure bound")
		assert.Equal(t, "deploy-pair-unreadable:town:running-commit", items[0].Key)
	})

	// A read that answers resets the count: failures on either side of a success
	// do not add up to the bound.
	t.Run("a success resets the count", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		good := fx.reg
		fx.run(pairT0)
		fx.reg = &fakePairRegistry{err: errors.New("the registry answered HTTP 503")}
		fx.run(pairT0.Add(pairReadyInterval))
		fx.run(pairT0.Add(2 * pairReadyInterval))
		require.Len(t, fx.check.observed(), 2)

		fx.reg = good
		fx.run(pairT0.Add(3 * pairReadyInterval))
		require.Len(t, fx.check.observed(), 1, "a successful read did not clear the unreadable item")

		fx.reg = &fakePairRegistry{err: errors.New("the registry answered HTTP 503")}
		fx.run(pairT0.Add(4 * pairReadyInterval))
		fx.run(pairT0.Add(5 * pairReadyInterval))
		assert.Len(t, fx.check.observed(), 2, "the failure count did not reset on a successful read")
	})
}

// TestPairReadyReadsTheGreensWithOneRefsCall: a repository holds 300 branches
// that are not green beside two green ones. The check reads the greens with one
// refs call under the green/ prefix, not by paging every branch, and judges both.
func TestPairReadyReadsTheGreensWithOneRefsCall(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	for i := range 300 {
		fx.api.branches = append(fx.api.branches, forgejo.Branch{Name: "feature/" + strconv.Itoa(i)})
	}
	fx.api.branches = append(fx.api.branches, pairBranch(pairOther))
	fx.api.compares[pairOther+"..."+pairRunning] = 0
	fx.api.compares[pairRunning+"..."+pairOther] = 7
	reg := fx.reg.(*fakePairRegistry)
	reg.digests[imagevalues.DaemonImage+"@"+pairOther12] = digestOf([]byte("other daemon"))
	reg.digests[imagevalues.PolecatImage+"@"+pairOther12] = digestOf([]byte("other polecat"))

	fx.run(pairT0)

	assert.Equal(t, []string{"green/"}, fx.api.refsQueries, "the greens were not read with one refs call under green/")
	var keys []string
	for _, item := range fx.check.observed() {
		keys = append(keys, item.Key)
	}
	assert.ElementsMatch(t, []string{
		"deploy-pair-ready:gastown:" + pairGreen12,
		"deploy-pair-ready:gastown:" + pairOther12,
	}, keys, "a green the refs call returned was not judged")
}

// TestPairReadyA404ReadsAsNoGreenRefs: a repository with no green refs answers
// 404 to the refs call. A wrong or moved repository name answers it too, so the
// answer is believed only when a read of the repository succeeds: then the pair
// the rig held is cleared and no unreadable item is raised. An unreadable
// repository, and any other refusal, keeps the pair and raises the unreadable
// item.
func TestPairReadyA404ReadsAsNoGreenRefs(t *testing.T) {
	t.Parallel()
	refusal := func(status int) error {
		return &forgejo.APIError{Method: http.MethodGet, Path: "/repos/town/gastown/git/refs/heads/green/", StatusCode: status, Body: "refused"}
	}
	t.Run("a 404 reads as no green refs", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 1)

		fx.api.branchErr = refusal(http.StatusNotFound)
		fx.run(pairT0.Add(pairReadyInterval))

		assert.Empty(t, fx.check.observed(), "a repository with no green refs kept the pair it held or raised an item")
	})
	t.Run("a 404 for a repository that is not readable raises the unreadable item and does not clear the held pair", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 1)

		fx.api.branchErr = refusal(http.StatusNotFound)
		fx.api.repoErr = refusal(http.StatusNotFound)
		fx.run(pairT0.Add(pairReadyInterval))

		items := fx.check.observed()
		require.Len(t, items, 2, "an unreadable repository cleared the pair the rig held")
		assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
		assert.Equal(t, "deploy-pair-unreadable:rig:gastown", items[1].Key)
		assert.Contains(t, items[1].Summary, "town/gastown")
	})
	t.Run("any other status is an unreadable listing", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 1)

		fx.api.branchErr = refusal(http.StatusForbidden)
		fx.run(pairT0.Add(pairReadyInterval))

		items := fx.check.observed()
		require.Len(t, items, 2, "a refused listing cleared the pair the rig held")
		assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
		assert.Equal(t, "deploy-pair-unreadable:rig:gastown", items[1].Key)
		assert.Contains(t, items[1].Summary, "403")
	})
}

// TestPairReadyReadsTheRepositoryOnlyAfterA404: a 404 from the refs listing is
// the only thing a repository read disambiguates. A listing that answers is
// judged with no repository read, so a repository read that would fail cannot
// fail that pass; a 404 costs one read, not one per pass (gt-zuovzb).
func TestPairReadyReadsTheRepositoryOnlyAfterA404(t *testing.T) {
	t.Parallel()
	t.Run("a good listing reads no repository and judges the greens", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.api.repoErr = errors.New("the repository is not readable")

		fx.run(pairT0)

		assert.Equal(t, 0, fx.api.repoReads, "a green listing that answered still read the repository")
		require.Len(t, fx.check.observed(), 1, "a repository read failed a pass whose green listing answered")
		assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, fx.check.observed()[0].Key)
	})
	t.Run("a 404 from the listing reads the repository once", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.api.branchErr = &forgejo.APIError{Method: http.MethodGet, Path: "/repos/town/gastown/git/refs/heads/green/", StatusCode: http.StatusNotFound, Body: "refused"}

		fx.run(pairT0)

		assert.Equal(t, 1, fx.api.repoReads, "a 404 from the listing was not checked with exactly one repository read")
	})
}

// TestPairReadyOneBranchsFailedReadKeepsThePass: a comparison or image read
// that fails on one branch makes the pass incomplete, not failed. The pairs it
// already confirmed are still raised, and a branch it could not judge keeps the
// pair it last held: one branch's failure cannot discard the pass.
func TestPairReadyOneBranchsFailedReadKeepsThePass(t *testing.T) {
	t.Parallel()
	t.Run("the pairs the pass confirmed are kept", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		// A second green commit whose first comparison has no fixture, so it
		// fails after the first branch's pair was confirmed.
		fx.api.branches = append(fx.api.branches, pairBranch(pairOther))

		fx.run(pairT0)

		items := fx.check.observed()
		require.Len(t, items, 2, "one branch's failed read discarded the pass's confirmed pair")
		assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
		assert.Equal(t, attention.KindDeployPairUnreadable, items[1].Kind)
		assert.Contains(t, items[1].Summary, "green/"+pairOther12)
	})

	t.Run("a branch the pass did not judge keeps the pair it held", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.api.branches = append(fx.api.branches, pairBranch(pairOther))
		fx.api.compares[pairOther+"..."+pairRunning] = 0
		fx.api.compares[pairRunning+"..."+pairOther] = 7
		fx.reg.(*fakePairRegistry).digests[imagevalues.DaemonImage+"@"+pairOther12] = digestOf([]byte("other daemon"))
		fx.reg.(*fakePairRegistry).digests[imagevalues.PolecatImage+"@"+pairOther12] = digestOf([]byte("other polecat"))
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 2)

		// The second branch's comparison now fails: its held pair is not judged,
		// so it stays, beside the unreadable item.
		delete(fx.api.compares, pairRunning+"..."+pairOther)
		fx.run(pairT0.Add(pairReadyInterval))

		items := fx.check.observed()
		require.Len(t, items, 3, "a pair the pass could not judge was cleared")
		assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
		assert.Equal(t, "deploy-pair-ready:gastown:"+pairOther12, items[1].Key)
		assert.Equal(t, attention.KindDeployPairUnreadable, items[2].Kind)
		assert.Contains(t, items[2].Summary, "green/"+pairOther12)
	})
}

// TestPairReadyKindsHaveTheirOwnCollector: the pair items and the check's
// unreadable items are two kinds from one read, so each has a collector of its
// own. Each collector returns only its kind, and a failed collector keeps only
// the previous items of its kind (gt-4nlpw8).
func TestPairReadyKindsHaveTheirOwnCollector(t *testing.T) {
	t.Parallel()
	ready := attention.Item{Key: "deploy-pair-ready:gastown:" + pairGreen12, Kind: attention.KindDeployPairReady}
	unreadable := attention.Item{Key: "deploy-pair-unreadable:rig:gastown", Kind: attention.KindDeployPairUnreadable}
	s := &attentionSources{pairReady: func() []attention.Item {
		return []attention.Item{ready, unreadable}
	}}

	var collectors []attentionCollector
	for _, c := range s.collectors() {
		if c.kind == attention.KindDeployPairReady || c.kind == attention.KindDeployPairUnreadable {
			collectors = append(collectors, c)
		}
	}
	require.Len(t, collectors, 2, "each kind the pair check raises needs a collector of its own")

	want := map[attention.Kind]attention.Item{
		attention.KindDeployPairReady:      ready,
		attention.KindDeployPairUnreadable: unreadable,
	}
	prev := attention.State{Items: []attention.Item{ready, unreadable}}
	for _, c := range collectors {
		items, err := c.collect(context.Background())
		require.NoError(t, err)
		require.Len(t, items, 1, "collector %s returned %d items, want only its own kind", c.kind, len(items))
		assert.Equal(t, want[c.kind], items[0])

		kept := c.kept(prev)
		require.Len(t, kept, 1, "collector %s kept %d items, want only its own kind", c.kind, len(kept))
		assert.Equal(t, c.kind, kept[0].Kind)
	}
}

// TestPairReadyRunningCommitRefusesAnInvalidCommit: the commit line is compared
// against green branch names, so a value that is not a full lowercase commit
// matches nothing and would raise silence. imagevalues refuses such a file at
// parse time, and the check raises its unreadable item rather than comparing
// the value.
func TestPairReadyRunningCommitRefusesAnInvalidCommit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		commitLine string
		want       string
	}{
		{name: "a short commit", commitLine: pairGreen12, want: "not a full 40-character lowercase commit"},
		{name: "an upper-case commit", commitLine: strings.ToUpper(pairGreen), want: "not a full 40-character lowercase commit"},
		{name: "an empty commit", commitLine: `""`, want: "has no commit line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.writeRunningRaw(t, tc.commitLine)

			_, err := pairReadyRunningCommit(fx.town)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)

			fx.run(pairT0)
			items := fx.check.observed()
			require.Len(t, items, 1)
			assert.Equal(t, "deploy-pair-unreadable:town:running-commit", items[0].Key)
			assert.Equal(t, attention.KindDeployPairUnreadable, items[0].Kind)
		})
	}
}

// TestPairReadyIsDueOnTheIntervalOnly: between reads the check does nothing, so
// a registry that has since lost the pair is not read until the interval is up.
func TestPairReadyIsDueOnTheIntervalOnly(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)

	fx.reg = &fakePairRegistry{}
	fx.run(pairT0.Add(time.Minute))
	assert.Len(t, fx.check.observed(), 1, "the check read before its interval was up")

	fx.run(pairT0.Add(pairReadyInterval))
	assert.Empty(t, fx.check.observed(), "the check did not read once its interval was up")
}

// TestPairReadyInterval: the check reads on every recovery heartbeat, so a pair
// is announced on the heartbeat after its images finish. The bound row reads
// both constants, so setting the interval back to a quarter hour turns it red.
func TestPairReadyInterval(t *testing.T) {
	t.Parallel()

	// The row pins the interval against the heartbeat it rides on: a throttle
	// longer than the heartbeat leaves a finished pair unread for whole beats.
	rows := []struct {
		name      string
		interval  time.Duration
		heartbeat time.Duration
	}{
		{"pair-ready check", pairReadyInterval, config.DefaultRecoveryHeartbeatInterval},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.interval > row.heartbeat {
				t.Errorf("the %s reads every %v, slower than the recovery heartbeat's %v", row.name, row.interval, row.heartbeat)
			}
		})
	}

	// The check itself reads three minutes after its last read and not two, so
	// a pair published in between is announced on the next heartbeat.
	t.Run("two minutes throttles, three reads", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.run(pairT0)
		require.Len(t, fx.check.observed(), 1)

		fx.reg = &fakePairRegistry{}
		fx.run(pairT0.Add(2 * time.Minute))
		assert.Len(t, fx.check.observed(), 1, "the check read 2 minutes after its last read")

		fx.run(pairT0.Add(3 * time.Minute))
		assert.Empty(t, fx.check.observed(), "the check did not read 3 minutes after its last read")
	})
}

// pairHandlerTransport answers each request in process, so the registry fixture
// opens no socket.
type pairHandlerTransport struct{ h http.Handler }

func (t pairHandlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

// pairRegistryHandler serves manifests by request path. status, when set,
// answers every request with that status. auth records the credential each
// request carried.
type pairRegistryHandler struct {
	manifests map[string][]byte
	status    int
	auth      []string
}

func (h *pairRegistryHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if user, token, ok := r.BasicAuth(); ok {
		h.auth = append(h.auth, user+":"+token)
	}
	if h.status != 0 {
		w.WriteHeader(h.status)
		return
	}
	body, ok := h.manifests[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Docker-Content-Digest", digestOf(body))
	_, _ = w.Write(body)
}

// TestPairReadyTokenNeverReachesLogOrItem: the production registry read sends
// the viewer's credential and the check's log and items carry none of it, on a
// read that succeeds and on one that fails.
func TestPairReadyTokenNeverReachesLogOrItem(t *testing.T) {
	t.Parallel()
	daemonBody := []byte(`{"schemaVersion":2,"daemon":true}`)
	polecatBody := []byte(`{"schemaVersion":2,"polecat":true}`)
	handler := &pairRegistryHandler{manifests: map[string][]byte{
		"/v2/bot-registry/" + imagevalues.DaemonImage + "/manifests/" + pairGreen12:  daemonBody,
		"/v2/bot-registry/" + imagevalues.PolecatImage + "/manifests/" + pairGreen12: polecatBody,
	}}
	reader := pairReadyTagReader{
		reg:   imagevalues.Registry{Scheme: "http", Host: "127.0.0.1:5001", Owner: "bot-registry"},
		user:  pairUser,
		token: pairToken,
		hc:    &http.Client{Transport: pairHandlerTransport{handler}},
	}

	t.Run("a pair that reads", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		fx.reg = reader

		fx.run(pairT0)

		items := fx.check.observed()
		require.Len(t, items, 1)
		assert.Contains(t, items[0].Summary, digestOf(daemonBody))
		assert.Contains(t, items[0].Summary, digestOf(polecatBody))
		assert.NotContains(t, items[0].Summary, pairToken)
		assert.NotContains(t, strings.Join(fx.logs, "\n"), pairToken)
		assert.Equal(t, []string{pairUser + ":" + pairToken, pairUser + ":" + pairToken}, handler.auth,
			"the registry was not read with the viewer's credential")
	})

	t.Run("a registry that fails", func(t *testing.T) {
		t.Parallel()
		fx := newPairFixture(t)
		failing := &pairRegistryHandler{status: http.StatusInternalServerError}
		fx.reg = pairReadyTagReader{
			reg:   reader.reg,
			user:  pairUser,
			token: pairToken,
			hc:    &http.Client{Transport: pairHandlerTransport{failing}},
		}

		fx.run(pairT0)

		items := fx.check.observed()
		require.Len(t, items, 1, "a failed registry read raised no unreadable item")
		assert.Equal(t, attention.KindDeployPairUnreadable, items[0].Kind)
		assert.NotContains(t, items[0].Summary, pairToken)
		require.NotEmpty(t, fx.logs, "the failed read was not logged")
		assert.NotContains(t, strings.Join(fx.logs, "\n"), pairToken)
	})
}

const (
	pairImagesRun  = int64(14757)
	pairImagesJob  = int64(311)
	pairImagesLine = "Error: rig devops pin fc7615ec3b0b is 44 commits behind main, over the 40-commit bound"
)

// setImagesRun makes the fixture's images workflow hold one run for sha: the
// run is the newest, and its only job reports the same status, so a succeeded
// run clears what a failed one raised.
func (fx *pairFixture) setImagesRun(sha, status string) {
	if fx.api.jobs == nil {
		fx.api.jobs = map[int64][]forgejo.ActionRunJob{}
	}
	if fx.api.logs == nil {
		fx.api.logs = map[int64]string{}
	}
	run := forgejo.ActionRun{
		ID: pairImagesRun, CommitSHA: sha, WorkflowID: pairReadyImagesWorkflow, Status: status,
	}
	// Runs are listed newest first, so the run this helper set is the one the
	// scan judges even when a case adds more behind it.
	fx.api.runs = append([]forgejo.ActionRun{run}, fx.api.runs...)
	fx.api.jobs[pairImagesRun] = []forgejo.ActionRunJob{
		{ID: pairImagesJob, RunID: pairImagesRun, Name: "images", Status: status},
	}
	fx.api.logs[pairImagesJob] = "[preflight] checking the pins\n" + pairImagesLine + "\n"
}

// TestImagesFailedRaisesAnItemForAFailedRun: an images run that ended failed or
// canceled for a green commit newer than the running one raises one item
// naming the commit and the first Error: line of the job it ran. The registry
// holds nothing, which is what a failed build leaves behind.
func TestImagesFailedRaisesAnItemForAFailedRun(t *testing.T) {
	t.Parallel()
	for _, status := range []string{deployRunFailed, deployRunCancelled} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.reg = &fakePairRegistry{}
			fx.setImagesRun(pairGreen, status)

			fx.run(pairT0)

			items := fx.check.observed()
			require.Len(t, items, 1)
			it := items[0]
			assert.Equal(t, attention.KindImagesFailed, it.Kind)
			assert.Equal(t, "images-failed:gastown:"+pairGreen12, it.Key)
			assert.Equal(t, "gastown", it.Rig)
			assert.Equal(t, pairGreen, it.SHA)
			assert.Contains(t, it.Summary, pairGreen12, "the item does not name the commit")
			assert.Contains(t, it.Summary, pairImagesLine, "the item does not carry the Error line")
			assert.Equal(t, attention.RuleImagesFailed, attention.RuleFor(it))
			require.NotEmpty(t, fx.api.runsQueries, "the images runs were not read")
			assert.Equal(t, pairReadyImagesWorkflow, fx.api.runsQueries[0].WorkflowID)
			assert.Equal(t, pairGreen, fx.api.runsQueries[0].HeadSHA)
			assert.Empty(t, fx.api.runsQueries[0].Event, "the run was looked up for one event, not every event")
		})
	}
}

// TestImagesFailedIsOneItemAndASuccessClearsIt: the item is keyed by the
// commit, so a second scan keeps one and does not duplicate it, and a later
// green run of the same commit clears it.
func TestImagesFailedIsOneItemAndASuccessClearsIt(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)

	fx.run(pairT0.Add(pairReadyInterval))
	items := fx.check.observed()
	require.Len(t, items, 1, "a second scan duplicated the failed build")
	assert.Equal(t, "images-failed:gastown:"+pairGreen12, items[0].Key)

	fx.setImagesRun(pairGreen, deployRunSucceeded)
	fx.run(pairT0.Add(2 * pairReadyInterval))

	assert.Empty(t, fx.check.observed(), "a green run for the commit did not clear the item")
}

// TestImagesFailedStandsWhileTheRerunIsInFlight: a new run that has not
// finished is no answer, so the failure the check last raised for the commit
// stands until the run settles. Clearing it when the re-run starts would report
// a fix nobody has seen yet.
func TestImagesFailedStandsWhileTheRerunIsInFlight(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)

	fx.setImagesRun(pairGreen, forgejo.RunStatusRunning)
	fx.run(pairT0.Add(pairReadyInterval))

	items := fx.check.observed()
	require.Len(t, items, 1, "an in-flight re-run cleared the item it has not answered yet")
	assert.Equal(t, attention.KindImagesFailed, items[0].Kind)

	fx.setImagesRun(pairGreen, deployRunSucceeded)
	fx.run(pairT0.Add(2 * pairReadyInterval))
	assert.Empty(t, fx.check.observed())
}

// TestImagesFailedWithAnUnreadableLogStillRaises: the run ended failed, which
// the scan knows whatever the log says, so every way of not reading the log
// still raises the item and says the log could not be read rather than passing
// for a build that did not fail.
func TestImagesFailedWithAnUnreadableLogStillRaises(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		apply func(fx *pairFixture)
		want  string
	}{
		{
			name:  "the run's jobs cannot be listed",
			apply: func(fx *pairFixture) { fx.api.jobsErr = errors.New("forgejo answered 500 on the job list") },
			want:  `the job log could not be read: log: "forgejo answered 500 on the job list"`,
		},
		{
			name:  "the job's log cannot be read",
			apply: func(fx *pairFixture) { fx.api.logErr = errors.New("forgejo answered 404 on the log") },
			want:  `the job log could not be read: log: "forgejo answered 404 on the log"`,
		},
		{
			name:  "the run names no job",
			apply: func(fx *pairFixture) { fx.api.jobs = nil },
			want:  "no failed job found, so no log was read",
		},
		{
			name:  "the log names no Error: line",
			apply: func(fx *pairFixture) { fx.api.logs[pairImagesJob] = "step failed\n" },
			want:  "the job log names no Error: line",
		},
		{
			// The run failed but the API marked no job failed. The check does not
			// read an arbitrary job's log for the reason, so it says none was found.
			name: "the run marks no job failed",
			apply: func(fx *pairFixture) {
				fx.api.jobs[pairImagesRun] = []forgejo.ActionRunJob{
					{ID: pairImagesJob, RunID: pairImagesRun, Name: "images", Status: deployRunSucceeded},
				}
			},
			want: "no failed job found, so no log was read",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.reg = &fakePairRegistry{}
			fx.setImagesRun(pairGreen, deployRunFailed)
			tc.apply(fx)

			fx.run(pairT0)

			items := fx.check.observed()
			require.Len(t, items, 1)
			assert.Equal(t, attention.KindImagesFailed, items[0].Kind)
			assert.Contains(t, items[0].Summary, tc.want)
			assert.Contains(t, items[0].Summary, pairGreen12)
		})
	}
}

// TestImagesFailedRefusesARunForAnotherCommit: the run list is asked for one
// commit, and a run it returns for another is not that commit's verdict. A
// filter a server ignores must not put another commit's failure in the queue.
func TestImagesFailedRefusesARunForAnotherCommit(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairOther, deployRunFailed)
	// A server that ignores the filter answers this commit's listing with the
	// other commit's failed run.
	fx.api.ignoreFilter = true

	fx.run(pairT0)

	assert.Empty(t, fx.check.observed(), "a failed run for another commit raised an item for this one")
}

// TestImagesFailedAbsentRunKeepsItsItem: a run list with no run for the commit
// is no answer, so the failure raised for it stands until a successful run
// clears it.
func TestImagesFailedAbsentRunKeepsItsItem(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)

	fx.api.runs = nil
	fx.run(pairT0.Add(pairReadyInterval))

	items := fx.check.observed()
	require.Len(t, items, 1, "a run list with no run for the commit cleared the failure")
	assert.Equal(t, attention.KindImagesFailed, items[0].Kind)
}

// TestImagesUnknownRaisesWhenTheRunListCannotBeRead: a run list that cannot be
// read says nothing about the commit, and it is not a clean commit. The commit
// gets one images-unknown item naming the error as quoted data; the rig is not
// marked unreadable, so the pass still answers for its other commits.
func TestImagesUnknownRaisesWhenTheRunListCannotBeRead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		apply func(fx *pairFixture)
		want  string
	}{
		{
			name:  "the run list fails",
			apply: func(fx *pairFixture) { fx.api.runErr = errors.New("forgejo answered 500 on the run list") },
			want:  `log: "forgejo answered 500 on the run list"`,
		},
		{
			name:  "the run list answers nothing",
			apply: func(fx *pairFixture) { fx.api.nilList = true },
			want:  `log: "the list is not there"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.reg = &fakePairRegistry{}
			tc.apply(fx)

			fx.run(pairT0)

			items := fx.check.observed()
			require.Len(t, items, 1, "an unreadable run list did not raise one unknown item")
			it := items[0]
			assert.Equal(t, attention.KindImagesUnknown, it.Kind)
			assert.Equal(t, "images-unknown:gastown:"+pairGreen12, it.Key)
			assert.Equal(t, pairGreen, it.SHA)
			assert.Equal(t, attention.RuleImagesUnknown, attention.RuleFor(it))
			assert.Contains(t, it.Summary, "images status unknown for "+pairGreen12+": the run list could not be read")
			assert.Contains(t, it.Summary, tc.want)
		})
	}
}

// TestImagesFailedRunListErrorKeepsWhatItHeld: after a failed run raised its
// item, a run list that then fails keeps that failed item, since the failure is
// still known, and raises the unknown item beside it, since the status is not.
func TestImagesFailedRunListErrorKeepsWhatItHeld(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)

	fx.api.runErr = errors.New("forgejo answered 500 on the run list")
	fx.run(pairT0.Add(pairReadyInterval))

	// observed is ordered by key, so the failed item (images-failed:) precedes
	// the unknown one (images-unknown:); the streak's own failed listing adds no
	// third item beside the unknown one.
	items := fx.check.observed()
	require.Len(t, items, 2, "an unreadable run list cleared the failure it had raised, or raised no unknown item")
	assert.Equal(t, attention.KindImagesFailed, items[0].Kind)
	assert.Equal(t, attention.KindImagesUnknown, items[1].Kind)
}

// TestImagesUnknownLogsOncePerStreak: a run list that keeps failing is logged
// when the streak starts and not on each read it stays failed. A readable list
// ends the streak, so the next failure is logged again.
func TestImagesUnknownLogsOncePerStreak(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	// The clone dates green at the read, so the one log this case counts is the
	// run list's.
	fx.git = pairDatedClone{fx.git, pairT0}
	fx.api.runErr = errors.New("forgejo answered 500 on the run list")

	fx.run(pairT0)
	fx.run(pairT0.Add(pairReadyInterval))
	fx.run(pairT0.Add(2 * pairReadyInterval))
	require.Len(t, fx.logs, 1, "a failing run list was logged on every read of its streak")
	require.Len(t, fx.check.observed(), 1, "the streak did not hold one unknown item")

	fx.api.runErr = nil
	fx.run(pairT0.Add(3 * pairReadyInterval))
	assert.Empty(t, fx.check.observed(), "a readable run list with no run for the commit did not clear the unknown item")

	fx.api.runErr = errors.New("forgejo answered 503 on the run list")
	fx.run(pairT0.Add(4 * pairReadyInterval))
	require.Len(t, fx.logs, 2, "a new streak after a readable list was not logged")
	assert.Contains(t, fx.logs[1], "503")
	require.Len(t, fx.check.observed(), 1)
}

// TestImagesUnknownIsClearedByAReadableList: the first readable run list answers
// the commit, whatever it says, so the unknown item goes: a succeeded run and an
// absent run clear it, and a failed run replaces it with the failed item.
func TestImagesUnknownIsClearedByAReadableList(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		apply func(fx *pairFixture)
		want  attention.Kind
	}{
		{
			name:  "a succeeded run",
			apply: func(fx *pairFixture) { fx.setImagesRun(pairGreen, deployRunSucceeded) },
		},
		{
			name:  "no run for the commit",
			apply: func(fx *pairFixture) { fx.api.runs = nil },
		},
		{
			name:  "a failed run",
			apply: func(fx *pairFixture) { fx.setImagesRun(pairGreen, deployRunFailed) },
			want:  attention.KindImagesFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.reg = &fakePairRegistry{}
			fx.api.runErr = errors.New("forgejo answered 500 on the run list")
			fx.run(pairT0)
			require.Len(t, fx.check.observed(), 1)

			fx.api.runErr = nil
			tc.apply(fx)
			fx.run(pairT0.Add(pairReadyInterval))

			items := fx.check.observed()
			if tc.want == "" {
				assert.Empty(t, items, "a readable run list left the unknown item standing")
				return
			}
			require.Len(t, items, 1, "the unknown item was not replaced by the readable answer")
			assert.Equal(t, tc.want, items[0].Kind)
		})
	}
}

// TestImagesFailedKeptByAnUnreadableRigIsNotReRead: a rig whose read fails keeps
// the failed item it held, and the failed run's answer with it, so the next
// readable read reuses the item instead of reading the job and its log again.
func TestImagesFailedKeptByAnUnreadableRigIsNotReRead(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)
	reads := fx.api.jobReads
	require.NotZero(t, reads, "the failed run's log was not read")

	fx.rigErr = errors.New("the rig's settings are unreadable")
	fx.run(pairT0.Add(pairReadyInterval))
	require.NotEmpty(t, fx.check.observed())

	fx.rigErr = nil
	fx.run(pairT0.Add(2 * pairReadyInterval))

	assert.Equal(t, reads, fx.api.jobReads, "a failed run kept through an unreadable read had its job or log read again")
	items := fx.check.observed()
	require.Len(t, items, 1)
	assert.Equal(t, attention.KindImagesFailed, items[0].Kind)
	assert.Contains(t, items[0].Summary, pairImagesLine)
}

// TestImagesFailedKeptByAPartialScanIsNotReRead: a scan that stops before the
// green commit keeps the failed item it held for that commit, and the failed
// run's answer with it, so the next full scan reuses the item instead of reading
// the job and its log again.
func TestImagesFailedKeptByAPartialScanIsNotReRead(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)
	reads := fx.api.jobReads
	require.NotZero(t, reads, "the failed run's log was not read")

	// Without the comparison the scan cannot judge the green commit, so it stops
	// there and keeps what it held for that commit.
	delete(fx.api.compares, pairGreen+"..."+pairRunning)
	fx.run(pairT0.Add(pairReadyInterval))
	require.NotEmpty(t, fx.check.observed(), "the partial scan dropped the failed item it could not judge")

	fx.api.compares[pairGreen+"..."+pairRunning] = 0
	fx.run(pairT0.Add(2 * pairReadyInterval))

	assert.Equal(t, reads, fx.api.jobReads, "a failed run kept through a partial scan had its job or log read again")
	items := fx.check.observed()
	require.Len(t, items, 1)
	assert.Equal(t, attention.KindImagesFailed, items[0].Kind)
}

// TestPairReadyDoesNotAskForRunsWhenThePairIsPublished: a commit whose pair is
// in the registry needs no run read, so a failed run for it raises nothing.
func TestPairReadyDoesNotAskForRunsWhenThePairIsPublished(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.setImagesRun(pairGreen, deployRunFailed)

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1)
	assert.Equal(t, attention.KindDeployPairReady, items[0].Kind)
	// The rig's go list streak lists the newest successful images runs, once and
	// with no commit; no read of the commit's own run is made.
	require.Len(t, fx.api.runsQueries, 1, "the streak's one listing is the only run read")
	assert.Empty(t, fx.api.runsQueries[0].HeadSHA, "a commit whose pair is published had its run read")
	assert.Equal(t, []string{deployRunSucceeded}, fx.api.runsQueries[0].Status)
}

// TestImagesFailedReadsAFailedRunsLogOnce: a failed run keeps its item across
// scans, so its job and log are read once rather than on every scan.
func TestImagesFailedReadsAFailedRunsLogOnce(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)
	reads := fx.api.jobReads
	require.NotZero(t, reads, "the failed run's log was not read")

	fx.run(pairT0.Add(pairReadyInterval))
	fx.run(pairT0.Add(2 * pairReadyInterval))

	assert.Equal(t, reads, fx.api.jobReads, "a failed run's job or log was read again on a later scan")
	items := fx.check.observed()
	require.Len(t, items, 1)
	assert.Contains(t, items[0].Summary, pairImagesLine)
}

// TestImagesFailedRereadsAnUnreadableLog: a log the check could not read is no
// answer to keep, so the next scan reads it again and names the Error line once
// it can.
func TestImagesFailedRereadsAnUnreadableLog(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.api.logErr = errors.New("forgejo answered 404 on the log")
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1)
	assert.Contains(t, fx.check.observed()[0].Summary, "the job log could not be read")

	fx.api.logErr = nil
	fx.run(pairT0.Add(pairReadyInterval))

	items := fx.check.observed()
	require.Len(t, items, 1)
	assert.Contains(t, items[0].Summary, pairImagesLine, "the log was not read again")
}

// TestImagesFailedQuotesTheLogLineAsData: the log is text a build writes, so the
// summary states its Error line quoted as CI output, with control characters
// dropped, double quotes made single, and the line capped at 160 characters.
func TestImagesFailedQuotesTheLogLineAsData(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "control characters and double quotes",
			line: "Error:\tthe\x07 pin \"drifted\"\x1b[0m",
			want: `log: "Error: the pin 'drifted'[0m"`,
		},
		{
			name: "a line past the cap",
			line: "Error: " + strings.Repeat("x", 300),
			want: `log: "Error: ` + strings.Repeat("x", 153) + `..."`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPairFixture(t)
			fx.reg = &fakePairRegistry{}
			fx.setImagesRun(pairGreen, deployRunFailed)
			fx.api.logs[pairImagesJob] = "[preflight] checking the pins\n" + tc.line + "\n"

			fx.run(pairT0)

			items := fx.check.observed()
			require.Len(t, items, 1)
			assert.Contains(t, items[0].Summary, tc.want)
		})
	}
}

// failedImagesItems runs the check on a failed images run for pairGreen whose
// job log is log, and returns the items it raised.
func failedImagesItems(t *testing.T, log string) []attention.Item {
	t.Helper()
	fx := newPairFixture(t)
	fx.reg = &fakePairRegistry{}
	fx.setImagesRun(pairGreen, deployRunFailed)
	fx.api.logs[pairImagesJob] = log
	fx.run(pairT0)
	return fx.check.observed()
}

// TestImagesErrorLineMatchesBothSpellings: buildkit prints its failure as
// "ERROR:" and the guards print theirs as "Error:", so either spelling names
// the line the item quotes, still first in log order.
func TestImagesErrorLineMatchesBothSpellings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, log, want string }{
		{"buildkit's ERROR line", "#3 ERROR: data.forgejo.org/oci/docker@sha256:7bf70dcb: not found", `log: "#3 ERROR: data.forgejo.org/oci/docker@sha256:7bf70dcb: not found"`},
		{"a guard's Error line before a later ERROR line", pairImagesLine + "\nERROR: failed to solve: process failed", `log: "` + pairImagesLine + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := failedImagesItems(t, tc.log)
			require.Len(t, items, 1)
			assert.Contains(t, items[0].Summary, tc.want)
		})
	}
}

// TestImagesErrorLineNeitherSpellingIsEmpty: a log with neither spelling (a
// lowercase "error:" is neither) names no reason, so the item still says so.
func TestImagesErrorLineNeitherSpellingIsEmpty(t *testing.T) {
	t.Parallel()
	items := failedImagesItems(t, "error: lowercase is neither spelling\nstep failed")
	require.Len(t, items, 1)
	assert.Contains(t, items[0].Summary, "the job log names no Error: line")
}

// TestPairReadyImagesFailureLineFallsBackWhenNoErrorLine: a failed images job
// that printed no "Error:" line still names its cause. The item quotes the last
// line the runner did not write before its "exit status N" line, the step that
// failed; else the first line beginning, after the runner timestamp, with a
// preflight prefix; and keeps the old sentence when neither is there.
func TestPairReadyImagesFailureLineFallsBackWhenNoErrorLine(t *testing.T) {
	t.Parallel()
	const stamp = "2026-11-30T22:56:44.945932995Z "
	for _, tc := range []struct{ name, log, line string }{
		{"a preflight success line before a later failure loses to the step that failed", stamp + "preflight: the green commit 92117bf5 is green, tag 92117bf50925\n" + stamp + "polecat-image: pin-drift guard: the image lacks modules\n" + stamp + "exit status 1\n", "polecat-image: pin-drift guard: the image lacks modules"},
		{"a preflight line with no exit status", stamp + "preflight: the pin a@sha256:1 cannot be checked\n", "preflight: the pin a@sha256:1 cannot be checked"},
		{"an imagepreflight line with no exit status", stamp + "imagepreflight: opening env: no such file\n", "imagepreflight: opening env: no such file"},
		{"a preflight line before exit status", stamp + "preflight: the pin a@sha256:1 cannot be checked\n" + stamp + "exit status 1\n", "preflight: the pin a@sha256:1 cannot be checked"},
		{"an imagepreflight line before exit status", stamp + "imagepreflight: opening env: no such file\n" + stamp + "exit status 1\n", "imagepreflight: opening env: no such file"},
		{"the last line before exit status", stamp + "Runner abc (version:v13) received task 1\n" + stamp + "gathering the pins\n" + stamp + "exit status 1\n", "gathering the pins"},
		{"a runner line before exit status is skipped", stamp + "building the daemon image\n" + stamp + "Runner abc (version:v13) starting job images\n" + stamp + "exit status 1\n", "building the daemon image"},
		{"an Error line still wins", stamp + "preflight: not the cause\n" + stamp + "Error: the real cause\n" + stamp + "exit status 1\n", "Error: the real cause"},
		{"a preflight word mid-line is no preflight line", stamp + "echo preflight: not at the start\n" + stamp + "exit status 1\n", "echo preflight: not at the start"},
		{"no line before exit status keeps the sentence", stamp + "Runner abc (version:v13) starting job images\n" + stamp + "exit status 1\n", ""},
		{"a non-numeric exit line is no exit status", stamp + "building\n" + stamp + "exit status one\n", ""},
		{"no exit status line keeps the sentence", stamp + "step failed\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := failedImagesItems(t, tc.log)
			require.Len(t, items, 1)
			if tc.line == "" {
				assert.Contains(t, items[0].Summary, "the job log names no Error: line")
				return
			}
			assert.Contains(t, items[0].Summary, `log: "`+stamp+tc.line+`"`)
		})
	}
}

// TestImagesFailedHasItsOwnCollector: a failed build is a third kind from the
// pair check's one read, so it needs a collector of its own to reach the queue
// and to survive a failed collector beside it.
func TestImagesFailedHasItsOwnCollector(t *testing.T) {
	t.Parallel()
	failed := attention.Item{Key: "images-failed:gastown:" + pairGreen12, Kind: attention.KindImagesFailed}
	s := &attentionSources{pairReady: func() []attention.Item { return []attention.Item{failed} }}

	var found bool
	for _, c := range s.collectors() {
		if c.kind != attention.KindImagesFailed {
			continue
		}
		found = true
		items, err := c.collect(context.Background())
		require.NoError(t, err)
		require.Len(t, items, 1)
		assert.Equal(t, failed, items[0])
		kept := c.kept(attention.State{Items: []attention.Item{failed}})
		require.Len(t, kept, 1)
		assert.Equal(t, attention.KindImagesFailed, kept[0].Kind)
	}
	assert.True(t, found, "no collector raises the images-failed kind, so its items never reach the queue")
}

// newPairSupersedeFixture is the rig at running with two greens: failed, whose
// images run ended failed and whose pair is missing, and ready, whose pair both
// images published. The clone is the rig's bare clone.
func newPairSupersedeFixture(t *testing.T, clone pairReadyGit, running, failed, ready string) *pairFixture {
	t.Helper()
	fx := newPairCloneFixture(t, clone, running, ready)
	fx.api.branches = []forgejo.Branch{pairBranch(failed), pairBranch(ready)}
	fx.setImagesRun(failed, deployRunFailed)
	return fx
}

// TestPairReadyClearsAFailedBuildSupersededByAReadyPair: a failed build for a
// green commit that is an ancestor of a ready green can never be rolled, so its
// items and its failed-run entry are dropped and only the ready item stands.
func TestPairReadyClearsAFailedBuildSupersededByAReadyPair(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fx := newPairSupersedeFixture(t, clone, c[0], c[1], c[2])

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "a superseded failed build raised %d items, want the ready one only", len(items))
	assert.Equal(t, "deploy-pair-ready:gastown:"+c[2][:12], items[0].Key)
	_, held := fx.check.failed[imagesFailedKey("gastown", c[1][:12])]
	assert.False(t, held, "the superseded failed build kept its failed-run entry")
}

// TestPairReadyKeepsAFailedBuildThatIsNotSuperseded: a failed build for a green
// commit that is not an ancestor of the ready green is not superseded, so its
// item and failed-run entry stand beside the ready item.
func TestPairReadyKeepsAFailedBuildThatIsNotSuperseded(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fx := newPairSupersedeFixture(t, clone, c[0], c[2], c[1])

	fx.run(pairT0)

	keys := pairItemKeys(fx.check.observed())
	assert.Contains(t, keys, "deploy-pair-ready:gastown:"+c[1][:12])
	assert.Contains(t, keys, "images-failed:gastown:"+c[2][:12], "a failed build not behind the ready green was dropped")
	_, held := fx.check.failed[imagesFailedKey("gastown", c[2][:12])]
	assert.True(t, held, "the unsuperseded failed build lost its failed-run entry")
}

// TestPairReadyDoesNotSupersedeByAGreenWhosePairIsMissing: a green commit whose
// pair is missing is not a ready green, so it supersedes nothing and the failed
// build behind it stands.
func TestPairReadyDoesNotSupersedeByAGreenWhosePairIsMissing(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fx := newPairSupersedeFixture(t, clone, c[0], c[1], c[2])
	fx.reg = &fakePairRegistry{}

	fx.run(pairT0)

	keys := pairItemKeys(fx.check.observed())
	assert.Contains(t, keys, "images-failed:gastown:"+c[1][:12], "a green with a missing pair superseded the failed build behind it")
	assert.NotContains(t, keys, "deploy-pair-ready:gastown:"+c[2][:12])
}

// TestPairReadyUnreadyGreenSupersedesNoFailedBuild: a newer green whose pair is
// published but whose pair-ready item is withheld, because its level is skewed,
// its level cannot be read or the ledger cannot be read, is not ready. The failed
// build behind it keeps its item and failed-run entry beside the green's own
// item, so a roll that is not ready still names the build that failed. Adding
// the green to the ready list before those reads turns each row red.
func TestPairReadyUnreadyGreenSupersedesNoFailedBuild(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	cases := map[string]struct {
		setup func(fx *pairFixture)
		own   string
	}{
		"skewed": {
			setup: func(fx *pairFixture) {
				fx.check.skew = &pairReadySkewReads{
					LevelAt:  func(context.Context, string) (int, error) { return 67, nil },
					Database: func(context.Context) (int, error) { return pairSchemaLevel, nil },
				}
			},
			own: pairReadySkewKey("gastown", c[2][:12]),
		},
		"level unreadable": {
			setup: func(fx *pairFixture) {
				fx.check.skew = &pairReadySkewReads{
					LevelAt:  func(context.Context, string) (int, error) { return 0, errors.New("the clone cannot read that commit") },
					Database: func(context.Context) (int, error) { return pairSchemaLevel, nil },
				}
			},
			own: pairReadySkewUnreadableKey("gastown", c[2][:12]),
		},
		"ledger unreadable": {
			setup: func(fx *pairFixture) {
				fx.check.ledger = pairRefusedLedger(update.ImageRecord{}, errors.New("the daemon image record images.json is damaged"))
			},
			own: "deploy-pair-unreadable:town:update-ledger",
		},
	}
	for name, tt := range cases {
		fx := newPairSupersedeFixture(t, clone, c[0], c[1], c[2])
		tt.setup(fx)

		fx.run(pairT0)

		keys := pairItemKeys(fx.check.observed())
		assert.Contains(t, keys, "images-failed:gastown:"+c[1][:12], name+": the failed build behind an unready green was dropped")
		assert.Contains(t, keys, tt.own, name+": the green's own item is missing")
		assert.NotContains(t, keys, "deploy-pair-ready:gastown:"+c[2][:12], name+": the green raised a ready item")
		_, held := fx.check.failed[imagesFailedKey("gastown", c[1][:12])]
		assert.True(t, held, name+": the failed build lost its failed-run entry")
	}
}

// pairAncestryFailClone is a clone whose ancestry read of failFrom fails, so a
// supersede pass cannot judge that green.
type pairAncestryFailClone struct {
	pairReadyGit
	failFrom string
}

func (c pairAncestryFailClone) IsAncestor(ancestor, descendant string) (bool, error) {
	if ancestor == c.failFrom {
		return false, errors.New("the clone could not judge the ancestry")
	}
	return c.pairReadyGit.IsAncestor(ancestor, descendant)
}

// TestPairReadySupersedeCannotJudgeKeepsTheFailedBuild: when ancestry cannot be
// judged, a clone read that fails or a rig with no clone at all, the failed build
// stands and the scan says it is incomplete, naming the green it could not judge
// and why.
func TestPairReadySupersedeCannotJudgeKeepsTheFailedBuild(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	cases := map[string]struct {
		setup  func(fx *pairFixture)
		reason string
	}{
		"clone read fails": {
			setup:  func(fx *pairFixture) { fx.git = pairAncestryFailClone{pairReadyGit: clone, failFrom: c[1]} },
			reason: "the clone could not judge the ancestry",
		},
		"no clone": {
			setup: func(fx *pairFixture) {
				fx.git = nil
				fx.api.compares = map[string]int{c[1] + "..." + c[0]: 0, c[0] + "..." + c[1]: 1, c[2] + "..." + c[0]: 0, c[0] + "..." + c[2]: 2}
			},
			reason: "the rig has no local clone to judge it behind a ready green",
		},
	}
	for name, tt := range cases {
		fx := newPairSupersedeFixture(t, clone, c[0], c[1], c[2])
		tt.setup(fx)

		fx.run(pairT0)

		items := fx.check.observed()
		assert.Contains(t, pairItemKeys(items), "images-failed:gastown:"+c[1][:12], name+": the failed build was cleared without a judged ancestry")
		var incomplete string
		for _, it := range items {
			if it.Key == "deploy-pair-unreadable:rig:gastown" {
				incomplete = it.Summary
			}
		}
		assert.Contains(t, incomplete, "green/"+c[1][:12], name+": the incomplete scan did not name the green it could not judge")
		assert.Contains(t, incomplete, tt.reason, name+": the incomplete scan did not name why it could not judge the green")
	}
}

// TestPairReadyClearsAStuckPairSupersededByAReadyPair: a stuck pair for a green
// commit an ancestor of a ready green can never be rolled, so its item is
// dropped, only the ready item stands, and the next pass does not raise it again.
func TestPairReadyClearsAStuckPairSupersededByAReadyPair(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	now := pairT0.Add(91 * time.Minute)
	fx := newPairSupersedeFixture(t, pairDatedClone{pairReadyGit: clone, at: pairT0}, c[0], c[1], c[2])

	fx.run(now)

	stuck := "deploy-pair-stuck:gastown:" + c[1][:12]
	assert.Equal(t, []string{"deploy-pair-ready:gastown:" + c[2][:12]}, pairItemKeys(fx.check.observed()),
		"a stuck pair behind the ready green kept an item")
	fx.run(now.Add(pairReadyInterval))
	assert.NotContains(t, pairItemKeys(fx.check.observed()), stuck, "the superseded stuck item came back on the next pass")
}

// TestPairReadySupersedeReadErrorKeepsTheItems: an ancestry the clone cannot
// judge leaves the stuck and ready items standing and makes the scan incomplete,
// so a read error is never read as "not behind".
func TestPairReadySupersedeReadErrorKeepsTheItems(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fail := pairAncestryFailClone{pairReadyGit: clone, failFrom: c[1]}
	fx := newPairSupersedeFixture(t, pairDatedClone{pairReadyGit: fail, at: pairT0}, c[0], c[1], c[2])

	fx.run(pairT0.Add(91 * time.Minute))

	keys := pairItemKeys(fx.check.observed())
	assert.Contains(t, keys, "deploy-pair-stuck:gastown:"+c[1][:12], "the stuck item was cleared without a judged ancestry")
	assert.Contains(t, keys, "deploy-pair-ready:gastown:"+c[2][:12], "the ready item was lost beside a failed ancestry read")
	assert.Contains(t, keys, "deploy-pair-unreadable:rig:gastown", "the unjudgeable ancestry did not make the scan incomplete")
}

// TestPairReadyReadyItemClearsOnceTheRunningCommitIsThePair: the ready item names
// a pair to roll; once the running commit is that green, the next pass raises
// nothing for it.
func TestPairReadyReadyItemClearsOnceTheRunningCommitIsThePair(t *testing.T) {
	t.Parallel()
	clone, c := pairCloneHistory(t)
	fx := newPairSupersedeFixture(t, clone, c[0], c[1], c[2])
	fx.run(pairT0)
	require.Equal(t, []string{"deploy-pair-ready:gastown:" + c[2][:12]}, pairItemKeys(fx.check.observed()))

	fx.writeRunning(t, c[2])
	fx.run(pairT0.Add(pairReadyInterval))

	assert.Empty(t, fx.check.observed(), "the ready item for the commit the daemon runs was not cleared")
}

// pairItemKeys is the key of each item, for asserting what a pass holds.
func pairItemKeys(items []attention.Item) []string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	return keys
}

// pairEmptyRange is the fixture's default clone: it holds no commits, and its
// diff of any range names no path, so the build-path check reads the range as
// unknown and raises the item it raised before the check.
type pairEmptyRange struct{ gitfake.Repo }

func (pairEmptyRange) DiffNameOnly(string, string) ([]string, error) { return nil, nil }

// pairDiffRead is a gitfake clone whose diff reads the range as gitfake does,
// unless err is set: then every range read fails with err.
type pairDiffRead struct {
	gitfake.Repo
	err error
}

func (c *pairDiffRead) DiffNameOnly(base, head string) ([]string, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.Repo.DiffNameOnly(base, head)
}

// pairRangeHistory is a bare clone as a gitfake repository, one commit on main
// for each of files, oldest first. Each commit writes its files over the one
// before it, so the range from a commit to the next holds what the next one
// writes and nothing else.
func pairRangeHistory(t *testing.T, files ...map[string]string) (gitfake.Repo, []string) {
	t.Helper()
	world := gitfake.New()
	bare := t.TempDir()
	world.InitBare(t, bare)
	var commits []string
	for i, f := range files {
		commits = append(commits, world.Commit(t, bare, "main", "commit "+strconv.Itoa(i), f))
	}
	return world.Open(bare), commits
}

// TestPairReadyItemsBuildFreeDocsOnlyRaisesNoItem: a green commit whose range from
// the running commit changes only docs/x.md, with both images published and the
// ledger known, raises no deploy-pair-ready item, and the check says why.
func TestPairReadyItemsBuildFreeDocsOnlyRaisesNoItem(t *testing.T) {
	t.Parallel()
	clone, c := pairRangeHistory(t, map[string]string{"f": "0"}, map[string]string{"docs/x.md": "x"})
	fx := newPairCloneFixture(t, clone, c[0], c[1])

	fx.run(pairT0)

	assert.Empty(t, fx.check.observed(), "a docs-only green raised an item")
	assert.Equal(t, []string{"deploy pair check: gastown: green/" + c[1][:12] +
		" changes no build path since the running commit, so no pair-ready item is raised"}, fx.logs)
}

// TestPairReadyItemsBuildFreeDocsPlusCmdRaisesTheItem: the same range plus one
// internal/cmd file changes a build path, so the green raises its item.
func TestPairReadyItemsBuildFreeDocsPlusCmdRaisesTheItem(t *testing.T) {
	t.Parallel()
	clone, c := pairRangeHistory(t, map[string]string{"f": "0"},
		map[string]string{"docs/x.md": "x", "internal/cmd/x.go": "package cmd"})
	fx := newPairCloneFixture(t, clone, c[0], c[1])

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "the check raised %d items, want the ready one", len(items))
	assert.Equal(t, "deploy-pair-ready:gastown:"+c[1][:12], items[0].Key)
	assert.Empty(t, fx.logs)
}

// TestPairReadyItemsBuildFreeDocsOnlyIsNotInTheReadyList: a docs-only green is not
// ready, so it supersedes nothing: the failed build behind it keeps its item.
func TestPairReadyItemsBuildFreeDocsOnlyIsNotInTheReadyList(t *testing.T) {
	t.Parallel()
	clone, c := pairRangeHistory(t, map[string]string{"f": "0"},
		map[string]string{"docs/a.md": "a"}, map[string]string{"docs/x.md": "x"})
	fx := newPairSupersedeFixture(t, clone, c[0], c[1], c[2])

	fx.run(pairT0)

	keys := pairItemKeys(fx.check.observed())
	assert.NotContains(t, keys, "deploy-pair-ready:gastown:"+c[2][:12], "a docs-only green raised its ready item")
	assert.Contains(t, keys, "images-failed:gastown:"+c[1][:12], "a docs-only green superseded the failed build behind it")
}

// TestPairReadyItemsBuildFreeReadErrorRaisesTheItem: a range the clone cannot diff
// raises the item as before, and the check logs the unreadable build path.
func TestPairReadyItemsBuildFreeReadErrorRaisesTheItem(t *testing.T) {
	t.Parallel()
	clone, c := pairRangeHistory(t, map[string]string{"f": "0"}, map[string]string{"docs/x.md": "x"})
	fx := newPairCloneFixture(t, &pairDiffRead{Repo: clone, err: errors.New("exit status 128")}, c[0], c[1])

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "a failed range read raised %d items, want the ready one", len(items))
	assert.Equal(t, "deploy-pair-ready:gastown:"+c[1][:12], items[0].Key)
	assert.Contains(t, strings.Join(fx.logs, "\n"), "deploy pair check: gastown: green/"+c[1][:12]+": build-path read failed:")
}

// TestPairReadyItemsBuildFreeClearsThePreviousItem: a range that could not be read
// raised the green's item; once the range reads as docs-only, the next pass clears it.
func TestPairReadyItemsBuildFreeClearsThePreviousItem(t *testing.T) {
	t.Parallel()
	clone, c := pairRangeHistory(t, map[string]string{"f": "0"}, map[string]string{"docs/x.md": "x"})
	diff := &pairDiffRead{Repo: clone, err: errors.New("exit status 128")}
	fx := newPairCloneFixture(t, diff, c[0], c[1])
	fx.run(pairT0)
	require.Len(t, fx.check.observed(), 1, "the unreadable range did not raise the item the next pass must clear")

	diff.err = nil
	fx.run(pairT0.Add(pairReadyInterval))

	assert.Empty(t, fx.check.observed(), "the docs-only green's item was not cleared on the next pass")
}

// TestPairReadyItemsBuildFreeNoCloneRaisesTheItem: a rig with no clone cannot diff
// the range, so the green raises its item as before, with no build-path read.
func TestPairReadyItemsBuildFreeNoCloneRaisesTheItem(t *testing.T) {
	t.Parallel()
	fx := newPairFixture(t)
	fx.git = nil

	fx.run(pairT0)

	items := fx.check.observed()
	require.Len(t, items, 1, "the check raised %d items, want the ready one", len(items))
	assert.Equal(t, "deploy-pair-ready:gastown:"+pairGreen12, items[0].Key)
	assert.Empty(t, fx.logs)
}
