package daemon

import (
	"context"
	"errors"
	"io/fs"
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
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/notify/notifyfake"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// infraNow is the clock every landing-infrastructure test pass runs on.
var infraNow = time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)

// fakeProber answers the landing-infrastructure probes from scripted results
// and records what it was asked, so no test reaches the network.
type fakeProber struct {
	// versions maps an API base to the error its version probe returns.
	versions map[string]error
	// pickups maps "owner/repo" to the run queue answer.
	pickups map[string]fakeRunPickup
	// holders maps "owner/repo" to the run-holder answer.
	holders map[string]fakeHolder
	// tokens is every token handed to a run queue probe, in order.
	tokens []string
	// bases is every API base the version probe was asked, in order.
	bases []string
	// holderTokens is every token handed to a run-holder read, in order, and
	// holderRepos the repositories it asked for.
	holderTokens []string
	holderRepos  []string
	// tasks maps "owner/repo" to the running ids a running-task read answers;
	// taskTokens is every token it was handed, in order.
	tasks      map[string][]int64
	taskTokens []string
}

// fakeRunPickup is one repository's run queue: the oldest run waiting on a
// runner, or the read that failed.
type fakeRunPickup struct {
	waiting bool
	since   time.Time
	runID   int64
	err     error
}

// fakeHolder is one repository's run-holder read: the run holding its runner,
// or the read that failed.
type fakeHolder struct {
	holder forgejo.RunHolder
	err    error
}

func (f *fakeProber) Version(_ context.Context, apiBase string) error {
	f.bases = append(f.bases, apiBase)
	return f.versions[apiBase]
}

func (f *fakeProber) Runs(_ context.Context, apiBase, token, owner, repo string) (forgejo.RunPickup, error) {
	f.tokens = append(f.tokens, token)
	a := f.pickups[owner+"/"+repo]
	if a.err != nil {
		return forgejo.RunPickup{}, a.err
	}
	return forgejo.RunPickup{Waiting: a.waiting, Since: a.since, ID: a.runID}, nil
}

func (f *fakeProber) HoldingRun(_ context.Context, apiBase, token, owner, repo string) (forgejo.RunHolder, error) {
	f.holderTokens = append(f.holderTokens, token)
	f.holderRepos = append(f.holderRepos, owner+"/"+repo)
	h := f.holders[owner+"/"+repo]
	return h.holder, h.err
}

func (f *fakeProber) RunningTaskIDs(_ context.Context, _, token, owner, repo string) ([]int64, error) {
	f.taskTokens = append(f.taskTokens, token)
	return f.tasks[owner+"/"+repo], nil
}

// TestForgejoProberRunningTaskIDsRefusesAnEmptyToken: the real prober builds
// its client from the token it is handed; an empty token fails that build (the
// empty role is refused before any token file or environment is read), so the
// read is refused rather than answered from the host's state.
func TestForgejoProberRunningTaskIDsRefusesAnEmptyToken(t *testing.T) {
	t.Parallel()
	got, err := forgejoProber{}.RunningTaskIDs(context.Background(), "https://fj", "", "o", "r")
	if err == nil || got != nil {
		t.Fatalf("a read with no token was not refused: ids = %v, err = %v", got, err)
	}
}

// infraDaemon is a daemon whose alerts go to a recorder and whose probe is
// driven by the targets and prober a test supplies.
func infraDaemon(t *testing.T, tgts []landingInfraTarget, prober infraProber) (*Daemon, *fakeProber, *notifyfake.Recorder) {
	t.Helper()
	d, rec := daemonWithRecorder(t)
	fp, _ := prober.(*fakeProber)
	d.landingInfraRigs = func() []landingInfraTarget { return tgts }
	d.landingInfraProber = prober
	return d, fp, rec
}

