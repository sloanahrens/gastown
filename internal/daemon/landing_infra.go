package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/rig"
	"github.com/steveyegge/gastown/internal/townconfig"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// The landing_infra patrol is the landing worker's companion.
// A Forgejo instance that is down, or a run queue no runner is picking up,
// does not change what landing does: the candidate gate waits out CI silence
// and the worker retries it on the infrastructure path. What it does change is
// that nothing is visibly wrong, so the town looks idle while every landing
// sits in a wait. This patrol asks the two questions that name that state —
// does the instance answer, is CI picking runs up — records them for the town
// health line, and raises one escalation per condition once the failure has
// lasted long enough to be an outage rather than a blip. The run-queue
// escalation also names the run holding the runner, so the reader who has to
// cancel one does not have to find it first.

// defaultLandingInfraInterval is how often the probe asks. A landing gate
// waits minutes, so a minute between observations sees an outage well before
// it has stranded much work, and two cheap requests a minute is nothing.
const defaultLandingInfraInterval = 60 * time.Second

// landingInfraProbeTimeout bounds one probe's single HTTP request. A probe
// makes one request and never retries: a retry inside a probe would make one
// observation take longer than the interval that schedules the next.
const landingInfraProbeTimeout = 5 * time.Second

// The escalation fingerprints, one per condition: a condition that persists
// across passes keeps one open escalation, and a recovery can close
// exactly the condition it names. The runner fingerprint is the
// one operators already have open for the condition, so it survives the signal
// changing from the runner listing to the run queue.
const (
	alertKeyForgejoDown   = "landing-forgejo-down"
	alertKeyRunnerOffline = "landing-runner-offline"
)

// landingInfraSource names this patrol in its escalations and log lines.
const landingInfraSource = "landing_infra"

// landingInfraExtraRunnerRedAfter is how long an extra_repos app repository's
// run may wait on a runner before its escalation raises.
const landingInfraExtraRunnerRedAfter = 5 * time.Minute

// landingInfraInterval is the wait between probe passes. Default 60s.
func landingInfraInterval(config *DaemonPatrolConfig) time.Duration {
	if c := landingInfraConfig(config); c != nil && c.IntervalStr != "" {
		if d, err := time.ParseDuration(c.IntervalStr); err == nil && d > 0 {
			return d
		}
	}
	return defaultLandingInfraInterval
}

// landingInfraConfig is the daemon patrol config's patrols.landing_infra block, or nil.
func landingInfraConfig(config *DaemonPatrolConfig) *LandingInfraConfig {
	if config == nil || config.Patrols == nil {
		return nil
	}
	return config.Patrols.LandingInfra
}

// landingInfraTarget is one rig the probe covers: the Forgejo instance its
// landing path uses and the repository its CI runs are pushed to.
//
// It carries paths, never secrets: the token file's name, not its contents.
// The token is read inside a pass and lives only in that pass's locals, so no
// token can reach the probe's recorded state.
type landingInfraTarget struct {
	Rig string
	// Owner and Repo are the rig's Forgejo repository, read from the same
	// remote URL the landing path pushes to.
	Owner, Repo string
	// APIBase is the instance's API root; empty when the rig's block names no
	// usable remote URL, and then BaseErr says why.
	APIBase string
	// BaseErr is why the remote URL could not be resolved to an instance.
	BaseErr error
	// TokenPath is the landing bot's token file, the way the Forgejo client
	// reads it. Empty with TokenErr set when the directory cannot be found.
	TokenPath string
	// TokenErr is why the token path could not be resolved.
	TokenErr error
	// ViewerTokenPath is the read-only viewer's token file, the credential the
	// deploy watch reads a repository with. The escalation's name
	// for the run holding the runner is read through it, so a town whose
	// viewer token is missing names no run rather than reading one with the
	// landing bot's write token.
	ViewerTokenPath string
	Extra           bool // true for a landing_infra.extra_repos app repository
}

