package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	updatejob "github.com/steveyegge/gastown/deploy/k8s/update-job"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/buildstamp"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/update"
)

// updateJobNamePrefix names the Job a pod roll creates: gt-update-<sha12> for
// the green commit it rolls to. The same commit names the same Job, so a second
// launch of one commit finds the first. It is updatejob's constant, which the
// admission policy in deploy/k8s/update-admission.yaml is held to.
const updateJobNamePrefix = updatejob.JobNamePrefix

const (
	// updateJobCreateTimeout bounds one create of the roll's Job, on the daemon's
	// clock. The create runs on the heartbeat, so a cluster that does not answer
	// costs this much and no more (gt-hlo2ac is the same class).
	updateJobCreateTimeout = 30 * time.Second

	// updateJobRequestSlack is how much shorter the create's request timeout is
	// than updateJobCreateTimeout, so the deadline on kubectl's context fires
	// before the daemon abandons the call and the two bounds agree.
	updateJobRequestSlack = 5 * time.Second

	// updateJobLookupTimeout bounds the gateway host lookup in gatewayURLForJob.
	// The launch runs on the heartbeat, so a stalled resolver must not hold it for
	// the system resolver's own retry budget; it is well under updateJobCreateTimeout.
	updateJobLookupTimeout = 5 * time.Second
)

// updateJobParkedNote ends the log line of a parked launch: what ends the park.
// A clock never does.
const updateJobParkedNote = "no retry until a newer pair-ready commit, an update Job for it in the cluster, or a daemon restart"

// errUpdateJobExists is what a cluster client returns when the Job it was asked
// to create is already there: the roll for that commit was launched already.
var errUpdateJobExists = errors.New("the update Job already exists")

// errUpdateJobNoAnswer is the create's outcome when the cluster did not answer
// within the bound. The create may still land on the server; the next attempt
// finds it by name.
var errUpdateJobNoAnswer = errors.New("the cluster did not answer the create within its bound")

// errUpdateJobPanicked is the create's outcome when the create panicked. The
// launch returns it at once rather than waiting out the bound.
var errUpdateJobPanicked = errors.New("the update job create panicked")

// errUpdateJobOutstanding refuses an attempt while an earlier abandoned create
// has not returned, so a hung cluster holds one goroutine, not one per attempt.
var errUpdateJobOutstanding = errors.New("an earlier create of the update Job has not returned")

// updateJobClient creates the roll's Job in the cluster from its rendered
// manifest, and bounds the request by requestTimeout. Production is
// kubectlUpdateJob; a test injects a fake.
type updateJobClient interface {
	CreateJob(ctx context.Context, name string, manifest []byte, requestTimeout time.Duration) error
	// ActiveJobs names the update Jobs the cluster has not yet seen finish.
	ActiveJobs(ctx context.Context) ([]string, error)
	// JobExists reports whether the cluster still holds the Job name. The Job a
	// finished roll leaves carries ttlSecondsAfterFinished, so a recorded Job can
	// be gone; a create would then succeed again.
	JobExists(ctx context.Context, name string) (bool, error)
}

// updateJobEncoder writes a rendered object as YAML. Production is
// updatejob.YAML; a test injects one that fails, since no rendered Job can fail
// to encode.
type updateJobEncoder func(w io.Writer, v any) error

// kubectlUpdateJob creates the Job with kubectl. It names no context, so in a pod
// kubectl uses the pod's service account. The manifest is written under dir first,
// because update.RunFunc has no stdin.
type kubectlUpdateJob struct {
	dir string
	run update.RunFunc
}

// newKubectlUpdateJob is the production client for a daemon in townRoot.
func newKubectlUpdateJob(townRoot string) updateJobClient {
	return kubectlUpdateJob{dir: update.Dir(townRoot), run: update.ExecRun}
}

// CreateJob applies manifest as the Job name, bounded by requestTimeout. kubectl
// reads zero as no bound, so a zero bound is refused before anything is written.
// kubectl's AlreadyExists answer is errUpdateJobExists; any other refusal names
// the exit status only, since the output of kubectl is not echoed.
//
// The bound is a context deadline, not kubectl's --request-timeout: with that flag
// kubectl loses its in-cluster config in the daemon pod and sends every request to
// http://localhost:8080, so the create fails (reproduced with kubectl
// v1.37.0). The deadline kills kubectl at the same point its own timeout would have.
func (k kubectlUpdateJob) CreateJob(ctx context.Context, name string, manifest []byte, requestTimeout time.Duration) error {
	if requestTimeout <= 0 {
		return fmt.Errorf("the create of %s has no request timeout to send", name)
	}
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return fmt.Errorf("create the update directory %s: %w", k.dir, err)
	}
	path := filepath.Join(k.dir, name+".yaml")
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		return fmt.Errorf("write the manifest of %s: %w", name, err)
	}
	bounded, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	out, exit, err := k.run(bounded, "", nil, "kubectl", "create", "-f", path)
	if err != nil {
		return fmt.Errorf("running kubectl create for %s: %w", name, err)
	}
	if exit == 0 {
		return nil
	}
	if strings.Contains(out, "AlreadyExists") {
		return errUpdateJobExists
	}
	return fmt.Errorf("kubectl create for %s exited %d", name, exit)
}

