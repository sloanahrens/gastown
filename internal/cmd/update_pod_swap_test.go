package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/update"
)

// podSwapOutput is the text a fake kubectl prints. It stands in for a command
// output that can hold a secret, so no error may carry it.
const podSwapOutput = "secret-token-in-output"

// podSwapCall is one command the fake runner was asked to run.
type podSwapCall struct {
	name string
	args []string
}

// podSwapTrackerCall is a call that names trackerd, with the calls recorded before it.
type podSwapTrackerCall struct {
	podSwapCall
	at int
}

// podSwapFake records the commands a swap runs. The verb field names the
// kubectl subcommand that fails; exit and err are what it returns. A deployment
// set narrows the failure to commands that name that Deployment.
//
// The dashboard's existence read (a get) answers present by default. absent makes
// it answer that the Deployment is not there. readExit and readErr fail the read,
// and readOut, when set, is the read's whole answer.
//
// The running pair read (a get of the daemon Deployment) answers the swap's pair
// by default. pairOut, when set, is its whole answer, and pairExit and pairErr
// fail it.
//
// The bd gateway reads (a get of the gateway Deployment, once for its name and
// once for its image) name no gateway by default, as a cluster before the
// cutover: kubectl prints nothing for --ignore-not-found. gateway, when set, is
// the image the Deployment runs and the name the existence read prints;
// gatewayOut is the image read's whole answer, gatewayNameOut the existence
// read's, and gatewayExit and gatewayErr fail either.
//
// A call that names deployment/trackerd goes to trackerCalls, never to calls. Its get
// prints nothing unless tracker, trackerOut, trackerExit or trackerErr says otherwise;
// a patch or rollout fails only with trackerVerb and trackerStepExit.
type podSwapFake struct {
	calls          []podSwapCall
	verb           string
	deployment     string
	exit           int
	err            error
	absent         bool
	readExit       int
	readErr        error
	readOut        string
	pairOut        string
	pairExit       int
	pairErr        error
	gateway        string
	gatewayOut     string
	gatewayNameOut string
	gatewayExit    int
	gatewayErr     error
	// The registry prune CronJob's existence read answers present by default: the
	// cluster has the CronJob, and kubectl prints its name for -o name. cronJob,
	// when set, is its whole answer; cronJobAbsent makes it answer that the
	// cluster has none. cronJobExit and cronJobErr fail the read.
	cronJob       string
	cronJobAbsent bool
	cronJobExit   int
	cronJobErr    error
	// The prune container's args read: cronJobArgsOut, when set, is its whole
	// answer, else podSwapCronJobArgs. cronJobArgsExit fails it.
	cronJobArgsOut  string
	cronJobArgsExit int
	// The live CronJob JSON read: cronJobJSONOut answers it and cronJobJSONExit fails it.
	cronJobJSONOut  string
	cronJobJSONExit int
	// The CronJob's patch: cronJobPatchExit and cronJobPatchErr fail that last
	// step, so a test holds Apply's failure there.
	cronJobPatchExit int
	cronJobPatchErr  error

	// The tracker-backup read answers absent unless trackerBackupPresent is set, so older
	// rows keep their calls; trackerBackupOut is its whole answer when set.
	trackerBackupPresent bool
	trackerBackupOut     string
	trackerBackupExit    int
	trackerBackupErr     error
	trackerBackupCalls   []podSwapTrackerCall
	// A server dry run is recorded in dryRuns, apart from calls as the drain
	// wait's lists are, so the older rows' indexes still read the real patches.
	// dryRunDeployment scopes dryRunExit and dryRunErr to the dry run of that
	// Deployment; unset fails the first dry run. A dry run never matches verb, so
	// a real patch's failure is still the real patch's.
	dryRuns          []podSwapCall
	dryRunDeployment string
	dryRunExit       int
	dryRunErr        error

	tracker         bool
	trackerOut      string
	trackerExit     int
	trackerErr      error
	trackerVerb     string
	trackerStepExit int
	trackerCalls    []podSwapTrackerCall

	// The drain wait's pod lists are recorded apart from calls, as the trackerd's
	// calls are, so the older rows' indexes still read the patches. podLists holds
	// each list's answer in turn, the last repeating; unset answers an empty list.
	// steps records the wait and the patches in order, and clock is the fake clock
	// its bound is read against.
	podLists    []string
	podListOut  string
	podListExit int
	podListErr  error
	steps       []string
	clock       time.Time
	sleepErr    error
}

// podSwapCronJobArgs is the args the default answer names: a --keep-digest with an
// old digest after it, between the other args.
const podSwapCronJobArgs = "prune\n--keep-digest\nsha256:old\n--dry-run=false\n"

func (f *podSwapFake) run(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
	if containsArg(args, "patch") && containsArg(args, "--dry-run=server") {
		f.dryRuns = append(f.dryRuns, podSwapCall{name: name, args: args})
		if f.dryRunErr != nil || f.dryRunExit != 0 {
			if f.dryRunDeployment == "" || containsArg(args, "deployment/"+f.dryRunDeployment) {
				return podSwapOutput, f.dryRunExit, f.dryRunErr
			}
		}
		return podSwapOutput, 0, nil
	}
	if containsArg(args, "cronjob/"+k8sdaemon.TrackerBackupName) {
		f.trackerBackupCalls = append(f.trackerBackupCalls, podSwapTrackerCall{podSwapCall: podSwapCall{name: name, args: args}, at: len(f.calls)})
		switch {
		case f.trackerBackupErr != nil || f.trackerBackupExit != 0:
			return podSwapOutput, f.trackerBackupExit, f.trackerBackupErr
		case f.trackerBackupOut != "":
			return f.trackerBackupOut, 0, nil
		case !f.trackerBackupPresent:
			return "", 0, nil
		default:
			return "cronjob.batch/" + k8sdaemon.TrackerBackupName + "\n", 0, nil
		}
	}
	if containsArg(args, "patch") {
		f.steps = append(f.steps, "patch")
	}
	if containsArg(args, "deployment/"+k8sdaemon.TrackerName) {
		f.trackerCalls = append(f.trackerCalls, podSwapTrackerCall{podSwapCall: podSwapCall{name: name, args: args}, at: len(f.calls)})
		switch {
		case containsArg(args, f.trackerVerb):
			return podSwapOutput, f.trackerStepExit, nil
		case !containsArg(args, "get"):
			return podSwapOutput, 0, nil
		case f.trackerErr != nil || f.trackerExit != 0:
			return podSwapOutput, f.trackerExit, f.trackerErr
		case f.trackerOut != "":
			return f.trackerOut, 0, nil
		case f.tracker:
			return "deployment.apps/" + k8sdaemon.TrackerName + "\n", 0, nil
		}
		return "", 0, nil
	}
	if containsArg(args, "get") && containsArg(args, "pods") && containsArg(args, podDaemonSelector) {
		f.steps = append(f.steps, "list")
		switch {
		case f.podListErr != nil || f.podListExit != 0:
			return podSwapOutput, f.podListExit, f.podListErr
		case f.podListOut != "":
			return f.podListOut, 0, nil
		default:
			return f.nextPodList(), 0, nil
		}
	}
	f.calls = append(f.calls, podSwapCall{name: name, args: args})
	if containsArg(args, registryPruneArgsJSONPath) {
		if f.cronJobArgsExit != 0 {
			return podSwapOutput, f.cronJobArgsExit, nil
		}
		if f.cronJobArgsOut != "" {
			return f.cronJobArgsOut, 0, nil
		}
		return podSwapCronJobArgs, 0, nil
	}
	if containsArg(args, "cronjob/"+registryPruneCronJob) && containsArg(args, "json") {
		if f.cronJobJSONExit != 0 {
			return podSwapOutput, f.cronJobJSONExit, nil
		}
		return f.cronJobJSONOut, 0, nil
	}
	if containsArg(args, "patch") && containsArg(args, "cronjob/"+registryPruneCronJob) {
		if f.cronJobPatchErr != nil || f.cronJobPatchExit != 0 {
			return podSwapOutput, f.cronJobPatchExit, f.cronJobPatchErr
		}
		return podSwapOutput, 0, nil
	}
	if containsArg(args, "cronjob/"+registryPruneCronJob) {
		if f.cronJobErr != nil || f.cronJobExit != 0 {
			return podSwapOutput, f.cronJobExit, f.cronJobErr
		}
		switch {
		case f.cronJob != "":
			return f.cronJob, 0, nil
		case f.cronJobAbsent:
			return "", 0, nil
		default:
			return "cronjob.batch/" + registryPruneCronJob + "\n", 0, nil
		}
	}
	if containsArg(args, "get") && containsArg(args, "deployment/"+k8sdaemon.Name) {
		if f.pairErr != nil || f.pairExit != 0 {
			return podSwapOutput, f.pairExit, f.pairErr
		}
		return f.pairAnswer(), 0, nil
	}
	if containsArg(args, "get") && containsArg(args, "deployment/"+k8sdaemon.BdGatewayName) {
		if f.gatewayErr != nil || f.gatewayExit != 0 {
			return podSwapOutput, f.gatewayExit, f.gatewayErr
		}
		if containsArg(args, "name") {
			return f.gatewayNameAnswer(), 0, nil
		}
		return f.gatewayAnswer(), 0, nil
	}
	if containsArg(args, "get") {
		if f.readErr != nil || f.readExit != 0 {
			return podSwapOutput, f.readExit, f.readErr
		}
		return f.readAnswer(), 0, nil
	}
	if f.deployment != "" && !containsArg(args, "deployment/"+f.deployment) {
		return podSwapOutput, 0, nil
	}
	if containsArg(args, f.verb) {
		return podSwapOutput, f.exit, f.err
	}
	return podSwapOutput, 0, nil
}

// readAnswer is what the existence read prints: the dashboard's name when it
// exists, nothing when it does not, and readOut when a test sets one.
func (f *podSwapFake) readAnswer() string {
	switch {
	case f.readOut != "":
		return f.readOut
	case f.absent:
		return ""
	default:
		return "deployment.apps/" + k8sdaemon.DashboardName + "\n"
	}
}

// pairAnswer is what the running pair read prints: pairOut when a test sets one,
// else the pair podSwapPair names, as the two lines the read's jsonpath prints.
func (f *podSwapFake) pairAnswer() string {
	if f.pairOut != "" {
		return f.pairOut
	}
	return podSwapPair.Daemon + "\n" + podSwapPair.Polecat
}

// gatewayAnswer is what the bd gateway image read prints: gatewayOut when a test
// sets one, nothing when the cluster has no gateway Deployment, else the
// Deployment's name and gateway, the two lines the read's jsonpath prints.
func (f *podSwapFake) gatewayAnswer() string {
	switch {
	case f.gatewayOut != "":
		return f.gatewayOut
	case f.gateway == "":
		return ""
	default:
		return k8sdaemon.BdGatewayName + "\n" + f.gateway
	}
}

// gatewayNameAnswer is what the bd gateway existence read prints: gatewayNameOut
// when a test sets one, nothing when the cluster has no gateway Deployment, else
// the Deployment's name, which kubectl prints for -o name.
func (f *podSwapFake) gatewayNameAnswer() string {
	switch {
	case f.gatewayNameOut != "":
		return f.gatewayNameOut
	case f.gateway == "":
		return ""
	default:
		return "deployment.apps/" + k8sdaemon.BdGatewayName + "\n"
	}
}

// nextPodList is the daemon pod list's answer: the next of podLists, the last
// repeating, and an empty list when a test sets none.
func (f *podSwapFake) nextPodList() string {
	if len(f.podLists) == 0 {
		return podSwapNoPods
	}
	out := f.podLists[0]
	if len(f.podLists) > 1 {
		f.podLists = f.podLists[1:]
	}
	return out
}

// sleep is the drain wait's poll: it records the step and advances the fake clock.
func (f *podSwapFake) sleep(_ context.Context, d time.Duration) error {
	f.steps = append(f.steps, "sleep")
	f.clock = f.clock.Add(d)
	return f.sleepErr
}

// now is the fake clock the drain wait's bound is measured against.
func (f *podSwapFake) now() time.Time { return f.clock }

// podSwapDeletingAt is a daemon pod the cluster started deleting at deleted,
// stating grace when non-nil.
func podSwapDeletingAt(name string, deleted time.Time, grace *int64) podCrashItem {
	item := podCrashItem{}
	item.Metadata.Name = name
	stamp := deleted.Format(time.RFC3339)
	item.Metadata.DeletionTimestamp = &stamp
	item.Spec.TerminationGracePeriodSeconds = grace
	return item
}

// podSwapPodList is the JSON a daemon pod list prints with items.
func podSwapPodList(items ...podCrashItem) string {
	data, err := json.Marshal(podCrashListing{Items: items})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// podSwapDeletingPod is the JSON a daemon pod list prints with one pod the
// cluster started deleting at podSwapStart, stating grace when non-nil.
func podSwapDeletingPod(grace *int64) string {
	return podSwapPodList(podSwapDeletingAt("daemon-a", podSwapStart, grace))
}

// podSwapNoPods is the JSON a daemon pod list prints with no pod.
const podSwapNoPods = `{"items":[]}`

// podSwapStart is when the drain wait's test clock starts, and the deletion time
// of the pods in its rows.
var podSwapStart = time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)

const (
	podSwapContext   = "control-cluster"
	podSwapNamespace = "gt"
)

// podSwapDigestRef is a daemon digest reference, the form a digest install records.
var podSwapDigestRef = "registry.internal:5000/town/gastown-daemon@sha256:" + strings.Repeat("e", 64)

// podSwapPolecatRef is the polecat half of the pair. The one patch carries it as
// the pod template's annotation.
var podSwapPolecatRef = "registry.internal:5000/town/gastown-polecat@sha256:" + strings.Repeat("f", 64)

// podSwapPair is a complete pair, both halves digests.
var podSwapPair = update.ImagePair{Daemon: podSwapDigestRef, Polecat: podSwapPolecatRef}

// podSwapGatewayWait is the gateway bound podSwapFor wires. It differs from the
// bound a digest install wires, so a test that reads the gateway's --timeout
// proves the swap reads its own field rather than the constant.
const podSwapGatewayWait = 4 * time.Minute

// podSwapFor is a swap wired to fake, with every required field set.
func podSwapFor(fake *podSwapFake) podDaemonSwap {
	return podDaemonSwap{
		Context:               podSwapContext,
		Namespace:             podSwapNamespace,
		Run:                   fake.run,
		RolloutTimeout:        5 * time.Minute,
		GatewayRolloutTimeout: podSwapGatewayWait,
		Sleep:                 fake.sleep,
		Now:                   fake.now,
	}
}