// landingInfraTargets lists the rigs the probe covers: every rig the landing
// worker serves (landingWorkerRigs, the landing_worker.rigs allowlist) whose
// merge_queue.forgejo block resolves (rig.ResolveForgejoConfig). That is the
// same block the landing worker lands through, so the probe watches the
// instance the rig's CI actually gates; a rig without it lands through
// GitHub and has no CI queue to watch. A rig outside the
// allowlist lands through nothing here, so it is not watched either.
func (d *Daemon) landingInfraTargets() []landingInfraTarget {
	pc := d.patrol()
	if d.landingInfraRigs != nil {
		return d.landingInfraRigs()
	}
	tokenDir, dirErr := landingWorkerConfig(pc).ForgejoTokenDir()
	var out []landingInfraTarget
	for _, name := range landingWorkerRigs(pc, d.getKnownRigs()) {
		fj := rig.ResolveForgejoConfigIn(d.repoFileOpener(), d.config.TownRoot, name)
		if fj == nil {
			continue
		}
		t := landingInfraTarget{Rig: name, TokenErr: dirErr}
		if dirErr == nil {
			t.TokenPath = filepath.Join(tokenDir, "forgejo-"+config.ForgejoRoleLanding+".env")
			t.ViewerTokenPath = filepath.Join(tokenDir, "forgejo-"+config.ForgejoRoleViewer+".env")
		}
		out = append(out, t.withRemote(fj.RemoteURL))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rig < out[j].Rig })
	return d.appendExtraRepoTargets(pc, out)
}

// appendExtraRepoTargets adds each landing_infra.extra_repos entry after the
// rigs, taking the first rig's instance and token paths; with no rig it carries
// a BaseErr. A malformed entry adds none and is logged once.
func (d *Daemon) appendExtraRepoTargets(pc *DaemonPatrolConfig, rigs []landingInfraTarget) []landingInfraTarget {
	refs, err := landingInfraConfig(pc).ExtraRepoRefs()
	if err != nil {
		d.landingInfra.warnExtra.Do(func() {
			d.logger.Printf("landing_infra: %v; no extra repository is watched", err)
		})
		return rigs
	}
	base := rigs
	for _, ref := range refs {
		t := landingInfraTarget{Rig: "app:" + ref.Owner + "/" + ref.Repo, Owner: ref.Owner, Repo: ref.Repo, Extra: true}
		if len(base) == 0 {
			t.BaseErr = errors.New("no rig lands through Forgejo to take the API base from")
		} else {
			first := base[0]
			t.APIBase, t.BaseErr = first.APIBase, first.BaseErr
			t.TokenPath, t.TokenErr, t.ViewerTokenPath = first.TokenPath, first.TokenErr, first.ViewerTokenPath
		}
		rigs = append(rigs, t)
	}
	return rigs
}

// withRemote fills in the repository and API root the rig's remote URL names,
// or BaseErr when it names neither.
func (t landingInfraTarget) withRemote(remoteURL string) landingInfraTarget {
	owner, repo, err := land.RepoFromRemoteURL(remoteURL)
	if err != nil {
		t.BaseErr = err
		return t
	}
	base, err := land.APIBaseFromRemoteURL(remoteURL)
	if err != nil {
		t.BaseErr = err
		return t
	}
	t.Owner, t.Repo, t.APIBase = owner, repo, base
	return t
}

// infraProber makes the probe's HTTP calls. The real one goes through the
// Forgejo API client; tests inject a fake, so no test reaches the network.
type infraProber interface {
	// Version asks the instance its version, the unauthenticated call.
	Version(ctx context.Context, apiBase string) error
	// Runs reports the oldest workflow run waiting to be picked up in
	// owner/repo, the repository's run pickup state.
	Runs(ctx context.Context, apiBase, token, owner, repo string) (forgejo.RunPickup, error)
	// HoldingRun reports the run holding owner/repo's runner, the run an
	// operator cancels when the queue stalls.
	HoldingRun(ctx context.Context, apiBase, token, owner, repo string) (forgejo.RunHolder, error)
	// RunningTaskIDs reports the Actions task ids running in owner/repo, the
	// read the daemon's runningTasks seam makes.
	RunningTaskIDs(ctx context.Context, apiBase, token, owner, repo string) ([]int64, error)
}

// forgejoProber is infraProber over the Forgejo client. Every probe call gets
// the one HTTP client whose timeout is the whole budget of a request.
type forgejoProber struct {
	http *http.Client
}

// newForgejoProber builds the real prober.
func newForgejoProber() infraProber {
	return forgejoProber{http: &http.Client{Timeout: landingInfraProbeTimeout}}
}