// infraTokenFile writes a role's token file the way the client reads one, and
// returns its path.
func infraTokenFile(t *testing.T, role, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "forgejo-"+role+".env")
	if err := os.WriteFile(path, []byte("FORGEJO_TOKEN="+token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// infraTargets is one rig landing through one Forgejo instance, with a
// readable landing bot token and a readable viewer token.
func infraTargets(t *testing.T) []landingInfraTarget {
	t.Helper()
	return []landingInfraTarget{{
		Rig:             "gastown",
		Owner:           "gastown",
		Repo:            "gastown",
		APIBase:         "https://forgejo.test/api/v1",
		TokenPath:       infraTokenFile(t, config.ForgejoRoleLanding, "token-from-file"),
		ViewerTokenPath: infraTokenFile(t, config.ForgejoRoleViewer, "viewer-token-from-file"),
	}}
}

func TestLandingInfraProbesTheInstanceAndTheRunQueue(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{
		versions: map[string]error{},
		pickups:  map[string]fakeRunPickup{"gastown/gastown": {waiting: true, since: infraNow.Add(-30 * time.Second), runID: 91}},
	}
	d, fp, _ := infraDaemon(t, infraTargets(t), prober)

	d.runLandingInfraProbe(infraNow)

	if len(fp.bases) != 1 || fp.bases[0] != "https://forgejo.test/api/v1" {
		t.Errorf("version probe asked %v, want the rig's API base once", fp.bases)
	}
	if len(fp.tokens) != 1 || fp.tokens[0] != "token-from-file" {
		t.Errorf("run queue probe tokens = %v, want the token read from the file", fp.tokens)
	}
	rep := d.landingInfra.report()
	if !rep.Configured || len(rep.Rigs) != 1 || rep.Rigs[0].Rig != "gastown" {
		t.Fatalf("report = %+v, want one configured rig", rep)
	}
	if !rep.Rigs[0].Forgejo.OK {
		t.Errorf("report = %+v, want the version probe green", rep.Rigs[0])
	}
	if got := townhealth.InfraRunnerVerdict(rep.Rigs[0].Runner, infraNow); got != townhealth.Green {
		t.Errorf("runner verdict = %s, want %s with a run only just queued", got, townhealth.Green)
	}
	if got := rep.Rigs[0].Runner.WaitingSince; !got.Equal(infraNow.Add(-30 * time.Second)) {
		t.Errorf("runner datum = %v, want the oldest waiting run's creation", got)
	}
}

// TestLandingInfraNoForgejoRigMeansNoFieldsAndNoProbe: a town where no rig
// carries merge_queue.forgejo makes no request and reports no field at all.
func TestLandingInfraNoForgejoRigMeansNoFieldsAndNoProbe(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{}
	d, fp, _ := infraDaemon(t, nil, prober)

	d.runLandingInfraProbe(infraNow)

	if len(fp.bases) != 0 || len(fp.tokens) != 0 {
		t.Errorf("probe ran with no forgejo rig: bases %v, tokens %v", fp.bases, fp.tokens)
	}
	if rep := d.landingInfra.report(); rep.Configured {
		t.Errorf("report = %+v, want no fields", rep)
	}
	if got := (&healthSources{d: d}).LandingInfra(); got.Configured {
		t.Errorf("health source = %+v, want no fields", got)
	}
}

// TestLandingInfraRaisesOneEscalationWhenForgejoTurnsRed: an instance that
// does not answer is degraded at first, escalates once when the failure
// passes the red threshold, does not escalate again while it holds, and is
// cleared when it answers again.
func TestLandingInfraRaisesOneEscalationWhenForgejoTurnsRed(t *testing.T) {
	t.Parallel()
	down := errors.New("dial tcp 127.0.0.1:3000: connect: connection refused")
	prober := &fakeProber{
		versions: map[string]error{"https://forgejo.test/api/v1": down},
		pickups:  map[string]fakeRunPickup{},
	}
	d, _, rec := infraDaemon(t, infraTargets(t), prober)

	d.runLandingInfraProbe(infraNow)
	if n := len(rec.Escalations()); n != 0 {
		t.Fatalf("escalations after one failing pass = %d, want 0: the failure is young", n)
	}
	if got := infraVerdictOf(t, d, townhealth.FieldForgejo, infraNow); got != townhealth.Degraded {
		t.Fatalf("forgejo verdict = %s, want %s", got, townhealth.Degraded)
	}

	red := infraNow.Add(townhealth.InfraRedAfter)
	d.runLandingInfraProbe(red)
	got := rec.Escalations()
	if len(got) != 1 {
		t.Fatalf("escalations at the threshold = %d, want 1", len(got))
	}
	if key := got[0].Escalation.Fingerprint; key != alertKeyForgejoDown {
		t.Errorf("fingerprint = %q, want %q", key, alertKeyForgejoDown)
	}
	if !strings.Contains(got[0].Escalation.Reason, "gastown") {
		t.Errorf("escalation reason = %q, want it to name the rig", got[0].Escalation.Reason)
	}

	d.runLandingInfraProbe(red.Add(time.Minute))
	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations while the outage holds = %d, want 1: it must not re-raise", n)
	}

	prober.versions["https://forgejo.test/api/v1"] = nil
	d.runLandingInfraProbe(red.Add(2 * time.Minute))
	clears := rec.Clears()
	if len(clears) != 1 {
		t.Fatalf("clears after recovery = %d, want 1", len(clears))
	}
	if keys := clears[0].Fingerprints; len(keys) != 1 || keys[0] != alertKeyForgejoDown {
		t.Errorf("cleared keys = %v, want [%s]", keys, alertKeyForgejoDown)
	}
}

// TestLandingInfraRaisesAndClearsTheRunnerCondition: a run nobody picks up
// degrades at first, escalates once when its wait passes the red threshold,
// does not escalate again while it holds, and is cleared when CI picks it up.
// The escalation names the run, which is what an operator opens.
func TestLandingInfraRaisesAndClearsTheRunnerCondition(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{
		versions: map[string]error{},
		pickups:  map[string]fakeRunPickup{"gastown/gastown": {waiting: true, since: infraNow, runID: 91}},
	}
	d, _, rec := infraDaemon(t, infraTargets(t), prober)

	late := infraNow.Add(townhealth.InfraRunnerDegradedAfter)
	d.runLandingInfraProbe(late)
	if n := len(rec.Escalations()); n != 0 {
		t.Fatalf("escalations after a late run = %d, want 0: it is degraded, not red", n)
	}
	if got := infraVerdictOf(t, d, townhealth.FieldRunner, late); got != townhealth.Degraded {
		t.Fatalf("runner verdict = %s, want %s", got, townhealth.Degraded)
	}

	red := infraNow.Add(townhealth.InfraRunnerRedAfter)
	d.runLandingInfraProbe(red)
	got := rec.Escalations()
	if len(got) != 1 || got[0].Escalation.Fingerprint != alertKeyRunnerOffline {
		t.Fatalf("escalations = %+v, want one keyed %s", got, alertKeyRunnerOffline)
	}
	if !strings.Contains(got[0].Escalation.Reason, "91") {
		t.Errorf("escalation reason = %q, want it to name the waiting run", got[0].Escalation.Reason)
	}
	if n := len(rec.Clears()); n != 0 {
		t.Fatalf("clears before recovery = %d, want 0", n)
	}

	d.runLandingInfraProbe(red.Add(time.Minute))
	if n := len(rec.Escalations()); n != 1 {
		t.Errorf("escalations while the queue stays stalled = %d, want 1: it must not re-raise", n)
	}

	prober.pickups["gastown/gastown"] = fakeRunPickup{}
	d.runLandingInfraProbe(red.Add(2 * time.Minute))
	clears := rec.Clears()
	if len(clears) != 1 || clears[0].Fingerprints[0] != alertKeyRunnerOffline {
		t.Fatalf("clears = %+v, want one for %s", clears, alertKeyRunnerOffline)
	}
}

// TestLandingInfraNamesTheRunHoldingTheRunner: the runner escalation names the
// run whoever reads it cancels to free the queue — the repository, the
// workflow, the run's id and its number in the repository, the ref, the job
// holding the runner and the URL — read through the viewer credential once for
// the raise, not once per pass.
func TestLandingInfraNamesTheRunHoldingTheRunner(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{
		versions: map[string]error{},
		pickups:  map[string]fakeRunPickup{"gastown/gastown": {waiting: true, since: infraNow, runID: 91}},
		holders: map[string]fakeHolder{"gastown/gastown": {holder: forgejo.RunHolder{
			Found: true,
			Run: forgejo.ActionRun{
				ID:         42,
				Index:      7,
				Status:     forgejo.RunStatusRunning,
				PrettyRef:  "main",
				WorkflowID: ".forgejo/workflows/staging.yml",
				HTMLURL:    "https://forgejo.test/gastown/gastown/actions/runs/42",
			},
			Job: forgejo.ActionRunJob{ID: 311, RunID: 42, Name: "build", Status: forgejo.JobStatusRunning},
		}}},
	}
	d, fp, rec := infraDaemon(t, infraTargets(t), prober)

	red := infraNow.Add(townhealth.InfraRunnerRedAfter)
	d.runLandingInfraProbe(red)

	got := rec.Escalations()
	if len(got) != 1 || got[0].Escalation.Fingerprint != alertKeyRunnerOffline {
		t.Fatalf("escalations = %+v, want one keyed %s", got, alertKeyRunnerOffline)
	}
	reason := got[0].Escalation.Reason
	for _, want := range []string{
		"gastown/gastown", "staging.yml", "run 42", "(#7)", "main", "job build",
		"https://forgejo.test/gastown/gastown/actions/runs/42",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("escalation reason %q does not name %q", reason, want)
		}
	}
	if len(fp.holderTokens) != 1 || fp.holderTokens[0] != "viewer-token-from-file" {
		t.Errorf("holder read tokens = %v, want the viewer token from its file", fp.holderTokens)
	}
	if len(fp.holderRepos) != 1 || fp.holderRepos[0] != "gastown/gastown" {
		t.Errorf("holder reads = %v, want the rig's own repository", fp.holderRepos)
	}

	d.runLandingInfraProbe(red.Add(time.Minute))
	if n := len(fp.holderRepos); n != 1 {
		t.Errorf("holder reads over two passes = %d, want 1: only the pass that raises reads", n)
	}
}

