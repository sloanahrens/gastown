package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/update"
)

// dnsLabelPattern is what a Kubernetes namespace or Deployment name must be; a
// value that reaches the kubectl argv is checked against it first.
var dnsLabelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// maxDNSLabelLength is the longest DNS label a namespace or Deployment name may be.
const maxDNSLabelLength = 63

// isDNSLabel reports whether name is a DNS label within the length limit.
func isDNSLabel(name string) bool {
	return len(name) <= maxDNSLabelLength && dnsLabelPattern.MatchString(name)
}

// podDaemonSwap puts a digest install's pair in force on a daemon that runs as a
// pod. Apply moves up to four Deployments to the pair: the bd gateway's, whose
// container takes the gateway image; the daemon's, whose container takes the daemon
// image and whose pod template takes the polecat image annotation; the dashboard's,
// whose container takes the daemon image; and the trackerd's, whose container takes
// the daemon image too. The trackerd moves first and its rollout completes before
// anything else moves: a new gateway speaks the new level to trackerd, which refuses
// a level it does not yet know. The gateway moves next, and the daemon does not move
// until the gateway's rollout is complete and its pod Ready (its readiness probe is
// bdgw ready), since the compatibility rule lets a gateway change run with the
// previous daemon for one roll. The gateway, the dashboard and the trackerd are
// optional, so Apply asks the cluster whether each Deployment exists and moves it only
// when it does and the pair names its image.
// It patches what it moves, then waits for each rollout, so the pair moves as one
// step and the caller's wait, restore and escalation work as they do for the
// container daemon. Before the first real patch it issues every patch, the
// trackerd's included, once with --dry-run=server, in the order the real patches
// run, so a patch the cluster refuses fails the swap with nothing moved. It also
// moves the registry prune and tracker-backup CronJobs, when the cluster has each,
// after the daemon's rollout and the dashboard's and trackerd's steps, with no wait.
// RunningPair reads the pair the Deployment runs now, which an
// install records before it swaps: the update Job's init container rewrites the
// values file with the new pair first. Apply refuses a pair whose daemon, polecat
// or bd gateway is not a digest reference, and a swap missing its context,
// namespace, rollout timeout or gateway rollout timeout, before any command
// runs. A failed step is named by the step and its exit, never by the command's
// output, which can hold a secret; a gateway step's failure is returned as
// update.GatewayStepError, so the install names the gateway rather than the
// daemon rollout that never started.
type podDaemonSwap struct {
	// Context is the kubectl context the Deployment runs in. Required unless
	// InCluster, and refused with it.
	Context string
	// InCluster runs kubectl with no --context, in the cluster the pod is in,
	// through the pod's service account.
	InCluster bool
	// Namespace is the namespace the Deployment runs in. Required.
	Namespace string
	// Deployment is the daemon's Deployment, whose daemon container takes the
	// image. Empty means the daemon's own Deployment name, k8sdaemon.Name. The
	// dashboard's Deployment is always k8sdaemon.DashboardName.
	Deployment string
	// Run runs kubectl. Every command Apply makes goes through it.
	Run update.RunFunc
	// RolloutTimeout bounds the wait for the rollout. Required; zero is refused.
	RolloutTimeout time.Duration
	// GatewayRolloutTimeout bounds the bd gateway's rollout wait. Required; zero
	// is refused, so no swap waits on a bound nobody chose.
	GatewayRolloutTimeout time.Duration
	// Sleep waits one poll step of the drain wait. Required; nil is refused, as a
	// nil rollout timeout is, so no swap waits on a sleep nobody chose.
	Sleep func(context.Context, time.Duration) error
	// Now reads the clock the drain wait's bound is measured against. Required;
	// nil is refused, as a nil rollout timeout is.
	Now func() time.Time
	// Out receives the one line Apply prints when the cluster has no dashboard
	// Deployment and the dashboard is not moved. Nil discards it.
	Out io.Writer
	// marshal encodes the patch. Nil means json.Marshal; a test replaces it, since
	// the patch holds only strings and no value of it fails to encode.
	marshal func(any) ([]byte, error)

	// readPruneManifest reads deploy/k8s/registry-prune.yaml at commit. Nil
	// refuses a committed pair (gt-6010kr).
	readPruneManifest func(commit string) ([]byte, error)
}

var _ update.ImageSwap = podDaemonSwap{}
var _ update.ImageRunningPair = podDaemonSwap{}

// dashboardAbsentLine is what Apply prints when the cluster has no dashboard
// Deployment, so the operator can see the dashboard was not moved.
const dashboardAbsentLine = "dashboard Deployment not found; not moved"

// registryPruneAbsentLine is what Apply prints when the cluster has no registry
// prune CronJob, so the operator can see the CronJob was not moved.
const registryPruneAbsentLine = "registry prune CronJob not found; not moved"

// registryPruneManifestRelPath is the manifest the roll compares the live prune
// pod template with, read at the rolled commit (gt-6010kr).
const registryPruneManifestRelPath = "deploy/k8s/registry-prune.yaml"

// registryPruneNoCommitLine is what Apply prints when the pair names no commit,
// so the pod template compare is skipped (gt-6010kr).
const registryPruneNoCommitLine = "registry prune CronJob pod template compare skipped: the pair names no commit"

// gatewayRolloutTimeout is the bound a digest install wires for the bd gateway's
// rollout, the wait between the gateway's patch and the daemon's. The gateway
// must be new and Ready before the daemon that needs it moves, so a gateway that
// never comes Ready fails the roll and restores the previous images while the
// daemon is still on its old pair; the bound is its own constant rather than the
// daemon's restart bound for that reason. daemonImageSwap wires it, as it wires
// the daemon's restart bound, so the live install takes both through one seam.
const gatewayRolloutTimeout = 3 * time.Minute

// runningPairJSONPath reads the pair the daemon's Deployment runs: the daemon
// container's image, then the pod template's polecat image annotation, on two
// lines. The annotation key's dot is escaped, as jsonpath requires. Both halves
// are read in one command, so a pair is one Deployment read.
var runningPairJSONPath = `{.spec.template.spec.containers[?(@.name=="` + k8sdaemon.Name + `")].image}{"\n"}{.spec.template.metadata.annotations.` +
	strings.ReplaceAll(k8sdaemon.PolecatImageAnnotation, ".", `\.`) + `}`

// gatewayImageJSONPath reads the bd gateway Deployment's name and the image its
// container runs, on two lines. The name line is what tells a missing Deployment
// (kubectl prints nothing for --ignore-not-found) from one whose gateway
// container names no image, which is an error, never an absent gateway.
var gatewayImageJSONPath = `{.metadata.name}{"\n"}{.spec.template.spec.containers[?(@.name=="` + k8sdaemon.BdGatewayName + `")].image}`