func (p forgejoProber) Version(ctx context.Context, apiBase string) error {
	c, err := forgejo.NewClient("",
		forgejo.WithBaseURL(apiBase),
		forgejo.WithoutToken(),
		forgejo.WithHTTPClient(p.http))
	if err != nil {
		return err
	}
	_, err = c.Version(ctx)
	return err
}

// errActionsOff is forgejoProber.Runs' answer for a repository with Actions
// off: its Actions API answers 404 and its repository reads has_actions false.
var errActionsOff = errors.New("actions is switched off on the repository")

// actionsOff reports whether err is a 404 Actions read on a repository reading has_actions false.
func actionsOff(ctx context.Context, c *forgejo.Client, owner, repo string, err error) bool {
	var apiErr *forgejo.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		return false
	}
	r, rerr := c.Repository(ctx, owner, repo)
	return rerr == nil && r.HasActions != nil && !*r.HasActions
}

func (p forgejoProber) Runs(ctx context.Context, apiBase, token, owner, repo string) (forgejo.RunPickup, error) {
	c, err := forgejo.NewClient("",
		forgejo.WithBaseURL(apiBase),
		forgejo.WithToken(token),
		forgejo.WithHTTPClient(p.http))
	if err != nil {
		return forgejo.RunPickup{}, err
	}
	pickup, err := c.WaitingRun(ctx, owner, repo)
	if err != nil && actionsOff(ctx, c, owner, repo, err) {
		return forgejo.RunPickup{}, errActionsOff
	}
	return pickup, err
}

func (p forgejoProber) HoldingRun(ctx context.Context, apiBase, token, owner, repo string) (forgejo.RunHolder, error) {
	c, err := forgejo.NewClient("",
		forgejo.WithBaseURL(apiBase),
		forgejo.WithToken(token),
		forgejo.WithHTTPClient(p.http))
	if err != nil {
		return forgejo.RunHolder{}, err
	}
	return c.HoldingRun(ctx, owner, repo)
}

func (p forgejoProber) RunningTaskIDs(ctx context.Context, apiBase, token, owner, repo string) ([]int64, error) {
	c, err := forgejo.NewClient("",
		forgejo.WithBaseURL(apiBase),
		forgejo.WithToken(token),
		forgejo.WithHTTPClient(p.http))
	if err != nil {
		return nil, err
	}
	ids, err := c.RunningTaskIDs(ctx, owner, repo)
	if err != nil && actionsOff(ctx, c, owner, repo, err) {
		return nil, nil
	}
	return ids, err
}

// infraResult is one probe's raw outcome for one rig, before the recorder
// turns it into the timed observation the fields judge.
type infraResult struct {
	// available is false when the probe could not be made at all; reason then
	// says why and the field reads UNKNOWN.
	available bool
	reason    string
	ok        bool
	detail    string
	// waitingSince is when the oldest run waiting on a runner was created;
	// zero when nothing is waiting. waitingRun is that run's id.
	waitingSince time.Time
	waitingRun   int64
	// notApplicable is set when the rig is parked or its repository has Actions off.
	notApplicable bool
}

// unavailable is a probe that could not be made.
func unavailable(reason string) infraResult { return infraResult{reason: reason} }

// infraObservation is one probe's outcome for one rig as the state holds it,
// with the clock the field's verdict is judged by.
type infraObservation struct {
	infraResult
	// since is when the current failing run began; zero when OK or when the
	// probe could not be made.
	since time.Time
}

// probe renders the observation as the townhealth field input.
func (o infraObservation) probe() townhealth.InfraProbe {
	if !o.available {
		reason := o.reason
		if reason == "" {
			reason = "the probe has not run yet"
		}
		return townhealth.InfraProbe{Unavailable: reason}
	}
	return townhealth.InfraProbe{
		OK: o.ok, Since: o.since, Detail: o.detail,
		WaitingSince: o.waitingSince, WaitingRun: o.waitingRun,
		NotApplicable: o.notApplicable,
	}
}

// landingInfraState is the probe's last observation, guarded by its own
// mutex: the patrol writes it on its goroutine and the town health
// computation reads it on the heartbeat's.
type landingInfraState struct {
	mu sync.Mutex
	// rigs is every covered rig, sorted; empty until the first pass, and
	// empty again when no rig lands through Forgejo — which is what makes
	// the forgejo and runner fields absent rather than unknown.
	rigs    []string
	forgejo map[string]infraObservation
	runner  map[string]infraObservation
	// alertedForgejo and alertedRunner record that an escalation is open for
	// that condition, so a pass while it holds raises nothing further.
	alertedForgejo bool
	alertedRunner  bool
	warnExtra      sync.Once // the malformed extra_repos line, once per daemon run
}