// TestLandingInfraHoldingRunThatCannotBeRead: an escalation whose holding run
// cannot be read says so and is raised anyway — CI not moving is the alarm,
// and a viewer credential is not what makes it one.
func TestLandingInfraHoldingRunThatCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		viewer  string
		holders map[string]fakeHolder
	}{
		{name: "no viewer credential"},
		{
			name:    "the read fails",
			viewer:  "viewer-token-from-file",
			holders: map[string]fakeHolder{"gastown/gastown": {err: errors.New("forgejo: GET /repos/gastown/gastown/actions/runs returned 404")}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tgts := []landingInfraTarget{{
				Rig: "gastown", Owner: "gastown", Repo: "gastown",
				APIBase:   "https://forgejo.test/api/v1",
				TokenPath: infraTokenFile(t, config.ForgejoRoleLanding, "token-from-file"),
			}}
			if tc.viewer != "" {
				tgts[0].ViewerTokenPath = infraTokenFile(t, config.ForgejoRoleViewer, tc.viewer)
			}
			prober := &fakeProber{
				versions: map[string]error{},
				pickups:  map[string]fakeRunPickup{"gastown/gastown": {waiting: true, since: infraNow, runID: 91}},
				holders:  tc.holders,
			}
			d, _, rec := infraDaemon(t, tgts, prober)

			d.runLandingInfraProbe(infraNow.Add(townhealth.InfraRunnerRedAfter))

			got := rec.Escalations()
			if len(got) != 1 {
				t.Fatalf("escalations = %+v, want the escalation raised anyway", got)
			}
			reason := got[0].Escalation.Reason
			if !strings.Contains(reason, "could not be read") {
				t.Errorf("escalation reason = %q, want it to say the holding run could not be read", reason)
			}
			if strings.Contains(reason, "run 42") {
				t.Errorf("escalation reason = %q, want no run named", reason)
			}
		})
	}
}