// RunningPair reads the pair the daemon runs now: its Deployment's daemon
// container image and polecat image annotation, and the bd gateway image the
// cluster runs, which is empty until the town has a bd-gateway Deployment. An
// install records the result before it swaps, so a failed install puts back the
// pair the cluster ran. The pair names no commit, since a Deployment carries no
// build. A command that fails, prints no pair, or names a half that is not a
// digest reference is an error naming the step; the command's output is not.
// A Deployment with no polecat annotation is refused on purpose: the update flow
// is pair-based, and a roll without the polecat half would stop dispatch, so an
// unannotated daemon is not a supported install target.
func (s podDaemonSwap) RunningPair(ctx context.Context) (update.ImagePair, error) {
	if err := s.validateTarget(); err != nil {
		return update.ImagePair{}, err
	}
	const step = "the running pair read"
	out, err := s.kubectlOutput(ctx, step, "get", "deployment/"+s.deployment(), "-o", "jsonpath="+runningPairJSONPath)
	if err != nil {
		return update.ImagePair{}, err
	}
	daemon, polecat, found := strings.Cut(out, "\n")
	if !found {
		return update.ImagePair{}, fmt.Errorf("%s printed no pair", step)
	}
	pair := update.ImagePair{Daemon: strings.TrimSpace(daemon), Polecat: strings.TrimSpace(polecat)}
	for _, half := range []struct{ what, ref string }{
		{"daemon", pair.Daemon},
		{"polecat", pair.Polecat},
	} {
		if !imagevalues.ValidRef(half.ref) {
			return update.ImagePair{}, fmt.Errorf("%s found %s image %q, which is not a digest reference, so the pair cannot be restored to it", step, half.what, half.ref)
		}
	}
	if pair.Bd, err = s.gatewayImage(ctx); err != nil {
		return update.ImagePair{}, err
	}
	return pair, nil
}

// gatewayImage reads the bd gateway image the cluster runs, empty when the
// cluster has no bd-gateway Deployment yet (the town before the cutover). A
// Deployment that exists but names no digest image is an error: a gateway the
// cluster runs names the image the pair compares and can restore.
func (s podDaemonSwap) gatewayImage(ctx context.Context) (string, error) {
	const step = "the bd gateway image read"
	out, err := s.kubectlOutput(ctx, step, "get", "deployment/"+k8sdaemon.BdGatewayName, "-o", "jsonpath="+gatewayImageJSONPath, "--ignore-not-found")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "", nil
	}
	name, image, found := strings.Cut(out, "\n")
	if !found || strings.TrimSpace(name) != k8sdaemon.BdGatewayName {
		return "", fmt.Errorf("%s printed no %s image", step, k8sdaemon.BdGatewayName)
	}
	image = strings.TrimSpace(image)
	if !imagevalues.ValidRef(image) {
		return "", fmt.Errorf("%s found bd gateway image %q, which is not a digest reference, so the pair cannot be restored to it", step, image)
	}
	return image, nil
}