// report is the probe's last observation as townhealth reads it.
func (st *landingInfraState) report() townhealth.LandingInfraReport {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.rigs) == 0 {
		return townhealth.LandingInfraReport{}
	}
	rep := townhealth.LandingInfraReport{Configured: true, Rigs: make([]townhealth.RigInfra, 0, len(st.rigs))}
	for _, name := range st.rigs {
		rep.Rigs = append(rep.Rigs, townhealth.RigInfra{
			Rig:     name,
			Forgejo: st.forgejo[name].probe(),
			Runner:  st.runner[name].probe(),
		})
	}
	return rep
}

// infraAlertAction is one escalation change a pass decided. Actions are
// applied by the caller after the state lock is released: gt escalate and
// gt escalate clear are subprocesses that can take seconds, and the health
// computation reads this state.
type infraAlertAction struct {
	key    string
	raise  bool
	detail string
	// reds is the rigs a raise is about, each with the field's own detail for
	// it: the text of the escalation and the repositories its body reads the
	// run holding the runner from. Empty for a clear.
	reds []infraRedRig
}

// infraRedRig is one rig whose probe reads red, with the health line's detail
// for it.
type infraRedRig struct {
	Rig    string
	Detail string
}

// triggerLandingInfraProbe runs one pass on its own goroutine when the
// patrol is on. A pass makes at most one request per instance plus one per
// rig, each bounded by landingInfraProbeTimeout, so inline it could stall the
// heartbeat by seconds; the single-flight guard drops a tick that arrives
// while a pass is still running rather than queueing it.
func (d *Daemon) triggerLandingInfraProbe() {
	if !d.isPatrolActive("landing_infra") {
		return
	}
	if !d.landingInfraRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer d.landingInfraRunning.Store(false)
		defer d.recoverPatrolPanic("landing_infra")
		d.runLandingInfraProbe(d.clk().Now())
	}()
}

// runLandingInfraProbe makes one pass: probe every covered rig, record what
// it saw, raise or clear the escalations the pass decided, and record the run.
func (d *Daemon) runLandingInfraProbe(now time.Time) {
	tgts := d.landingInfraTargets()
	d.applyInfraAlerts(d.nameHoldingRuns(tgts, d.probeLandingInfra(now, tgts)))
	d.recordPatrolRun(&patrolLastRunMemory{}, "landing_infra", d.clk().Now())
}

// applyInfraAlerts raises and clears the escalations a pass decided.
func (d *Daemon) applyInfraAlerts(actions []infraAlertAction) {
	for _, a := range actions {
		if a.raise {
			d.escalateAlert(a.key, landingInfraSource, a.detail)
			continue
		}
		d.clearAlerts(a.detail, a.key)
	}
}

// nameHoldingRuns gives a runner escalation the text naming the run holding
// the runner, which is the run whoever reads the escalation cancels to free
// the queue. A pass reads only the rigs whose escalation it is
// raising, so a stalled queue costs one read per red rig once, not one per
// tick; and every way that read can disappoint becomes the escalation's text,
// never a failure to raise the alarm the pass already decided on.
func (d *Daemon) nameHoldingRuns(tgts []landingInfraTarget, actions []infraAlertAction) []infraAlertAction {
	for i := range actions {
		if !actions[i].raise || actions[i].key != alertKeyRunnerOffline {
			continue
		}
		prober := d.infraProberOrDefault()
		for _, red := range actions[i].reds {
			t, ok := infraTargetFor(tgts, red.Rig)
			if !ok {
				continue
			}
			actions[i].detail += "\n" + holdingRunText(prober, t)
		}
	}
	return actions
}

// infraTargetFor is the target a pass covered for rig.
func infraTargetFor(tgts []landingInfraTarget, rig string) (landingInfraTarget, bool) {
	for _, t := range tgts {
		if t.Rig == rig {
			return t, true
		}
	}
	return landingInfraTarget{}, false
}