// podSwapPatchBody is the strategic-merge patch a swap sends, decoded so a test
// reads what the patch sets rather than matching its bytes.
type podSwapPatchBody struct {
	Spec struct {
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Name  string `json:"name"`
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// TestUpdatePodSwapMovesBothDeploymentsInOrder holds the swap's commands: the
// dashboard's existence read, the bd gateway's read (this cluster has no gateway,
// so the gateway is not moved), the registry prune CronJob's reads, the daemon's
// patch, the dashboard's patch, the wait on each rollout, then the CronJob's
// patch. The daemon's patch carries the polecat annotation; the dashboard's
// carries only the daemon image, and no annotation, so the annotations it already
// has stay.
func TestUpdatePodSwapMovesBothDeploymentsInOrder(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}

	if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	if len(fake.calls) != 9 {
		t.Fatalf("commands = %+v, want the three existence reads and the args read, the daemon's and dashboard's patches, both rollout waits, then the CronJob's patch", fake.calls)
	}
	prefix := []string{"--context", podSwapContext, "-n", podSwapNamespace}
	if want := append(slices.Clone(prefix), "get", "deployment/"+k8sdaemon.DashboardName, "-o", "name", "--ignore-not-found"); !slices.Equal(fake.calls[0].args, want) {
		t.Errorf("first command = %q, want the existence read %q", fake.calls[0].args, want)
	}
	if want := gatewayPresentArgs(prefix); !slices.Equal(fake.calls[1].args, want) {
		t.Errorf("second command = %q, want the bd gateway existence read %q", fake.calls[1].args, want)
	}
	patchArgs := func(deployment string) []string {
		return append(slices.Clone(prefix), "patch", "deployment/"+deployment, "--type=strategic", "-p")
	}
	rolloutArgs := func(deployment string) []string {
		return append(slices.Clone(prefix), "rollout", "status", "deployment/"+deployment, "--timeout=5m0s")
	}
	checkPatch := func(t *testing.T, args []string, deployment string) podSwapPatchBody {
		t.Helper()
		shape := patchArgs(deployment)
		if len(args) != len(shape)+1 || !slices.Equal(args[:len(shape)], shape) {
			t.Fatalf("patch argv = %q, want %q and one body", args, shape)
		}
		var body podSwapPatchBody
		if err := json.Unmarshal([]byte(args[len(shape)]), &body); err != nil {
			t.Fatalf("patch body is not JSON: %v", err)
		}
		return body
	}

	daemon := checkPatch(t, fake.calls[4].args, k8sdaemon.Name)
	if got := daemon.Spec.Template.Metadata.Annotations[k8sdaemon.PolecatImageAnnotation]; got != podSwapPolecatRef {
		t.Errorf("polecat annotation = %q, want the pair's polecat digest", got)
	}
	if c := daemon.Spec.Template.Spec.Containers; len(c) != 1 || c[0].Name != k8sdaemon.Name || c[0].Image != podSwapDigestRef {
		t.Errorf("daemon containers = %+v, want %s on the pair's daemon digest alone", c, k8sdaemon.Name)
	}

	dashboard := checkPatch(t, fake.calls[5].args, k8sdaemon.DashboardName)
	if c := dashboard.Spec.Template.Spec.Containers; len(c) != 1 || c[0].Name != k8sdaemon.DashboardName || c[0].Image != podSwapDigestRef {
		t.Errorf("dashboard containers = %+v, want %s on the pair's daemon digest alone", c, k8sdaemon.DashboardName)
	}
	if got := dashboard.Spec.Template.Metadata.Annotations; len(got) != 0 {
		t.Errorf("dashboard annotations = %v, want none, so the pod template's own annotations are kept", got)
	}

	if !slices.Equal(fake.calls[6].args, rolloutArgs(k8sdaemon.Name)) {
		t.Errorf("seventh command = %q, want the daemon's rollout wait %q", fake.calls[6].args, rolloutArgs(k8sdaemon.Name))
	}
	if !slices.Equal(fake.calls[7].args, rolloutArgs(k8sdaemon.DashboardName)) {
		t.Errorf("eighth command = %q, want the dashboard's rollout wait %q", fake.calls[7].args, rolloutArgs(k8sdaemon.DashboardName))
	}
}

// TestPodDaemonSwapWaitsForTheDrainingDaemonPod holds the drain wait: a pod the
// cluster is deleting in the first list and still deleting in the second keeps
// every patch back, and the swap patches only after the third list finds it gone.
// A list that never clears makes no patch at all; a cluster with no deleting pod
// makes one list and no wait, so a quiet swap is unchanged.
func TestPodDaemonSwapWaitsForTheDrainingDaemonPod(t *testing.T) {
	t.Parallel()
	grace := int64(60)
	deleting := podSwapDeletingPod(&grace)

	t.Run("a draining pod holds every patch until it is gone", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{clock: podSwapStart, podLists: []string{deleting, deleting, podSwapNoPods}}

		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if want := []string{"list", "sleep", "list", "sleep", "list", "patch", "patch", "patch"}; !slices.Equal(fake.steps, want) {
			t.Fatalf("steps = %q, want the three lists, two polls, then the patches; no patch may precede the last list", fake.steps)
		}
		if got, want := fake.clock.Sub(podSwapStart), 2*podDrainPoll; got != want {
			t.Errorf("waited %v of fake time over the two polls, want %v", got, want)
		}
		if len(fake.calls) != 9 {
			t.Fatalf("commands = %d, want the 9 a swap made before the drain wait", len(fake.calls))
		}
		if !containsArg(fake.calls[4].args, "deployment/"+k8sdaemon.Name) || !containsArg(fake.calls[5].args, "deployment/"+k8sdaemon.DashboardName) {
			t.Errorf("patches = %q and %q, want the daemon's then the dashboard's, in the order patched before", fake.calls[4].args, fake.calls[5].args)
		}
	})

	t.Run("a draining pod that never goes makes no patch", func(t *testing.T) {
		t.Parallel()
		const graceSeconds = 60
		grace := int64(graceSeconds)
		for _, tt := range []struct {
			name  string
			grace *int64
			want  time.Duration
		}{
			{"the pod's own grace period", &grace, (graceSeconds + 30) * time.Second},
			{"the render's minimum when the pod states none", nil, time.Duration(k8sdaemon.MinimumTerminationGraceSeconds+30) * time.Second},
		} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				list := podSwapDeletingPod(tt.grace)
				fake := &podSwapFake{clock: podSwapStart, podLists: []string{list}}

				err := podSwapFor(fake).Apply(context.Background(), podSwapPair)
				if err == nil || !strings.Contains(err.Error(), "the daemon pod drain wait") {
					t.Fatalf("Apply error = %v, want the drain wait named", err)
				}
				if got := fake.clock.Sub(podSwapStart); got != tt.want {
					t.Errorf("waited %v of fake time, want the pod's grace plus 30s = %v", got, tt.want)
				}
				if len(fake.calls) != 0 {
					t.Errorf("commands = %+v, want no patch while the pod drains", fake.calls)
				}
			})
		}
	})

	t.Run("no draining pod makes one list and no wait", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{clock: podSwapStart}

		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if want := []string{"list", "patch", "patch", "patch"}; !slices.Equal(fake.steps, want) {
			t.Errorf("steps = %q, want one list and no sleep, then the patches as before", fake.steps)
		}
		if len(fake.calls) != 9 {
			t.Fatalf("commands = %d, want the 9 a quiet swap made before, with the list recorded apart", len(fake.calls))
		}
		if !containsArg(fake.calls[4].args, "patch") || !containsArg(fake.calls[4].args, "deployment/"+k8sdaemon.Name) {
			t.Errorf("fifth command = %q, want the daemon's patch as before", fake.calls[4].args)
		}
	})

	t.Run("a draining pod holds the bd gateway's patch back too", func(t *testing.T) {
		t.Parallel()
		grace := int64(60)
		fake := &podSwapFake{
			clock:    podSwapStart,
			podLists: []string{podSwapDeletingPod(&grace), podSwapNoPods},
			gateway:  podSwapBdNext,
		}

		if err := podSwapFor(fake).Apply(context.Background(), podSwapBdPair()); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if want := []string{"list", "sleep", "list", "patch", "patch", "patch", "patch"}; !slices.Equal(fake.steps, want) {
			t.Fatalf("steps = %q, want the drain wait, then the gateway's, daemon's, dashboard's and CronJob's patches", fake.steps)
		}
	})
}

// TestPodDaemonSwapDrainWaitUsesTheLatestPodBound holds the bound over several
// deleting pods: with an early-deleted short-grace pod and a later-deleted
// long-grace pod both still listed, the wait polls past the early pod's bound
// and fails only at the later one's. A bound from the earliest pod would stop it
// while the later pod is still inside its grace, and the swap could start a
// second daemon beside it.
func TestPodDaemonSwapDrainWaitUsesTheLatestPodBound(t *testing.T) {
	t.Parallel()
	earlyGrace, lateGrace := int64(60), int64(120)
	earlyDeleted := podSwapStart
	lateDeleted := podSwapStart.Add(60 * time.Second)
	list := podSwapPodList(
		podSwapDeletingAt("daemon-early", earlyDeleted, &earlyGrace),
		podSwapDeletingAt("daemon-late", lateDeleted, &lateGrace),
	)
	fake := &podSwapFake{clock: podSwapStart, podLists: []string{list}}

	err := podSwapFor(fake).Apply(context.Background(), podSwapPair)
	if err == nil || !strings.Contains(err.Error(), "the daemon pod drain wait") {
		t.Fatalf("Apply error = %v, want the drain wait named", err)
	}
	// The latest bound: the late pod's deletion (60s) plus its own grace (120s)
	// plus 30s. The early pod's bound is 90s, so a bound from the earliest pod
	// would fail the wait 120s sooner.
	const want = 210 * time.Second
	const earliest = 90 * time.Second
	if got := fake.clock.Sub(podSwapStart); got != want {
		t.Errorf("waited %v of fake time, want the latest pod's bound %v, not the earliest pod's %v", got, want, earliest)
	}
	if len(fake.calls) != 0 {
		t.Errorf("commands = %+v, want no patch while either pod drains", fake.calls)
	}
}

// TestPodDaemonSwapDrainWaitFailsBeforeAnyPatch holds the wait's refusals: a list
// that exits nonzero or cannot run, a listing that does not decode, a deletion
// time that does not parse and a poll that cannot wait each fail before any
// patch, naming the drain wait and never the command's output.
func TestPodDaemonSwapDrainWaitFailsBeforeAnyPatch(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		fake *podSwapFake
	}{
		{"a list that exits nonzero", &podSwapFake{podListExit: 1}},
		{"a list that cannot run", &podSwapFake{podListErr: errors.New("kubectl not found")}},
		{"a listing that does not decode", &podSwapFake{podListOut: podSwapOutput}},
		{"a deletion time that does not parse", &podSwapFake{podListOut: `{"items":[{"metadata":{"name":"daemon-a","deletionTimestamp":"not-a-time"}}]}`}},
		{"a poll that cannot wait", &podSwapFake{podLists: []string{podSwapDeletingPod(nil)}, sleepErr: errors.New("wait canceled")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.fake.clock = podSwapStart

			err := podSwapFor(tt.fake).Apply(context.Background(), podSwapPair)
			if err == nil || !strings.Contains(err.Error(), "the daemon pod drain wait") {
				t.Fatalf("Apply error = %v, want the drain wait named", err)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("error %q carries the command output", err)
			}
			if len(tt.fake.calls) != 0 {
				t.Errorf("commands = %+v, want no patch before the wait's error", tt.fake.calls)
			}
		})
	}
}

// TestDaemonImageSwapRequiresTheDrainWaitSeams holds daemonImageSwap's wiring:
// a pod-target run with no clock or no sleep is refused by name before any swap
// is built, as the installer's wired refuses its own effects. Neither seam falls
// back to the real clock or a real sleep.
func TestDaemonImageSwapRequiresTheDrainWaitSeams(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		deps update.Deps
		want string
	}{
		{
			name: "a run with no clock is refused by name",
			deps: update.Deps{Sleep: func(context.Context, time.Duration) error { return nil }},
			want: "no clock is wired for the pod swap's drain wait",
		},
		{
			name: "a run with no sleep is refused by name",
			deps: update.Deps{Clock: updateClock{}},
			want: "no sleep is wired for the pod swap's drain wait",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pod := &podDaemonTarget{Context: podSwapContext, Namespace: podSwapNamespace}
			seams := updateSeams{PodRun: (&podSwapFake{}).run}
			swap, running, err := daemonImageSwap(seams, t.TempDir(), tt.deps, pod, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("daemonImageSwap error = %v, want one containing %q", err, tt.want)
			}
			if swap != nil || running != nil {
				t.Errorf("daemonImageSwap returned swap %v, running %v with the error, want neither", swap, running)
			}
		})
	}
}

// TestDaemonImageSwapWiresThePruneManifestRead holds the pod swap's wiring: a
// pod-target run gets the prune manifest read, so a committed pair compares the
// rolled manifest with the live pod template. The closure is not called here: it
// starts git.
func TestDaemonImageSwapWiresThePruneManifestRead(t *testing.T) {
	t.Parallel()
	pod := &podDaemonTarget{Context: podSwapContext, Namespace: podSwapNamespace}
	seams := updateSeams{PodRun: (&podSwapFake{}).run}
	deps := update.Deps{Clock: updateClock{}, Sleep: func(context.Context, time.Duration) error { return nil }}
	swap, _, err := daemonImageSwap(seams, t.TempDir(), deps, pod, io.Discard)
	if err != nil {
		t.Fatalf("daemonImageSwap: %v", err)
	}
	if swap.(podDaemonSwap).readPruneManifest == nil {
		t.Error("daemonImageSwap left readPruneManifest nil; a committed pair would be refused")
	}
}

// gatewayPresentArgs is the argv of the bd gateway existence read Apply makes: the
// Deployment's name, or nothing when the cluster has no gateway.
func gatewayPresentArgs(prefix []string) []string {
	return append(slices.Clone(prefix),
		"get", "deployment/"+k8sdaemon.BdGatewayName,
		"-o", "name", "--ignore-not-found",
	)
}

// TestPodDaemonSwapSkipsAnAbsentDashboard holds the town with no dashboard: after
// the reads, only the daemon's patch and rollout wait and the CronJob's patch
// run, no command names the dashboard, and a line after the prune skip says the
// dashboard was not moved.
func TestPodDaemonSwapSkipsAnAbsentDashboard(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{absent: true}
	var out bytes.Buffer
	swap := podSwapFor(fake)
	swap.Out = &out

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fake.calls) != 7 {
		t.Fatalf("commands = %+v, want the reads, then the daemon's patch and rollout wait and the CronJob's patch", fake.calls)
	}
	if !containsArg(fake.calls[4].args, "patch") || !containsArg(fake.calls[4].args, "deployment/"+k8sdaemon.Name) {
		t.Errorf("fifth command = %q, want the daemon's patch", fake.calls[4].args)
	}
	if !slices.Equal(fake.calls[5].args, append(slices.Clone(fake.calls[4].args[:4]), "rollout", "status", "deployment/"+k8sdaemon.Name, "--timeout=5m0s")) {
		t.Errorf("sixth command = %q, want the daemon's rollout wait", fake.calls[5].args)
	}
	for _, c := range fake.calls[1:] {
		if containsArg(c.args, "deployment/"+k8sdaemon.DashboardName) {
			t.Errorf("command %q names the dashboard, want none once the dashboard is absent", c.args)
		}
	}
	if got, want := out.String(), registryPruneNoCommitLine+"\n"+dashboardAbsentLine+"\n"; got != want {
		t.Errorf("output = %q, want exactly %q", got, want)
	}
}

// TestPodDaemonSwapPrintsNoDashboardLineWhenTheDashboardIsMoved holds the line to
// the absent town: a present dashboard is moved and says nothing about it, so
// the prune compare's no-commit line is the only line.
func TestPodDaemonSwapPrintsNoDashboardLineWhenTheDashboardIsMoved(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	var out bytes.Buffer
	swap := podSwapFor(fake)
	swap.Out = &out

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, want := out.String(), registryPruneNoCommitLine+"\n"; got != want {
		t.Errorf("output = %q, want exactly %q", got, want)
	}
}