// TestLandingInfraUnreadableRunQueueIsUnknown: a run list the landing bot
// cannot read is an unanswerable question, never a runner verdict — the 403 a
// non-owner gets on the repository runner API is exactly what this signal
// replaced.
func TestLandingInfraUnreadableRunQueueIsUnknown(t *testing.T) {
	t.Parallel()
	forbidden := errors.New("forgejo: GET /repos/gastown/gastown/actions/runs returned 403: user should be the owner of the repo")
	prober := &fakeProber{
		versions: map[string]error{},
		pickups:  map[string]fakeRunPickup{"gastown/gastown": {err: forbidden}},
	}
	d, _, rec := infraDaemon(t, infraTargets(t), prober)

	d.runLandingInfraProbe(infraNow)
	d.runLandingInfraProbe(infraNow.Add(24 * time.Hour))

	if n := len(rec.Escalations()); n != 0 {
		t.Errorf("escalations = %d, want 0: an unreadable queue is not a stalled runner", n)
	}
	if got := infraVerdictOf(t, d, townhealth.FieldRunner, infraNow); got != townhealth.VerdictUnknown {
		t.Errorf("runner verdict = %s, want %s", got, townhealth.VerdictUnknown)
	}
	rep := d.landingInfra.report()
	if !strings.Contains(rep.Rigs[0].Runner.Unavailable, "403") {
		t.Errorf("runner unavailable reason = %q, want it to name the error", rep.Rigs[0].Runner.Unavailable)
	}
}

// TestLandingInfraUnanswerableProbeNeverEscalates: a missing token file and a
// rig whose block names no base URL read UNKNOWN and raise nothing, however
// long they stay that way.
func TestLandingInfraUnanswerableProbeNeverEscalates(t *testing.T) {
	t.Parallel()
	tgts := []landingInfraTarget{{
		Rig:       "gastown",
		TokenPath: filepath.Join(t.TempDir(), "missing.env"),
		APIBase:   "https://forgejo.test/api/v1",
		Owner:     "gastown",
		Repo:      "gastown",
	}}
	prober := &fakeProber{versions: map[string]error{}, pickups: map[string]fakeRunPickup{}}
	d, _, rec := infraDaemon(t, tgts, prober)

	d.runLandingInfraProbe(infraNow)
	d.runLandingInfraProbe(infraNow.Add(24 * time.Hour))

	if n := len(rec.Escalations()); n != 0 {
		t.Errorf("escalations = %d, want 0: an unanswerable probe is not an outage", n)
	}
	if got := infraVerdictOf(t, d, townhealth.FieldRunner, infraNow); got != townhealth.VerdictUnknown {
		t.Errorf("runner verdict = %s, want %s", got, townhealth.VerdictUnknown)
	}
	if len(prober.tokens) != 0 {
		t.Errorf("runner probe ran without a token: %v", prober.tokens)
	}
}

// TestLandingInfraRigWithoutABaseURLIsUnknown: a rig that carries
// merge_queue.forgejo but names no usable remote URL reads unknown with the
// reason, and neither probe is made.
func TestLandingInfraRigWithoutABaseURLIsUnknown(t *testing.T) {
	t.Parallel()
	tgts := []landingInfraTarget{{
		Rig:       "gastown",
		BaseErr:   errors.New(`forgejo remote "" is not a URL with a scheme and host`),
		TokenPath: "/town/forgejo-landing.env",
	}}
	prober := &fakeProber{}
	d, _, rec := infraDaemon(t, tgts, prober)

	d.runLandingInfraProbe(infraNow)

	if len(prober.bases) != 0 || len(prober.tokens) != 0 {
		t.Errorf("probes ran without a base URL: %v %v", prober.bases, prober.tokens)
	}
	if n := len(rec.Escalations()); n != 0 {
		t.Errorf("escalations = %d, want 0", n)
	}
	rep := d.landingInfra.report()
	if rep.Rigs[0].Forgejo.Unavailable == "" || rep.Rigs[0].Runner.Unavailable == "" {
		t.Errorf("report = %+v, want both probes unknown with a reason", rep.Rigs[0])
	}
}