// updateJobCondition is one entry of a Job's status.conditions.
type updateJobCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// updateJobFinished reports whether a Job's conditions say it has finished: a
// Complete or a Failed condition with status True. Pod counts do not say it. A Job
// with a failed pod keeps starting pods while its backoffLimit allows, so a
// failed count alone is a roll still in progress.
func updateJobFinished(conds []updateJobCondition) bool {
	for _, c := range conds {
		if (c.Type == "Complete" || c.Type == "Failed") && c.Status == "True" {
			return true
		}
	}
	return false
}

// ActiveJobs lists the update's Jobs in the update namespace and names those whose
// conditions do not yet say they finished (updateJobFinished). A Job with no
// status, one that is suspended, one with a pod still running and one between
// retries are all active: a hold that read them as finished would start a second
// roll over a roll still in progress. kubectl's answer is read by its shape only;
// its output is not echoed.
func (k kubectlUpdateJob) ActiveJobs(ctx context.Context) ([]string, error) {
	out, exit, err := k.run(ctx, "", nil, "kubectl", "get", "jobs",
		"-n", updatejob.DefaultNamespace, "-l", "app.kubernetes.io/name="+updatejob.Name, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("running kubectl get jobs: %w", err)
	}
	if exit != 0 {
		return nil, fmt.Errorf("kubectl get jobs exited %d", exit)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Conditions []updateJobCondition `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, errors.New("the kubectl get jobs answer is not a Job list")
	}
	var active []string
	for _, j := range list.Items {
		if !strings.HasPrefix(j.Metadata.Name, updateJobNamePrefix) {
			continue
		}
		if updateJobFinished(j.Status.Conditions) {
			continue
		}
		active = append(active, j.Metadata.Name)
	}
	return active, nil
}

// JobExists reports whether the cluster still holds the Job name. kubectl's
// NotFound answer is the Job being gone, which is not an error: the sweep after
// ttlSecondsAfterFinished removes a finished Job, and an operator may delete one.
// Any other nonzero exit, or a run that cannot start, is an error, so a read the
// daemon cannot make never passes as gone. kubectl's answer is read by its shape
// only; its output is not echoed.
func (k kubectlUpdateJob) JobExists(ctx context.Context, name string) (bool, error) {
	out, exit, err := k.run(ctx, "", nil, "kubectl", "get", "job", name, "-n", updatejob.DefaultNamespace)
	if err != nil {
		return false, fmt.Errorf("running kubectl get job %s: %w", name, err)
	}
	if exit == 0 {
		return true, nil
	}
	if strings.Contains(out, "NotFound") {
		return false, nil
	}
	return false, fmt.Errorf("kubectl get job %s exited %d", name, exit)
}

// updateJobName is the Job name for the green commit sha.
func updateJobName(sha string) string {
	return updateJobNamePrefix + greenRefShortSHA(sha)
}

// launchUpdateJob creates the roll Job for the green commit sha. It is the UR
// template rendered for that commit, with the running daemon image, renamed to
// updateJobName(sha). A Job that already exists is errUpdateJobExists and is not
// created twice. The run it starts records its source as the daemon, since the
// patrol started it: the update container carries --from-daemon.
func (d *Daemon) launchUpdateJob(ctx context.Context, settings config.UpdateSettings, sha string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.updateJob == nil {
		return errors.New("no cluster client is wired into this daemon")
	}
	running, ok, err := d.runningImages()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("no values file names the running daemon image")
	}
	gatewayURL, err := d.gatewayURLForJob()
	if err != nil {
		return err
	}
	m, err := updatejob.Build(updatejob.Values{
		Image:        running.Daemon,
		GreenCommit:  sha,
		MaxRuntime:   settings.MaxRuntime,
		BdGatewayURL: gatewayURL,
		// The patrol starts this Job, so the run it begins records the daemon as
		// its source, not manual. The admission policy admits the flag only as the
		// update container's seventh argument.
		FromDaemon: true,
	})
	if err != nil {
		return fmt.Errorf("render the update Job: %w", err)
	}
	name := updateJobName(sha)
	m.Job.Metadata.Name = name
	encode := d.updateJobEncode
	if encode == nil {
		encode = updatejob.YAML
	}
	var buf bytes.Buffer
	if err := encode(&buf, m.Job); err != nil {
		return fmt.Errorf("encode the update Job: %w", err)
	}
	return d.updateJob.CreateJob(ctx, name, buf.Bytes(), d.updateJobRequestTimeout())
}

// runningImages is the image pair the running values file names, read from the
// town's gastown directory. A missing file answers false with no error; a file that
// cannot be read or parsed is an error, so the caller never takes it for absent.
func (d *Daemon) runningImages() (imagevalues.Values, bool, error) {
	running, ok, err := imagevalues.LoadIn(filepath.Join(d.config.TownRoot, "gastown"))
	if err != nil {
		return imagevalues.Values{}, false, fmt.Errorf("read the running images: %w", err)
	}
	return running, ok, nil
}

// bdGatewayServiceHost is the host name of the bd gateway's in-cluster Service in the
// namespace the Job lands in: bd-gateway.gt.svc. updatejob.Build gives the Job that
// namespace by default, and the daemon's kubectl calls name the same one, so the host
// is spelled from that constant. The Job resolves it through cluster DNS, so the
// daemon hands it on unchanged. The admission policy pins the same URL
// (deploy/k8s/update-admission.yaml), and a test holds the two equal.
const bdGatewayServiceHost = k8sdaemon.BdGatewayName + "." + updatejob.DefaultNamespace + ".svc"

// gatewayURLForJob is the gateway URL the update Job is given: the daemon's own
// BD_GATEWAY_URL with its host name, when it is a name, replaced by the address the
// daemon resolves. The daemon pod reaches the gateway through a hostAlias, which
// the admission policy forbids on the Job, so the Job is handed the
// address instead of the name the daemon's own environment carries. A host that is
// the gateway's in-cluster Service name is handed on as it is, since the Job reaches
// that name through cluster DNS. An unset variable stays empty and the Job renders
// without a gateway; a host that is already an IP is passed through. A value that
// carries userinfo is refused before any lookup: the gateway credential reaches the
// Job by file, so no valid setup carries one. An https host that is a name is
// refused: the address would stand in for the name in the TLS server name, and
// verification fails unless the certificate carries that address. The lookup is
// bounded by updateJobLookupTimeout. The raw value is never echoed in an error,
// since a credential may sit in it.
func (d *Daemon) gatewayURLForJob() (string, error) {
	raw := d.env(k8sdaemon.BdGatewayURLEnv)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("%s is not a URL with a host", k8sdaemon.BdGatewayURLEnv)
	}
	if u.User != nil {
		return "", fmt.Errorf("%s carries userinfo: the update Job takes its gateway credential from a file, so no valid setup needs one", k8sdaemon.BdGatewayURLEnv)
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil || host == bdGatewayServiceHost {
		return raw, nil
	}
	if u.Scheme == "https" {
		return "", fmt.Errorf("%s is an https URL on the name %s: the update Job cannot be given an address for it without breaking TLS verification", k8sdaemon.BdGatewayURLEnv, host)
	}
	lookup := d.lookupHost
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	addrs, err := boundedLookupHost(updateJobLookupTimeout, lookup, host)
	if err != nil {
		return "", fmt.Errorf("resolve the gateway host %s for the update Job: %w", host, err)
	}
	for _, addr := range addrs {
		ip := net.ParseIP(addr)
		if ip == nil || ip.To4() == nil {
			continue
		}
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort(ip.To4().String(), port)
		} else {
			u.Host = ip.To4().String()
		}
		return u.String(), nil
	}
	return "", fmt.Errorf("resolve the gateway host %s for the update Job: the lookup answered no IPv4 address", host)
}

// updateJobBound is the deadline on one create: updateJobCreateTimeout, unless a
// test shortened it through updateTriggerState.jobBound.
func (d *Daemon) updateJobBound() time.Duration {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	if d.updateTrigger.jobBound > 0 {
		return d.updateTrigger.jobBound
	}
	return updateJobCreateTimeout
}

// updateJobRequestTimeout is kubectl's bound on the create: the deadline less
// updateJobRequestSlack, so kubectl gives up before the daemon abandons the call.
func (d *Daemon) updateJobRequestTimeout() time.Duration {
	return d.updateJobBound() - updateJobRequestSlack
}

// launchUpdateJobBounded runs launchUpdateJob under updateJobBound on the
// daemon's clock. The create is abandoned at the deadline whether or not the
// cluster client honors its context, so one hung cluster costs the heartbeat one
// bound. An abandoned create keeps its goroutine until it returns;
// until then a later attempt returns errUpdateJobOutstanding instead of starting
// a second create. A create that times out is never recorded as launched: the
// retry finds the Job by its name if the server took it.
func (d *Daemon) launchUpdateJobBounded(settings config.UpdateSettings, sha string) error {
	d.updateTrigger.mu.Lock()
	outstanding := d.updateTrigger.jobOutstanding
	d.updateTrigger.mu.Unlock()
	if outstanding != nil {
		select {
		case <-outstanding:
		default:
			return errUpdateJobOutstanding
		}
	}
	returned := make(chan struct{})
	d.updateTrigger.mu.Lock()
	d.updateTrigger.jobOutstanding = returned
	d.updateTrigger.mu.Unlock()

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	deadline := d.clk().AfterFunc(d.updateJobBound(), func() { cancel(errUpdateJobNoAnswer) })
	defer deadline.Stop()

	done := make(chan error, 1)
	go func() {
		defer d.recoverPatrolPanic("update")
		// A panic in the create answers the caller here, ahead of the guard, so the
		// launch does not wait out the bound.
		completed := false
		defer func() {
			if !completed {
				done <- errUpdateJobPanicked
			}
		}()
		var err error
		// The create has returned, so it is no longer outstanding. This comes before
		// the send: the caller can take the answer and attempt the next launch at
		// once, and a close that waited for the goroutine to finish would let that
		// attempt find this create still outstanding. A panic closes it too.
		func() {
			defer close(returned)
			err = d.launchUpdateJob(ctx, settings, sha)
		}()
		completed = true
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errUpdateJobNoAnswer
	}
}

// pairReadySHAForRoll is the green commit a pod roll goes to: the pair-ready item
// that is ahead of the running commit. clone returns the rig's local clone, which
// judges ancestry with no fetch, the same read the pair check makes. Among several
// candidates the one every other descends from is the roll. It returns the sha, or
// "" and the reason no roll starts. A candidate the clone cannot judge refuses the
// whole decision, so an unjudged pair never stands in for a judged one. A candidate
// whose commit carries the skew guard's unreadable item is skipped, so one unread
// level does not stop a roll to a commit that reads fine; when nothing is left to
// roll and a candidate was shadowed, the reason names the unread level.
func pairReadySHAForRoll(items []attention.Item, running string, clone func(rig string) pairReadyGit) (string, string) {
	type candidate struct {
		sha string
		git pairReadyGit
	}
	// The guard's unreadable item can sit beside a ready item for the same commit
	// when the two cross passes; that commit is not a roll target.
	unread := map[string]bool{}
	for _, it := range items {
		if it.Kind == attention.KindDeployPairUnreadable && strings.HasPrefix(it.Key, pairReadySkewUnreadableKeyPrefix) {
			unread[it.SHA] = true
		}
	}
	var cands []candidate
	shadowed := ""
	for _, it := range items {
		if it.Kind != attention.KindDeployPairReady || it.SHA == running {
			continue
		}
		// A commit whose schema level the pass could not read is skipped, never
		// a reason to refuse the whole decision: a ready pair for a commit that
		// reads fine still rolls.
		if unread[it.SHA] {
			if shadowed == "" {
				shadowed = it.SHA
			}
			continue
		}
		git := clone(it.Rig)
		if git == nil {
			return "", fmt.Sprintf("clone missing: the local clone of %s is missing, so pair-ready %s cannot be judged", it.Rig, greenRefShortSHA(it.SHA))
		}
		ahead, err := git.IsAncestor(running, it.SHA)
		if err != nil {
			return "", fmt.Sprintf("ancestry check failed: judging pair-ready %s against the running commit in the local clone: %v", greenRefShortSHA(it.SHA), err)
		}
		if ahead {
			cands = append(cands, candidate{sha: it.SHA, git: git})
		}
	}
	switch len(cands) {
	case 0:
		// A shadowed commit is skipped above, so the reason names why nothing
		// was left to roll.
		if shadowed != "" {
			return "", fmt.Sprintf("the schema level of the bd pin of green/%s could not be read, so no roll starts", greenRefShortSHA(shadowed))
		}
		// A pair equal to the running commit is the build the daemon already
		// runs: naming it says why no roll starts.
		for _, it := range items {
			if it.Kind == attention.KindDeployPairReady && it.SHA == running {
				return "", "the daemon already runs " + greenRefShortSHA(running)
			}
		}
		return "", "no pair-ready green commit is ahead of the running commit"
	case 1:
		return cands[0].sha, ""
	}
	for _, c := range cands {
		newest := true
		for _, o := range cands {
			if o.sha == c.sha {
				continue
			}
			below, err := c.git.IsAncestor(o.sha, c.sha)
			if err != nil {
				return "", fmt.Sprintf("pair not judgeable: judging pair-ready %s against %s in the local clone: %v", greenRefShortSHA(o.sha), greenRefShortSHA(c.sha), err)
			}
			if !below {
				newest = false
				break
			}
		}
		if newest {
			return c.sha, ""
		}
	}
	return "", "commits not linear: the pair-ready green commits do not form one line; not launching"
}

// runningCommit is the commit the running daemon was rendered from: its own full
// build commit when it is one, else the commit line of the town's values file. A
// partial roll leaves the values file naming the old commit, so the file alone
// makes the build already live read as newer than the one the daemon runs; the
// daemon's own commit is the authority when it is known in full.
func (d *Daemon) runningCommit() (string, error) {
	if sha, err := d.fullBuildCommit(); err == nil {
		if _, err := buildstamp.Short(sha); err == nil {
			return sha, nil
		}
	}
	return pairReadyRunningCommit(d.config.TownRoot)
}

// triggerPodUpdate is the due decision for a daemon that runs as a pod. The roll
// starts only when a pair-ready green commit is ahead of the running one, and it
// starts as the Job the cluster runs, never as a child this process would lose
// when the roll replaces it. A pair whose Job the daemon has seen in the cluster
// is not due: its roll ran, and only a newer pair starts one.
func (d *Daemon) triggerPodUpdate(now time.Time, settings config.UpdateSettings, reason string, facts UpdateFacts) {
	running, err := d.runningCommit()
	if err != nil {
		d.noteUpdateNotDue("running commit unreadable: " + err.Error())
		return
	}
	items := d.pairReady.observed()
	sha, why := pairReadySHAForRoll(items, running, d.pairReadyBareClone)
	if sha == "" {
		d.noteUpdateNotDue(why)
		return
	}
	if hold := d.updateRollHold(now, facts, pairReadyRigFor(items, sha)); hold != "" {
		d.noteUpdateNotDue(hold)
		return
	}
	// The Job outlives the roll it ran: a partial roll leaves the running values
	// naming the same pair, so without this every window asks for a Job the
	// cluster already holds and logs a roll that keeps starting. The record is
	// checked against the cluster first: the sweep after ttlSecondsAfterFinished
	// (or an operator's delete) can take the Job away, and a Job that is gone is
	// no evidence the roll ran, so the pair is due again. A parked commit is
	// checked the same way, so a Job a person launched for it by hand reads as
	// already ran and clears the park.
	parkedSHA, parkedWhy := d.updateJobParked()
	if d.updateJobKnownExists(sha) || parkedSHA == sha {
		held, err := d.updateJobPresent(sha)
		if err != nil {
			if parkedSHA == sha {
				d.noteUpdateNotDue(fmt.Sprintf("the update Job for %s failed and is parked: %s; its update Job cannot be read: %v; not starting a roll", greenRefShortSHA(sha), parkedWhy, err))
				return
			}
			d.noteUpdateNotDue(fmt.Sprintf("the update Job for %s cannot be read: %v; not starting a roll", greenRefShortSHA(sha), err))
			return
		}
		if held {
			d.noteUpdateJobSuccess()
			d.noteUpdateJobExists(sha)
			d.noteUpdateNotDue(updateJobAlreadyRan(sha))
			return
		}
		d.forgetUpdateJobExists(sha)
	} else {
		// A daemon that did not create the Job (a new process, or one another
		// hand made) reads the cluster before the due line, so a Job the cluster
		// holds is reported not due rather than as a roll that never starts.
		// A read that fails holds nothing here: the roll is decided
		// as before, and a cluster the create cannot reach is reported there.
		if held, readErr := d.updateJobPresent(sha); readErr == nil && held {
			d.noteUpdateJobSuccess()
			d.noteUpdateJobExists(sha)
			d.noteUpdateNotDue(updateJobAlreadyRan(sha))
			return
		}
	}
	if parkedSHA != "" {
		if parkedSHA == sha {
			d.noteUpdateNotDue(fmt.Sprintf("the update Job for %s failed and is parked: %s", greenRefShortSHA(sha), parkedWhy))
			return
		}
		// A newer pair-ready commit is a new roll, so the old commit's park ends.
		d.clearUpdateJobPark()
	}
	d.clearUpdateNotDue()
	// The pod's due maintenance runs before the roll replaces the daemon. Its
	// cycle runs on its own goroutine, so the heartbeat never waits: the roll
	// waits for a later check once the cycle has ended.
	if _, waiting := d.maintenanceBeforeRoll(d.ctx); waiting {
		return
	}
	d.logger.Printf("update: due (%s); pair-ready %s; starting the update Job", reason, greenRefShortSHA(sha))
	err = d.launchUpdateJobBounded(settings, sha)
	switch {
	case errors.Is(err, errUpdateJobExists):
		// The roll for this commit is in the cluster already: wait out the
		// suppression as for a launch, rather than create it again.
		d.noteUpdateJobSuccess()
		d.noteUpdateLaunch(now)
		d.noteUpdateJobExists(sha)
		d.noteUpdateNotDue(updateJobAlreadyRan(sha))
		d.logger.Printf("update: Job %s is already launched", updateJobName(sha))
	case errors.Is(err, errUpdateJobNoAnswer):
		why := fmt.Sprintf("timed out after %s", d.updateJobBound())
		d.noteUpdateJobFailure(sha, why)
		d.logger.Printf("update: launch of the update Job %s; parked: %s", why, updateJobParkedNote)
	case errors.Is(err, errUpdateJobOutstanding):
		// An earlier create is still out on the cluster. That is a wait, not a
		// refused launch of this commit, so it parks nothing.
		d.logger.Printf("update: waiting on an outstanding Job create; %s not started", updateJobName(sha))
	case err != nil:
		d.noteUpdateJobFailure(sha, err.Error())
		d.logger.Printf("update: launch of the update Job for %s failed: %v; parked: %s", greenRefShortSHA(sha), err, updateJobParkedNote)
	default:
		d.noteUpdateJobSuccess()
		d.noteUpdateLaunch(now)
		d.noteUpdateJobExists(sha)
		d.logger.Printf("update: created Job %s", updateJobName(sha))
	}
}

// updateRollHold names the reason a pod roll to the pair-ready commit must not
// start now, or "" when none holds. Every hold is read before a Job is created,
// and a read that fails holds the roll rather than passing as clear:
//   - an unfinished roll: a run is in progress (its heartbeat is fresh, or it
//     launched inside the suppression window), or a gt-update-* Job is still active;
//   - the maintenance flag is held (a gc cycle, a squash run, or the archive pass),
//     so a roll would kill it in flight;
//   - the daily budget check is running, so a roll would cut it short before it
//     writes its record;
//   - a person set the roll hold (roll-hold.json); an unreadable hold record holds too;
//   - main's verdict: the post-land verdict of main's tip (mainVerdictHold).
//
// The failed-run hold on main's target and the min_interval hold are updateDue's,
// which runs before this: it answers due only when the last run ended at least
// MinInterval ago, or none has ended.
func (d *Daemon) updateRollHold(now time.Time, facts UpdateFacts, rig string) string {
	if facts.Running {
		return "an update run is in progress"
	}
	// No bound on how long the flag may stay held, by choice: a flag stuck held
	// surfaces through the town's drift red hold (3 hours or 100 landings behind),
	// and the gc cycle has its own timeouts. A hold past maintenanceFlagAlarmBound
	// also wakes the overseer (collectUpdateRollHeld).
	if d.maintenanceGCRunning.Load() {
		holder := d.maintenanceFlagHolderName()
		at := d.clk().Now()
		if held := at.Sub(d.maintenanceFlagHeld.start(at)); held >= maintenanceFlagAlarmBound && d.maintenanceFlagHeld.announce() {
			d.logger.Printf("update: a roll has been held %s by %s (step %s)", held, holder, d.maintenanceRunningStep())
		}
		return "the maintenance flag is held by " + holder + "; not starting a roll"
	}
	d.maintenanceFlagHeld.clear()
	if d.tierSweepBudgetRunning.Load() {
		return "the daily budget check is running; not starting a roll"
	}
	hold, held, err := update.ReadRollHold(d.config.TownRoot)
	if err != nil {
		return "the roll hold cannot be read: " + err.Error() + "; not starting a roll"
	}
	if held {
		return fmt.Sprintf("update rolls held by %s since %s: %s", hold.Owner, hold.Since.Format(time.RFC3339), hold.Reason)
	}
	active, err := d.activeUpdateJobs()
	if err != nil {
		return "the update Jobs cannot be read: " + err.Error() + "; not starting a roll"
	}
	if len(active) > 0 {
		return "update Job " + strings.Join(active, ", ") + " is still active; not starting a roll"
	}
	if rig == "" {
		return "no rig names the pair-ready commit, so main's verdict cannot be read; not starting a roll"
	}
	return d.mainVerdictHold(now, rig)
}

// maintenanceFlagHolderName names the maintenance flag's holder for a hold reason
// and the held item.
func (d *Daemon) maintenanceFlagHolderName() string {
	if holder, _ := d.maintenanceFlagHolder.Load().(string); holder != "" {
		return holder
	}
	return "a maintenance cycle"
}

// maintenanceFlagHold is when an update roll first saw the maintenance flag held,
// and whether its long-hold line is logged. The trigger and the attention pass
// both read it, so a lock guards it.
type maintenanceFlagHold struct {
	mu        sync.Mutex
	since     time.Time // zero when no hold is recorded
	announced bool
}

// start records a hold first seen at now unless one is recorded, and returns the
// recorded start.
func (h *maintenanceFlagHold) start(now time.Time) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.since.IsZero() {
		h.since = now
	}
	return h.since
}

// clear forgets the recorded hold: the flag is free.
func (h *maintenanceFlagHold) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.since, h.announced = time.Time{}, false
}

// heldSince returns the recorded start, zero when none is recorded.
func (h *maintenanceFlagHold) heldSince() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.since
}

// announce reports whether the long-hold line is owed for the recorded hold, and
// marks it given.
func (h *maintenanceFlagHold) announce() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	owed := !h.announced
	h.announced = true
	return owed
}

// updatePendingVerdictBound is how long main's tip may stay pending before a roll
// holds on it. The post-land runner alarms a pending verdict once its
// post_land_timeout passes (landworker.PostLandStatusDefaultTimeout unless the rig
// sets merge_queue.post_land_timeout) and keeps the entry readable for its alarm
// window after that. This bound sits above that default, so a verdict the runner
// still allows passes and one it has alarmed holds. A rig whose timeout is longer
// than this bound holds on verdicts the runner is still waiting for: raise the
// bound with the timeout.
const updatePendingVerdictBound = 90 * time.Minute

// updatePendingBound is updatePendingVerdictBound, unless a test set
// pendingVerdictBound to shorten it.
func (d *Daemon) updatePendingBound() time.Duration {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	if d.updateTrigger.pendingVerdictBound > 0 {
		return d.updateTrigger.pendingVerdictBound
	}
	return updatePendingVerdictBound
}

// mainVerdictHold names why a roll onto rig must wait for main's verdict, or ""
// when main's tip is green or a young pending verdict. Main's tip is read from
// origin, and its verdict from the rig's post-land runner. The rules:
//   - red: hold, named with the tip;
//   - pending: pass while young; a verdict pending past updatePendingBound holds,
//     since a sweep that stalled is not a green;
//   - unknown (no verdict recorded for the tip): hold;
//   - a tip that cannot be resolved, a store that cannot be read, or no runner for
//     the rig: hold, each with its own reason.
func (d *Daemon) mainVerdictHold(now time.Time, rig string) string {
	tip, err := d.rigMainTip(rig)
	if err != nil {
		return fmt.Sprintf("main's tip for %s cannot be resolved: %v; not starting a roll", rig, err)
	}
	v, err := d.rigVerdictOf(rig, tip)
	if err != nil {
		return fmt.Sprintf("main's verdict for %s cannot be read: %v; not starting a roll", rig, err)
	}
	switch v.State {
	case landworker.CommitVerdictGreen:
		return ""
	case landworker.CommitVerdictRed:
		return fmt.Sprintf("main is red at %s; not starting a roll onto it", greenRefShortSHA(tip))
	case landworker.CommitVerdictPending:
		age := now.Sub(v.Since)
		if age > d.updatePendingBound() {
			return fmt.Sprintf("main's verdict is still pending after %s; not starting a roll", formatUpdateAge(age))
		}
		return ""
	}
	return fmt.Sprintf("no post-land verdict is recorded for main's tip %s; not starting a roll", greenRefShortSHA(tip))
}

// rigMainTip is the tip of rig's main as origin reports it, read through the
// rig's bare repository under a bound. It never fetches. A failed read is an
// error, so a tip the daemon cannot read is never taken as green.
func (d *Daemon) rigMainTip(rig string) (string, error) {
	run := d.updateRemoteRun
	if run == nil {
		run = update.ExecRun
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateRemoteTimeout)
	defer cancel()
	return update.RemoteMainSHA(ctx, run, constants.RigBareRepoPath(filepath.Join(d.config.TownRoot, rig)))
}

// rigVerdictOf is the post-land verdict of commit on rig, read from the rig's
// post-land runner. A rig with no runner has no verdict to read.
func (d *Daemon) rigVerdictOf(rig, commit string) (landworker.CommitVerdict, error) {
	runner := d.postLandRunners.get(rig)
	if runner == nil {
		return landworker.CommitVerdict{}, fmt.Errorf("no post-land runner is wired for %s", rig)
	}
	return runner.VerdictOf(commit)
}

// activeUpdateJobs names the update Jobs the cluster still runs, under the same
// bound as a create.
func (d *Daemon) activeUpdateJobs() ([]string, error) {
	if d.updateJob == nil {
		return nil, errors.New("no cluster client is wired into this daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), d.updateJobBound())
	defer cancel()
	return d.updateJob.ActiveJobs(ctx)
}

// pairReadyRigFor is the rig of the pair-ready item for sha, or "" when none names
// it.
func pairReadyRigFor(items []attention.Item, sha string) string {
	for _, it := range items {
		if it.Kind == attention.KindDeployPairReady && it.SHA == sha {
			return it.Rig
		}
	}
	return ""
}

// updateJobParked names the commit a failed pod launch parked and the failure it
// was parked for; both empty when none is parked.
func (d *Daemon) updateJobParked() (sha, why string) {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	return d.updateTrigger.jobParkedSHA, d.updateTrigger.jobParkedWhy
}

// noteUpdateJobFailure parks the commit a pod launch failed for, so no later
// heartbeat creates the Job again until something changes.
func (d *Daemon) noteUpdateJobFailure(sha, why string) {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	d.updateTrigger.jobParkedSHA = sha
	d.updateTrigger.jobParkedWhy = why
}

// clearUpdateJobPark ends the park once a newer pair-ready commit is the roll's
// target, so the old commit's failure no longer holds the roll.
func (d *Daemon) clearUpdateJobPark() {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	d.updateTrigger.jobParkedSHA = ""
	d.updateTrigger.jobParkedWhy = ""
}

// noteUpdateJobSuccess clears the park once the commit's Job is in the cluster,
// whether this daemon created it or a person did.
func (d *Daemon) noteUpdateJobSuccess() {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	d.updateTrigger.jobParkedSHA = ""
	d.updateTrigger.jobParkedWhy = ""
}

// updateJobAlreadyRan is the not-due reason for a pair whose Job the cluster
// already holds: a launch of it would find the same Job.
func updateJobAlreadyRan(sha string) string {
	return fmt.Sprintf("the roll for %s already ran", greenRefShortSHA(sha))
}

// updateJobKnownExists reports whether this daemon knows the cluster holds the
// Job for sha: a create of it succeeded or answered AlreadyExists.
func (d *Daemon) updateJobKnownExists(sha string) bool {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	return d.updateTrigger.jobExistsFor == sha
}

// noteUpdateJobExists records that the cluster holds the Job for sha, so that
// pair starts no new roll until a newer one is ready.
func (d *Daemon) noteUpdateJobExists(sha string) {
	d.updateTrigger.mu.Lock()
	d.updateTrigger.jobExistsFor = sha
	d.updateTrigger.mu.Unlock()
}

// forgetUpdateJobExists drops the record for sha once the cluster no longer holds
// its Job, so the pair is due again. A record for another sha is left alone, since
// this read says nothing about it.
func (d *Daemon) forgetUpdateJobExists(sha string) {
	d.updateTrigger.mu.Lock()
	defer d.updateTrigger.mu.Unlock()
	if d.updateTrigger.jobExistsFor == sha {
		d.updateTrigger.jobExistsFor = ""
	}
}

// updateJobPresent reports whether the cluster still holds the Job for sha, under
// the same bound as a create. A read that fails is an error, so a recorded Job is
// dropped only when the cluster says it is gone: a cluster the daemon cannot ask
// holds the pair rather than passing as absent.
func (d *Daemon) updateJobPresent(sha string) (bool, error) {
	if d.updateJob == nil {
		return false, errors.New("no cluster client is wired into this daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), d.updateJobBound())
	defer cancel()
	return d.updateJob.JobExists(ctx, updateJobName(sha))
}