// podSwapBdNext is a bd gateway digest a pair names, distinct from the image the
// fake's cluster runs before the swap.
var podSwapBdNext = "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("5", 64)

// podSwapBdPair is podSwapPair with the gateway image a pod install's values file
// names.
func podSwapBdPair() update.ImagePair {
	pair := podSwapPair
	pair.Bd = podSwapBdNext
	return pair
}

// TestDigestInstallerGatewayMovesTheGatewayFirst holds the gateway step: when
// the cluster has a bd-gateway Deployment and the pair names its image, Apply
// patches the gateway and waits for its rollout, with the swap's gateway bound,
// before the daemon's patch. A cluster with no gateway, or a pair that names no
// gateway image, moves the daemon alone and leaves the gateway as it is.
func TestDigestInstallerGatewayMovesTheGatewayFirst(t *testing.T) {
	t.Parallel()

	t.Run("a cluster with a gateway moves it before the daemon", func(t *testing.T) {
		t.Parallel()
		prefix := []string{"--context", podSwapContext, "-n", podSwapNamespace}
		fake := &podSwapFake{gateway: "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("4", 64)}
		const bound = 7 * time.Minute
		swap := podSwapFor(fake)
		swap.GatewayRolloutTimeout = bound

		if err := swap.Apply(context.Background(), podSwapBdPair()); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if len(fake.calls) != 11 {
			t.Fatalf("commands = %+v, want the reads, the gateway's patch and wait, then the daemon's, the dashboard's and their waits, then the CronJob's patch", fake.calls)
		}
		want := append(slices.Clone(prefix), "patch", "deployment/"+k8sdaemon.BdGatewayName, "--type=strategic", "-p")
		if got := fake.calls[4].args; len(got) != len(want)+1 || !slices.Equal(got[:len(want)], want) {
			t.Fatalf("fifth command = %q, want the gateway's patch %q and one body", got, want)
		}
		var body podSwapPatchBody
		if err := json.Unmarshal([]byte(fake.calls[4].args[len(want)]), &body); err != nil {
			t.Fatalf("the gateway patch body is not JSON: %v", err)
		}
		if c := body.Spec.Template.Spec.Containers; len(c) != 1 || c[0].Name != k8sdaemon.BdGatewayName || c[0].Image != podSwapBdNext {
			t.Errorf("gateway containers = %+v, want %s on the pair's gateway digest alone", c, k8sdaemon.BdGatewayName)
		}
		if got := body.Spec.Template.Metadata.Annotations; len(got) != 0 {
			t.Errorf("gateway annotations = %v, want none, so the pod template's own annotations are kept", got)
		}
		want = append(slices.Clone(prefix), "rollout", "status", "deployment/"+k8sdaemon.BdGatewayName, "--timeout="+bound.String())
		if got := fake.calls[5].args; !slices.Equal(got, want) {
			t.Errorf("sixth command = %q, want the gateway's rollout wait %q", got, want)
		}
		want = append(slices.Clone(prefix), "patch", "deployment/"+k8sdaemon.Name, "--type=strategic", "-p")
		if got := fake.calls[6].args; len(got) != len(want)+1 || !slices.Equal(got[:len(want)], want) {
			t.Errorf("seventh command = %q, want the daemon's patch %q, which waits for the gateway rollout", got, want)
		}
	})

	t.Run("the gateway wait carries the install's bound", func(t *testing.T) {
		t.Parallel()
		prefix := []string{"--context", podSwapContext, "-n", podSwapNamespace}
		fake := &podSwapFake{gateway: "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("4", 64)}
		swap := podSwapFor(fake)
		swap.GatewayRolloutTimeout = gatewayRolloutTimeout

		if err := swap.Apply(context.Background(), podSwapBdPair()); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if len(fake.calls) < 6 {
			t.Fatalf("commands = %+v, want the gateway's rollout wait as the sixth", fake.calls)
		}
		want := append(slices.Clone(prefix), "rollout", "status", "deployment/"+k8sdaemon.BdGatewayName, "--timeout=3m0s")
		if got := fake.calls[5].args; !slices.Equal(got, want) {
			t.Errorf("sixth command = %q, want the gateway's rollout wait %q at the install's bound", got, want)
		}
	})

	t.Run("a pair that names no gateway image leaves the cluster's gateway alone", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{gateway: "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("4", 64)}

		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		assertDaemonMovedWithoutGateway(t, fake)
	})

	t.Run("a cluster with no gateway Deployment moves the daemon alone", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}

		if err := podSwapFor(fake).Apply(context.Background(), podSwapBdPair()); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		assertDaemonMovedWithoutGateway(t, fake)
	})
}

// assertDaemonMovedWithoutGateway holds a swap that leaves the gateway alone: the
// daemon and the dashboard are patched and waited on, the CronJob is patched, and
// no command patches the gateway.
func assertDaemonMovedWithoutGateway(t *testing.T, fake *podSwapFake) {
	t.Helper()
	if len(fake.calls) != 9 {
		t.Fatalf("commands = %+v, want the reads, both patches and both rollout waits, then the CronJob's patch", fake.calls)
	}
	patched := 0
	for _, c := range fake.calls {
		if !containsArg(c.args, "patch") {
			continue
		}
		patched++
		if containsArg(c.args, "deployment/"+k8sdaemon.BdGatewayName) {
			t.Errorf("command %q patches the gateway, want it left as it is", c.args)
		}
	}
	if patched != 3 {
		t.Errorf("patches = %d, want the daemon's, the dashboard's and the CronJob's", patched)
	}
	for _, c := range fake.calls {
		if containsArg(c.args, "rollout") && containsArg(c.args, "deployment/"+k8sdaemon.BdGatewayName) {
			t.Errorf("command %q waits on the gateway, want no gateway step", c.args)
		}
	}
}

// TestDigestInstallerGatewayFailsTheGatewayStep holds a gateway step that fails:
// the failure is an update.GatewayStepError naming the step, no daemon patch
// runs, and the command's output is never carried. The daemon's image is
// therefore not set until the gateway's rollout reports ready.
func TestDigestInstallerGatewayFailsTheGatewayStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fake podSwapFake
		want string
	}{
		{
			name: "a gateway patch that exits nonzero stops before the daemon's patch",
			fake: podSwapFake{verb: "patch", deployment: k8sdaemon.BdGatewayName, exit: 1},
			want: "the bd gateway's patch exited 1",
		},
		{
			name: "a gateway patch the runner cannot start stops before the daemon's patch",
			fake: podSwapFake{verb: "patch", deployment: k8sdaemon.BdGatewayName, err: errors.New("kubectl not found")},
			want: "running kubectl for the bd gateway's patch",
		},
		{
			name: "a gateway rollout that never reports ready stops before the daemon's patch",
			fake: podSwapFake{verb: "rollout", deployment: k8sdaemon.BdGatewayName, exit: 1},
			want: "the bd gateway's rollout status exited 1",
		},
		{
			name: "a gateway rollout the runner cannot start stops before the daemon's patch",
			fake: podSwapFake{verb: "rollout", deployment: k8sdaemon.BdGatewayName, err: errors.New("kubectl not found")},
			want: "running kubectl for the bd gateway's rollout status",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			fake.gateway = "registry.internal:5000/town/gastown-bd@sha256:" + strings.Repeat("4", 64)
			err := podSwapFor(&fake).Apply(context.Background(), podSwapBdPair())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Apply error = %v, want one naming %q", err, tt.want)
			}
			var gw update.GatewayStepError
			if !errors.As(err, &gw) {
				t.Errorf("Apply error = %T, want update.GatewayStepError so the install names the gateway step", err)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("Apply error carries the command's output: %v", err)
			}
			for _, c := range fake.calls {
				if containsArg(c.args, "patch") && containsArg(c.args, "deployment/"+k8sdaemon.Name) {
					t.Errorf("command %q patches the daemon, want the daemon left on its old image until the gateway is Ready", c.args)
				}
			}
		})
	}
}

// TestDigestInstallerGatewayStopsOnAnUnreadableGatewayRead: a gateway read that
// fails stops the swap before any patch, so an unreadable cluster never reads as
// a gateway that is not there and nothing moves past it.
func TestDigestInstallerGatewayStopsOnAnUnreadableGatewayRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fake podSwapFake
		want string
	}{
		{
			name: "a read that exits nonzero fails the step",
			fake: podSwapFake{gatewayExit: 1},
			want: "the bd gateway's existence read exited 1",
		},
		{
			name: "a read the runner cannot run fails the step",
			fake: podSwapFake{gatewayErr: errors.New("kubectl not found")},
			want: "running kubectl for the bd gateway's existence read",
		},
		{
			name: "a read that answers with another Deployment fails the step",
			fake: podSwapFake{gatewayNameOut: "deployment.apps/" + k8sdaemon.DashboardName + "\n"},
			want: "printed a name other than the bd gateway's",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			err := podSwapFor(&fake).Apply(context.Background(), podSwapBdPair())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Apply error = %v, want one containing %q", err, tt.want)
			}
			for _, c := range fake.calls {
				if containsArg(c.args, "patch") {
					t.Errorf("command %q patches a Deployment, want none before the gateway read holds", c.args)
				}
			}
		})
	}
}

// TestPodDaemonSwapRefusesAnUnreadableDashboardRead holds the existence read to its
// refusals: a read that exits nonzero, one the runner cannot run, and one whose
// answer is not the dashboard's name each fail the step before any patch runs, so
// an unreadable cluster never passes as a dashboard that is not there.
func TestPodDaemonSwapRefusesAnUnreadableDashboardRead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fake podSwapFake
		want string
	}{
		{
			name: "a read that exits nonzero fails the step",
			fake: podSwapFake{readExit: 1},
			want: "the dashboard's existence read exited 1",
		},
		{
			name: "a read the runner cannot run fails the step",
			fake: podSwapFake{readErr: errors.New("kubectl not found")},
			want: "running kubectl for the dashboard's existence read",
		},
		{
			name: "a read that answers with something other than the dashboard fails, without echoing it",
			fake: podSwapFake{readOut: podSwapOutput + "\n"},
			want: "the dashboard's existence read printed a name other than the dashboard's",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			err := podSwapFor(&fake).Apply(context.Background(), podSwapPair)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Apply error = %v, want one containing %q", err, tt.want)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("Apply error carries the command's output: %v", err)
			}
			if len(fake.calls) != 1 {
				t.Errorf("commands = %+v, want only the existence read: no patch may run on either Deployment", fake.calls)
			}
		})
	}
}

// TestPodDaemonSwapReadsTheRunningPair holds the read an install records before
// it swaps: a kubectl get of the daemon's Deployment, in the swap's context and
// namespace, whose two lines are the daemon container's image and the pod
// template's polecat annotation, then a get of the bd-gateway Deployment for the
// gateway image. The pair names no commit, since a Deployment carries no build.
func TestPodDaemonSwapReadsTheRunningPair(t *testing.T) {
	t.Parallel()

	t.Run("a swap with no runner refuses before any command", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		swap := podSwapFor(fake)
		swap.Run = nil
		if _, err := swap.RunningPair(context.Background()); err == nil || !strings.Contains(err.Error(), "no command runner wired") {
			t.Fatalf("RunningPair error = %v, want the missing runner refused", err)
		}
		if len(fake.calls) != 0 {
			t.Errorf("commands = %+v, want none", fake.calls)
		}
	})

	t.Run("the read names both Deployments in the swap's context and namespace", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		pair, err := podSwapFor(fake).RunningPair(context.Background())
		if err != nil {
			t.Fatalf("RunningPair: %v", err)
		}
		if want := (update.ImagePair{Daemon: podSwapPair.Daemon, Polecat: podSwapPair.Polecat}); pair != want {
			t.Errorf("RunningPair = %+v, want %+v with no gateway image", pair, want)
		}
		if len(fake.calls) != 2 {
			t.Fatalf("commands = %+v, want the daemon read and the gateway read", fake.calls)
		}
		prefix := []string{"--context", podSwapContext, "-n", podSwapNamespace}
		want := append(slices.Clone(prefix),
			"get", "deployment/"+k8sdaemon.Name,
			"-o", "jsonpath="+runningPairJSONPath,
		)
		if !slices.Equal(fake.calls[0].args, want) {
			t.Errorf("daemon read argv = %q, want %q", fake.calls[0].args, want)
		}
		want = append(slices.Clone(prefix),
			"get", "deployment/"+k8sdaemon.BdGatewayName,
			"-o", "jsonpath="+gatewayImageJSONPath,
			"--ignore-not-found",
		)
		if !slices.Equal(fake.calls[1].args, want) {
			t.Errorf("gateway read argv = %q, want %q", fake.calls[1].args, want)
		}
	})

	t.Run("a cluster with a bd-gateway Deployment names its image", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{gateway: podSwapBdRef}
		pair, err := podSwapFor(fake).RunningPair(context.Background())
		if err != nil {
			t.Fatalf("RunningPair: %v", err)
		}
		if want := (update.ImagePair{Daemon: podSwapPair.Daemon, Polecat: podSwapPair.Polecat, Bd: podSwapBdRef}); pair != want {
			t.Errorf("RunningPair = %+v, want %+v with the gateway image", pair, want)
		}
	})

	t.Run("in-cluster the reads name no context", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		swap := podSwapFor(fake)
		swap.Context, swap.InCluster = "", true
		if _, err := swap.RunningPair(context.Background()); err != nil {
			t.Fatalf("RunningPair: %v", err)
		}
		for _, call := range fake.calls {
			if want := []string{"-n", podSwapNamespace}; !slices.Equal(call.args[:2], want) {
				t.Errorf("read argv = %q, want it to start with %q", call.args, want)
			}
		}
	})
}