// TestLandingInfraInstanceIsProbedOncePerPass: two rigs on one instance make
// one version request between them; the runner list is per repository, so
// each rig still asks its own.
func TestLandingInfraInstanceIsProbedOncePerPass(t *testing.T) {
	t.Parallel()
	tokenPath := infraTokenFile(t, config.ForgejoRoleLanding, "token-from-file")
	tgts := []landingInfraTarget{
		{Rig: "alpha", Owner: "gastown", Repo: "alpha", APIBase: "https://forgejo.test/api/v1", TokenPath: tokenPath},
		{Rig: "beta", Owner: "gastown", Repo: "beta", APIBase: "https://forgejo.test/api/v1", TokenPath: tokenPath},
	}
	prober := &fakeProber{
		versions: map[string]error{},
		pickups:  map[string]fakeRunPickup{"gastown/alpha": {}, "gastown/beta": {}},
	}
	d, fp, _ := infraDaemon(t, tgts, prober)

	d.runLandingInfraProbe(infraNow)

	if len(fp.bases) != 1 {
		t.Errorf("version probe calls = %d, want 1 for the shared instance", len(fp.bases))
	}
	if len(fp.tokens) != 2 {
		t.Errorf("runner probe calls = %d, want one per rig", len(fp.tokens))
	}
	if rep := d.landingInfra.report(); len(rep.Rigs) != 2 {
		t.Errorf("report = %+v, want both rigs", rep)
	}
}

// TestRunLandingInfraProbeRecordsTheLastRun: a finished pass records
// landing_infra at the daemon clock's time, Forgejo down or not; an inactive
// patrol records nothing.
func TestRunLandingInfraProbeRecordsTheLastRun(t *testing.T) {
	t.Parallel()
	recordedAt := infraNow.Add(7 * time.Minute) // the daemon clock, not the pass's now
	cases := []struct {
		name         string
		down         bool
		pass         func(d *Daemon)
		wantRecorded bool
	}{
		{"a pass records its run", false, func(d *Daemon) { d.runLandingInfraProbe(infraNow) }, true},
		{"a pass with Forgejo down records its run", true, func(d *Daemon) { d.runLandingInfraProbe(infraNow) }, true},
		{"an inactive patrol records nothing", false, func(d *Daemon) {
			d.disabledPatrols = map[string]bool{"landing_infra": true}
			d.triggerLandingInfraProbe()
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			versions := map[string]error{}
			if tc.down {
				versions["https://forgejo.test/api/v1"] = errors.New("connection refused")
			}
			prober := &fakeProber{versions: versions, pickups: map[string]fakeRunPickup{"gastown/gastown": {}}}
			d, _, _ := infraDaemon(t, infraTargets(t), prober)
			d.clock = clockwork.NewFakeClockAt(recordedAt)

			tc.pass(d)

			runs, err := ReadPatrolLastRuns(d.config.TownRoot)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadPatrolLastRuns: %v", err)
			}
			at, ok := runs["landing_infra"]
			if ok != tc.wantRecorded || (ok && !at.Equal(recordedAt)) {
				t.Fatalf("landing_infra recorded = %v at %v, want %v at the daemon clock's %v", ok, at, tc.wantRecorded, recordedAt)
			}
		})
	}
}

// TestLandingInfraTokenNeverLeavesThePass: the landing bot's token is read
// from its file, handed to the probe, and appears in no field, no detail and
// no escalation.
func TestLandingInfraTokenNeverLeavesThePass(t *testing.T) {
	t.Parallel()
	const token = "s3cr3t-landing-token"
	tgts := []landingInfraTarget{{
		Rig: "gastown", Owner: "gastown", Repo: "gastown",
		APIBase: "https://forgejo.test/api/v1", TokenPath: infraTokenFile(t, config.ForgejoRoleLanding, token),
	}}
	prober := &fakeProber{
		versions: map[string]error{"https://forgejo.test/api/v1": errors.New("down")},
		pickups:  map[string]fakeRunPickup{"gastown/gastown": {err: errors.New("boom")}},
	}
	d, fp, rec := infraDaemon(t, tgts, prober)

	d.runLandingInfraProbe(infraNow)
	d.runLandingInfraProbe(infraNow.Add(townhealth.InfraRedAfter))

	if len(fp.tokens) != 2 || fp.tokens[0] != token {
		t.Fatalf("probe tokens = %v, want the token read from the file", fp.tokens)
	}
	rep := d.landingInfra.report()
	if strings.Contains(rep.Rigs[0].Runner.Detail, token) {
		t.Errorf("the token reached a field detail: %q", rep.Rigs[0].Runner.Detail)
	}
	for _, c := range rec.Calls() {
		for _, s := range []string{c.Escalation.Description, c.Escalation.Reason, c.Reason} {
			if strings.Contains(s, token) {
				t.Errorf("the token reached an alert: %q", s)
			}
		}
	}
}