// holdingRunText is the escalation's line for the run holding a repository's
// runner: the repository, the workflow, the run's id and its number in the
// repository, the ref it runs on, the job holding the runner and the URL that
// opens the run. A run that cannot be read says so with the reason, which is
// what tells an operator to look at the viewer credential rather than at the
// runner.
func holdingRunText(prober infraProber, t landingInfraTarget) string {
	repo := t.Owner + "/" + t.Repo
	token, err := readInfraViewerToken(t)
	var holder forgejo.RunHolder
	if err == nil {
		holder, err = prober.HoldingRun(context.Background(), t.APIBase, token, t.Owner, t.Repo)
	}
	if err != nil {
		return "holding run: " + repo + ": could not be read: " + firstLine(err.Error())
	}
	if !holder.Found {
		return "holding run: " + repo + ": none: no run has been picked up"
	}
	line := fmt.Sprintf("holding run: %s %s run %d (#%d) on %s",
		repo, workflowFileBase(holder.Run.WorkflowID), holder.Run.ID, holder.Run.Index, holder.Run.PrettyRef)
	if holder.Job.Name != "" {
		line += ", job " + holder.Job.Name
	} else {
		line += ", no job running in it"
	}
	if holder.Run.HTMLURL != "" {
		line += "\nrun: " + holder.Run.HTMLURL
	}
	return line
}

// readInfraViewerToken reads the read-only viewer's token, the credential the
// deploy watch reads a repository with. It is read per raise into a
// local, so no token outlives the escalation that needed it.
func readInfraViewerToken(t landingInfraTarget) (string, error) {
	if t.ViewerTokenPath == "" {
		return "", errors.New("no " + config.ForgejoRoleViewer + " token file is configured")
	}
	return forgejo.ReadTokenFile(t.ViewerTokenPath)
}

// infraProberOrDefault is the prober a pass makes its calls with.
func (d *Daemon) infraProberOrDefault() infraProber {
	if d.landingInfraProber != nil {
		return d.landingInfraProber
	}
	return newForgejoProber()
}

// probeLandingInfra runs one pass over tgts and folds the outcome into the
// daemon's state, returning the escalation changes it decided. It holds the
// state lock only around the fold: the probes run before it is taken, and the
// escalations are left to the caller, so neither a slow request nor a slow
// gt escalate can stall the heartbeat that reads this state.
func (d *Daemon) probeLandingInfra(now time.Time, tgts []landingInfraTarget) []infraAlertAction {
	// A town where no rig lands through Forgejo has nothing to probe: the
	// state empties, the fields go absent, and an escalation left open for a
	// condition nothing observes any more is cleared.
	if len(tgts) == 0 {
		return d.landingInfra.observeNothing()
	}
	prober := d.infraProberOrDefault()
	// The role's token file is one path for the town; every target carries
	// the same one (landingInfraTargets). It is read here, per pass, into a
	// local: nothing that outlives the pass holds it.
	token, tokenErr := readLandingInfraToken(tgts[0])
	// One instance is asked once per pass: the version probe answers a
	// question about the instance, not about the rig that named it.
	versions := make(map[string]infraResult)
	forgejoObs := make(map[string]infraResult, len(tgts))
	runnerObs := make(map[string]infraResult, len(tgts))
	for _, t := range tgts {
		forgejoObs[t.Rig] = probeForgejo(prober, versions, t)
		if !t.Extra && rigParked(d.config.TownRoot, t.Rig) {
			runnerObs[t.Rig] = infraResult{available: true, notApplicable: true}
			continue
		}
		runnerObs[t.Rig] = probeRunPickup(prober, t, token, tokenErr)
	}
	return d.landingInfra.record(now, tgts, forgejoObs, runnerObs)
}

// readLandingInfraToken reads the landing bot's token, the one secret the
// probe needs, the way the landing worker reads it. A missing or unreadable
// file is not an error the probe invents a token for: it is the reason the
// runner probe cannot be made, and the field then reads unknown.
func readLandingInfraToken(t landingInfraTarget) (string, error) {
	if t.TokenErr != nil {
		return "", t.TokenErr
	}
	if t.TokenPath == "" {
		return "", errors.New("no landing bot token file is configured")
	}
	return forgejo.ReadTokenFile(t.TokenPath)
}