// Apply waits for any daemon pod the cluster is still terminating, then patches
// the trackerd's Deployment when the cluster has one and waits for that rollout,
// then patches the bd gateway's Deployment when the cluster has one and the pair
// names its image, waits for that rollout, then patches the daemon's Deployment and
// the dashboard's when the cluster has it, and waits for each of those. All the bodies
// are encoded, and the cluster is asked which Deployments and registry prune CronJob
// exist, before any patch runs. Each patch is then issued once with --dry-run=server,
// the trackerd's included, in the order the real patches run, so a patch the cluster
// refuses fails the swap before the first real patch. A failure before the first real
// patch, the drain wait and the existence reads included, is returned as
// update.SwapNotStartedError; a failed step stops the swap at that step, and a failed
// trackerd step moves nothing else. The trackerd is patched and waited on before the
// gateway's patch; an absent trackerd runs no further command and prints nothing. The
// drain wait comes before the first patch, so a restore cannot patch the draining
// pod's own ReplicaSet up beside it. After the daemon's rollout and the dashboard's
// step, each present CronJob is patched to the pair and not waited on, or its absent
// line printed.
// The caller restores the previous pair through this same Apply, which asks the same
// question and moves whichever Deployments and CronJobs exist.
func (s podDaemonSwap) Apply(ctx context.Context, pair update.ImagePair) error {
	if err := s.validate(pair); err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	daemonPatch, err := s.daemonPatch(pair)
	if err != nil {
		return update.SwapNotStartedError{Err: fmt.Errorf("encoding the daemon's pod patch: %w", err)}
	}
	dashboardPatch, err := s.dashboardPatch(pair)
	if err != nil {
		return update.SwapNotStartedError{Err: fmt.Errorf("encoding the dashboard's pod patch: %w", err)}
	}
	gatewayPatch := ""
	if pair.Bd != "" {
		if gatewayPatch, err = s.gatewayPatch(pair); err != nil {
			return update.SwapNotStartedError{Err: fmt.Errorf("encoding the bd gateway's pod patch: %w", err)}
		}
	}
	trackerdPatch, err := s.trackerdPatch(pair)
	if err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	if err := s.waitDaemonDrain(ctx); err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	present, err := s.dashboardPresent(ctx)
	if err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	gatewayPresent, err := s.gatewayPresent(ctx)
	if err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	trackerdPresent, err := s.trackerdPresent(ctx)
	if err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	move, err := s.pruneCronJob(ctx, pair)
	if err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	trackerBackup, err := s.trackerBackupCronJob(ctx, pair)
	if err != nil {
		return update.SwapNotStartedError{Err: err}
	}
	movesGateway := gatewayPresent && pair.Bd != ""
	daemon, dashboard := s.deployment(), k8sdaemon.DashboardName
	// Every patch is proved against the cluster server-side, in the order the real
	// patches run, before the first real patch changes anything. A server dry run
	// authorizes the verb as the real patch does, so a Role without it refuses here
	// and the swap has moved nothing.
	var writes []swapPatch
	if trackerdPresent {
		writes = append(writes, swapPatch{"the trackerd's patch", "deployment/" + k8sdaemon.TrackerName, trackerdPatch})
	}
	if movesGateway {
		writes = append(writes, swapPatch{"the bd gateway's patch", "deployment/" + k8sdaemon.BdGatewayName, gatewayPatch})
	}
	writes = append(writes, swapPatch{"the daemon's patch", "deployment/" + daemon, daemonPatch})
	if present {
		writes = append(writes, swapPatch{"the dashboard's patch", "deployment/" + dashboard, dashboardPatch})
	}
	if move.present {
		writes = append(writes, swapPatch{"the registry prune CronJob's patch", "cronjob/" + registryPruneCronJob, move.patch})
	}
	if trackerBackup.present {
		writes = append(writes, swapPatch{"the tracker backup CronJob's patch", "cronjob/" + k8sdaemon.TrackerBackupName, trackerBackup.patch})
	}
	for _, write := range writes {
		if err := s.dryRunPatch(ctx, write); err != nil {
			return update.SwapNotStartedError{Err: err}
		}
	}
	timeout := "--timeout=" + s.RolloutTimeout.String()
	if trackerdPresent {
		// The trackerd is new and Ready before the gateway that speaks the new level
		// to it moves; a trackerd step that fails moves nothing else.
		if err := s.kubectl(ctx, "the trackerd's patch", "patch", "deployment/"+k8sdaemon.TrackerName, "--type=strategic", "-p", trackerdPatch); err != nil {
			return err
		}
		if err := s.kubectl(ctx, "the trackerd's rollout status", "rollout", "status", "deployment/"+k8sdaemon.TrackerName, timeout); err != nil {
			return err
		}
	}
	if movesGateway {
		// The gateway is new before the daemon that needs it: the daemon's patch
		// waits on this rollout, whose completion requires the bdgw ready probe.
		if err := s.kubectl(ctx, "the bd gateway's patch", "patch", "deployment/"+k8sdaemon.BdGatewayName, "--type=strategic", "-p", gatewayPatch); err != nil {
			return update.GatewayStepError{Err: err}
		}
		gatewayTimeout := "--timeout=" + s.GatewayRolloutTimeout.String()
		if err := s.kubectl(ctx, "the bd gateway's rollout status", "rollout", "status", "deployment/"+k8sdaemon.BdGatewayName, gatewayTimeout); err != nil {
			return update.GatewayStepError{Err: err}
		}
	}
	if err := s.kubectl(ctx, "the daemon's patch", "patch", "deployment/"+daemon, "--type=strategic", "-p", daemonPatch); err != nil {
		return err
	}
	if present {
		if err := s.kubectl(ctx, "the dashboard's patch", "patch", "deployment/"+dashboard, "--type=strategic", "-p", dashboardPatch); err != nil {
			return err
		}
	}
	if err := s.kubectl(ctx, "the daemon's rollout status", "rollout", "status", "deployment/"+daemon, timeout); err != nil {
		return err
	}
	if present {
		if err := s.kubectl(ctx, "the dashboard's rollout status", "rollout", "status", "deployment/"+dashboard, timeout); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(s.out(), dashboardAbsentLine)
	}
	// The CronJobs go last and are not waited on; their next scheduled Jobs take the pair up.
	if !move.present {
		fmt.Fprintln(s.out(), registryPruneAbsentLine)
	} else if err := s.kubectl(ctx, "the registry prune CronJob's patch", "patch", "cronjob/"+registryPruneCronJob, "--type=strategic", "-p", move.patch); err != nil {
		return err
	}
	// An absent tracker-backup CronJob prints nothing, as an absent trackerd does:
	// a town without the tracker backup has nothing to move.
	if !trackerBackup.present {
		return nil
	}
	return s.kubectl(ctx, "the tracker backup CronJob's patch", "patch", "cronjob/"+k8sdaemon.TrackerBackupName, "--type=strategic", "-p", trackerBackup.patch)
}

// swapPatch is one patch the swap will make: the step that names it, the resource
// it patches and the encoded body.
type swapPatch struct{ step, resource, body string }

// dryRunPatch issues p with --dry-run=server, the real patch's argv plus the flag,
// so the cluster authorizes the verb without changing anything and starts no
// rollout. The step names the failure with the server dry run suffix; the
// command's output is never in the error. The flag sits among the argv's flags so
// the patch body stays the last argument, as the real patch's is.
func (s podDaemonSwap) dryRunPatch(ctx context.Context, p swapPatch) error {
	return s.kubectl(ctx, p.step+" (server dry run)", "patch", "--dry-run=server", p.resource, "--type=strategic", "-p", p.body)
}

// waitDaemonDrain keeps every patch of this run back while a daemon pod is still
// terminating, so a restore that patches the draining pod's own ReplicaSet up
// cannot start a second daemon beside it (gt-bim9vg). It lists the daemon's pods
// the way the crash probe does and, while any has a deletion timestamp, waits one
// podDrainPoll and lists again. The bound is the latest of every deleting pod's
// deletionTimestamp plus its own terminationGracePeriodSeconds, or
// MinimumTerminationGraceSeconds when it states none, plus 30s, so the wait ends
// only when every deleting pod is gone. A list that fails, a listing that does
// not decode, and a deleting pod still listed past that bound are errors naming
// the step before any patch runs; the command's output is never one.
func (s podDaemonSwap) waitDaemonDrain(ctx context.Context) error {
	const step = "the daemon pod drain wait"
	for {
		out, err := s.kubectlOutput(ctx, step, "get", "pods", "-l", podDaemonSelector, "-o", "json")
		if err != nil {
			return err
		}
		var list podCrashListing
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			return fmt.Errorf("%s: the daemon pod list is not JSON", step)
		}
		bound, terminating, err := daemonDrainBound(list.Items)
		if err != nil {
			return fmt.Errorf("%s: %w", step, err)
		}
		if !terminating {
			return nil
		}
		now := s.Now()
		if !now.Before(bound) {
			return fmt.Errorf("%s: a daemon pod is still terminating after its grace period, so the daemon's pod template is not changed", step)
		}
		wait := podDrainPoll
		if remaining := bound.Sub(now); remaining < wait {
			wait = remaining
		}
		if err := s.Sleep(ctx, wait); err != nil {
			return fmt.Errorf("%s: %w", step, err)
		}
	}
}