// TestLandingInfraEscalationClearsWhenNoRigLandsThroughForgejo: a rig the
// operator removes must not leave an alarm nothing can clear.
func TestLandingInfraEscalationClearsWhenNoRigLandsThroughForgejo(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{
		versions: map[string]error{"https://forgejo.test/api/v1": errors.New("down")},
		pickups:  map[string]fakeRunPickup{"gastown/gastown": {}},
	}
	d, _, rec := infraDaemon(t, infraTargets(t), prober)
	d.runLandingInfraProbe(infraNow)
	d.runLandingInfraProbe(infraNow.Add(townhealth.InfraRedAfter))
	if len(rec.Escalations()) != 1 {
		t.Fatalf("escalations = %+v, want one before the rig is removed", rec.Escalations())
	}

	d.landingInfraRigs = func() []landingInfraTarget { return nil }
	d.runLandingInfraProbe(infraNow.Add(townhealth.InfraRedAfter + time.Minute))

	if clears := rec.Clears(); len(clears) != 1 || clears[0].Fingerprints[0] != alertKeyForgejoDown {
		t.Errorf("clears = %+v, want one for %s", clears, alertKeyForgejoDown)
	}
}

// TestLandingInfraIntervalDefaultsToAMinute pins the probe cadence and its
// config key.
func TestLandingInfraIntervalDefaultsToAMinute(t *testing.T) {
	t.Parallel()
	if got := landingInfraInterval(nil); got != time.Minute {
		t.Errorf("default interval = %v, want 1m", got)
	}
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingInfra: &LandingInfraConfig{IntervalStr: "15s"}}}
	if got := landingInfraInterval(cfg); got != 15*time.Second {
		t.Errorf("configured interval = %v, want 15s", got)
	}
	bad := &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingInfra: &LandingInfraConfig{IntervalStr: "soon"}}}
	if got := landingInfraInterval(bad); got != time.Minute {
		t.Errorf("unparseable interval = %v, want the default", got)
	}
}

// TestIsPatrolEnabledLandingInfraDefaultsOn: the probe is on unless the
// operator turns it off; it makes no request where no rig lands through
// Forgejo, so leaving it on costs a town nothing.
func TestIsPatrolEnabledLandingInfraDefaultsOn(t *testing.T) {
	t.Parallel()
	if !IsPatrolEnabled(nil, "landing_infra") {
		t.Error("landing_infra is off with no config, want on")
	}
	off := false
	cfg := &DaemonPatrolConfig{Patrols: &PatrolsConfig{LandingInfra: &LandingInfraConfig{Enabled: &off}}}
	if IsPatrolEnabled(cfg, "landing_infra") {
		t.Error("landing_infra is on with enabled:false, want off")
	}
	on := true
	cfg.Patrols.LandingInfra.Enabled = &on
	if !IsPatrolEnabled(cfg, "landing_infra") {
		t.Error("landing_infra is off with enabled:true, want on")
	}
}

// TestLandingInfraTargetsHonorLandingWorkerRigs: the probe covers only the
// rigs the landing worker serves. Rig B carries a Forgejo block but is not in
// landing_worker.rigs, so nothing lands through it and the probe must not
// watch its instance or runner queue.
func TestLandingInfraTargetsHonorLandingWorkerRigs(t *testing.T) {
	t.Parallel()
	d, _ := daemonWithRecorder(t)
	f := useGitfake(t, d)
	d.knownRigsCache, d.knownRigsCacheValid = []string{"A", "B"}, true
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		LandingWorker: &LandingWorkerConfig{Rigs: []string{"A"}},
	}}
	for _, rigName := range []string{"A", "B"} {
		forgejoRigConfig(t, d.config.TownRoot, rigName)
		f.InitBare(t, filepath.Join(d.config.TownRoot, rigName, ".repo.git"))
	}

	got := d.landingInfraTargets()

	if len(got) != 1 || got[0].Rig != "A" {
		t.Errorf("landingInfraTargets() rigs = %v, want only the landing worker's rig A", targetRigs(got))
	}
}