// probeForgejo asks the rig's instance its version, reusing the answer a
// previous target already got for the same instance.
func probeForgejo(prober infraProber, versions map[string]infraResult, t landingInfraTarget) infraResult {
	if t.BaseErr != nil {
		return unavailable(fmt.Sprintf("the rig's Forgejo settings name no usable remote URL: %v", t.BaseErr))
	}
	if seen, ok := versions[t.APIBase]; ok {
		return seen
	}
	res := infraResult{available: true}
	if err := prober.Version(context.Background(), t.APIBase); err != nil {
		res.detail = err.Error()
	} else {
		res.ok = true
	}
	versions[t.APIBase] = res
	return res
}

// rigParked reports whether rig reads parked; an unreadable park state is not parked.
func rigParked(townRoot, rig string) bool {
	p, err := townconfig.ParkState(townRoot, rig)
	return err == nil && p != nil
}

// probeRunPickup asks the rig's repository whether a run is waiting on a
// runner, and for how long. A queue the token cannot read is a question nobody
// could ask, so it reads UNKNOWN rather than a verdict: an instance-level
// runner no repository listing contains is exactly what made the old runner
// list answer 403.
func probeRunPickup(prober infraProber, t landingInfraTarget, token string, tokenErr error) infraResult {
	if t.BaseErr != nil {
		return unavailable(fmt.Sprintf("the rig's Forgejo settings name no usable remote URL: %v", t.BaseErr))
	}
	if tokenErr != nil {
		return unavailable("the landing bot's token is unusable: " + tokenErr.Error())
	}
	if token == "" {
		return unavailable("the landing bot's token file holds no token")
	}
	pickup, err := prober.Runs(context.Background(), t.APIBase, token, t.Owner, t.Repo)
	if errors.Is(err, errActionsOff) {
		return infraResult{available: true, notApplicable: true}
	}
	if err != nil {
		return unavailable("the run queue could not be read: " + err.Error())
	}
	// The run and its age are the whole observation; the field names both, and
	// its verdict is what judges them. ok stays the version probe's answer.
	if !pickup.Waiting {
		return infraResult{available: true}
	}
	return infraResult{available: true, waitingSince: pickup.Since, waitingRun: pickup.ID}
}

// record folds one pass into the state and returns the escalation changes:
// the forgejo condition is red while any covered rig's instance has failed for
// InfraRedAfter, the runner condition while any rig has had a run waiting on a
// runner for InfraRunnerRedAfter, or any extra repository for
// landingInfraExtraRunnerRedAfter. Each raises once and stays raised until the
// covered rigs all read green again.
func (st *landingInfraState) record(now time.Time, tgts []landingInfraTarget, forgejoObs, runnerObs map[string]infraResult) []infraAlertAction {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rigs = st.rigs[:0]
	for _, t := range tgts {
		st.rigs = append(st.rigs, t.Rig)
	}
	st.forgejo = advance(st.forgejo, st.rigs, forgejoObs, now)
	st.runner = advance(st.runner, st.rigs, runnerObs, now)

	var actions []infraAlertAction
	actions = append(actions, st.judge(now, forgejoCondition, st.forgejo, tgts, &st.alertedForgejo)...)
	actions = append(actions, st.judge(now, runPickupCondition, st.runner, tgts, &st.alertedRunner)...)
	return actions
}

// infraConditionSpec is one condition the patrol watches: the health line's
// field, the rule its verdicts come from, and the fingerprint and wording of
// its escalation.
type infraConditionSpec struct {
	field   string
	verdict func(townhealth.InfraProbe, time.Time) townhealth.Verdict
	// extraVerdict, when set, judges an extra_repos target in place of verdict.
	extraVerdict func(townhealth.InfraProbe, time.Time) townhealth.Verdict
	key          string
	failing      string
	back         string
}

// The two conditions. The wording names the failing run's age from the same
// constants the field judges by, so the escalation cannot drift from the line.
var (
	forgejoCondition = infraConditionSpec{
		field:   townhealth.FieldForgejo,
		verdict: townhealth.InfraVerdict,
		key:     alertKeyForgejoDown,
		failing: "the Forgejo instance the landing path uses has not answered for over " + townhealth.Short(townhealth.InfraRedAfter),
		back:    "the Forgejo instance answers again",
	}
	runPickupCondition = infraConditionSpec{
		field:        townhealth.FieldRunner,
		verdict:      townhealth.InfraRunnerVerdict,
		extraVerdict: extraRunnerVerdict,
		key:          alertKeyRunnerOffline,
		failing:      "a CI run has waited too long for a runner",
		back:         "CI is picking runs up again",
	}
)