// TestPodSwapRefusesAnUnreadableGatewayImage holds the gateway read's refusals: a
// command that fails or exits nonzero, an answer that names no gateway, and one
// whose image is not a digest are each an error naming the step. An unreadable or
// unfamiliar cluster is never a cluster without a gateway.
func TestPodSwapRefusesAnUnreadableGatewayImage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fake podSwapFake
		want string
	}{
		{
			name: "a read that exits nonzero fails the step",
			fake: podSwapFake{gatewayExit: 1},
			want: "the bd gateway image read exited 1",
		},
		{
			name: "a read the runner cannot run fails the step",
			fake: podSwapFake{gatewayErr: errors.New("kubectl not found")},
			want: "running kubectl for the bd gateway image read",
		},
		{
			name: "an answer that names no gateway image fails the step",
			fake: podSwapFake{gatewayOut: k8sdaemon.BdGatewayName},
			want: "printed no bd-gateway image",
		},
		{
			name: "an answer naming another Deployment fails the step",
			fake: podSwapFake{gatewayOut: k8sdaemon.DashboardName + "\n" + podSwapBdRef},
			want: "printed no bd-gateway image",
		},
		{
			name: "a gateway Deployment with no gateway container fails the step",
			fake: podSwapFake{gatewayOut: k8sdaemon.BdGatewayName + "\n"},
			want: "bd gateway image",
		},
		{
			name: "a gateway image that is a tag is refused",
			fake: podSwapFake{gatewayOut: k8sdaemon.BdGatewayName + "\ngt-bd:latest"},
			want: `bd gateway image "gt-bd:latest"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			pair, err := podSwapFor(&fake).RunningPair(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("RunningPair error = %v, want one containing %q", err, tt.want)
			}
			if pair != (update.ImagePair{}) {
				t.Errorf("RunningPair returned %+v with the error, want no pair", pair)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("RunningPair error carries the command's output: %v", err)
			}
		})
	}
}

// TestPodSwapRefusesWhenCurrentPairUnreadable holds the read's refusals: a
// command that fails, prints no pair, or names a half that is not a digest
// reference is an error naming the step, never an error carrying the command's
// output, and the install it feeds stops before any swap.
func TestPodSwapRefusesWhenCurrentPairUnreadable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fake podSwapFake
		want string
	}{
		{
			name: "a read that exits nonzero fails the step",
			fake: podSwapFake{pairExit: 1},
			want: "the running pair read exited 1",
		},
		{
			name: "a read the runner cannot run fails the step",
			fake: podSwapFake{pairErr: errors.New("kubectl not found")},
			want: "running kubectl for the running pair read",
		},
		{
			name: "a read that prints no pair fails the step",
			fake: podSwapFake{pairOut: podSwapOutput},
			want: "the running pair read printed no pair",
		},
		{
			name: "a daemon image that is a tag is refused",
			fake: podSwapFake{pairOut: "gt-daemon:latest\n" + podSwapPolecatRef},
			want: `daemon image "gt-daemon:latest"`,
		},
		{
			name: "a polecat annotation that is missing is refused",
			fake: podSwapFake{pairOut: podSwapDigestRef + "\n"},
			want: "polecat image",
		},
		{
			name: "a polecat annotation that is a tag is refused",
			fake: podSwapFake{pairOut: podSwapDigestRef + "\ngt-polecat:latest"},
			want: `polecat image "gt-polecat:latest"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			pair, err := podSwapFor(&fake).RunningPair(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("RunningPair error = %v, want one containing %q", err, tt.want)
			}
			if pair != (update.ImagePair{}) {
				t.Errorf("RunningPair returned %+v with the error, want no pair", pair)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("RunningPair error carries the command's output: %v", err)
			}
		})
	}

	t.Run("the digest install refuses before any swap", func(t *testing.T) {
		t.Parallel()
		got := captureWiredInstall(t, "--pod-context", podSwapContext, "--pod-namespace", podSwapNamespace)
		got.kube.readErr = errors.New("kubectl not found")

		res, err := got.deps.Installer.Install(context.Background(), rollbackNewCommit)
		if err == nil || !strings.Contains(err.Error(), "the pair the daemon runs now") {
			t.Fatalf("Install = %+v, %v; want the unreadable pair refused", res, err)
		}
		if update.ClassifyInstall(res) == update.ResultOK {
			t.Errorf("Install result = %+v, want no successful install", res)
		}
		for _, call := range got.kube.calls {
			if containsArg(call, "patch") {
				t.Errorf("kubectl ran %q, want no patch before the pair is read", call)
			}
		}
		rec, rerr := (update.FileImageLedger{Dir: update.Dir(got.townRoot)}).Read()
		if rerr != nil || rec != (update.ImageRecord{}) {
			t.Errorf("record = %+v, %v; want nothing recorded before the swap", rec, rerr)
		}
	})
}

// containsArg reports whether args holds exactly arg.
func containsArg(args []string, arg string) bool {
	for _, a := range args {
		if a == arg {
			return true
		}
	}
	return false
}

func TestPodDaemonSwapAcceptsANameAtTheDNSLabelLimit(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	swap := podSwapFor(fake)
	swap.Namespace = strings.Repeat("a", 63)
	swap.Deployment = strings.Repeat("b", 63)

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fake.calls) != 9 {
		t.Errorf("commands = %d, want 9 at the limit", len(fake.calls))
	}
}

func TestPodDaemonSwapUsesTheNamedDeployment(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	swap := podSwapFor(fake)
	swap.Deployment = "daemon-canary"

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	// The daemon's patch and rollout wait name the configured Deployment; the
	// dashboard's patch and wait name the dashboard's, whatever the daemon is.
	for _, i := range []int{4, 6} {
		if !containsArg(fake.calls[i].args, "deployment/daemon-canary") {
			t.Errorf("command %v does not name the configured Deployment", fake.calls[i].args)
		}
	}
	for _, i := range []int{5, 7} {
		if !containsArg(fake.calls[i].args, "deployment/"+k8sdaemon.DashboardName) {
			t.Errorf("command %v does not name the dashboard Deployment", fake.calls[i].args)
		}
	}
}

func TestPodDaemonSwapRefusesAnUnusableTargetOrPair(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		pair    update.ImagePair
		mutate  func(*podDaemonSwap)
		wantErr string
	}{
		{
			name:    "a daemon tag reference is refused",
			pair:    update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon:latest", Polecat: podSwapPolecatRef},
			wantErr: "is not a digest reference",
		},
		{
			name:    "a daemon digest with a short hash is refused",
			pair:    update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon@sha256:abc", Polecat: podSwapPolecatRef},
			wantErr: "is not a digest reference",
		},
		{
			name:    "a polecat tag reference is refused, since the annotation would name a tag",
			pair:    update.ImagePair{Daemon: podSwapDigestRef, Polecat: "registry.internal:5000/town/gastown-polecat:latest"},
			wantErr: "polecat image",
		},
		{
			name:    "an empty polecat is refused",
			pair:    update.ImagePair{Daemon: podSwapDigestRef},
			wantErr: "polecat image",
		},
		{
			name:    "a bd gateway tag reference is refused, since the patch would name a tag",
			pair:    update.ImagePair{Daemon: podSwapDigestRef, Polecat: podSwapPolecatRef, Bd: "registry.internal:5000/town/gastown-bd:latest"},
			wantErr: `bd gateway image "registry.internal:5000/town/gastown-bd:latest"`,
		},
		{
			name:    "a bd gateway digest with a short hash is refused",
			pair:    update.ImagePair{Daemon: podSwapDigestRef, Polecat: podSwapPolecatRef, Bd: "registry.internal:5000/town/gastown-bd@sha256:abc"},
			wantErr: "bd gateway image",
		},
		{
			name:    "an empty context is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Context = "" },
			wantErr: "no usable kubectl context",
		},
		{
			name:    "a context that reads as a kubectl flag is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Context = "--cluster=control" },
			wantErr: "no usable kubectl context",
		},
		{
			name:    "an empty namespace is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Namespace = "" },
			wantErr: "is not a Kubernetes namespace name",
		},
		{
			name:    "a namespace with an uppercase letter is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Namespace = "GT" },
			wantErr: "is not a Kubernetes namespace name",
		},
		{
			name:    "a namespace one character past the DNS label limit is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Namespace = strings.Repeat("a", 64) },
			wantErr: "is not a Kubernetes namespace name",
		},
		{
			name:    "a deployment that is not a Kubernetes name is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Deployment = "daemon/x" },
			wantErr: "is not a Kubernetes name",
		},
		{
			name:    "a deployment one character past the DNS label limit is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Deployment = strings.Repeat("a", 64) },
			wantErr: "is not a Kubernetes name",
		},
		{
			name:    "a zero rollout timeout is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.RolloutTimeout = 0 },
			wantErr: "has no rollout timeout",
		},
		{
			name:    "a negative rollout timeout is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.RolloutTimeout = -time.Second },
			wantErr: "has no rollout timeout",
		},
		{
			name:    "a zero bd gateway rollout timeout is refused, never read as the install's bound",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.GatewayRolloutTimeout = 0 },
			wantErr: "has no bd gateway rollout timeout",
		},
		{
			name:    "a negative bd gateway rollout timeout is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.GatewayRolloutTimeout = -time.Second },
			wantErr: "has no bd gateway rollout timeout",
		},
		{
			name:    "a swap with no runner is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Run = nil },
			wantErr: "no command runner wired",
		},
		{
			name:    "a swap with no drain wait sleep is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Sleep = nil },
			wantErr: "has no drain wait sleep",
		},
		{
			name:    "a swap with no clock is refused",
			pair:    podSwapPair,
			mutate:  func(s *podDaemonSwap) { s.Now = nil },
			wantErr: "has no clock",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &podSwapFake{}
			swap := podSwapFor(fake)
			if tt.mutate != nil {
				tt.mutate(&swap)
			}
			err := swap.Apply(context.Background(), tt.pair)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Apply error = %v, want one containing %q", err, tt.wantErr)
			}
			if len(fake.calls) != 0 {
				t.Errorf("commands = %+v, want none before the refusal", fake.calls)
			}
		})
	}
}

func TestPodDaemonSwapStopsWhenThePatchCannotEncode(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	swap := podSwapFor(fake)
	swap.marshal = func(any) ([]byte, error) { return nil, errors.New("encode refused") }

	err := swap.Apply(context.Background(), podSwapPair)
	if err == nil || !strings.Contains(err.Error(), "encoding the daemon's pod patch") {
		t.Fatalf("Apply error = %v, want the patch encoding named", err)
	}
	if len(fake.calls) != 0 {
		t.Errorf("commands = %+v, want none when the patch cannot be built", fake.calls)
	}
}

// TestPodDaemonSwapStopsWhenTheDashboardPatchCannotEncode holds the second body's
// encoding: the daemon's body encodes, the dashboard's does not, and no command
// runs, so the daemon is not moved before the dashboard's patch is known to build.
func TestPodDaemonSwapStopsWhenTheDashboardPatchCannotEncode(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	swap := podSwapFor(fake)
	encodes := 0
	swap.marshal = func(v any) ([]byte, error) {
		encodes++
		if encodes > 1 {
			return nil, errors.New("encode refused")
		}
		return json.Marshal(v)
	}

	err := swap.Apply(context.Background(), podSwapPair)
	if err == nil || !strings.Contains(err.Error(), "encoding the dashboard's pod patch") {
		t.Fatalf("Apply error = %v, want the dashboard patch encoding named", err)
	}
	if len(fake.calls) != 0 {
		t.Errorf("commands = %+v, want none when the dashboard patch cannot be built", fake.calls)
	}
}

// TestDigestInstallerGatewayStopsWhenTheGatewayPatchCannotEncode holds the
// gateway body's encoding: the daemon's and the dashboard's bodies encode, the
// gateway's does not, and no command runs, so no Deployment moves before every
// body is known to build.
func TestDigestInstallerGatewayStopsWhenTheGatewayPatchCannotEncode(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	swap := podSwapFor(fake)
	encodes := 0
	swap.marshal = func(v any) ([]byte, error) {
		encodes++
		if encodes > 2 {
			return nil, errors.New("encode refused")
		}
		return json.Marshal(v)
	}

	err := swap.Apply(context.Background(), podSwapBdPair())
	if err == nil || !strings.Contains(err.Error(), "encoding the bd gateway's pod patch") {
		t.Fatalf("Apply error = %v, want the gateway patch encoding named", err)
	}
	if len(fake.calls) != 0 {
		t.Errorf("commands = %+v, want none when the gateway patch cannot be built", fake.calls)
	}
}

func TestPodDaemonSwapFailureNamesTheStepNotTheOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		fake      podSwapFake
		wantStep  string
		wantCalls int
	}{
		{
			name:      "a failing daemon patch stops before the dashboard is patched",
			fake:      podSwapFake{verb: "patch", deployment: k8sdaemon.Name, exit: 1},
			wantStep:  "the daemon's patch exited 1",
			wantCalls: 5,
		},
		{
			name:      "a failing dashboard patch stops before the rollout waits",
			fake:      podSwapFake{verb: "patch", deployment: k8sdaemon.DashboardName, exit: 1},
			wantStep:  "the dashboard's patch exited 1",
			wantCalls: 6,
		},
		{
			name:      "a failing daemon rollout stops before the dashboard's wait",
			fake:      podSwapFake{verb: "rollout", deployment: k8sdaemon.Name, exit: 1},
			wantStep:  "the daemon's rollout status exited 1",
			wantCalls: 7,
		},
		{
			name:      "a failing dashboard rollout is named as the dashboard's rollout",
			fake:      podSwapFake{verb: "rollout", deployment: k8sdaemon.DashboardName, exit: 1},
			wantStep:  "the dashboard's rollout status exited 1",
			wantCalls: 8,
		},
		{
			name:      "a daemon patch command that cannot start is named as the daemon's patch",
			fake:      podSwapFake{verb: "patch", deployment: k8sdaemon.Name, err: errors.New("kubectl not found")},
			wantStep:  "the daemon's patch",
			wantCalls: 5,
		},
		{
			name:      "a dashboard patch command that cannot start is named as the dashboard's patch",
			fake:      podSwapFake{verb: "patch", deployment: k8sdaemon.DashboardName, err: errors.New("kubectl not found")},
			wantStep:  "the dashboard's patch",
			wantCalls: 6,
		},
		{
			name:      "a rollout command that cannot start is named as the rollout",
			fake:      podSwapFake{verb: "rollout", deployment: k8sdaemon.Name, err: errors.New("kubectl not found")},
			wantStep:  "the daemon's rollout status",
			wantCalls: 7,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			err := podSwapFor(&fake).Apply(context.Background(), podSwapPair)
			if err == nil || !strings.Contains(err.Error(), tt.wantStep) {
				t.Fatalf("Apply error = %v, want one naming %q", err, tt.wantStep)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("Apply error carries the command's output: %v", err)
			}
			if len(fake.calls) != tt.wantCalls {
				t.Errorf("commands = %d, want %d: the swap must stop at the failed step", len(fake.calls), tt.wantCalls)
			}
		})
	}
}