// daemonDrainBound is the latest time by which every listed pod the cluster is
// deleting is certainly gone: the maximum over each pod's deletionTimestamp plus
// its own terminationGracePeriodSeconds, or the render's minimum when it states
// none, plus 30s. A pod deleted later or with a longer grace holds the bound
// past the others, so the wait ends only when every deleting pod is gone. It
// reports whether any pod is deleting at all, and a deletion time that does not
// parse is an error: the wait cannot bound a pod it cannot read.
func daemonDrainBound(items []podCrashItem) (time.Time, bool, error) {
	var bound time.Time
	terminating := false
	for _, pod := range items {
		if pod.Metadata.DeletionTimestamp == nil {
			continue
		}
		deleted, err := time.Parse(time.RFC3339, *pod.Metadata.DeletionTimestamp)
		if err != nil {
			// The pod's name is left out of the error: it is the cluster's text,
			// and the step already names what failed.
			return time.Time{}, false, errors.New("a listed daemon pod reports no readable deletion time")
		}
		grace := time.Duration(k8sdaemon.MinimumTerminationGraceSeconds) * time.Second
		if stated := pod.Spec.TerminationGracePeriodSeconds; stated != nil {
			grace = time.Duration(*stated) * time.Second
		}
		podBound := deleted.Add(grace + 30*time.Second)
		if !terminating || podBound.After(bound) {
			bound = podBound
		}
		terminating = true
	}
	return bound, terminating, nil
}

// dashboardPresent asks the cluster whether the dashboard's Deployment exists. The
// renderer creates it only for a town with a dashboard, and the cluster is the fact,
// so Apply does not decide from the values. An empty answer is absent, the dashboard's
// own name is present, and any other answer, a nonzero exit or a runner error is an
// error: an unreadable cluster never reads as a dashboard that is not there.
func (s podDaemonSwap) dashboardPresent(ctx context.Context) (bool, error) {
	const step = "the dashboard's existence read"
	out, err := s.kubectlOutput(ctx, step, "get", "deployment/"+k8sdaemon.DashboardName, "-o", "name", "--ignore-not-found")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(out) {
	case "":
		return false, nil
	case "deployment.apps/" + k8sdaemon.DashboardName, "deployment/" + k8sdaemon.DashboardName:
		return true, nil
	default:
		return false, fmt.Errorf("%s printed a name other than the dashboard's", step)
	}
}

// gatewayPresent asks the cluster whether the bd gateway's Deployment exists: the
// town before the cutover has none, and the renderer creates it only for a town
// with a gateway. An empty answer is absent, the gateway's own name is present,
// and any other answer, a nonzero exit or a runner error is an error, so an
// unreadable cluster never reads as a gateway that is not there.
func (s podDaemonSwap) gatewayPresent(ctx context.Context) (bool, error) {
	const step = "the bd gateway's existence read"
	out, err := s.kubectlOutput(ctx, step, "get", "deployment/"+k8sdaemon.BdGatewayName, "-o", "name", "--ignore-not-found")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(out) {
	case "":
		return false, nil
	case "deployment.apps/" + k8sdaemon.BdGatewayName, "deployment/" + k8sdaemon.BdGatewayName:
		return true, nil
	default:
		return false, fmt.Errorf("%s printed a name other than the bd gateway's", step)
	}
}

// trackerdPresent asks the cluster whether the trackerd Deployment exists. The
// renderer creates it only for a town that renders a tracker, and the cluster is
// the fact, so the caller does not decide from the values. An empty answer is
// absent, the trackerd's own name is present, and any other answer, a nonzero exit
// or a runner error is an error: an unreadable cluster never reads as a trackerd
// that is not there.
func (s podDaemonSwap) trackerdPresent(ctx context.Context) (bool, error) {
	const step = "the trackerd existence read"
	out, err := s.kubectlOutput(ctx, step, "get", "deployment/"+k8sdaemon.TrackerName, "-o", "name", "--ignore-not-found")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(out) {
	case "":
		return false, nil
	case "deployment.apps/" + k8sdaemon.TrackerName, "deployment/" + k8sdaemon.TrackerName:
		return true, nil
	default:
		return false, fmt.Errorf("%s printed a name other than the trackerd's", step)
	}
}

// cronJobMove is a CronJob's step: whether the cluster has the CronJob and, when it
// does, the patch that moves its container to the pair. Apply asks before any
// patch runs.
type cronJobMove struct {
	present bool
	patch   string
}

// pruneCronJob asks the cluster whether the registry prune CronJob exists, and
// when it does, checks that the pair's daemon image is one the prune can take. An
// empty answer is absent and is not checked against the image: there is nothing to
// move. The CronJob's own name is present; any other answer, a nonzero exit or a
// runner error is an error naming the existence read, so an unreadable cluster
// never reads as a CronJob that is not there. A daemon image imagevalues.ValidRef
// rejects is an error naming the image: the CronJob is not moved to it.
//
// For a present CronJob the patch sets the prune container's image to the pair's
// daemon image and the element after --keep-digest to the pair's digest, keeping the
// other args in order. A failed args read, or a list with no --keep-digest or one
// that ends on it, is an error naming the args read.
//
// When the pair names a commit and the live pod template matches the manifest at
// that commit, the patch also takes the manifest's args and spec.schedule, with the
// element after --keep-digest still the pair's digest and spec.suspend never set.
// A manifest with no --keep-digest is refused before any patch (gt-0rc0hx).
func (s podDaemonSwap) pruneCronJob(ctx context.Context, pair update.ImagePair) (cronJobMove, error) {
	const step = "the registry prune CronJob's existence read"
	out, err := s.kubectlOutput(ctx, step, "get", "cronjob/"+registryPruneCronJob, "-o", "name", "--ignore-not-found")
	if err != nil {
		return cronJobMove{}, err
	}
	switch strings.TrimSpace(out) {
	case "":
		return cronJobMove{}, nil
	case "cronjob.batch/" + registryPruneCronJob, "cronjob/" + registryPruneCronJob:
	default:
		return cronJobMove{}, fmt.Errorf("%s printed a name other than the registry prune CronJob's", step)
	}
	if !imagevalues.ValidRef(pair.Daemon) {
		return cronJobMove{}, fmt.Errorf("the daemon image %q is not one the registry prune CronJob takes, so the CronJob is not moved", pair.Daemon)
	}
	// ValidRef above guarantees the @ that starts the digest.
	_, digest, _ := strings.Cut(pair.Daemon, "@")
	// Only a CronJob the existence read named gets here: an absent one returned above, unread and unpatched.
	var manifest pruneManifest
	var manifestArgs []string
	var liveSchedule string
	differs, committed := false, pair.Commit != ""
	if !committed {
		fmt.Fprintln(s.out(), registryPruneNoCommitLine)
	} else {
		var err error
		if manifest, err = pruneManifestAt(pair.Commit, s.readPruneManifest); err != nil {
			return cronJobMove{}, err
		}
		if manifestArgs, err = keepDigestArgs(manifest.args, digest); err != nil {
			return cronJobMove{}, fmt.Errorf("%s at %s: %w", registryPruneManifestRelPath, pair.Commit, err)
		}
		if differs, liveSchedule, err = s.checkPruneCronJobTemplate(ctx, pair, manifest.template); err != nil {
			return cronJobMove{}, err
		}
	}
	const argsStep = "the registry prune CronJob's args read"
	out, err = s.kubectlOutput(ctx, argsStep, "get", "cronjob/"+registryPruneCronJob, "-o", registryPruneArgsJSONPath)
	if err != nil {
		return cronJobMove{}, err
	}
	liveArgs := registryPruneArgs(out)
	args, err := keepDigestArgs(liveArgs, digest)
	if err != nil {
		return cronJobMove{}, fmt.Errorf("%s: %w", argsStep, err)
	}
	schedule := ""
	if committed && !differs {
		args, schedule = manifestArgs, manifest.schedule
		fmt.Fprintln(s.out(), registryPruneApplyLine(pair.Commit, liveArgs, args, liveSchedule, schedule))
	}
	patch, err := s.encode(cronJobPatch(pair.Daemon, args, schedule))
	if err != nil {
		return cronJobMove{}, fmt.Errorf("encoding the registry prune CronJob's pod patch: %w", err)
	}
	return cronJobMove{present: true, patch: patch}, nil
}