// observeNothing empties the state when no rig lands through Forgejo: the
// fields go absent, and an escalation still open for a condition nothing
// observes any more is cleared rather than left to alarm forever.
func (st *landingInfraState) observeNothing() []infraAlertAction {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rigs = nil
	st.forgejo = nil
	st.runner = nil
	var actions []infraAlertAction
	if st.alertedForgejo {
		st.alertedForgejo = false
		actions = append(actions, infraAlertAction{key: alertKeyForgejoDown, detail: "no rig lands through Forgejo any more"})
	}
	if st.alertedRunner {
		st.alertedRunner = false
		actions = append(actions, infraAlertAction{key: alertKeyRunnerOffline, detail: "no rig lands through Forgejo any more"})
	}
	return actions
}

// judge decides one condition's escalation: raise it when any covered rig is
// red and none is open, clear it when every covered rig is green and one is
// open, and otherwise leave it alone. A degraded or unanswerable probe is
// neither: clearing on it would close an outage on evidence that does not say
// the outage ended.
func (st *landingInfraState) judge(now time.Time, c infraConditionSpec, obs map[string]infraObservation, tgts []landingInfraTarget, open *bool) []infraAlertAction {
	red, green, reds := infraCondition(obs, tgts, now, c)
	switch {
	case red && !*open:
		*open = true
		return []infraAlertAction{{key: c.key, raise: true, reds: reds, detail: c.failing + ": " + infraRedText(reds)}}
	case !red && green && *open:
		*open = false
		return []infraAlertAction{{key: c.key, detail: c.back}}
	default:
		return nil
	}
}

// infraRedText is the red rigs as one escalation's sentence names them.
func infraRedText(reds []infraRedRig) string {
	lines := make([]string, 0, len(reds))
	for _, red := range reds {
		lines = append(lines, red.Rig+": "+red.Detail)
	}
	return strings.Join(lines, "; ")
}

// infraCondition judges every covered target's probe: red when some target is
// red, green when every target is green, and the red targets' reasons for the
// alert to name. The reason is the field's own detail, so the escalation says
// what the health line says.
func infraCondition(obs map[string]infraObservation, tgts []landingInfraTarget, now time.Time, c infraConditionSpec) (red, green bool, reds []infraRedRig) {
	green = true
	for _, t := range tgts {
		p := obs[t.Rig].probe()
		verdict := c.verdict
		if t.Extra && c.extraVerdict != nil {
			verdict = c.extraVerdict
		}
		switch verdict(p, now) {
		case townhealth.Red:
			red, green = true, false
			reds = append(reds, infraRedRig{Rig: t.Rig, Detail: firstLine(townhealth.InfraField(c.field, t.Rig, p, now).Detail)})
		case townhealth.Green:
		default:
			green = false
		}
	}
	return red, green, reds
}

// extraRunnerVerdict is the runner verdict for an extra_repos app repository:
// the rig rule, with RED at landingInfraExtraRunnerRedAfter. It judges only the
// escalation; the health line still reads each runner field by the rig rule, so
// an app repository is red there at townhealth.InfraRunnerRedAfter.
func extraRunnerVerdict(p townhealth.InfraProbe, now time.Time) townhealth.Verdict {
	if p.Unavailable == "" && !p.WaitingSince.IsZero() && now.Sub(p.WaitingSince) >= landingInfraExtraRunnerRedAfter {
		return townhealth.Red
	}
	return townhealth.InfraRunnerVerdict(p, now)
}

// firstLine keeps one client error's first line. A Forgejo error carries the
// server's response body, and a message whose title is cut at the first
// newline should at least be cut at a complete sentence.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// advance folds one pass's results into the previous observations: a failure
// that was already failing keeps the time its run began, and a healthy or
// unanswerable probe clears it.
func advance(prev map[string]infraObservation, rigs []string, results map[string]infraResult, now time.Time) map[string]infraObservation {
	next := make(map[string]infraObservation, len(rigs))
	for _, rig := range rigs {
		res := results[rig]
		o := infraObservation{infraResult: res}
		if res.available && !res.ok {
			if before, ok := prev[rig]; ok && before.available && !before.ok {
				o.since = before.since
			}
			if o.since.IsZero() {
				o.since = now
			}
		}
		next[rig] = o
	}
	return next
}