// TestPodDaemonSwapDryRunsEveryPatchBeforeTheFirstRealPatch holds the swap's
// server dry runs: each patch the swap will make is issued once with
// --dry-run=server, in the order the real patches run, before the first real
// patch. A dry run that fails stops the swap as update.SwapNotStartedError
// naming the step, so a patch the cluster refuses (a Role without the verb)
// moves nothing.
func TestPodDaemonSwapDryRunsEveryPatchBeforeTheFirstRealPatch(t *testing.T) {
	t.Parallel()

	t.Run("a refused dashboard dry run stops the swap before any real patch", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{dryRunDeployment: k8sdaemon.DashboardName, dryRunExit: 1}
		err := podSwapFor(fake).Apply(context.Background(), podSwapPair)
		var notStarted update.SwapNotStartedError
		if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), "the dashboard's patch (server dry run)") || strings.Contains(err.Error(), podSwapOutput) {
			t.Fatalf("Apply error = %v, want a SwapNotStartedError naming the dashboard's server dry run, without output", err)
		}
		if len(fake.dryRuns) != 2 || slices.ContainsFunc(fake.dryRuns, func(c podSwapCall) bool { return !containsArg(c.args, "--dry-run=server") }) {
			t.Errorf("dry runs = %+v, want the daemon's and the refused dashboard's, each with --dry-run=server", fake.dryRuns)
		}
		if slices.ContainsFunc(fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") }) {
			t.Errorf("real calls = %+v, want no patch without --dry-run=server before every dry run passes", fake.calls)
		}
	})

	t.Run("a refused trackerd dry run stops the swap before any real patch", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{tracker: true, dryRunDeployment: k8sdaemon.TrackerName, dryRunExit: 1}
		err := podSwapFor(fake).Apply(context.Background(), podSwapPair)
		var notStarted update.SwapNotStartedError
		if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), "the trackerd's patch (server dry run)") || strings.Contains(err.Error(), podSwapOutput) {
			t.Fatalf("Apply error = %v, want a SwapNotStartedError naming the trackerd's server dry run, without output", err)
		}
		if slices.ContainsFunc(fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") }) || slices.ContainsFunc(fake.trackerCalls, func(c podSwapTrackerCall) bool { return containsArg(c.args, "patch") }) {
			t.Errorf("calls = %+v, trackerd calls = %+v, want no real patch after the refused trackerd dry run", fake.calls, fake.trackerCalls)
		}
	})

	t.Run("the trackerd's dry run joins the others in the real patches' order", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{tracker: true}
		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		want := []string{
			"deployment/" + k8sdaemon.TrackerName,
			"deployment/" + k8sdaemon.Name,
			"deployment/" + k8sdaemon.DashboardName,
			"cronjob/" + registryPruneCronJob,
		}
		if len(fake.dryRuns) != len(want) {
			t.Fatalf("dry runs = %+v, want one per real patch, the trackerd's included", fake.dryRuns)
		}
		for i, resource := range want {
			if !containsArg(fake.dryRuns[i].args, "patch") || !containsArg(fake.dryRuns[i].args, resource) || !containsArg(fake.dryRuns[i].args, "--dry-run=server") {
				t.Errorf("dry run %d = %+v, want a patch of %q with --dry-run=server", i, fake.dryRuns[i], resource)
			}
		}
		daemon := indexOfPodSwapCall(fake.calls, "patch", "deployment/"+k8sdaemon.Name)
		if len(fake.trackerCalls) < 3 || !containsArg(fake.trackerCalls[1].args, "patch") || daemon < 0 || fake.trackerCalls[2].at > daemon {
			t.Fatalf("trackerd calls = %+v, daemon patch at %d, want the trackerd's patch and rollout wait before the daemon's patch", fake.trackerCalls, daemon)
		}
	})

	t.Run("an absent trackerd has no dry run, patch or wait", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if len(fake.dryRuns) != 3 || slices.ContainsFunc(fake.dryRuns, func(c podSwapCall) bool { return containsArg(c.args, "deployment/"+k8sdaemon.TrackerName) }) || slices.ContainsFunc(fake.trackerCalls, func(c podSwapTrackerCall) bool { return containsArg(c.args, "patch") || containsArg(c.args, "rollout") }) {
			t.Errorf("dry runs = %+v, trackerd calls = %+v, want only the others' dry runs and no trackerd patch or wait", fake.dryRuns, fake.trackerCalls)
		}
	})

	t.Run("every dry run passes, then the real patches and waits run as before", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if len(fake.calls) != 9 || len(fake.dryRuns) != 3 {
			t.Fatalf("calls = %+v, dry runs = %+v, want the nine calls a swap made before and one dry run per patch", fake.calls, fake.dryRuns)
		}
		for i, at := range []int{4, 5, 8} {
			real := fake.calls[at].args
			atPatch := slices.Index(real, "patch")
			if atPatch < 0 {
				t.Fatalf("call %d = %q is not a patch", at, real)
			}
			if want := slices.Insert(slices.Clone(real), atPatch+1, "--dry-run=server"); !slices.Equal(fake.dryRuns[i].args, want) {
				t.Errorf("dry run %d = %q, want the real patch's argv %q plus --dry-run=server", i, fake.dryRuns[i].args, want)
			}
		}
		for i, want := range [][]string{
			{"patch", "deployment/" + k8sdaemon.Name},
			{"patch", "deployment/" + k8sdaemon.DashboardName},
			{"rollout", "status", "deployment/" + k8sdaemon.Name},
			{"rollout", "status", "deployment/" + k8sdaemon.DashboardName},
			{"patch", "cronjob/" + registryPruneCronJob},
		} {
			for _, arg := range want {
				if !containsArg(fake.calls[4+i].args, arg) {
					t.Errorf("call %d = %q, want the old order's %q", 4+i, fake.calls[4+i].args, want)
				}
			}
		}
	})

	t.Run("an absent gateway, dashboard and CronJob leave only the daemon's patch dry-run", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{absent: true, cronJobAbsent: true}
		if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if len(fake.dryRuns) != 1 || !containsArg(fake.dryRuns[0].args, "deployment/"+k8sdaemon.Name) || !containsArg(fake.dryRuns[0].args, "--dry-run=server") {
			t.Errorf("dry runs = %+v, want only the daemon's patch with --dry-run=server", fake.dryRuns)
		}
	})

	t.Run("a dry run the runner cannot start is a swap not started without output", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{dryRunErr: errors.New("kubectl not found")}
		err := podSwapFor(fake).Apply(context.Background(), podSwapPair)
		var notStarted update.SwapNotStartedError
		if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), "running kubectl for the daemon's patch (server dry run)") || strings.Contains(err.Error(), podSwapOutput) {
			t.Fatalf("Apply error = %v, want a SwapNotStartedError naming the daemon's server dry run, without output", err)
		}
	})
}

// TestPodDaemonSwapInClusterOmitsContext: an InCluster swap runs the patch and
// the rollout wait with the namespace and no --context, and a swap that names
// neither a context nor InCluster, or both, is refused before any command runs.
func TestPodDaemonSwapInClusterOmitsContext(t *testing.T) {
	t.Parallel()

	t.Run("one Apply patches and waits with the namespace and no --context", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		swap := podSwapFor(fake)
		swap.Context = ""
		swap.InCluster = true

		if err := swap.Apply(context.Background(), podSwapPair); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		if len(fake.calls) != 9 {
			t.Fatalf("commands = %+v, want the reads, both patches, both rollout waits, then the CronJob's patch", fake.calls)
		}
		for _, c := range fake.calls {
			if containsArg(c.args, "--context") {
				t.Errorf("command %v carries --context, want none in-cluster", c.args)
			}
			if !slices.Equal(c.args[:2], []string{"-n", podSwapNamespace}) {
				t.Errorf("command %v does not start with the namespace", c.args)
			}
		}
		if !containsArg(fake.calls[4].args, "patch") || !containsArg(fake.calls[5].args, "patch") {
			t.Errorf("fifth and sixth commands %v are not the patches", fake.calls[4:6])
		}
		if !containsArg(fake.calls[6].args, "rollout") || !containsArg(fake.calls[7].args, "rollout") {
			t.Errorf("seventh and eighth commands %v are not the rollout waits", fake.calls[6:8])
		}
	})

	t.Run("a swap with neither a context nor InCluster is refused before any command runs", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		swap := podSwapFor(fake)
		swap.Context = ""

		if err := swap.Apply(context.Background(), podSwapPair); err == nil {
			t.Fatal("Apply accepted a swap with no context, want an error")
		}
		if len(fake.calls) != 0 {
			t.Errorf("commands run = %+v, want none", fake.calls)
		}
	})

	t.Run("a swap that names both a context and InCluster is refused before any command runs", func(t *testing.T) {
		t.Parallel()
		fake := &podSwapFake{}
		swap := podSwapFor(fake)
		swap.InCluster = true

		if err := swap.Apply(context.Background(), podSwapPair); err == nil || !strings.Contains(err.Error(), "both a kubectl context and the in-cluster") {
			t.Fatalf("Apply error = %v, want the context and in-cluster refusal", err)
		}
		if len(fake.calls) != 0 {
			t.Errorf("commands run = %+v, want none", fake.calls)
		}
	})
}

func TestPodDaemonSwapKeepDigestArgs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		args    []string
		want    []string
		wantErr bool
	}{
		{
			name: "one flag sets its element",
			args: []string{"prune", "--keep-digest", "sha256:old", "--dry-run=false"},
			want: []string{"prune", "--keep-digest", "sha256:new", "--dry-run=false"},
		},
		{
			name: "two flags set both elements",
			args: []string{"--keep-digest", "sha256:a", "--keep-digest", "sha256:b"},
			want: []string{"--keep-digest", "sha256:new", "--keep-digest", "sha256:new"},
		},
		{
			name:    "no flag is an error",
			args:    []string{"prune", "--dry-run=false"},
			wantErr: true,
		},
		{
			name:    "a list ending on the flag is an error",
			args:    []string{"prune", "--keep-digest"},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := keepDigestArgs(tc.args, "sha256:new")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("keepDigestArgs(%q) = %q, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("keepDigestArgs(%q): %v", tc.args, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("keepDigestArgs(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}

	t.Run("the input list is unchanged after a call", func(t *testing.T) {
		t.Parallel()
		args := []string{"prune", "--keep-digest", "sha256:old"}
		before := slices.Clone(args)
		if _, err := keepDigestArgs(args, "sha256:new"); err != nil {
			t.Fatalf("keepDigestArgs: %v", err)
		}
		if !slices.Equal(args, before) {
			t.Errorf("input = %q, want it unchanged as %q", args, before)
		}
	})
}

func TestPodDaemonSwapCronJobPatch(t *testing.T) {
	t.Parallel()
	args := []string{"prune", "--keep-digest", "sha256:new"}
	raw, err := json.Marshal(cronJobPatch("registry.example/gt:new", args, ""))
	if err != nil {
		t.Fatalf("encoding the patch: %v", err)
	}
	var body struct {
		Spec struct {
			JobTemplate struct {
				Spec struct {
					Template struct {
						Spec struct {
							Containers []struct {
								Name  string   `json:"name"`
								Image string   `json:"image"`
								Args  []string `json:"args"`
							} `json:"containers"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			} `json:"jobTemplate"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("patch is not JSON: %v", err)
	}
	containers := body.Spec.JobTemplate.Spec.Template.Spec.Containers
	if len(containers) != 1 {
		t.Fatalf("containers = %+v, want the one prune container", containers)
	}
	c := containers[0]
	if c.Name != "prune" || c.Image != "registry.example/gt:new" || !slices.Equal(c.Args, args) {
		t.Errorf("container = %+v, want name prune, image registry.example/gt:new, and args %q", c, args)
	}
}

// TestPodDaemonSwapPruneCronJob holds pruneCronJob's answers: an empty answer is
// absent and is not checked against the image, either name kubectl prints for the
// CronJob is present, and another name, a failed read, and a daemon image the
// prune cannot take are errors naming the existence read or the image. The image
// is checked before anything else is read, so a refusal and an absent CronJob
// leave the existence read as the only command.
func TestPodDaemonSwapPruneCronJob(t *testing.T) {
	t.Parallel()
	const present = "cronjob.batch/" + registryPruneCronJob + "\n"
	tests := []struct {
		name        string
		fake        podSwapFake
		pair        update.ImagePair
		wantPresent bool
		wantErr     string
	}{
		{name: "an empty answer is absent", fake: podSwapFake{cronJobAbsent: true}, pair: podSwapPair},
		{name: "an absent CronJob with a daemon image the prune cannot take is still absent", fake: podSwapFake{cronJobAbsent: true}, pair: update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon:latest", Polecat: podSwapPolecatRef}},
		{name: "cronjob.batch is present", fake: podSwapFake{cronJob: present}, pair: podSwapPair, wantPresent: true},
		{name: "cronjob is present", fake: podSwapFake{cronJob: "cronjob/" + registryPruneCronJob + "\n"}, pair: podSwapPair, wantPresent: true},
		{name: "another name is refused", fake: podSwapFake{cronJob: "deployment.apps/" + k8sdaemon.DashboardName + "\n"}, pair: podSwapPair, wantErr: "printed a name other than the registry prune CronJob's"},
		{name: "a read that exits nonzero is refused", fake: podSwapFake{cronJob: present, cronJobExit: 1}, pair: podSwapPair, wantErr: "kubectl for the registry prune CronJob's existence read exited 1"},
		{name: "a read that cannot run is refused", fake: podSwapFake{cronJob: present, cronJobErr: errors.New("kubectl not found")}, pair: podSwapPair, wantErr: "running kubectl for the registry prune CronJob's existence read"},
		{name: "a daemon image that is not a digest reference is refused", fake: podSwapFake{cronJob: present}, pair: update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon:latest", Polecat: podSwapPolecatRef}, wantErr: "is not one the registry prune CronJob takes"},
		{name: "a daemon digest with uppercase hex is refused", fake: podSwapFake{cronJob: present}, pair: update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon@sha256:" + strings.Repeat("A", 64), Polecat: podSwapPolecatRef}, wantErr: "is not one the registry prune CronJob takes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			move, err := podSwapFor(&fake).pruneCronJob(context.Background(), tt.pair)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("pruneCronJob: %v", err)
				}
				if move.present != tt.wantPresent {
					t.Errorf("present = %v, want %v", move.present, tt.wantPresent)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("pruneCronJob error = %v, want one containing %q", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), podSwapOutput) {
					t.Errorf("pruneCronJob error carries the command's output: %v", err)
				}
				if move.present {
					t.Errorf("present = true with an error, want false")
				}
			}
			wantArgs := []string{"--context", podSwapContext, "-n", podSwapNamespace, "get", "cronjob/" + registryPruneCronJob, "-o", "name", "--ignore-not-found"}
			if len(fake.calls) == 0 || !slices.Equal(fake.calls[0].args, wantArgs) {
				t.Fatalf("first command = %+v, want the existence read %q", fake.calls, wantArgs)
			}
			if tt.wantErr != "" || !tt.wantPresent {
				if len(fake.calls) != 1 {
					t.Errorf("commands = %+v, want the existence read alone", fake.calls)
				}
			}
		})
	}
}

// podSwapCronJobBody is the registry prune CronJob patch, decoded so a test reads
// the prune container's image and args.
type podSwapCronJobBody struct {
	Spec struct {
		Schedule    string
		Suspend     *bool
		JobTemplate struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name, Image string
							Args        []string
						}
					}
				}
			}
		}
	}
}

// TestPodDaemonSwapPruneCronJobArgsPatch holds the patch for a present CronJob: the
// prune container takes the pair's daemon image and the cluster's args, in order,
// with the digest after --keep-digest.
func TestPodDaemonSwapPruneCronJobArgsPatch(t *testing.T) {
	t.Parallel()
	fake := podSwapFake{cronJob: "cronjob.batch/" + registryPruneCronJob + "\n", cronJobArgsOut: "prune\n--dry-run=false\n--keep-digest\nsha256:old\n--keep-last\n3\n"}
	move, err := podSwapFor(&fake).pruneCronJob(context.Background(), podSwapPair)
	if err != nil {
		t.Fatalf("pruneCronJob: %v", err)
	}
	var body podSwapCronJobBody
	if err := json.Unmarshal([]byte(move.patch), &body); err != nil {
		t.Fatalf("patch is not JSON: %v", err)
	}
	containers := body.Spec.JobTemplate.Spec.Template.Spec.Containers
	wantArgs := []string{"prune", "--dry-run=false", "--keep-digest", "sha256:" + strings.Repeat("e", 64), "--keep-last", "3"}
	if len(containers) != 1 || containers[0].Name != "prune" || containers[0].Image != podSwapPair.Daemon || !slices.Equal(containers[0].Args, wantArgs) {
		t.Errorf("containers = %+v, want the one prune container with image %q and args %q", containers, podSwapPair.Daemon, wantArgs)
	}
}

// TestPodDaemonSwapPruneCronJobArgsRefusals holds the refusals after a present
// CronJob: a failed args read, args with no --keep-digest or ending on it, and a
// patch that will not encode are errors naming their step, with no move.
func TestPodDaemonSwapPruneCronJobArgsRefusals(t *testing.T) {
	t.Parallel()
	const present = "cronjob.batch/" + registryPruneCronJob + "\n"
	const argsRead = "the registry prune CronJob's args read"
	failEncode := func(any) ([]byte, error) { return nil, errors.New("encode refused") }
	tests := []struct {
		name    string
		fake    podSwapFake
		marshal func(any) ([]byte, error)
		wantErr string
	}{
		{name: "a failed args read is refused", fake: podSwapFake{cronJob: present, cronJobArgsExit: 1}, wantErr: "kubectl for " + argsRead + " exited 1"},
		{name: "args with no --keep-digest are refused", fake: podSwapFake{cronJob: present, cronJobArgsOut: "prune\n--dry-run=false\n"}, wantErr: argsRead + ": the list has no --keep-digest"},
		{name: "args ending on --keep-digest are refused", fake: podSwapFake{cronJob: present, cronJobArgsOut: "prune\n--keep-digest\n"}, wantErr: argsRead + ": the list ends on --keep-digest"},
		{name: "a patch that will not encode is refused", fake: podSwapFake{cronJob: present}, marshal: failEncode, wantErr: "encoding the registry prune CronJob's pod patch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			swap := podSwapFor(&fake)
			swap.marshal = tt.marshal
			move, err := swap.pruneCronJob(context.Background(), podSwapPair)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("pruneCronJob error = %v, want one containing %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("pruneCronJob error carries the command's output: %v", err)
			}
			if move.present || move.patch != "" {
				t.Errorf("move = %+v with an error, want none", move)
			}
		})
	}
}