// checkPruneCronJobTemplate compares the live prune pod template with rolled at
// pair.Commit, printing the drift line when it differs, and returns whether it
// differed and the live schedule (gt-6010kr). A live CronJob with no spec.schedule
// is refused before any patch (gt-0rc0hx).
func (s podDaemonSwap) checkPruneCronJobTemplate(ctx context.Context, pair update.ImagePair, rolled map[string]any) (bool, string, error) {
	const step = "the registry prune CronJob's pod template read"
	var live map[string]any
	if out, err := s.kubectlOutput(ctx, step, "get", "cronjob/"+registryPruneCronJob, "-o", "json"); err != nil {
		return false, "", err
	} else if json.Unmarshal([]byte(out), &live) != nil || len(live) == 0 {
		return false, "", fmt.Errorf("%s: the answer is not a JSON object", step)
	}
	liveTemplate, err := prunePodTemplate(live)
	if err != nil {
		return false, "", fmt.Errorf("%s: %w", step, err)
	}
	spec, _ := live["spec"].(map[string]any)
	liveSchedule, ok := spec["schedule"].(string)
	if !ok || liveSchedule == "" {
		return false, "", fmt.Errorf("%s: the CronJob has no spec.schedule", step)
	}
	w := &driftWalk{templateCompare: true}
	w.object("", rolled, liveTemplate)
	if w.err != nil {
		return false, "", fmt.Errorf("comparing the registry prune CronJob's pod template with %s at %s: %w", registryPruneManifestRelPath, pair.Commit, w.err)
	}
	slices.Sort(w.drift)
	if len(w.drift) != 0 {
		fmt.Fprintf(s.out(), "registry prune CronJob pod template differs from %s at %s: %s; needs a hand apply of %s\n", registryPruneManifestRelPath, pair.Commit, strings.Join(w.drift, "; "), registryPruneManifestRelPath)
		return true, liveSchedule, nil
	}
	return false, liveSchedule, nil
}

// pruneManifest is what the roll reads from deploy/k8s/registry-prune.yaml at the
// rolled commit: the pod template it compares, and the args and schedule the patch
// takes when the compare finds no difference (gt-0rc0hx).
type pruneManifest struct {
	template map[string]any
	args     []string
	schedule string
}

func pruneManifestAt(commit string, read func(string) ([]byte, error)) (pruneManifest, error) {
	if read == nil {
		return pruneManifest{}, errors.New("no registry prune manifest read is wired")
	}
	data, err := read(commit)
	if err != nil {
		return pruneManifest{}, fmt.Errorf("reading %s at %s: %w", registryPruneManifestRelPath, commit, err)
	}
	docs, err := parsePolicyFile(registryPruneManifestRelPath, data)
	var doc staticPolicyDoc
	if err == nil {
		if doc, err = findPolicyDoc(docs, registryPruneManifestRelPath, "CronJob", registryPruneCronJob); err == nil {
			m, mErr := manifestPruneFields(doc.body)
			if mErr != nil {
				return pruneManifest{}, fmt.Errorf("%s at %s: %w", registryPruneManifestRelPath, commit, mErr)
			}
			return m, nil
		}
	}
	return pruneManifest{}, fmt.Errorf("parsing %s at %s: %w", registryPruneManifestRelPath, commit, err)
}