// TestLandingInfraTargetsEmptyAllowlistWatchesEveryForgejoRig: with no
// landing_worker.rigs allowlist, every known rig is served, so the probe covers
// each rig whose Forgejo block resolves. Rig C has no Forgejo block and lands
// through GitHub, so it is still not watched.
func TestLandingInfraTargetsEmptyAllowlistWatchesEveryForgejoRig(t *testing.T) {
	t.Parallel()
	d, _ := daemonWithRecorder(t)
	f := useGitfake(t, d)
	d.knownRigsCache, d.knownRigsCacheValid = []string{"A", "B", "C"}, true
	d.patrolConfig = &DaemonPatrolConfig{Patrols: &PatrolsConfig{
		LandingWorker: &LandingWorkerConfig{},
	}}
	for _, rigName := range []string{"A", "B"} {
		forgejoRigConfig(t, d.config.TownRoot, rigName)
		f.InitBare(t, filepath.Join(d.config.TownRoot, rigName, ".repo.git"))
	}

	got := d.landingInfraTargets()

	if want := []string{"A", "B"}; !slices.Equal(targetRigs(got), want) {
		t.Errorf("landingInfraTargets() rigs = %v, want %v with no allowlist", targetRigs(got), want)
	}
}

// targetRigs names the rigs in a probe target list, for a failure message.
func targetRigs(tgts []landingInfraTarget) []string {
	var names []string
	for _, t := range tgts {
		names = append(names, t.Rig)
	}
	return names
}

// infraVerdictOf reads one field's verdict from the daemon's own state, the
// way the health computation will.
func infraVerdictOf(t *testing.T, d *Daemon, name string, now time.Time) townhealth.Verdict {
	t.Helper()
	rep := (&healthSources{d: d}).LandingInfra()
	if len(rep.Rigs) != 1 {
		t.Fatalf("report = %+v, want one rig", rep)
	}
	if name == townhealth.FieldRunner {
		return townhealth.InfraRunnerVerdict(rep.Rigs[0].Runner, now)
	}
	return townhealth.InfraVerdict(rep.Rigs[0].Forgejo, now)
}

// TestPatrolGuard2LandingInfraSurvivesAPanic: a panic in the rig read ends the pass, not the daemon.
func TestPatrolGuard2LandingInfraSurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, _ := daemonWithRecorder(t)
		reached := make(chan struct{})
		d.landingInfraRigs = func() []landingInfraTarget {
			defer close(reached)
			panic("rigs boom")
		}
		d.triggerLandingInfraProbe()
		synctest.Wait()
		select {
		case <-reached:
		default:
			t.Fatal("the pass never reached the rig seam")
		}
		if recs := d.heartbeatPanics.since(time.Time{}); d.landingInfraRunning.Load() || len(recs) != 1 || recs[0].step != "patrol:landing_infra" {
			t.Errorf("running = %v, panics = %+v, want the flag clear and one patrol:landing_infra record", d.landingInfraRunning.Load(), recs)
		}
	})
}

// actionsForgejo is an httptest Forgejo for the Actions-off tests: Actions reads
// answer a repo's tasks body or actionsStatus (404); repository reads answer repo.
type actionsForgejo struct {
	repo          string
	actionsStatus int
	tasks         map[string]string
	runs          atomic.Int32
}