// TestPodDaemonSwapPruneCronJobTakesManifestArgsAndSchedule holds the committed-pair
// patch and line: with no template difference the patch carries the manifest's args
// and schedule with the pair's keep-digest and no suspend, and the line names the
// changed values or says both are unchanged; with a template difference the patch
// stays today's and the roll succeeds (gt-0rc0hx).
func TestPodDaemonSwapPruneCronJobTakesManifestArgsAndSchedule(t *testing.T) {
	t.Parallel()
	oldArgs := []string{"update", "images", "prune", "--if-older-than", "120m", "--keep-digest", "sha256:" + strings.Repeat("d", 64)}
	manifestArgs := []string{"update", "images", "prune", "--if-older-than", "55m", "--keep-digest", "sha256:REPLACE-WITH-DAEMON-DIGEST"}
	appliedArgs := []string{"update", "images", "prune", "--if-older-than", "55m", "--keep-digest", "sha256:" + strings.Repeat("e", 64)}
	oldPatchArgs := []string{"update", "images", "prune", "--if-older-than", "120m", "--keep-digest", "sha256:" + strings.Repeat("e", 64)}
	argsJSON := func(args []string) string {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("encoding args: %v", err)
		}
		return string(raw)
	}
	liveJSON := func(args []string, schedule string) string {
		return strings.Replace(strings.Replace(podSwapPruneLiveJSON, `["update","images","prune","--keep-digest","sha256:old"]`, argsJSON(args), 1), `"schedule":"30 * * * *"`, `"schedule":"`+schedule+`"`, 1)
	}
	manifestJSON := func(args []string, schedule string) string {
		return strings.Replace(strings.Replace(podSwapPruneManifestJSON, `["update","images","prune","--keep-digest","sha256:old"]`, argsJSON(args), 1), `"schedule":"30 * * * *"`, `"schedule":"`+schedule+`"`, 1)
	}
	tests := []struct {
		name, live, manifest, argsOut string
		wantArgs                      []string
		wantSchedule, wantOut         string
		wantDrift                     string
	}{
		{
			name:         "args and schedule differ",
			live:         liveJSON(oldArgs, "10 * * * *"),
			manifest:     manifestJSON(manifestArgs, "45 * * * *"),
			argsOut:      strings.Join(oldArgs, "\n") + "\n",
			wantArgs:     appliedArgs,
			wantSchedule: "45 * * * *",
			wantOut: "registry prune CronJob takes args and schedule from " + registryPruneManifestRelPath + " at " + podSwapPruneCommit +
				": args " + strings.Join(oldArgs, " ") + " -> " + strings.Join(appliedArgs, " ") + "; schedule 10 * * * * -> 45 * * * *",
		},
		{
			name:         "args and schedule unchanged",
			live:         liveJSON(appliedArgs, "30 * * * *"),
			manifest:     manifestJSON(manifestArgs, "30 * * * *"),
			argsOut:      strings.Join(appliedArgs, "\n") + "\n",
			wantArgs:     appliedArgs,
			wantSchedule: "30 * * * *",
			wantOut:      "registry prune CronJob args and schedule unchanged from " + registryPruneManifestRelPath + " at " + podSwapPruneCommit,
		},
		{
			name:      "pod template differs",
			live:      strings.Replace(liveJSON(oldArgs, "30 * * * *"), `"serviceAccountName":"gt-registry-prune"`, `"serviceAccountName":"other"`, 1),
			manifest:  manifestJSON(manifestArgs, "45 * * * *"),
			argsOut:   strings.Join(oldArgs, "\n") + "\n",
			wantArgs:  oldPatchArgs,
			wantDrift: "spec.serviceAccountName",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &podSwapFake{cronJob: "cronjob.batch/" + registryPruneCronJob + "\n", cronJobJSONOut: tt.live, cronJobArgsOut: tt.argsOut}
			swap := podSwapFor(fake)
			swap.readPruneManifest = func(string) ([]byte, error) { return []byte(tt.manifest), nil }
			out := &bytes.Buffer{}
			swap.Out = out
			if err := swap.Apply(context.Background(), podSwapPrunePair); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			bodyJSON := ""
			for _, c := range fake.calls {
				if containsArg(c.args, "patch") && !containsArg(c.args, "--dry-run=server") && containsArg(c.args, "cronjob/"+registryPruneCronJob) {
					bodyJSON = c.args[len(c.args)-1]
				}
			}
			var body podSwapCronJobBody
			if err := json.Unmarshal([]byte(bodyJSON), &body); err != nil {
				t.Fatalf("CronJob patch body %q is not JSON: %v", bodyJSON, err)
			}
			containers := body.Spec.JobTemplate.Spec.Template.Spec.Containers
			if len(containers) != 1 || containers[0].Image != podSwapPrunePair.Daemon || !slices.Equal(containers[0].Args, tt.wantArgs) || body.Spec.Schedule != tt.wantSchedule || body.Spec.Suspend != nil {
				t.Errorf("patch = %+v, want image %q, args %q, schedule %q and no suspend", body, podSwapPrunePair.Daemon, tt.wantArgs, tt.wantSchedule)
			}
			got := out.String()
			if tt.wantDrift != "" {
				if strings.Count(got, "\n") != 1 || !strings.Contains(got, tt.wantDrift) || !strings.Contains(got, "needs a hand apply of "+registryPruneManifestRelPath) || strings.Contains(got, "takes args and schedule") {
					t.Errorf("output = %q, want one drift line naming %q alone", got, tt.wantDrift)
				}
			} else if got != tt.wantOut+"\n" {
				t.Errorf("output = %q, want %q", got, tt.wantOut+"\n")
			}
		})
	}
}

// TestPodDaemonSwapMovesTheCronJobAfterTheDaemonRollout holds the CronJob patch after the daemon's patch and rollout wait, with no wait on the CronJob.
func TestPodDaemonSwapMovesTheCronJobAfterTheDaemonRollout(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fake.calls) != 9 {
		t.Fatalf("commands = %+v, want the CronJob's patch as the ninth", fake.calls)
	}
	daemonPatch, daemonRollout, cronJobPatch := fake.calls[4].args, fake.calls[6].args, fake.calls[8].args
	if !containsArg(daemonPatch, "patch") || !containsArg(daemonPatch, "deployment/"+k8sdaemon.Name) {
		t.Errorf("fifth command = %q, want the daemon's patch", daemonPatch)
	}
	if !containsArg(daemonRollout, "rollout") || !containsArg(daemonRollout, "deployment/"+k8sdaemon.Name) {
		t.Errorf("seventh command = %q, want the daemon's rollout wait", daemonRollout)
	}
	want := []string{"--context", podSwapContext, "-n", podSwapNamespace, "patch", "cronjob/" + registryPruneCronJob, "--type=strategic", "-p"}
	if len(cronJobPatch) != len(want)+1 || !slices.Equal(cronJobPatch[:len(want)], want) {
		t.Errorf("CronJob patch argv = %q, want %q and one body", cronJobPatch, want)
	}
	if slices.ContainsFunc(fake.calls, func(c podSwapCall) bool {
		return containsArg(c.args, "rollout") && containsArg(c.args, "cronjob/"+registryPruneCronJob)
	}) {
		t.Errorf("commands = %+v, want none that waits on the CronJob", fake.calls)
	}
}

// TestPodDaemonSwapPrintsTheLineWhenTheCronJobIsAbsent: an absent CronJob is not patched, says so on Out, and the swap succeeds.
func TestPodDaemonSwapPrintsTheLineWhenTheCronJobIsAbsent(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{cronJobAbsent: true}
	var out bytes.Buffer
	swap := podSwapFor(fake)
	swap.Out = &out

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, want := out.String(), registryPruneAbsentLine+"\n"; got != want {
		t.Errorf("output = %q, want exactly %q", got, want)
	}
	for _, c := range fake.calls {
		if containsArg(c.args, "patch") && containsArg(c.args, "cronjob/"+registryPruneCronJob) {
			t.Errorf("command %q patches the CronJob, want none when the cluster has none", c.args)
		}
	}
}

// TestPodDaemonSwapRefusesCronJobArgsWithNoKeepDigest: Apply stops at the args read, naming it, before any patch runs.
func TestPodDaemonSwapRefusesCronJobArgsWithNoKeepDigest(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{cronJobArgsOut: "prune\n--dry-run=false\n"}

	err := podSwapFor(fake).Apply(context.Background(), podSwapPair)
	if err == nil || !strings.Contains(err.Error(), "the registry prune CronJob's args read: the list has no --keep-digest") {
		t.Fatalf("Apply error = %v, want one naming the args read and the missing --keep-digest", err)
	}
	if slices.ContainsFunc(fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") }) {
		t.Errorf("commands = %+v, want none before the args step holds", fake.calls)
	}
}

// TestPodDaemonSwapStopsWhenTheCronJobPatchFails: a CronJob patch that fails
// returns Apply's last step's error with nothing run after it, never its output.
func TestPodDaemonSwapStopsWhenTheCronJobPatchFails(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		fake podSwapFake
		want string
	}{
		{"a patch that exits nonzero", podSwapFake{cronJobPatchExit: 1}, "kubectl for the registry prune CronJob's patch exited 1"},
		{"a patch the runner cannot start", podSwapFake{cronJobPatchErr: errors.New("kubectl not found")}, "running kubectl for the registry prune CronJob's patch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			err := podSwapFor(&fake).Apply(context.Background(), podSwapPair)
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), podSwapOutput) {
				t.Fatalf("Apply error = %v, want one naming %q and not the output", err, tt.want)
			}
			if last := fake.calls[len(fake.calls)-1].args; !containsArg(last, "patch") || !containsArg(last, "cronjob/"+registryPruneCronJob) {
				t.Errorf("last command = %q, want the failed CronJob patch with nothing after it", last)
			}
		})
	}
}

// lastCronJobPatchMoved decodes the last CronJob patch in calls: its image and its keep-digest.
func lastCronJobPatchMoved(t *testing.T, calls []podSwapCall) (image, digest string) {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		args := calls[i].args
		if !containsArg(args, "patch") || !containsArg(args, "cronjob/"+registryPruneCronJob) {
			continue
		}
		var body podSwapCronJobBody
		if err := json.Unmarshal([]byte(args[len(args)-1]), &body); err != nil {
			t.Fatalf("CronJob patch body is not JSON: %v", err)
		}
		containers := body.Spec.JobTemplate.Spec.Template.Spec.Containers
		if len(containers) != 1 {
			t.Fatalf("CronJob patch containers = %+v, want the one prune container", containers)
		}
		for j, arg := range containers[0].Args {
			if arg == pruneKeepDigestFlag && j+1 < len(containers[0].Args) {
				return containers[0].Image, containers[0].Args[j+1]
			}
		}
		t.Fatalf("CronJob patch args %q hold no %s with a digest", containers[0].Args, pruneKeepDigestFlag)
	}
	t.Fatalf("commands = %+v, want the CronJob's patch", calls)
	return "", ""
}

// TestPodDaemonSwapRestoreMovesTheCronJobBack: restoring the previous pair runs
// Apply again and patches the CronJob back to the previous image and keep-digest.
func TestPodDaemonSwapRestoreMovesTheCronJobBack(t *testing.T) {
	t.Parallel()
	previous := update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon@sha256:" + strings.Repeat("d", 64), Polecat: podSwapPolecatRef}
	keepDigest := "prune\n" + pruneKeepDigestFlag + "\nsha256:"
	fake := &podSwapFake{cronJobArgsOut: keepDigest + strings.Repeat("d", 64) + "\n--dry-run=false\n"}
	swap := podSwapFor(fake)

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply the roll: %v", err)
	}
	if image, digest := lastCronJobPatchMoved(t, fake.calls); image != podSwapPair.Daemon || digest != "sha256:"+strings.Repeat("e", 64) {
		t.Errorf("roll CronJob patch = image %q, keep-digest %q, want the pair's %q and its digest", image, digest, podSwapPair.Daemon)
	}

	// The roll left the CronJob on the new digest; the restore reads it and sets the previous.
	fake.cronJobArgsOut = keepDigest + strings.Repeat("e", 64) + "\n--dry-run=false\n"
	before := len(fake.calls)
	if err := swap.Apply(context.Background(), previous); err != nil {
		t.Fatalf("Apply the restore: %v", err)
	}
	if image, digest := lastCronJobPatchMoved(t, fake.calls[before:]); image != previous.Daemon || digest != "sha256:"+strings.Repeat("d", 64) {
		t.Errorf("restore CronJob patch = image %q, keep-digest %q, want the previous pair's %q and its digest", image, digest, previous.Daemon)
	}
}

func TestPodSwapFakeSetsTrackerdCallsApart(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	fake.run(context.Background(), "", nil, "kubectl", "patch", "deployment/"+k8sdaemon.Name)
	out, exit, err := fake.run(context.Background(), "", nil, "kubectl", "get", "deployment/"+k8sdaemon.TrackerName, "-o", "name")
	if len(fake.calls) != 1 || len(fake.trackerCalls) != 1 || fake.trackerCalls[0].at != 1 || out != "" || exit != 0 || err != nil {
		t.Fatalf("calls = %d, trackerCalls = %+v, read = %q, %d, %v, want one call, the trackerd call at 1, and an empty read", len(fake.calls), fake.trackerCalls, out, exit, err)
	}
}

func TestPodSwapFakeAnswersTheTrackerdRead(t *testing.T) {
	t.Parallel()
	get := []string{"get", "deployment/" + k8sdaemon.TrackerName, "-o", "name"}
	tests := []struct {
		fake     podSwapFake
		args     []string
		wantOut  string
		wantExit int
		wantErr  bool
	}{
		{podSwapFake{tracker: true}, get, "deployment.apps/" + k8sdaemon.TrackerName + "\n", 0, false},
		{podSwapFake{tracker: true, trackerOut: "custom"}, get, "custom", 0, false},
		{podSwapFake{trackerExit: 1}, get, podSwapOutput, 1, false},
		{podSwapFake{trackerErr: errors.New("kubectl not found")}, get, podSwapOutput, 0, true},
		{podSwapFake{trackerVerb: "patch", trackerStepExit: 1}, []string{"patch", "deployment/" + k8sdaemon.TrackerName}, podSwapOutput, 1, false},
	}
	for _, tt := range tests {
		out, exit, err := tt.fake.run(context.Background(), "", nil, "kubectl", tt.args...)
		if out != tt.wantOut || exit != tt.wantExit || (err != nil) != tt.wantErr {
			t.Errorf("run(%v) = %q, %d, %v, want %q, %d, error %t", tt.args, out, exit, err, tt.wantOut, tt.wantExit, tt.wantErr)
		}
	}
}