// manifestPruneFields reads the pod template, the prune container's args and
// spec.schedule from a registry prune CronJob document.
func manifestPruneFields(body map[string]any) (pruneManifest, error) {
	template, err := prunePodTemplate(body)
	if err != nil {
		return pruneManifest{}, err
	}
	spec, _ := body["spec"].(map[string]any)
	schedule, ok := spec["schedule"].(string)
	if !ok || schedule == "" {
		return pruneManifest{}, fmt.Errorf("the %s document has no spec.schedule", registryPruneCronJob)
	}
	podSpec, _ := template["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)
	for _, c := range containers {
		container, _ := c.(map[string]any)
		if container["name"] != registryPruneContainer {
			continue
		}
		raw, ok := container["args"].([]any)
		if !ok {
			return pruneManifest{}, fmt.Errorf("the %s container has no args list", registryPruneContainer)
		}
		args := make([]string, len(raw))
		for i, v := range raw {
			if args[i], ok = v.(string); !ok {
				return pruneManifest{}, fmt.Errorf("the %s container's args[%d] is not a string", registryPruneContainer, i)
			}
		}
		return pruneManifest{template: template, args: args, schedule: schedule}, nil
	}
	return pruneManifest{}, fmt.Errorf("the pod template has no %s container", registryPruneContainer)
}

func prunePodTemplate(body map[string]any) (map[string]any, error) {
	spec, _ := body["spec"].(map[string]any)
	job, _ := spec["jobTemplate"].(map[string]any)
	jobSpec, _ := job["spec"].(map[string]any)
	template, _ := jobSpec["template"].(map[string]any)
	if len(template) == 0 {
		return nil, fmt.Errorf("the %s document has no spec.jobTemplate.spec.template", registryPruneCronJob)
	}
	return template, nil
}

// trackerBackupCronJob reads whether the tracker-backup CronJob exists and builds its patch.
func (s podDaemonSwap) trackerBackupCronJob(ctx context.Context, pair update.ImagePair) (cronJobMove, error) {
	const step = "the tracker backup CronJob's existence read"
	out, err := s.kubectlOutput(ctx, step, "get", "cronjob/"+k8sdaemon.TrackerBackupName, "-o", "name", "--ignore-not-found")
	if err != nil {
		return cronJobMove{}, err
	}
	switch strings.TrimSpace(out) {
	case "":
		return cronJobMove{}, nil
	case "cronjob.batch/" + k8sdaemon.TrackerBackupName, "cronjob/" + k8sdaemon.TrackerBackupName:
	default:
		return cronJobMove{}, fmt.Errorf("%s printed a name other than the tracker backup CronJob's", step)
	}
	podSpec := map[string]any{"initContainers": []map[string]string{{"name": k8sdaemon.TrackerBackupCopyContainer, "image": pair.Daemon}}}
	job := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": podSpec}}}
	patch, err := s.encode(map[string]any{"spec": map[string]any{"jobTemplate": job}})
	if err != nil {
		return cronJobMove{}, fmt.Errorf("encoding the tracker backup CronJob's pod patch: %w", err)
	}
	return cronJobMove{present: true, patch: patch}, nil
}

// out is the writer Apply's line goes to: Out when set, else nowhere.
func (s podDaemonSwap) out() io.Writer {
	if s.Out == nil {
		return io.Discard
	}
	return s.Out
}

// daemonPatch is the strategic-merge patch that puts pair in force on the daemon's
// Deployment: the daemon container's image and the pod template's polecat image
// annotation, which the rendered pod projects into its polecat image file.
func (s podDaemonSwap) daemonPatch(pair update.ImagePair) (string, error) {
	return s.encode(podTemplatePatch(map[string]string{k8sdaemon.PolecatImageAnnotation: pair.Polecat}, k8sdaemon.Name, pair.Daemon))
}

// dashboardPatch is the strategic-merge patch that puts the daemon image of pair on
// the dashboard's container. It sets no annotation, so the pod template's own
// annotations, such as a hand restart's, are kept.
func (s podDaemonSwap) dashboardPatch(pair update.ImagePair) (string, error) {
	return s.encode(podTemplatePatch(nil, k8sdaemon.DashboardName, pair.Daemon))
}

// gatewayPatch is the strategic-merge patch that puts the bd gateway image of pair
// on the gateway's container. It sets no annotation, as the dashboard's does not:
// a gateway roll keeps the annotations the pod template already carries.
func (s podDaemonSwap) gatewayPatch(pair update.ImagePair) (string, error) {
	return s.encode(podTemplatePatch(nil, k8sdaemon.BdGatewayName, pair.Bd))
}

// trackerdPatch is the strategic-merge patch that puts the daemon image of pair on
// the trackerd container. trackerd runs the daemon image, so the daemon half of the
// pair is its image. It sets no annotation, as the dashboard's does not.
func (s podDaemonSwap) trackerdPatch(pair update.ImagePair) (string, error) {
	patch, err := s.encode(podTemplatePatch(nil, k8sdaemon.TrackerName, pair.Daemon))
	if err != nil {
		return "", fmt.Errorf("encoding the trackerd's pod patch: %w", err)
	}
	return patch, nil
}

// podTemplatePatch is the body that sets container's image, by name, in a
// Deployment's pod template, and the template's annotations when given. A nil map
// leaves the annotations out, since a null annotation would remove them.
func podTemplatePatch(annotations map[string]string, container, image string) map[string]any {
	template := map[string]any{
		"spec": map[string]any{
			"containers": []map[string]string{{"name": container, "image": image}},
		},
	}
	if annotations != nil {
		template["metadata"] = map[string]any{"annotations": annotations}
	}
	return map[string]any{"spec": map[string]any{"template": template}}
}

// encode is the JSON of a patch body. Map keys encode in sorted order, so the same
// body is the same bytes.
func (s podDaemonSwap) encode(body map[string]any) (string, error) {
	marshal := s.marshal
	if marshal == nil {
		marshal = json.Marshal
	}
	data, err := marshal(body)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// deployment is the Deployment Apply names: the field when set, else the
// daemon's own.
func (s podDaemonSwap) deployment() string {
	if s.Deployment == "" {
		return k8sdaemon.Name
	}
	return s.Deployment
}

// validate refuses a swap whose inputs cannot reach kubectl as intended, before
// any command runs.
func (s podDaemonSwap) validate(pair update.ImagePair) error {
	if err := s.validateTarget(); err != nil {
		return err
	}
	if s.RolloutTimeout <= 0 {
		return errors.New("the pod daemon swap has no rollout timeout")
	}
	if s.GatewayRolloutTimeout <= 0 {
		return errors.New("the pod daemon swap has no bd gateway rollout timeout")
	}
	if s.Sleep == nil {
		return errors.New("the pod daemon swap has no drain wait sleep")
	}
	if s.Now == nil {
		return errors.New("the pod daemon swap has no clock")
	}
	if err := checkPodDigest("daemon", pair.Daemon); err != nil {
		return err
	}
	if err := checkPodDigest("polecat", pair.Polecat); err != nil {
		return err
	}
	if pair.Bd == "" {
		return nil
	}
	return checkPodDigest("bd gateway", pair.Bd)
}

// validateTarget refuses a runner or a Deployment the swap cannot name in a
// kubectl command, before any command runs.
func (s podDaemonSwap) validateTarget() error {
	if s.Run == nil {
		return errors.New("the pod daemon swap has no command runner wired")
	}
	if err := checkPodTarget(s.Context, s.InCluster); err != nil {
		return err
	}
	if err := checkPodNamespace(s.Namespace); err != nil {
		return err
	}
	if !isDNSLabel(s.deployment()) {
		return fmt.Errorf("the pod daemon swap deployment %q is not a Kubernetes name", s.deployment())
	}
	return nil
}

// checkPodContext refuses a kubectl context that is empty or would read as a flag.
func checkPodContext(kubeContext string) error {
	if kubeContext == "" || strings.HasPrefix(kubeContext, "-") {
		return fmt.Errorf("the pod daemon swap names no usable kubectl context %q", kubeContext)
	}
	return nil
}

// checkPodTarget refuses a pod target that names both a kubectl context and the
// in-cluster service account, or neither. Without InCluster the context is
// checked as checkPodContext checks it.
func checkPodTarget(kubeContext string, inCluster bool) error {
	if inCluster {
		if kubeContext != "" {
			return errors.New("the pod daemon swap names both a kubectl context and the in-cluster service account")
		}
		return nil
	}
	return checkPodContext(kubeContext)
}

// podKubectlPrefix is the argv every kubectl command against a pod starts with:
// the context when the target names one, then the namespace. With InCluster the
// context is omitted, so kubectl uses the pod's service account.
func podKubectlPrefix(kubeContext, namespace string, inCluster bool) []string {
	if inCluster {
		return []string{"-n", namespace}
	}
	return []string{"--context", kubeContext, "-n", namespace}
}

// checkPodNamespace refuses a namespace that is not a Kubernetes namespace name.
func checkPodNamespace(namespace string) error {
	if !isDNSLabel(namespace) {
		return fmt.Errorf("the pod daemon swap namespace %q is not a Kubernetes namespace name", namespace)
	}
	return nil
}

// checkPodDigest refuses an image reference that is not a digest reference, since
// a tag names whatever the registry holds at pull time. The what argument,
// "daemon" or "polecat", names the image in the error.
func checkPodDigest(what, ref string) error {
	_, digest, found := strings.Cut(ref, "@")
	if !found || !imagevalues.ValidDigest(digest) {
		return fmt.Errorf("the %s image %q is not a digest reference, so the pod cannot roll out to it", what, ref)
	}
	return nil
}

// kubectl runs one kubectl step against the swap's context and namespace, or in
// the cluster when the swap is InCluster. step names the step, such as "the
// daemon's patch". A nonzero exit or a Run error is named by step; the command's
// output is not.
func (s podDaemonSwap) kubectl(ctx context.Context, step string, args ...string) error {
	_, err := s.kubectlOutput(ctx, step, args...)
	return err
}

// kubectlOutput is kubectl for a step that reads the command's output. The output
// is returned to the caller and is never put in an error.
func (s podDaemonSwap) kubectlOutput(ctx context.Context, step string, args ...string) (string, error) {
	argv := append(podKubectlPrefix(s.Context, s.Namespace, s.InCluster), args...)
	out, exit, err := s.Run(ctx, "", nil, "kubectl", argv...)
	if err != nil {
		return "", fmt.Errorf("running kubectl for %s: %w", step, err)
	}
	if exit != 0 {
		return "", fmt.Errorf("kubectl for %s exited %d", step, exit)
	}
	return out, nil
}

// podDrainPoll is one poll step of the drain wait: how long Apply waits before
// it lists the daemon's pods again while one is terminating.
const podDrainPoll = 5 * time.Second

// podCrashNotReadyAfter is how long a daemon pod may stay not Ready after it was
// created before the crash probe calls it crashing: a pod the Deployment started
// minutes ago that never became Ready cannot report the new build.
const podCrashNotReadyAfter = 3 * time.Minute

// podCrashRestartLimit is the restart count at which one container is reported
// crashing. A container that has restarted twice is dying even when the poll
// that reads it catches it between deaths.
const podCrashRestartLimit = 2

// podDaemonCrashing reads the daemon Deployment's newest pod through kubectl and
// reports whether it is crashing and, when it is, why. A container waiting with
// reason CrashLoopBackOff, a container restarted podCrashRestartLimit times or
// more, or a pod still not Ready podCrashNotReadyAfter its creation all read as
// crashing; why names the container and the reason. A read that fails or cannot
// be judged is an error, never a healthy answer: an unreadable pod list says
// nothing about the pod.
//
// The list is the daemon Deployment's own selector, podDaemonSelector, so it is
// the pods that Deployment rolled. A pod the cluster is deleting is skipped: it
// is not the pod that must come up. now stamps the pod's age.
func podDaemonCrashing(ctx context.Context, run update.RunFunc, target podDaemonTarget, now time.Time) (bool, string, error) {
	if run == nil {
		return false, "", errors.New("pod daemon crash probe: no command runner is wired")
	}
	target, err := podCrashTarget(target)
	if err != nil {
		return false, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, podProbeBound)
	defer cancel()
	argv := append(podKubectlPrefix(target.Context, target.Namespace, target.InCluster), "get", "pods", "-l", podDaemonSelector, "-o", "json")
	out, exit, err := run(ctx, "", nil, "kubectl", argv...)
	if err != nil {
		return false, "", fmt.Errorf("pod daemon crash probe: running the daemon pod list: %w", err)
	}
	if exit != 0 {
		// The output is left out of the error: a pod's output can hold a secret.
		return false, "", fmt.Errorf("pod daemon crash probe: the daemon pod list exited %d", exit)
	}
	return judgeDaemonPod(out, now)
}

// podCrashTarget is the probe's target with surrounding space trimmed, or the
// refusal for a value kubectl could not be given as written.
func podCrashTarget(target podDaemonTarget) (podDaemonTarget, error) {
	target.Context = strings.TrimSpace(target.Context)
	target.Namespace = strings.TrimSpace(target.Namespace)
	if target.InCluster {
		if target.Context != "" {
			return podDaemonTarget{}, errors.New("pod daemon crash probe: names both a kube context and the in-cluster service account")
		}
	} else if target.Context == "" || strings.HasPrefix(target.Context, "-") {
		return podDaemonTarget{}, fmt.Errorf("pod daemon crash probe: the kube context %q is not a usable kubectl context", target.Context)
	}
	if !isDNSLabel(target.Namespace) {
		return podDaemonTarget{}, fmt.Errorf("pod daemon crash probe: the namespace %q is not a Kubernetes namespace name", target.Namespace)
	}
	return target, nil
}

// podCrashListing is the part of `kubectl get pods -o json` the crash probe
// reads. It is its own shape rather than the pair check's podListing because it
// judges a different part of a pod: when it was created, whether it is Ready,
// and each container's restart count and waiting state.
type podCrashListing struct {
	Items []podCrashItem `json:"items"`
}

// podCrashItem is one pod as the crash probe reads it.
type podCrashItem struct {
	Metadata struct {
		Name              string  `json:"name"`
		CreationTimestamp string  `json:"creationTimestamp"`
		DeletionTimestamp *string `json:"deletionTimestamp"`
	} `json:"metadata"`
	// Spec carries the pod's own grace period, which the drain wait bounds a
	// terminating pod by.
	Spec struct {
		TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds"`
	} `json:"spec"`
	Status struct {
		Conditions        []podCrashCondition       `json:"conditions"`
		ContainerStatuses []podCrashContainerStatus `json:"containerStatuses"`
	} `json:"status"`
}

// podCrashCondition is one pod condition, as the pod reports it.
type podCrashCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// podCrashContainerStatus is one container as the crash probe reads it: whether
// it reports itself ready, how often it has restarted, and the state it waits
// in when it is not running.
type podCrashContainerStatus struct {
	Name         string `json:"name"`
	Ready        bool   `json:"ready"`
	RestartCount int    `json:"restartCount"`
	State        struct {
		Waiting *podCrashWaiting `json:"waiting"`
	} `json:"state"`
}

// podCrashWaiting is a container's waiting state and its reason.
type podCrashWaiting struct {
	Reason string `json:"reason"`
}

// judgeDaemonPod judges the newest live pod in the list kubectl printed: the
// CrashLoopBackOff wait first, then the restart count, then the pod that stayed
// not Ready past podCrashNotReadyAfter its creation. The checks are answered in
// that order, so a pod that both waits in CrashLoopBackOff and has restarted
// reports the reason it is waiting in.
func judgeDaemonPod(out string, now time.Time) (bool, string, error) {
	var list podCrashListing
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return false, "", errors.New("pod daemon crash probe: the daemon pod list is not JSON")
	}
	pod, created, err := newestDaemonPod(list.Items)
	if err != nil {
		return false, "", err
	}
	for _, status := range pod.Status.ContainerStatuses {
		if waiting := status.State.Waiting; waiting != nil && waiting.Reason == "CrashLoopBackOff" {
			return true, status.Name + ": CrashLoopBackOff", nil
		}
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.RestartCount >= podCrashRestartLimit {
			return true, fmt.Sprintf("%s: restarted %d times", status.Name, status.RestartCount), nil
		}
	}
	if podCrashReady(pod) {
		return false, "", nil
	}
	age := now.Sub(created)
	if age < podCrashNotReadyAfter {
		return false, "", nil
	}
	return true, fmt.Sprintf("%s: not Ready %s after creation", podCrashContainerName(pod), age.Round(time.Second)), nil
}

// newestDaemonPod is the newest pod in items that the cluster is not deleting,
// and when it was created. The newest pod is the one the Deployment rolled, so a
// reading from an old pod a rollout left behind cannot end a wait for the new
// one. A list with no live pod, or a pod whose creation time does not parse, is
// an error: neither says anything about the pod that must come up.
func newestDaemonPod(items []podCrashItem) (podCrashItem, time.Time, error) {
	var newest podCrashItem
	var newestAt time.Time
	found := false
	for _, pod := range items {
		if pod.Metadata.DeletionTimestamp != nil {
			continue
		}
		created, err := time.Parse(time.RFC3339, pod.Metadata.CreationTimestamp)
		if err != nil {
			return podCrashItem{}, time.Time{}, fmt.Errorf("pod daemon crash probe: the daemon pod %s reports no readable creation time", pod.Metadata.Name)
		}
		if found && !created.After(newestAt) {
			continue
		}
		newest, newestAt, found = pod, created, true
	}
	if !found {
		return podCrashItem{}, time.Time{}, errors.New("pod daemon crash probe: the daemon pod list names no pod to judge")
	}
	return newest, newestAt, nil
}

// podCrashReady reports whether the pod's Ready condition says True. A pod with
// no Ready condition yet is not Ready.
func podCrashReady(pod podCrashItem) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == "Ready" {
			return condition.Status == "True"
		}
	}
	return false
}