func (s *actionsForgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/")
	if !ok {
		_, _ = w.Write([]byte(`{"version":"16.0.5"}`))
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) == 2 {
		if s.repo == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(s.repo))
		return
	}
	s.runs.Add(1)
	if body := s.tasks[parts[1]]; len(parts) == 4 && parts[3] == "tasks" && body != "" {
		_, _ = w.Write([]byte(body))
		return
	}
	if s.actionsStatus != 0 {
		http.Error(w, "not found", s.actionsStatus)
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// rigTownRoot writes the town config ParkState reads, registering rig.
func rigTownRoot(t *testing.T, rig string, parked bool) string {
	t.Helper()
	root := t.TempDir()
	entry := map[bool]string{true: `{"parked":{"since":"2026-09-07T20:46:21Z","by":"operator"}}`, false: `{}`}[parked]
	mustWrite(t, filepath.Join(root, "mayor", "town.json"), []byte(`{"type":"town","version":2,"name":"gt"}`))
	mustWrite(t, filepath.Join(root, "mayor", "rigs.json"), []byte(`{"version":1,"rigs":{"`+rig+`":`+entry+`}}`))
	return root
}

// TestLandingInfraRunnerNotApplicable: a parked rig is not asked for its runs
// and reads GREEN "not applicable"; an unreadable park state is still asked.
func TestLandingInfraRunnerNotApplicable(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		park, breakPark bool
		repo            string
		actionsStatus   int
		wantRuns        int
		want            townhealth.Verdict
		wantErr         string
	}{
		"parked rig":            {park: true, repo: `{"has_actions":false}`, wantRuns: 0, want: townhealth.Green},
		"unreadable park state": {breakPark: true, repo: `{"has_actions":true}`, wantRuns: 1, want: townhealth.VerdictUnknown, wantErr: "404"},
		"actions off":           {repo: `{"has_actions":false}`, wantRuns: 1, want: townhealth.Green},
		"actions on":            {repo: `{"has_actions":true}`, wantRuns: 1, want: townhealth.VerdictUnknown, wantErr: "404"},
		"has_actions absent":    {repo: `{}`, wantRuns: 1, want: townhealth.VerdictUnknown, wantErr: "404"},
		"repository read fails": {wantRuns: 1, want: townhealth.VerdictUnknown, wantErr: "404"},
		"not a 404":             {repo: `{"has_actions":false}`, actionsStatus: http.StatusForbidden, wantRuns: 1, want: townhealth.VerdictUnknown, wantErr: "403"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := rigTownRoot(t, "beaver", tc.park)
			if tc.breakPark {
				mustWrite(t, filepath.Join(root, "mayor", "rigs.json"), []byte("{"))
			}
			srv := &actionsForgejo{repo: tc.repo, actionsStatus: tc.actionsStatus}
			//testpolicy:allow no-network — the rule is the subject, an httptest server answers the probe in-process on loopback, and the daemon reads it through the production prober
			httpSrv := httptest.NewServer(srv)
			t.Cleanup(httpSrv.Close)
			d, _, _ := infraDaemon(t, []landingInfraTarget{{Rig: "beaver", Owner: "gastown", Repo: "beaver", APIBase: httpSrv.URL + "/api/v1", TokenPath: infraTokenFile(t, config.ForgejoRoleLanding, "tok")}}, newForgejoProber())
			d.config.TownRoot = root
			d.runLandingInfraProbe(infraNow)
			r := d.landingInfra.report().Rigs[0].Runner
			if runs := srv.runs.Load(); runs != int32(tc.wantRuns) {
				t.Errorf("run reads = %d, want %d", runs, tc.wantRuns)
			}
			if got := townhealth.InfraRunnerVerdict(r, infraNow); got != tc.want {
				t.Errorf("InfraRunnerVerdict = %s, want %s (runner %+v)", got, tc.want, r)
			}
			if tc.want == townhealth.Green {
				if !r.NotApplicable {
					t.Errorf("NotApplicable = false, want true")
				}
				if v := townhealth.InfraField(townhealth.FieldRunner, "beaver", r, infraNow).Value; v != "not applicable" {
					t.Errorf("runner field value = %q, want %q", v, "not applicable")
				}
			} else {
				if r.NotApplicable {
					t.Errorf("NotApplicable = true, want false")
				}
				if !strings.Contains(r.Unavailable, tc.wantErr) {
					t.Errorf("Unavailable = %q, want it to contain %q", r.Unavailable, tc.wantErr)
				}
			}
		})
	}
}

// TestLandingInfraRunnerEscalationClearsWhenRigIsParked: parking the red rig clears its escalation.
func TestLandingInfraRunnerEscalationClearsWhenRigIsParked(t *testing.T) {
	t.Parallel()
	prober := &fakeProber{versions: map[string]error{}, pickups: map[string]fakeRunPickup{"gastown/gastown": {waiting: true, since: infraNow, runID: 91}}}
	d, _, rec := infraDaemon(t, infraTargets(t), prober)
	d.config.TownRoot = rigTownRoot(t, "gastown", false)
	red := infraNow.Add(townhealth.InfraRunnerRedAfter)
	d.runLandingInfraProbe(red)
	if len(rec.Escalations()) != 1 {
		t.Fatalf("escalations = %+v, want one before the park", rec.Escalations())
	}
	d.config.TownRoot = rigTownRoot(t, "gastown", true)
	d.runLandingInfraProbe(red.Add(time.Minute))
	if clears := rec.Clears(); len(clears) != 1 || !slices.Contains(clears[0].Fingerprints, alertKeyRunnerOffline) {
		t.Errorf("clears = %+v, want one for %s", clears, alertKeyRunnerOffline)
	}
}

// TestCIEngineRunningTasksSkipsRepositoryWithActionsOff: an Actions-off repo answers no ids.
func TestCIEngineRunningTasksSkipsRepositoryWithActionsOff(t *testing.T) {
	t.Parallel()
	srv := &actionsForgejo{repo: `{"has_actions":false}`, tasks: map[string]string{"beta": `{"total_count":1,"workflow_runs":[{"id":42}]}`}}
	//testpolicy:allow no-network — the rule is the subject, an httptest server answers the probe in-process on loopback, and the daemon reads it through the production prober
	httpSrv := httptest.NewServer(srv)
	t.Cleanup(httpSrv.Close)
	d, _, _ := infraDaemon(t, []landingInfraTarget{
		{Rig: "alpha", Owner: "o", Repo: "alpha", APIBase: httpSrv.URL + "/api/v1", ViewerTokenPath: infraTokenFile(t, config.ForgejoRoleViewer, "token")},
		{Rig: "beta", Owner: "o", Repo: "beta", APIBase: httpSrv.URL + "/api/v1", ViewerTokenPath: infraTokenFile(t, config.ForgejoRoleViewer, "token")},
	}, newForgejoProber())
	got, err := d.ciEngineRunningTasks(context.Background())
	if err != nil || len(got) != 1 || !got[42] {
		t.Errorf("running tasks = %v, %v; want only 42 and no error", got, err)
	}
}