// TestPodDaemonSwapTrackerdPresent holds the cluster's answers to the trackerd
// existence read: no answer means the tracker is not there, either name form means
// it is, and anything else, a nonzero exit or a runner error is an error that
// carries none of the command's output.
func TestPodDaemonSwapTrackerdPresent(t *testing.T) {
	t.Parallel()
	const step = "the trackerd existence read"
	tests := []struct {
		name        string
		fake        podSwapFake
		want        bool
		wantRefused bool
	}{
		{name: "an empty answer is absent", fake: podSwapFake{}},
		{name: "the apps name form is present", fake: podSwapFake{trackerOut: "deployment.apps/" + k8sdaemon.TrackerName + "\n"}, want: true},
		{name: "the short name form is present", fake: podSwapFake{trackerOut: "deployment/" + k8sdaemon.TrackerName + "\n"}, want: true},
		{name: "another name is an error, never a present Deployment", fake: podSwapFake{trackerOut: podSwapOutput}, wantRefused: true},
		{name: "a nonzero exit is an error", fake: podSwapFake{trackerExit: 1}, wantRefused: true},
		{name: "a runner error is an error", fake: podSwapFake{trackerErr: errors.New("kubectl not found")}, wantRefused: true},
	}
	for _, tt := range tests {
		fake := tt.fake
		present, err := podSwapFor(&fake).trackerdPresent(context.Background())
		if tt.wantRefused {
			if err == nil || !strings.Contains(err.Error(), step) || strings.Contains(err.Error(), podSwapOutput) {
				t.Errorf("%s: trackerdPresent = %t, %v, want an error naming %q and carrying no output", tt.name, present, err, step)
			}
			continue
		}
		if err != nil || present != tt.want {
			t.Errorf("%s: trackerdPresent = %t, %v, want %t and no error", tt.name, present, err, tt.want)
		}
	}
}

// TestPodDaemonSwapTrackerdPatch holds the trackerd body: one container named
// trackerd on the pair's daemon image, and no annotation, so the pod template's
// own annotations are kept.
func TestPodDaemonSwapTrackerdPatch(t *testing.T) {
	t.Parallel()
	patch, err := podSwapFor(&podSwapFake{}).trackerdPatch(podSwapPair)
	if err != nil {
		t.Fatalf("trackerdPatch: %v", err)
	}
	var body podSwapPatchBody
	if err := json.Unmarshal([]byte(patch), &body); err != nil {
		t.Fatalf("trackerdPatch body %q is not JSON: %v", patch, err)
	}
	containers := body.Spec.Template.Spec.Containers
	if len(containers) != 1 || containers[0].Name != k8sdaemon.TrackerName || containers[0].Image != podSwapPair.Daemon {
		t.Errorf("trackerdPatch containers = %+v, want one named %s on %s", containers, k8sdaemon.TrackerName, podSwapPair.Daemon)
	}
	if annotations := body.Spec.Template.Metadata.Annotations; len(annotations) != 0 {
		t.Errorf("trackerdPatch annotations = %v, want none", annotations)
	}
}

// TestPodDaemonSwapTrackerdPatchCannotEncode holds the trackerd body's encoding:
// a marshal that refuses is an error naming the trackerd's pod patch, never a
// patch built from nothing.
func TestPodDaemonSwapTrackerdPatchCannotEncode(t *testing.T) {
	t.Parallel()
	swap := podSwapFor(&podSwapFake{})
	swap.marshal = func(any) ([]byte, error) { return nil, errors.New("encode refused") }

	_, err := swap.trackerdPatch(podSwapPair)
	if err == nil || !strings.Contains(err.Error(), "encoding the trackerd's pod patch") {
		t.Fatalf("trackerdPatch error = %v, want the trackerd patch encoding named", err)
	}
}

// TestPodDaemonSwapStopsWhenTheTrackerdPatchCannotEncode holds Apply's trackerd
// body through the call site: the daemon's and the dashboard's bodies encode, the
// trackerd's does not, and no command runs, so no Deployment moves before every
// body is known to build.
func TestPodDaemonSwapStopsWhenTheTrackerdPatchCannotEncode(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	swap := podSwapFor(fake)
	encodes := 0
	swap.marshal = func(v any) ([]byte, error) {
		encodes++
		if encodes > 2 {
			return nil, errors.New("encode refused")
		}
		return json.Marshal(v)
	}

	err := swap.Apply(context.Background(), podSwapPair)
	var notStarted update.SwapNotStartedError
	if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), "encoding the trackerd's pod patch") {
		t.Fatalf("Apply error = %v, want a SwapNotStartedError naming the trackerd patch encoding", err)
	}
	if len(fake.calls) != 0 || len(fake.trackerCalls) != 0 {
		t.Errorf("commands = %+v, trackerd calls = %+v, want none when the trackerd patch cannot be built", fake.calls, fake.trackerCalls)
	}
}

// TestPodDaemonSwapMovesTrackerdBeforeTheGateway holds the trackerd's place in the
// roll: when the cluster has one, Apply patches it to the pair's daemon digest and
// waits on its rollout before the bd gateway's patch, so the new gateway never meets
// an old trackerd. The gateway, the daemon and the dashboard are patched after that
// rollout.
func TestPodDaemonSwapMovesTrackerdBeforeTheGateway(t *testing.T) {
	t.Parallel()
	pair := podSwapBdPair()
	fake := &podSwapFake{tracker: true, gateway: pair.Bd}
	if err := podSwapFor(fake).Apply(context.Background(), pair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fake.trackerCalls) != 3 {
		t.Fatalf("trackerd calls = %+v, want the existence read, the patch and the rollout wait", fake.trackerCalls)
	}
	read, patch, rollout := fake.trackerCalls[0], fake.trackerCalls[1], fake.trackerCalls[2]
	if !containsArg(read.args, "get") || !containsArg(read.args, "deployment/"+k8sdaemon.TrackerName) {
		t.Errorf("first trackerd call = %+v, want the existence read", read)
	}
	if read.at > patch.at || patch.at > rollout.at {
		t.Errorf("trackerd read at %d, patch at %d, rollout at %d, want them in that order", read.at, patch.at, rollout.at)
	}
	// Each later Deployment's patch comes at or after the trackerd's rollout wait:
	// the commands name each patch rather than fix its index.
	for _, name := range []string{k8sdaemon.BdGatewayName, k8sdaemon.Name, k8sdaemon.DashboardName} {
		at := indexOfPodSwapCall(fake.calls, "patch", "deployment/"+name)
		if at < 0 {
			t.Fatalf("commands = %+v, want the %s's patch", fake.calls, name)
		}
		if at < rollout.at {
			t.Errorf("the %s's patch at %d, before the trackerd's rollout wait at %d, want the trackerd ready first", name, at, rollout.at)
		}
	}
	var body podSwapPatchBody
	if err := json.Unmarshal([]byte(patch.args[len(patch.args)-1]), &body); err != nil {
		t.Fatalf("trackerd patch body is not JSON: %v", err)
	}
	containers := body.Spec.Template.Spec.Containers
	if len(containers) != 1 || containers[0].Name != k8sdaemon.TrackerName || containers[0].Image != pair.Daemon {
		t.Errorf("trackerd patch containers = %+v, want %s on the pair's daemon digest %s", containers, k8sdaemon.TrackerName, pair.Daemon)
	}
	if annotations := body.Spec.Template.Metadata.Annotations; len(annotations) != 0 {
		t.Errorf("trackerd patch annotations = %v, want none", annotations)
	}
	want := []string{"--context", podSwapContext, "-n", podSwapNamespace, "rollout", "status", "deployment/" + k8sdaemon.TrackerName, "--timeout=5m0s"}
	if !slices.Equal(rollout.args, want) {
		t.Errorf("trackerd rollout argv = %q, want %q", rollout.args, want)
	}
}

// indexOfPodSwapCall is the first command in calls that carries every one of args, or -1.
func indexOfPodSwapCall(calls []podSwapCall, args ...string) int {
	return slices.IndexFunc(calls, func(c podSwapCall) bool {
		for _, arg := range args {
			if !containsArg(c.args, arg) {
				return false
			}
		}
		return true
	})
}

// TestPodDaemonSwapSkipsAnAbsentTrackerd holds the town with no trackerd: the
// existence read answers absent, Apply runs no trackerd patch or wait, and prints
// only the prune compare's no-commit line.
func TestPodDaemonSwapSkipsAnAbsentTrackerd(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{}
	var out bytes.Buffer
	swap := podSwapFor(fake)
	swap.Out = &out

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fake.trackerCalls) != 1 {
		t.Fatalf("trackerd calls = %+v, want only the existence read", fake.trackerCalls)
	}
	if c := fake.trackerCalls[0]; !containsArg(c.args, "get") {
		t.Errorf("the one trackerd call = %q, want the existence read", c.args)
	}
	for _, c := range fake.trackerCalls {
		if containsArg(c.args, "patch") || containsArg(c.args, "rollout") {
			t.Errorf("trackerd call %q moves the trackerd, want none when it is absent", c.args)
		}
	}
	if got, want := out.String(), registryPruneNoCommitLine+"\n"; got != want {
		t.Errorf("output = %q, want exactly %q", got, want)
	}
}

// TestPodDaemonSwapRefusesAnUnreadableTrackerdRead holds the existence read's
// refusals: an exit, a runner error or a name other than the trackerd's stops Apply
// before any patch runs, and the error names the step, never the command's output.
func TestPodDaemonSwapRefusesAnUnreadableTrackerdRead(t *testing.T) {
	t.Parallel()
	const step = "the trackerd existence read"
	tests := []struct {
		name string
		fake podSwapFake
	}{
		{name: "a nonzero exit", fake: podSwapFake{trackerExit: 1}},
		{name: "a runner error", fake: podSwapFake{trackerErr: errors.New("kubectl not found")}},
		{name: "a name other than the trackerd's", fake: podSwapFake{trackerOut: podSwapOutput}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			err := podSwapFor(&fake).Apply(context.Background(), podSwapPair)
			var notStarted update.SwapNotStartedError
			if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), step) || strings.Contains(err.Error(), podSwapOutput) {
				t.Fatalf("Apply error = %v, want a SwapNotStartedError naming %q and carrying no output", err, step)
			}
			if slices.ContainsFunc(fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") }) {
				t.Errorf("commands = %+v, want no patch before the trackerd read holds", fake.calls)
			}
			if slices.ContainsFunc(fake.trackerCalls, func(c podSwapTrackerCall) bool { return containsArg(c.args, "patch") }) {
				t.Errorf("trackerd commands = %+v, want no patch before the read holds", fake.trackerCalls)
			}
		})
	}
}

// TestPodDaemonSwapFailureNamesTheTrackerdStep holds a failed trackerd patch and a
// failed trackerd rollout: each stops Apply at that step and returns an error naming
// it, with none of the command's output.
func TestPodDaemonSwapFailureNamesTheTrackerdStep(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		fake             podSwapFake
		wantStep         string
		wantTrackerCalls int
	}{
		{
			name:             "a failed trackerd patch stops before the rollout waits",
			fake:             podSwapFake{tracker: true, trackerVerb: "patch", trackerStepExit: 1},
			wantStep:         "kubectl for the trackerd's patch exited 1",
			wantTrackerCalls: 2,
		},
		{
			name:             "a failed trackerd rollout is named as the trackerd's rollout",
			fake:             podSwapFake{tracker: true, trackerVerb: "rollout", trackerStepExit: 1},
			wantStep:         "kubectl for the trackerd's rollout status exited 1",
			wantTrackerCalls: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := tt.fake
			err := podSwapFor(&fake).Apply(context.Background(), podSwapPair)
			if err == nil || !strings.Contains(err.Error(), tt.wantStep) || strings.Contains(err.Error(), podSwapOutput) {
				t.Fatalf("Apply error = %v, want one naming %q and carrying no output", err, tt.wantStep)
			}
			if len(fake.trackerCalls) != tt.wantTrackerCalls {
				t.Errorf("trackerd calls = %+v, want %d: the swap must stop at the failed step", fake.trackerCalls, tt.wantTrackerCalls)
			}
			// A failed trackerd step moves nothing else: the gateway, the daemon and the
			// dashboard are patched after the trackerd's rollout, so none is patched.
			if slices.ContainsFunc(fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") }) {
				t.Errorf("calls = %+v, want no gateway, daemon or dashboard patch after a failed trackerd step", fake.calls)
			}
		})
	}
}

// TestPodDaemonSwapRestoreMovesTrackerdBack: restoring the previous pair runs Apply
// again, patches the trackerd back to the previous pair's daemon digest, and makes
// no other patch until the trackerd's rollout is complete.
func TestPodDaemonSwapRestoreMovesTrackerdBack(t *testing.T) {
	t.Parallel()
	previous := update.ImagePair{Daemon: "registry.internal:5000/town/gastown-daemon@sha256:" + strings.Repeat("a", 64), Polecat: podSwapPolecatRef}
	fake := &podSwapFake{tracker: true}
	swap := podSwapFor(fake)

	if err := swap.Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply the roll: %v", err)
	}
	if image := lastTrackerdPatchImage(t, fake.trackerCalls); image != podSwapPair.Daemon {
		t.Errorf("roll trackerd patch = image %q, want the pair's %q", image, podSwapPair.Daemon)
	}

	before, callsBefore := len(fake.trackerCalls), len(fake.calls)
	if err := swap.Apply(context.Background(), previous); err != nil {
		t.Fatalf("Apply the restore: %v", err)
	}
	if image := lastTrackerdPatchImage(t, fake.trackerCalls[before:]); image != previous.Daemon {
		t.Errorf("restore trackerd patch = image %q, want the previous pair's %q", image, previous.Daemon)
	}
	rolloutAt := fake.trackerCalls[len(fake.trackerCalls)-1].at
	if first := indexOfPodSwapCall(fake.calls[callsBefore:], "patch"); first < 0 || callsBefore+first < rolloutAt {
		t.Errorf("restore's first other patch = %d, trackerd rollout at %d, want the trackerd's rollout before any other patch", callsBefore+first, rolloutAt)
	}
}

// lastTrackerdPatchImage decodes the last trackerd patch in calls: the image its one
// named container takes.
func lastTrackerdPatchImage(t *testing.T, calls []podSwapTrackerCall) string {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		args := calls[i].args
		if !containsArg(args, "patch") {
			continue
		}
		var body podSwapPatchBody
		if err := json.Unmarshal([]byte(args[len(args)-1]), &body); err != nil {
			t.Fatalf("trackerd patch body is not JSON: %v", err)
		}
		containers := body.Spec.Template.Spec.Containers
		if len(containers) != 1 || containers[0].Name != k8sdaemon.TrackerName {
			t.Fatalf("trackerd patch containers = %+v, want the one %s container", containers, k8sdaemon.TrackerName)
		}
		return containers[0].Image
	}
	t.Fatalf("tracker calls = %+v, want the trackerd's patch", calls)
	return ""
}