// podCrashContainerName names the container the not-Ready reason is about: the
// first container that does not report itself ready, else the first container
// the pod reports, else the pod itself, which reports no container.
func podCrashContainerName(pod podCrashItem) string {
	for _, status := range pod.Status.ContainerStatuses {
		if !status.Ready {
			return status.Name
		}
	}
	if len(pod.Status.ContainerStatuses) > 0 {
		return pod.Status.ContainerStatuses[0].Name
	}
	return "pod " + pod.Metadata.Name
}

// registryPruneCronJob is the CronJob that prunes the registry from the daemon
// image. Its prune container runs the prune, and the element after --keep-digest
// in its args is the digest the prune keeps.
const (
	registryPruneCronJob   = "gt-registry-prune"
	registryPruneContainer = "prune"
	pruneKeepDigestFlag    = "--keep-digest"
	// registryPruneArgsJSONPath prints the prune container's args one per line.
	registryPruneArgsJSONPath = `jsonpath={range .spec.jobTemplate.spec.template.spec.containers[?(@.name=="prune")].args[*]}{@}{"\n"}{end}`
)

// keepDigestArgs returns args with the element after each --keep-digest set to
// digest. The list must hold a --keep-digest with an element after it: a prune
// whose digest cannot be found is not one the swap may patch. The input is not
// changed.
func keepDigestArgs(args []string, digest string) ([]string, error) {
	next := slices.Clone(args)
	found := false
	for i, arg := range args {
		if arg != pruneKeepDigestFlag {
			continue
		}
		if i+1 == len(args) {
			return nil, errors.New("the list ends on --keep-digest with no digest after it, so nothing is patched")
		}
		next[i+1] = digest
		found = true
	}
	if !found {
		return nil, errors.New("the list has no --keep-digest, so nothing is patched")
	}
	return next, nil
}