func TestPodDaemonSwapMovesTheTrackerBackupCronJob(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{trackerBackupPresent: true}
	if err := podSwapFor(fake).Apply(context.Background(), podSwapPair); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	wantBody := `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"initContainers":[{"image":"` + podSwapPair.Daemon + `","name":"` + k8sdaemon.TrackerBackupCopyContainer + `"}]}}}}}}`
	trackerDry := slices.IndexFunc(fake.dryRuns, func(c podSwapCall) bool { return containsArg(c.args, "cronjob/"+k8sdaemon.TrackerBackupName) })
	if trackerDry < 1 || !containsArg(fake.dryRuns[trackerDry-1].args, "cronjob/"+registryPruneCronJob) || fake.dryRuns[trackerDry].args[len(fake.dryRuns[trackerDry].args)-1] != wantBody {
		t.Errorf("dry runs = %+v, want the tracker-backup dry run after the prune CronJob's with body %s", fake.dryRuns, wantBody)
	}
	if len(fake.trackerBackupCalls) != 2 || !containsArg(fake.trackerBackupCalls[0].args, "get") || fake.trackerBackupCalls[1].args[len(fake.trackerBackupCalls[1].args)-1] != wantBody {
		t.Fatalf("tracker-backup calls = %+v, want the read and the patch with body %s", fake.trackerBackupCalls, wantBody)
	}
	if prune := indexOfPodSwapCall(fake.calls, "patch", "cronjob/"+registryPruneCronJob); prune < 0 || fake.trackerBackupCalls[1].at <= prune {
		t.Errorf("prune patch at %d, tracker-backup patch at %d, want the tracker-backup patch after the prune CronJob's", prune, fake.trackerBackupCalls[1].at)
	}
}

// TestPodDaemonSwapTrackerBackupCronJobOutcomes covers absent, read failures, other name and encode failure.
func TestPodDaemonSwapTrackerBackupCronJobOutcomes(t *testing.T) {
	t.Parallel()
	const readStep = "the tracker backup CronJob's existence read"
	tests := []struct {
		name    string
		fake    podSwapFake
		marshal func(any) ([]byte, error)
		wantErr string
	}{
		{"absent", podSwapFake{}, nil, ""},
		{"read exits nonzero", podSwapFake{trackerBackupExit: 1}, nil, "kubectl for " + readStep + " exited 1"},
		{"read cannot start", podSwapFake{trackerBackupErr: errors.New("kubectl not found")}, nil, "running kubectl for " + readStep},
		{"other name", podSwapFake{trackerBackupOut: "cronjob.batch/" + registryPruneCronJob + "\n"}, nil, readStep + " printed a name other than the tracker backup CronJob's"},
		{"encode fails", podSwapFake{trackerBackupPresent: true}, func(v any) ([]byte, error) {
			if data, _ := json.Marshal(v); bytes.Contains(data, []byte(`"initContainers"`)) {
				return nil, errors.New("encode refused")
			}
			return json.Marshal(v)
		}, "encoding the tracker backup CronJob's pod patch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			swap := podSwapFor(&tt.fake)
			swap.Out, swap.marshal = &out, tt.marshal
			err := swap.Apply(context.Background(), podSwapPair)
			if tt.wantErr == "" {
				if err != nil || out.String() != registryPruneNoCommitLine+"\n" {
					t.Fatalf("Apply = %v, output %q; want success and only the no-commit line: an absent tracker-backup CronJob prints nothing of its own", err, out.String())
				}
			} else {
				var notStarted update.SwapNotStartedError
				if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), podSwapOutput) {
					t.Fatalf("Apply error = %v, want SwapNotStartedError containing %q without output", err, tt.wantErr)
				}
			}
			if slices.ContainsFunc(tt.fake.trackerBackupCalls, func(c podSwapTrackerCall) bool { return containsArg(c.args, "patch") }) ||
				(tt.wantErr != "" && slices.ContainsFunc(tt.fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") })) {
				t.Errorf("calls = %+v, tracker-backup calls = %+v, want no patch", tt.fake.calls, tt.fake.trackerBackupCalls)
			}
		})
	}
}

const podSwapPruneCommit = "0123456789abcdef0123456789abcdef01234567"

var podSwapPrunePair = func() update.ImagePair { p := podSwapPair; p.Commit = podSwapPruneCommit; return p }()

const podSwapPruneSpec = `"serviceAccountName":"gt-registry-prune","containers":[{"name":"prune","image":"forgejo:3000/bot-registry/gastown-daemon@sha256:old","command":["gt"],"args":["update","images","prune","--keep-digest","sha256:old"],"env":[{"name":"XDG_CONFIG_HOME","value":"/run/gt/xdg"},{"name":"GIT_CONFIG_COUNT","value":"1"}],"volumeMounts":[{"name":"town-state","mountPath":"/gt","readOnly":true},{"name":"viewer-token","mountPath":"/run/gt/viewer.env","subPath":"viewer.env"}]}],"volumes":[{"name":"town-state","persistentVolumeClaim":{"claimName":"town-state"}},{"name":"viewer-token","secret":{"secretName":"daemon-forgejo-viewer.env"}}]`
const podSwapPruneManifestJSON = `{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"` + registryPruneCronJob + `","namespace":"gt"},"spec":{"schedule":"30 * * * *","jobTemplate":{"spec":{"template":{"spec":{` + podSwapPruneSpec + `}}}}}}`
const podSwapPruneLiveJSON = `{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"` + registryPruneCronJob + `","namespace":"gt","resourceVersion":"7"},"spec":{"schedule":"30 * * * *","suspend":false,"jobTemplate":{"spec":{"template":{"spec":{` + podSwapPruneSpec + `,"restartPolicy":"Never"}}}}}}`

func TestPodDaemonSwapPruneCronJobTemplateDiff(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, old, new, want string
		applies              bool
	}{
		{name: "a changed env value", old: `"value":"/run/gt/xdg"`, new: `"value":"/other"`, want: "env[name=XDG_CONFIG_HOME]"},
		{name: "a removed env entry", old: `,{"name":"GIT_CONFIG_COUNT","value":"1"}`, new: ``, want: "env[name=GIT_CONFIG_COUNT]"},
		{name: "a live-only env entry", old: `"env":[`, new: `"env":[{"name":"LIVE_ONLY","value":"x"},`, want: "env[name=LIVE_ONLY]: rendered absent"},
		{name: "a changed volume", old: `"secretName":"daemon-forgejo-viewer.env"`, new: `"secretName":"other"`, want: "volumes[name=viewer-token]"},
		{name: "an added volume", old: `"volumes":[`, new: `"volumes":[{"name":"extra","emptyDir":{}},`, want: "volumes[name=extra]"},
		{name: "a changed volumeMount", old: `"subPath":"viewer.env"`, new: `"subPath":"other.env"`, want: "volumeMounts[mountPath=/run/gt/viewer.env]"},
		{name: "an added volumeMount", old: `"volumeMounts":[`, new: `"volumeMounts":[{"name":"extra","mountPath":"/extra"},`, want: "volumeMounts[mountPath=/extra]"},
		{name: "a changed command", old: `"command":["gt"]`, new: `"command":["other"]`, want: "containers[name=prune].command[0]: rendered "},
		{name: "an added command entry", old: `"command":["gt"]`, new: `"command":["gt","extra"]`, want: "containers[name=prune].command: rendered "},
		{name: "a changed service account", old: `"serviceAccountName":"gt-registry-prune"`, new: `"serviceAccountName":"other"`, want: "spec.serviceAccountName"},
		{name: "args alone", old: `"args":["update","images","prune","--keep-digest","sha256:old"]`, new: `"args":["update","images","prune","--keep-digest","sha256:new","--extra"]`, applies: true},
		{name: "image alone", old: `"image":"forgejo:3000/bot-registry/gastown-daemon@sha256:old"`, new: `"image":"other:1"`, applies: true},
		{name: "schedule alone", old: `"schedule":"30 * * * *"`, new: `"schedule":"0 0 * * *"`, want: "schedule 0 0 * * * -> 30 * * * *", applies: true},
		{name: "suspend alone", old: `"suspend":false`, new: `"suspend":true`, applies: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			live := strings.Replace(podSwapPruneLiveJSON, tt.old, tt.new, 1)
			if tt.old != "" && live == podSwapPruneLiveJSON {
				t.Fatalf("mutation %q matched nothing", tt.old)
			}
			swap := podSwapFor(&podSwapFake{cronJob: "cronjob.batch/" + registryPruneCronJob + "\n", cronJobJSONOut: live, cronJobArgsOut: "update\nimages\nprune\n--keep-digest\nsha256:" + strings.Repeat("e", 64) + "\n"})
			swap.readPruneManifest = func(commit string) ([]byte, error) {
				return map[string][]byte{podSwapPruneCommit: []byte(podSwapPruneManifestJSON)}[commit], nil
			}
			out := &bytes.Buffer{}
			swap.Out = out
			move, err := swap.pruneCronJob(context.Background(), podSwapPrunePair)
			if err != nil || !move.present || move.patch == "" {
				t.Fatalf("pruneCronJob = %+v, %v, want the patch built as before", move, err)
			}
			got := out.String()
			want := tt.want
			if tt.applies && want == "" {
				want = "args and schedule unchanged from " + registryPruneManifestRelPath + " at " + podSwapPruneCommit
			}
			if strings.Count(got, "\n") != 1 || !strings.Contains(got, want) || strings.Contains(got, "restartPolicy") {
				t.Errorf("output = %q, want one line naming %q with server defaults ignored", got, want)
			}
			if handApply := strings.Contains(got, "needs a hand apply of "+registryPruneManifestRelPath); handApply == tt.applies {
				t.Errorf("output = %q, hand apply = %v, want applies = %v", got, handApply, tt.applies)
			}
		})
	}
	fake, out := &podSwapFake{}, &bytes.Buffer{}
	swap := podSwapFor(fake)
	swap.Out = out
	move, err := swap.pruneCronJob(context.Background(), podSwapPair)
	if err != nil || !move.present || out.String() != registryPruneNoCommitLine+"\n" || slices.ContainsFunc(fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "json") }) {
		t.Fatalf("pruneCronJob = %+v, %v, output %q, calls %+v, want the patch, the no-commit line and no JSON read", move, err, out.String(), fake.calls)
	}
}
func TestPodDaemonSwapPruneCronJobTemplateRefusesBeforeAnyPatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		fake     podSwapFake
		manifest []byte
		readErr  error
		want     string
	}{
		{"the live JSON read exits nonzero", podSwapFake{cronJobJSONExit: 1}, []byte(podSwapPruneManifestJSON), nil, "kubectl for the registry prune CronJob's pod template read exited 1"},
		{"the live answer is not JSON", podSwapFake{cronJobJSONOut: podSwapOutput}, []byte(podSwapPruneManifestJSON), nil, "not a JSON object"},
		{"the live CronJob has no pod template", podSwapFake{cronJobJSONOut: `{"spec":{}}`}, []byte(podSwapPruneManifestJSON), nil, "has no spec.jobTemplate.spec.template"},
		{"the manifest read fails", podSwapFake{}, nil, errors.New("commit missing"), "reading deploy/k8s/registry-prune.yaml at " + podSwapPruneCommit},
		{"the compare cannot print a value", podSwapFake{cronJobJSONOut: podSwapPruneLiveJSON}, []byte(strings.Replace(podSwapPruneManifestJSON, `"serviceAccountName"`, `"terminationGracePeriodSeconds":.nan,"serviceAccountName"`, 1)), nil, "comparing the registry prune CronJob's pod template with deploy/k8s/registry-prune.yaml at " + podSwapPruneCommit},
		{"the manifest read is not wired", podSwapFake{}, nil, nil, "no registry prune manifest read is wired"},
		{"the manifest does not parse", podSwapFake{}, []byte("kind: ["), nil, "parsing deploy/k8s/registry-prune.yaml at " + podSwapPruneCommit},
		{"the manifest holds no prune CronJob", podSwapFake{}, []byte(`{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"other","namespace":"gt"},"spec":{}}`), nil, "holds no CronJob " + registryPruneCronJob},
		{"the manifest CronJob has no pod template", podSwapFake{}, []byte(`{"apiVersion":"batch/v1","kind":"CronJob","metadata":{"name":"` + registryPruneCronJob + `","namespace":"gt"},"spec":{}}`), nil, "has no spec.jobTemplate.spec.template"},
		{"the manifest has no schedule", podSwapFake{}, []byte(strings.Replace(podSwapPruneManifestJSON, `"schedule":"30 * * * *",`, ``, 1)), nil, "has no spec.schedule"},
		{"the manifest has no prune container", podSwapFake{}, []byte(strings.Replace(podSwapPruneManifestJSON, `"name":"prune"`, `"name":"other"`, 1)), nil, "has no prune container"},
		{"the manifest prune container has no args list", podSwapFake{}, []byte(strings.Replace(podSwapPruneManifestJSON, `"args":["update","images","prune","--keep-digest","sha256:old"]`, `"args":"none"`, 1)), nil, "has no args list"},
		{"the manifest prune args hold a non-string", podSwapFake{}, []byte(strings.Replace(podSwapPruneManifestJSON, `"--keep-digest"`, `7`, 1)), nil, "args[3] is not a string"},
		{"the manifest args have no --keep-digest", podSwapFake{}, []byte(strings.Replace(podSwapPruneManifestJSON, `["update","images","prune","--keep-digest","sha256:old"]`, `["update","images","prune"]`, 1)), nil, "the list has no --keep-digest"},
		{"the live CronJob has no schedule", podSwapFake{cronJobJSONOut: strings.Replace(podSwapPruneLiveJSON, `"schedule":"30 * * * *",`, ``, 1)}, []byte(podSwapPruneManifestJSON), nil, "the CronJob has no spec.schedule"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			swap := podSwapFor(&tt.fake)
			if tt.manifest != nil || tt.readErr != nil {
				swap.readPruneManifest = func(string) ([]byte, error) { return tt.manifest, tt.readErr }
			}
			err := swap.Apply(context.Background(), podSwapPrunePair)
			if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), podSwapOutput) {
				t.Fatalf("Apply error = %v, want one containing %q and not the output", err, tt.want)
			}
			if slices.ContainsFunc(tt.fake.calls, func(c podSwapCall) bool { return containsArg(c.args, "patch") }) || len(tt.fake.dryRuns) != 0 {
				t.Errorf("calls = %+v, dryRuns = %+v, want no patch before the compare holds", tt.fake.calls, tt.fake.dryRuns)
			}
		})
	}
}

// TestPodDaemonSwapAbsentPruneCronJobIsNotCompared holds the town whose cluster
// has no prune CronJob: pruneCronJob returns an absent move from the existence
// read, so no manifest or CronJob JSON is read and no patch is built.
func TestPodDaemonSwapAbsentPruneCronJobIsNotCompared(t *testing.T) {
	t.Parallel()
	fake := &podSwapFake{cronJobAbsent: true}
	swap := podSwapFor(fake)
	swap.readPruneManifest = func(string) ([]byte, error) {
		t.Error("readPruneManifest ran for an absent prune CronJob")
		return nil, nil
	}
	move, err := swap.pruneCronJob(context.Background(), podSwapPrunePair)
	if err != nil || move.present || move.patch != "" {
		t.Fatalf("pruneCronJob = %+v, %v, want absent with no patch and no error", move, err)
	}
	for _, c := range fake.calls {
		if containsArg(c.args, "json") || containsArg(c.args, "patch") {
			t.Errorf("call %q for an absent CronJob, want no CronJob JSON read and no patch", c.args)
		}
	}
}