// registryPruneArgs splits the args read's answer into the prune container's args:
// an empty answer is an empty list, else one arg per line, with the newline that
// ends the last line dropped.
func registryPruneArgs(out string) []string {
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

// registryPruneApplyLine is the one line the roll prints when it takes the prune
// CronJob's args and schedule from the manifest: the old and new values when either
// differs, or that both are unchanged (gt-0rc0hx).
func registryPruneApplyLine(commit string, oldArgs, newArgs []string, oldSchedule, newSchedule string) string {
	if slices.Equal(oldArgs, newArgs) && oldSchedule == newSchedule {
		return fmt.Sprintf("registry prune CronJob args and schedule unchanged from %s at %s", registryPruneManifestRelPath, commit)
	}
	return fmt.Sprintf("registry prune CronJob takes args and schedule from %s at %s: args %s -> %s; schedule %s -> %s",
		registryPruneManifestRelPath, commit, strings.Join(oldArgs, " "), strings.Join(newArgs, " "), oldSchedule, newSchedule)
}

// cronJobPatch is the strategic-merge patch that sets the image and the args of the
// registry prune CronJob's prune container in its job template. A strategic merge
// replaces a container's args as one list, so args is the whole list. A non-empty
// schedule also sets spec.schedule; spec.suspend is never set (gt-0rc0hx).
func cronJobPatch(image string, args []string, schedule string) map[string]any {
	container := map[string]any{"name": registryPruneContainer, "image": image, "args": args}
	podSpec := map[string]any{"containers": []map[string]any{container}}
	job := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": podSpec}}}
	spec := map[string]any{"jobTemplate": job}
	if schedule != "" {
		spec["schedule"] = schedule
	}
	return map[string]any{"spec": spec}
}
