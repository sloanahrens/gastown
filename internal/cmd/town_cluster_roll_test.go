package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	k8s "github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/runnerroll"
	"github.com/steveyegge/gastown/internal/update"
)

// clusterRollFixture is a cluster roll with every seam faked: an in-memory
// landing hold, quiet waits, a recording cluster client and a render over a
// temporary town. A test changes the field it exercises.
type clusterRollFixture struct {
	events  *rollEvents
	store   *rollStore
	kubectl *recordingKubectl
	signals *fakeRollSignals
	out     *bytes.Buffer
	deps    clusterRollDeps
}

// newClusterRollFixture builds the fixture over render, answering every cluster
// call through answer.
func newClusterRollFixture(t *testing.T, render clusterRenderDeps, answer update.RunFunc) *clusterRollFixture {
	t.Helper()
	ev := &rollEvents{}
	ctx, cancel := context.WithCancel(context.Background())
	signals := &fakeRollSignals{ctx: ctx, cancel: cancel, stopCh: make(chan struct{})}
	t0 := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	f := &clusterRollFixture{
		events: ev,
		store:  &rollStore{events: ev},
		kubectl: &recordingKubectl{answer: func(call recordedKubectlCall) (string, int, error) {
			return answer(context.Background(), "", nil, call.name, call.args...)
		}},
		signals: signals,
		out:     &bytes.Buffer{},
	}
	f.deps = clusterRollDeps{
		apply: &clusterRollApplier{
			render:      render,
			kubectl:     f.kubectl.run,
			rolloutWait: 10 * time.Minute,
			out:         f.out,
		},
		store:    f.store,
		holdPath: filepath.Join("/town", runnerroll.LandingHoldName),
		landing: func(context.Context) (string, int, bool, error) {
			ev.add("landing")
			return runnerroll.RollPause, 0, true, nil
		},
		runs: func(context.Context) ([]runnerroll.WorkflowRun, error) {
			ev.add("runs")
			return nil, nil
		},
		clock:       &rollClock{now: t0},
		now:         func() time.Time { return t0 },
		signals:     signals.source,
		landingWait: 10 * time.Minute,
		runsWait:    20 * time.Minute,
		rolloutWait: 10 * time.Minute,
		out:         f.out,
	}
	return f
}

// isRevisionRead reports whether a call reads a Deployment's recorded revision,
// the rollback lines' read before the first apply: a get of one Deployment by
// name printing a jsonpath of its metadata, not the readiness wait's read of the
// status. The annotation key's spelling is never read (gt-d6izyk).
func isRevisionRead(args []string) bool {
	if len(args) < 5 || args[0] != "get" || args[1] != "deployment" || strings.HasPrefix(args[2], "-") {
		return false
	}
	for i := 3; i+1 < len(args); i++ {
		if args[i] == "-o" {
			return strings.HasPrefix(args[i+1], "jsonpath") && strings.Contains(args[i+1], ".metadata")
		}
	}
	return false
}

// clusterRollAnswering answers the cluster calls a roll makes beyond the diff's
// reads: an apply succeeds, a rollout status succeeds, a ready read answers True
// and a changed Deployment records revision 7. The Deployment drift reads go to
// drift, which the drift tests' own answering supplies.
func clusterRollAnswering(t *testing.T, drift update.RunFunc) update.RunFunc {
	t.Helper()
	return clusterRollAnsweringRevisions(t, drift, func(string) (string, int, error) { return "7", 0, nil })
}

// clusterRollAnsweringRevisions is clusterRollAnswering with the answer a
// Deployment's revision read gives, so a test drives a revision it cannot read.
func clusterRollAnsweringRevisions(t *testing.T, drift update.RunFunc, revision func(name string) (string, int, error)) update.RunFunc {
	t.Helper()
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if name != "kubectl" {
			t.Fatalf("ran %q, want kubectl", name)
		}
		switch {
		case len(args) > 0 && args[0] == "apply":
			return "", 0, nil
		case len(args) > 1 && args[0] == "rollout" && args[1] == "status":
			return "", 0, nil
		case len(args) > 1 && args[0] == "get" && args[1] == "deployment":
			if isRevisionRead(args) {
				return revision(args[2])
			}
			return "True", 0, nil
		}
		return drift(ctx, dir, env, name, args...)
	}
}

// driftGatewayProbeMoved moves the live bd gateway's readiness probe away from
// the render's, the hand patch a render change reaches the cluster to undo.
func driftGatewayProbeMoved(t *testing.T, live map[string]any) {
	t.Helper()
	if live["metadata"].(map[string]any)["name"] != k8sdaemon.BdGatewayName {
		return
	}
	probe := driftObjectAt(driftContainers(live)[0].(map[string]any), "readinessProbe")
	probe["initialDelaySeconds"] = float64(10)
	probe["periodSeconds"] = float64(15)
}

// clusterRollFourDeployments is the fixture's render over the town whose flags
// render the dashboard, trackerd and the bd gateway beside the daemon.
func clusterRollFourDeployments(t *testing.T) *clusterRollFixture {
	t.Helper()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	return newClusterRollFixture(t, d.render, clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved)))
}

// appliedObjects returns the "applying kind/name" lines the roll printed.
func appliedObjects(out *bytes.Buffer) []string {
	var applied []string
	for _, line := range driftLines(out) {
		if name, ok := strings.CutPrefix(line, "applying "); ok {
			applied = append(applied, name)
		}
	}
	return applied
}

// noDifferencesLine is the line the roll prints when the compare finds nothing.
// The compare covers the Deployments only, so the line must say that and nothing
// wider.
func noDifferencesLine(t *testing.T, out *bytes.Buffer) string {
	t.Helper()
	for _, line := range driftLines(out) {
		if strings.HasPrefix(line, "no differences:") {
			return line
		}
	}
	t.Fatalf("the roll printed no no-differences line; printed:\n%s", out.String())
	return ""
}

// driftServiceChanged makes a live Service differ from the render, the change
// the roll's Deployment-only compare does not see.
func driftServiceChanged(t *testing.T, live map[string]any) {
	t.Helper()
	if live["kind"] != "Service" {
		return
	}
	driftObjectAt(live, "metadata", "annotations")["example.test/hand-patched"] = "true"
}

// appliedDeployment decodes the Deployment the roll handed kubectl under name.
func appliedDeployment(t *testing.T, k *recordingKubectl, name string) k8sdaemon.Deployment {
	t.Helper()
	for _, call := range k.calls {
		if len(call.args) == 0 || call.args[0] != "apply" {
			continue
		}
		var deployment k8sdaemon.Deployment
		if err := yaml.Unmarshal([]byte(call.stdin), &deployment); err != nil {
			continue
		}
		if deployment.Kind == "Deployment" && deployment.Metadata.Name == name {
			return deployment
		}
	}
	t.Fatalf("no apply call carried deployment/%s", name)
	return k8sdaemon.Deployment{}
}

// TestTownClusterRollAppliesTheDiffAndWaits: a gateway probe that differs from
// the render applies the workload kinds in the roll's order and waits for each
// Deployment's rollout and Available condition, all under the landing hold.
func TestTownClusterRollAppliesTheDiffAndWaits(t *testing.T) {
	t.Parallel()
	f := clusterRollFourDeployments(t)

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}

	wantApplied := []string{
		"persistentvolumeclaim/town-state",
		"persistentvolumeclaim/landing-work",
		"persistentvolumeclaim/dolt-backup",
		"persistentvolumeclaim/bd-gateway-workspace",
		"persistentvolumeclaim/bd-gateway-log",
		"serviceaccount/daemon",
		"service/forgejo",
		"service/dashboard",
		"service/trackerd",
		"service/bd-gateway",
		"service/bd-gateway-push",
		"deployment/bd-gateway",
		"deployment/daemon",
		"deployment/dashboard",
		"deployment/trackerd",
	}
	if got := appliedObjects(f.out); !slices.Equal(got, wantApplied) {
		t.Errorf("applied = %v, want %v", got, wantApplied)
	}
	if !slices.Contains(f.events.calls, "hold:create") {
		t.Fatalf("calls = %v, want the hold taken before the apply", f.events.calls)
	}
	if f.store.present {
		t.Error("the landing hold is still in place after a clean roll")
	}
	want := []string{"hold:create", "landing", "runs", "hold:remove"}
	if !slices.Equal(f.events.calls, want) {
		t.Errorf("calls = %v, want %v", f.events.calls, want)
	}
	for _, name := range []string{"daemon", "dashboard", "trackerd", "bd-gateway"} {
		resource := "deployment/" + name
		wait := "waiting for " + resource + " to roll out"
		if !strings.Contains(f.out.String(), wait) {
			t.Errorf("the roll never waited for %s; printed:\n%s", resource, f.out.String())
		}
		if !strings.Contains(f.out.String(), resource+" is ready") {
			t.Errorf("the roll never read %s's readiness; printed:\n%s", resource, f.out.String())
		}
	}
	if !strings.Contains(f.out.String(), "deployment/bd-gateway: ") {
		t.Errorf("the roll never printed the gateway's difference; printed:\n%s", f.out.String())
	}
}

// TestTownClusterRollAppliesTheRenderedDeployment: the object handed kubectl is
// the render's own Deployment, not a re-rendered or edited copy.
func TestTownClusterRollAppliesTheRenderedDeployment(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved)))

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v", err)
	}
	if got := appliedDeployment(t, f.kubectl, k8sdaemon.BdGatewayName); !reflect.DeepEqual(got, m.BdGatewayDeployment) {
		t.Errorf("applied gateway differs from the rendered one")
	}
}

// TestTownClusterRollEmptyDiffTakesNoHold: a cluster whose Deployments already
// match the render is never restarted, so no hold is taken and nothing is
// applied. The line says the Deployments match, never the namespace or the
// manifests, since only the Deployments were compared.
func TestTownClusterRollEmptyDiffTakesNoHold(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, clusterRollAnswering(t, driftAnswering(t, m, nil)))

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}
	line := noDifferencesLine(t, f.out)
	if !strings.Contains(line, "the live Deployments match the rendered Deployments") {
		t.Errorf("the empty-diff line = %q, want it to name the Deployments", line)
	}
	for _, banned := range []string{"namespace", "manifests"} {
		if strings.Contains(line, banned) {
			t.Errorf("the empty-diff line = %q, want no %q, since only the Deployments were compared", line, banned)
		}
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken and no wait", f.events.calls)
	}
	for _, call := range f.kubectl.calls {
		if len(call.args) > 0 && call.args[0] != "get" {
			t.Errorf("ran kubectl %v, want only the diff's reads", call.args)
		}
	}
	if got := appliedObjects(f.out); len(got) != 0 {
		t.Errorf("applied = %v, want nothing", got)
	}
}

// TestTownClusterRollIgnoresAServiceOnlyDifference: the compare covers only the
// Deployments, so a live Service that differs from the render is not seen. The
// roll reports the Deployments matching, takes no hold and applies nothing,
// which pins the stated limit.
func TestTownClusterRollIgnoresAServiceOnlyDifference(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, clusterRollAnswering(t, driftAnswering(t, m, driftServiceChanged)))

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}
	if line := noDifferencesLine(t, f.out); !strings.Contains(line, "the live Deployments match the rendered Deployments") {
		t.Errorf("the empty-diff line = %q, want it to name the Deployments", line)
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
	if got := appliedObjects(f.out); len(got) != 0 {
		t.Errorf("applied = %v, want nothing", got)
	}
}

// TestTownClusterRollRefusesStaticDocuments: a static document in the render is
// refused by kind and name before the hold is taken and before any cluster read.
func TestTownClusterRollRefusesStaticDocuments(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		object  k8s.StaticObject
		wantErr string
	}{
		{
			name:    "a static Secret",
			object:  k8s.StaticObject{Kind: "Secret", Name: "gt-daemon-keys"},
			wantErr: `Secret "gt-daemon-keys"`,
		},
		{
			name:    "a static admission policy",
			object:  k8s.StaticObject{Kind: "ValidatingAdmissionPolicy", Name: "bd-gateway-service"},
			wantErr: `ValidatingAdmissionPolicy "bd-gateway-service"`,
		},
		{
			name:    "a static document that names nothing",
			object:  k8s.StaticObject{},
			wantErr: "names no kind and no name",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := driftTestSeams(t, nil)
			render := d.render
			build := render.build
			render.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				m, err := build(v)
				if err != nil {
					return m, err
				}
				m.Static = []k8s.StaticObject{tc.object}
				return m, nil
			}
			f := newClusterRollFixture(t, render, func(context.Context, string, []string, string, ...string) (string, int, error) {
				t.Error("read the cluster before refusing a static document")
				return "", 0, nil
			})

			err := runTownClusterRoll(f.deps)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one naming %s", err, tc.wantErr)
			}
			if len(f.events.calls) != 0 {
				t.Errorf("calls = %v, want no hold taken", f.events.calls)
			}
			if len(f.kubectl.calls) != 0 {
				t.Errorf("read the cluster %d time(s) before refusing", len(f.kubectl.calls))
			}
		})
	}
}

// TestTownClusterRollDryRunPrintsTheDiffAndWritesNothing: --dry-run prints the
// steps and the diff lines, takes no hold and makes no write call.
func TestTownClusterRollDryRunPrintsTheDiffAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := clusterRollFourDeployments(t)
	f.deps.dryRun = true

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("dry run: %v\nprinted:\n%s", err, f.out.String())
	}
	for _, step := range []string{"step 1/5:", "step 5/5:"} {
		if !strings.Contains(f.out.String(), step) {
			t.Errorf("the dry run did not print %q; printed:\n%s", step, f.out.String())
		}
	}
	if !strings.Contains(f.out.String(), "deployment/bd-gateway: ") {
		t.Errorf("the dry run did not print the gateway's diff line; printed:\n%s", f.out.String())
	}
	if !strings.Contains(f.out.String(), "the live Deployments differ from the rendered Deployments:") {
		t.Errorf("the dry run did not name the Deployments it compared; printed:\n%s", f.out.String())
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
	for _, call := range f.kubectl.calls {
		if len(call.args) == 0 || call.args[0] != "get" {
			t.Errorf("ran kubectl %v, want only the diff's reads", call.args)
		}
	}
}

// TestTownClusterRollDryRunSaysTheDeploymentsMatch: a dry run whose Deployments
// match prints the Deployments-only line, never a whole-namespace match, and
// takes no hold.
func TestTownClusterRollDryRunSaysTheDeploymentsMatch(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, clusterRollAnswering(t, driftAnswering(t, m, nil)))
	f.deps.dryRun = true

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("dry run: %v\nprinted:\n%s", err, f.out.String())
	}
	line := noDifferencesLine(t, f.out)
	if !strings.Contains(line, "the live Deployments match the rendered Deployments") {
		t.Errorf("the dry run's empty-diff line = %q, want it to name the Deployments", line)
	}
	for _, banned := range []string{"namespace", "manifests"} {
		if strings.Contains(line, banned) {
			t.Errorf("the dry run's empty-diff line = %q, want no %q", line, banned)
		}
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
}

// TestTownClusterRollFailingApplyReleasesTheHold: an apply kubectl refuses ends
// the roll non-zero and gives the landing hold back.
func TestTownClusterRollFailingApplyReleasesTheHold(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	answer := clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved))
	f := newClusterRollFixture(t, d.render, func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 0 && args[0] == "apply" {
			return "", 1, nil
		}
		return answer(ctx, dir, env, name, args...)
	})

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "kubectl exited 1") {
		t.Fatalf("err = %v, want a failing apply", err)
	}
	if f.store.present {
		t.Error("the landing hold is still in place after a failed apply")
	}
	if !slices.Contains(f.events.calls, "hold:remove") {
		t.Errorf("calls = %v, want the hold released", f.events.calls)
	}
}

// TestTownClusterRollWaitFailureReleasesTheHold: each way a Deployment's rollout or
// readiness check can fail ends the roll non-zero and gives the landing hold back,
// so a rollout kubectl could not confirm is never reported as ready.
func TestTownClusterRollWaitFailureReleasesTheHold(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		answer  func(call recordedKubectlCall) (string, int, error)
		wantErr string
	}{
		{
			name: "the rollout cannot start",
			answer: func(call recordedKubectlCall) (string, int, error) {
				return "", 0, errors.New("exec: kubectl not found")
			},
			wantErr: "exec: kubectl not found",
		},
		{
			name: "the rollout does not finish",
			answer: func(call recordedKubectlCall) (string, int, error) {
				return "", 1, nil
			},
			wantErr: "did not complete its rollout within",
		},
		{
			name: "the readiness cannot be read",
			answer: func(call recordedKubectlCall) (string, int, error) {
				if call.args[0] == "get" {
					return "", 0, errors.New("exec: kubectl not found")
				}
				return "", 0, nil
			},
			wantErr: "exec: kubectl not found",
		},
		{
			name: "the readiness read fails",
			answer: func(call recordedKubectlCall) (string, int, error) {
				if call.args[0] == "get" {
					return "", 1, nil
				}
				return "", 0, nil
			},
			wantErr: "reading the readiness of",
		},
		{
			name: "the Deployment is not Available",
			answer: func(call recordedKubectlCall) (string, int, error) {
				if call.args[0] == "get" {
					return "False", 0, nil
				}
				return "", 0, nil
			},
			wantErr: `is not ready: its Available condition is "False"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, town := driftFourDeploymentSeams(t)
			m := driftTestRendered(t, d, driftTestFlags(t, town))
			drift := driftAnswering(t, m, driftGatewayProbeMoved)
			f := newClusterRollFixture(t, d.render, func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				switch {
				case len(args) > 0 && args[0] == "apply":
					return "", 0, nil
				case len(args) > 1 && args[0] == "get" && args[1] == "deployment" && isRevisionRead(args):
					// The rollback lines read this before the first apply, so the
					// case below drives the wait, not the revision.
					return "7", 0, nil
				case len(args) > 1 && args[0] == "rollout":
					return tc.answer(recordedKubectlCall{name: name, args: args})
				case len(args) > 1 && args[0] == "get" && args[1] == "deployment":
					return tc.answer(recordedKubectlCall{name: name, args: args})
				}
				return drift(ctx, dir, env, name, args...)
			})

			err := runTownClusterRoll(f.deps)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
			}
			if f.store.present {
				t.Error("the landing hold is still in place after a failed wait")
			}
			if !slices.Contains(f.events.calls, "hold:remove") {
				t.Errorf("calls = %v, want the hold released", f.events.calls)
			}
		})
	}
}

// driftGatewayAndDashboardChanged moves the live bd gateway's readiness probe and
// the live dashboard's TZ value away from the render, so two Deployments differ
// and the roll prints two undo lines.
func driftGatewayAndDashboardChanged(t *testing.T, live map[string]any) {
	t.Helper()
	driftGatewayProbeMoved(t, live)
	if live["kind"] != "Deployment" || live["metadata"].(map[string]any)["name"] != k8sdaemon.DashboardName {
		return
	}
	driftEnvOf(t, driftContainer(t, live, k8sdaemon.DashboardName), "TZ")["value"] = "UTC"
}

// clusterRollTwoChangedDeployments is the four-Deployment fixture whose live
// gateway and dashboard both differ from the render, with the gateway's rollout
// finishing but its Available condition False.
func clusterRollTwoChangedDeployments(t *testing.T) *clusterRollFixture {
	t.Helper()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	revisions := map[string]string{k8sdaemon.BdGatewayName: "7", k8sdaemon.DashboardName: "4"}
	answer := clusterRollAnsweringRevisions(t, driftAnswering(t, m, driftGatewayAndDashboardChanged), func(name string) (string, int, error) {
		return revisions[name], 0, nil
	})
	return newClusterRollFixture(t, d.render, func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 2 && args[0] == "get" && args[1] == "deployment" && !isRevisionRead(args) && args[2] == k8sdaemon.BdGatewayName {
			return "False", 0, nil
		}
		return answer(ctx, dir, env, name, args...)
	})
}

// kubectlRollSequence is the cluster calls a roll made from its first revision
// read on, which is after the compare: each apply named by the object it wrote
// on stdin, and each wait and revision read by what it read.
func kubectlRollSequence(t *testing.T, k *recordingKubectl) []string {
	t.Helper()
	var sequence []string
	started := false
	for _, call := range k.calls {
		switch {
		case call.args[0] == "get" && isRevisionRead(call.args):
			started = true
			sequence = append(sequence, "revision "+call.args[2])
		case !started:
		case call.args[0] == "apply":
			var object struct {
				Kind     string
				Metadata struct{ Name string }
			}
			if err := yaml.Unmarshal([]byte(call.stdin), &object); err != nil {
				t.Fatalf("decoding the applied object: %v", err)
			}
			sequence = append(sequence, "apply "+strings.ToLower(object.Kind)+"/"+object.Metadata.Name)
		case call.args[0] == "rollout":
			sequence = append(sequence, "rollout "+call.args[2])
		case call.args[0] == "get":
			sequence = append(sequence, "ready deployment/"+call.args[2])
		default:
			t.Fatalf("unexpected kubectl call %v", call.args)
		}
	}
	return sequence
}

// TestTownClusterRollWaitsForEachDeploymentBeforeTheNextApply: the bd gateway is
// applied first of the Deployments and its rollout and Available condition are
// waited for before the daemon is applied, then the same for each Deployment in
// turn, so a gateway that does not come back is never followed by the daemon it
// fronts being replaced.
func TestTownClusterRollWaitsForEachDeploymentBeforeTheNextApply(t *testing.T) {
	t.Parallel()
	f := clusterRollFourDeployments(t)

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}

	want := []string{
		"revision bd-gateway",
		"apply persistentvolumeclaim/town-state",
		"apply persistentvolumeclaim/landing-work",
		"apply persistentvolumeclaim/dolt-backup",
		"apply persistentvolumeclaim/bd-gateway-workspace",
		"apply persistentvolumeclaim/bd-gateway-log",
		"apply serviceaccount/daemon",
		"apply service/forgejo",
		"apply service/dashboard",
		"apply service/trackerd",
		"apply service/bd-gateway",
		"apply service/bd-gateway-push",
		"apply deployment/bd-gateway",
		"rollout deployment/bd-gateway",
		"ready deployment/bd-gateway",
		"apply deployment/daemon",
		"rollout deployment/daemon",
		"ready deployment/daemon",
		"apply deployment/dashboard",
		"rollout deployment/dashboard",
		"ready deployment/dashboard",
		"apply deployment/trackerd",
		"rollout deployment/trackerd",
		"ready deployment/trackerd",
	}
	if got := kubectlRollSequence(t, f.kubectl); !slices.Equal(got, want) {
		t.Errorf("cluster calls = %v, want %v", got, want)
	}
}

// TestTownClusterRollGatewayNotReadyStopsAndPrintsTheRollbackLines: a gateway
// whose rollout finishes but that never becomes Available stops the roll with the
// daemon, the dashboard and trackerd unapplied, gives the landing hold back,
// exits non-zero and leaves the undo line of each changing Deployment, with the
// revision the cluster recorded.
func TestTownClusterRollGatewayNotReadyStopsAndPrintsTheRollbackLines(t *testing.T) {
	t.Parallel()
	f := clusterRollTwoChangedDeployments(t)

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "deployment/bd-gateway is not ready") {
		t.Fatalf("err = %v, want the gateway's missing readiness", err)
	}
	wantApplied := []string{
		"persistentvolumeclaim/town-state",
		"persistentvolumeclaim/landing-work",
		"persistentvolumeclaim/dolt-backup",
		"persistentvolumeclaim/bd-gateway-workspace",
		"persistentvolumeclaim/bd-gateway-log",
		"serviceaccount/daemon",
		"service/forgejo",
		"service/dashboard",
		"service/trackerd",
		"service/bd-gateway",
		"service/bd-gateway-push",
		"deployment/bd-gateway",
	}
	if got := appliedObjects(f.out); !slices.Equal(got, wantApplied) {
		t.Errorf("applied = %v, want the gateway and nothing after it", got)
	}
	for _, call := range f.kubectl.calls {
		if call.args[0] == "rollout" && call.args[2] != "deployment/bd-gateway" {
			t.Errorf("waited for %s after the gateway did not come back", call.args[2])
		}
		if slices.Contains(call.args, "undo") {
			t.Errorf("the roll ran %v; it prints the undo command rather than rolling back", call.args)
		}
	}
	if f.store.present {
		t.Error("the landing hold is still in place after the gateway did not come back")
	}
	if !slices.Contains(f.events.calls, "hold:remove") {
		t.Errorf("calls = %v, want the hold released", f.events.calls)
	}
	lines := driftLines(f.out)
	wantLines := []string{
		"kubectl rollout undo deployment/bd-gateway -n gt --to-revision=7",
		"kubectl rollout undo deployment/dashboard -n gt --to-revision=4",
	}
	for _, line := range wantLines {
		if !slices.Contains(lines, line) {
			t.Errorf("the roll never printed %q; printed:\n%s", line, f.out.String())
		}
	}
}

// TestTownClusterRollStopsBeforeAnyApplyWhenARevisionIsUnreadable: every way a
// changed Deployment's recorded revision can be missing stops the roll before the
// first apply, so a printed undo command always names a revision that exists, and
// the landing hold is given back.
func TestTownClusterRollStopsBeforeAnyApplyWhenARevisionIsUnreadable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		revision func(string) (string, int, error)
		wantErr  string
	}{
		{
			name:     "a changed Deployment records no revision",
			revision: func(string) (string, int, error) { return "", 0, nil },
			wantErr:  "deployment/bd-gateway records no revision",
		},
		{
			name:     "the revision read cannot start",
			revision: func(string) (string, int, error) { return "", 0, errors.New("exec: kubectl not found") },
			wantErr:  "exec: kubectl not found",
		},
		{
			name:     "the revision read exits non-zero",
			revision: func(string) (string, int, error) { return "", 1, nil },
			wantErr:  "kubectl exited 1",
		},
		{
			name:     "the revision is not a number",
			revision: func(string) (string, int, error) { return "seven", 0, nil },
			wantErr:  "not a positive number",
		},
		{
			name:     "the revision is zero",
			revision: func(string) (string, int, error) { return "0", 0, nil },
			wantErr:  "not a positive number",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, town := driftFourDeploymentSeams(t)
			m := driftTestRendered(t, d, driftTestFlags(t, town))
			f := newClusterRollFixture(t, d.render, clusterRollAnsweringRevisions(t, driftAnswering(t, m, driftGatewayAndDashboardChanged), tc.revision))

			err := runTownClusterRoll(f.deps)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
			}
			if got := appliedObjects(f.out); len(got) != 0 {
				t.Errorf("applied = %v, want nothing before a revision that could be read", got)
			}
			if f.store.present {
				t.Error("the landing hold is still in place after a revision could not be read")
			}
			if !slices.Contains(f.events.calls, "hold:remove") {
				t.Errorf("calls = %v, want the hold released", f.events.calls)
			}
		})
	}
}

// TestLiveDeploymentRevision: the undo line names the recorded revision as a
// normalised positive integer, and a value that names none is refused.
func TestLiveDeploymentRevision(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, answer, want, wantErr string
	}{
		{name: "a plain revision", answer: "7", want: "7"},
		{name: "a signed revision", answer: "+7", want: "7"},
		{name: "a zero-padded revision", answer: "07", want: "7"},
		{name: "a revision with whitespace", answer: " 7\n", want: "7"},
		{name: "a zero revision", answer: "0", wantErr: "not a positive number"},
		{name: "a negative revision", answer: "-1", wantErr: "not a positive number"},
		{name: "a non-numeric revision", answer: "x", wantErr: "not a positive number"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kubectl := clusterRollAnsweringRevisions(t, nil, func(string) (string, int, error) { return tc.answer, 0, nil })
			got, err := liveDeploymentRevision(context.Background(), kubectl, "gt", "bd-gateway")
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
			} else if tc.wantErr == "" && (err != nil || got != tc.want) {
				t.Fatalf("revision = %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}

// TestTownClusterRollRevisionReadRoutesOnTheCallShape: a reworded revision
// annotation's key is still a revision read, and the readiness read is not
// (gt-d6izyk).
func TestTownClusterRollRevisionReadRoutesOnTheCallShape(t *testing.T) {
	t.Parallel()
	reworded := []string{"get", "deployment", "bd-gateway", "-n", "gt", "-o", `jsonpath={.metadata.annotations.gt\.io/rev}`}
	if !isRevisionRead(reworded) {
		t.Errorf("a reworded revision read is not one: %q", reworded)
	}
	if readiness := []string{"get", "deployment", "bd-gateway", "-n", "gt", "-o", readyConditionJSONPath}; isRevisionRead(readiness) {
		t.Errorf("the readiness read is a revision read: %q", readiness)
	}
}

// TestTownClusterRollReportsImageAndPolecatChanges: a differing container image
// or polecat annotation is one line and counts the Deployment as changed; equal
// values add none; a bad annotation or an absent Deployment refuses before the hold.
func TestTownClusterRollReportsImageAndPolecatChanges(t *testing.T) {
	t.Parallel()
	image := "registry.example.test/gastown/daemon@sha256:" + strings.Repeat("8", 64)
	polecat := "registry.example.test/gastown/polecat@sha256:" + strings.Repeat("2", 64)
	cases := []struct {
		name   string
		mutate func(map[string]any)
		absent bool
		want   string
		err    bool
	}{
		{"a different image", func(live map[string]any) { driftContainers(live)[0].(map[string]any)["image"] = image }, false, "container image containers/", false},
		{"a different polecat annotation", func(live map[string]any) {
			driftObjectAt(live, "spec", "template", "metadata", "annotations")[k8sdaemon.PolecatImageAnnotation] = polecat
		}, false, "annotation " + k8sdaemon.PolecatImageAnnotation, false},
		{"equal images and annotation", func(map[string]any) {}, false, "", false},
		{"an annotation that is not a string", func(live map[string]any) {
			driftObjectAt(live, "spec", "template", "metadata", "annotations")[k8sdaemon.PolecatImageAnnotation] = 7
		}, false, "not a string", true},
		{"a Deployment the cluster does not hold", nil, true, "does not hold the deployment/" + k8sdaemon.Name, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, town := driftFourDeploymentSeams(t)
			m := driftTestRendered(t, d, driftTestFlags(t, town))
			answer := driftAnswering(t, m, func(_ *testing.T, live map[string]any) {
				if tc.mutate != nil && live["kind"] == "Deployment" && live["metadata"].(map[string]any)["name"] == k8sdaemon.Name {
					tc.mutate(live)
				}
			})
			f := newClusterRollFixture(t, d.render, clusterRollAnswering(t, func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if tc.absent && len(args) > 1 && args[0] == "get" && args[1] == "deployment/"+k8sdaemon.Name {
					return "", 0, nil
				}
				return answer(ctx, dir, env, name, args...)
			}))
			err := runTownClusterRoll(f.deps)
			if tc.err {
				if err == nil || !strings.Contains(err.Error(), tc.want) || len(f.events.calls) != 0 {
					t.Fatalf("err = %v, calls = %v, want %q before any hold", err, f.events.calls, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
			}
			line := strings.Contains(f.out.String(), "deployment/"+k8sdaemon.Name+": "+tc.want)
			undo := strings.Contains(f.out.String(), "kubectl rollout undo deployment/"+k8sdaemon.Name)
			if line != (tc.want != "") || undo != (tc.want != "") {
				t.Errorf("diff line = %t, undo = %t, want %t; printed:\n%s", line, undo, tc.want != "", f.out.String())
			}
		})
	}
}

// TestTownClusterRollUnreadableCompareTakesNoHold: a diff the cluster cannot
// answer stops the roll before the hold is taken, since an unread cluster is not
// one in step.
func TestTownClusterRollUnreadableCompareTakesNoHold(t *testing.T) {
	t.Parallel()
	d, _, _ := driftFourDeploymentSeams(t)
	f := newClusterRollFixture(t, d.render, func(context.Context, string, []string, string, ...string) (string, int, error) {
		return "", 1, errors.New("kubectl could not reach the cluster")
	})

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "kubectl could not reach the cluster") {
		t.Fatalf("err = %v, want the unreadable compare", err)
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
}

// TestTownClusterRollRefusesWithoutAWiredApplier: a roll with no applier, or one
// missing a seam, refuses before it takes the hold, dry run included.
func TestTownClusterRollRefusesWithoutAWiredApplier(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		applier *clusterRollApplier
		dryRun  bool
		wantErr string
	}{
		{name: "no applier", wantErr: "no applier"},
		{name: "no applier, dry run", dryRun: true, wantErr: "no applier"},
		{name: "no cluster client", applier: &clusterRollApplier{rolloutWait: time.Minute}, wantErr: "no cluster client"},
		{name: "no render seams", applier: &clusterRollApplier{kubectl: func(context.Context, string, []string, string, ...string) (string, int, error) {
			return "", 0, nil
		}, rolloutWait: time.Minute}, wantErr: "no render seams"},
		{name: "no inputs", applier: &clusterRollApplier{
			kubectl: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 0, nil
			},
			render: clusterRenderDeps{
				findTown: func() (string, error) { return "/town", nil },
				build:    k8sdaemon.Build,
				encode:   k8sdaemon.YAML,
			},
			rolloutWait: time.Minute,
		}, wantErr: "no render input seams"},
		{name: "no rollout wait", applier: &clusterRollApplier{
			kubectl: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 0, nil
			},
			render: clusterRenderDepsAt(t, t.TempDir(), io.Discard),
		}, wantErr: "the rollout wait must be longer than zero"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := clusterRollDeps{apply: tc.applier, dryRun: tc.dryRun, out: io.Discard}
			err := runTownClusterRoll(d)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
			}
		})
	}
}

// TestTownClusterRollWithoutRecordedFlagsRefuses: a town where no live render
// recorded its flags has no render to apply, so the roll names the file to
// produce rather than applying nothing.
func TestTownClusterRollWithoutRecordedFlagsRefuses(t *testing.T) {
	t.Parallel()
	f := newClusterRollFixture(t, clusterRenderDepsAt(t, t.TempDir(), io.Discard), func(context.Context, string, []string, string, ...string) (string, int, error) {
		t.Error("read the cluster before refusing a town with no recorded flags")
		return "", 0, nil
	})

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "no live render has recorded its flags") {
		t.Fatalf("err = %v, want a refusal naming the recorded flags", err)
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
}

// clusterRollFlagsCmd is the cluster roll command with every flag defined except
// missing, so a flag the roll cannot read is reachable without a bad command.
func clusterRollFlagsCmd(missing string) *cobra.Command {
	cmd := &cobra.Command{}
	if missing != "landing-wait" {
		cmd.Flags().Duration("landing-wait", 10*time.Minute, "")
	}
	if missing != "runs-wait" {
		cmd.Flags().Duration("runs-wait", 20*time.Minute, "")
	}
	if missing != "rollout-wait" {
		cmd.Flags().Duration("rollout-wait", 10*time.Minute, "")
	}
	if missing != "dry-run" {
		cmd.Flags().Bool("dry-run", false, "")
	}
	return cmd
}

// TestTownClusterRollRefusesAFlagItCannotRead: a flag the command does not carry
// stops the roll before the town is looked up.
func TestTownClusterRollRefusesAFlagItCannotRead(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"landing-wait", "runs-wait", "rollout-wait", "dry-run"} {
		findTown := func() (string, error) {
			t.Errorf("the town was looked up although --%s could not be read", name)
			return "", nil
		}

		err := runTownClusterRollIn(clusterRollFlagsCmd(name), findTown, adminCheckGetenv(nil), nil)

		if err == nil || !strings.Contains(err.Error(), "reading --"+name) {
			t.Errorf("--%s missing: err = %v, want it to name reading --%s", name, err, name)
		}
	}
}

// TestTownClusterRollRefusesWhenTheTownIsNotFound: a dry run names the lookup it
// could not make rather than running outside a town. A real roll refuses before
// the lookup, so this row sets --dry-run.
func TestTownClusterRollRefusesWhenTheTownIsNotFound(t *testing.T) {
	t.Parallel()
	out := &bytes.Buffer{}
	cmd := clusterRollFlagsCmd("")
	cmd.SetOut(out)
	if err := cmd.Flags().Set("dry-run", "true"); err != nil {
		t.Fatalf("setting --dry-run: %v", err)
	}
	findTown := func() (string, error) { return "", errors.New("no town above the working directory") }

	err := runTownClusterRollIn(cmd, findTown, adminCheckGetenv(nil), nil)

	if err == nil || !strings.Contains(err.Error(), "finding the town root") {
		t.Fatalf("err = %v, want it to name finding the town root", err)
	}
	if out.Len() != 0 {
		t.Errorf("the roll printed %q before refusing", out.String())
	}
}

// TestTownClusterRollRefusesARealRoll: a real roll refuses inside the daemon pod
// and outside it, before it looks the town up or takes the hold, and names the
// plan and deployer apply path.
func TestTownClusterRollRefusesARealRoll(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{name: "inside a pod", env: map[string]string{podEnv: "10.20.30.40"}},
		{name: "outside a pod", env: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := &bytes.Buffer{}
			cmd := clusterRollFlagsCmd("")
			cmd.SetOut(out)
			findTown := func() (string, error) {
				t.Error("the town was looked up although a real roll refuses")
				return "", nil
			}
			err := runTownClusterRollIn(cmd, findTown, adminCheckGetenv(tc.env), nil)
			if err == nil || out.Len() != 0 {
				t.Fatalf("a real roll: error = %v, output = %q, want a refusal that prints nothing", err, out.String())
			}
			for _, want := range []string{"no credential for the control cluster", "gt town cluster plan", "gt town deployer request --kind apply", "operator's approval", "docs/guides/cluster-deploy.md"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to hold %q", err, want)
				}
			}
		})
	}
}

// TestTownClusterRollDryRunSaysIfThePodIsReachable: a passing pod check prints the
// reachable line; a failing one prints the steps and diff, then refuses at the
// hold; a failed check survives a render that fails too.
func TestTownClusterRollDryRunSaysIfThePodIsReachable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		reach      error
		renderFail bool
	}{
		{name: "reachable"},
		{name: "not reachable", reach: errors.New("kubectl exited 1")},
		{name: "not reachable, render fails", reach: errors.New("kubectl exited 1"), renderFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRollFourDeployments(t)
			f.deps.dryRun = true
			f.deps.podReach = func(context.Context) error { return tc.reach }
			if tc.renderFail {
				f.deps.apply.render.findTown = func() (string, error) { return "", errors.New("no town") }
			}
			err := runTownClusterRoll(f.deps)
			printed := f.out.String()
			said := strings.Contains(printed, "is reachable for the landing hold\n")
			if said != (tc.reach == nil) {
				t.Errorf("reach line = %t, want %t; printed:\n%s", said, tc.reach == nil, printed)
			}
			if tc.renderFail {
				if err == nil || !strings.Contains(err.Error(), "recorded render flags cannot be read") || !strings.Contains(err.Error(), "could not take the landing hold") {
					t.Fatalf("err = %v, want both the render failure and the hold refusal", err)
				}
				return
			}
			refused := err != nil && strings.Contains(err.Error(), "could not take the landing hold")
			if refused != (tc.reach != nil) || !strings.Contains(printed, "deployment/bd-gateway: ") || len(f.events.calls) != 0 {
				t.Errorf("check %v: refused = %t, err = %v; want the refusal by the check, the diff printed, no hold; printed:\n%s", tc.reach, refused, err, printed)
			}
		})
	}
}

// TestTownClusterRollDryRunInAPodRunsNothingInThePod: a dry run outside a pod runs
// one command in the daemon pod, and inside one runs none. Both stop at the
// missing render, after the check.
func TestTownClusterRollDryRunInAPodRunsNothingInThePod(t *testing.T) {
	t.Parallel()
	for _, pod := range []string{"", "10.20.30.40"} {
		var argvs [][]string
		fakeExec := func(_ context.Context, argv []string, _ []byte) ([]byte, int, error) {
			argvs = append(argvs, argv)
			return nil, 0, nil
		}
		out := &bytes.Buffer{}
		cmd := clusterRollFlagsCmd("")
		cmd.SetOut(out)
		if err := cmd.Flags().Set("dry-run", "true"); err != nil {
			t.Fatalf("setting --dry-run: %v", err)
		}
		findTown := func() (string, error) { return t.TempDir(), nil }
		err := runTownClusterRollIn(cmd, findTown, adminCheckGetenv(map[string]string{podEnv: pod}), fakeExec)
		if err == nil || !strings.Contains(err.Error(), "no live render has recorded its flags") {
			t.Fatalf("pod %q: error = %v, want the dry run to stop at the missing render", pod, err)
		}
		if wantRuns := map[bool]int{true: 0, false: 1}[pod != ""]; len(argvs) != wantRuns {
			t.Errorf("pod %q: ran %d commands in the daemon pod, want %d", pod, len(argvs), wantRuns)
		}
		if pod != "" && strings.Contains(out.String(), "is reachable for the landing hold") {
			t.Errorf("pod %q: printed the reach line, want none; printed:\n%s", pod, out.String())
		}
	}
}

// TestClusterRollDepsForWiresThePodReach: the pod check runs true in the daemon
// pod through the exec clusterRollDepsFor is given.
func TestClusterRollDepsForWiresThePodReach(t *testing.T) {
	t.Parallel()
	var argv []string
	fakeExec := func(_ context.Context, got []string, _ []byte) ([]byte, int, error) {
		argv = got
		return nil, 0, nil
	}
	d := clusterRollDepsFor("/town", fakeExec, fixedRunsSeam(), io.Discard, time.Minute, time.Minute, time.Minute, true)
	if err := d.podReach(t.Context()); err != nil {
		t.Fatalf("podReach: %v", err)
	}
	want := []string{"kubectl", "exec", "-i", podRunDeployment, "-c", podRunContainer, "-n", podRunNamespace, "--", "true"}
	if !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

// TestTownClusterRollDryRunInAPodPrintsTheRefusalLine: a dry run keeps running
// in a pod and prints the one-line note; without the pod variable it prints
// nothing. The town lookup's own error ends both runs.
func TestTownClusterRollDryRunInAPodPrintsTheRefusalLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pod string
		wantLine  bool
	}{
		{name: "in a pod", pod: "10.20.30.40", wantLine: true},
		{name: "outside a pod", wantLine: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := &bytes.Buffer{}
			cmd := clusterRollFlagsCmd("")
			cmd.SetOut(out)
			if err := cmd.Flags().Set("dry-run", "true"); err != nil {
				t.Fatalf("setting --dry-run: %v", err)
			}
			findTown := func() (string, error) { return "", errors.New("no town above the working directory") }
			err := runTownClusterRollIn(cmd, findTown, adminCheckGetenv(map[string]string{podEnv: tc.pod}), nil)

			if err == nil || !strings.Contains(err.Error(), "finding the town root") {
				t.Fatalf("error = %v, want the town lookup to have run and failed", err)
			}
			if got := strings.Contains(out.String(), "a real roll refuses here"); got != tc.wantLine {
				t.Errorf("refusal line printed = %v, want %v; output:\n%s", got, tc.wantLine, out.String())
			}
			if !tc.wantLine {
				return
			}
			for _, want := range []string{"gt town cluster plan", "gt town deployer request --kind apply"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("refusal line = %q, want it to hold %q", out.String(), want)
				}
			}
			if strings.Contains(out.String(), "on the Mac") {
				t.Errorf("refusal line = %q, want no route to the Mac", out.String())
			}
		})
	}
}

// TestTownClusterRollRefusesWithoutItsTwoSeams: a roll with nowhere to print and
// a real roll with no signal source each refuse before the hold.
func TestTownClusterRollRefusesWithoutItsTwoSeams(t *testing.T) {
	t.Parallel()
	t.Run("nowhere to print", func(t *testing.T) {
		t.Parallel()
		err := runTownClusterRoll(clusterRollDeps{})
		if err == nil || !strings.Contains(err.Error(), "nowhere to print") {
			t.Fatalf("err = %v, want a refusal with nowhere to print", err)
		}
	})
	t.Run("no signal source", func(t *testing.T) {
		t.Parallel()
		f := clusterRollFourDeployments(t)
		f.deps.signals = nil

		err := runTownClusterRoll(f.deps)
		if err == nil || !strings.Contains(err.Error(), "no signal source") {
			t.Fatalf("err = %v, want a refusal naming the signal source", err)
		}
		if len(f.events.calls) != 0 {
			t.Errorf("calls = %v, want no hold taken", f.events.calls)
		}
	})
}

// TestTownClusterRollRefusesAnUnreadableRender: each input the render needs, and
// its build, refuses the roll before the hold and before any cluster read.
func TestTownClusterRollRefusesAnUnreadableRender(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		render  func(t *testing.T) clusterRenderDeps
		wantErr string
	}{
		{
			name: "not in a town",
			render: func(t *testing.T) clusterRenderDeps {
				render := clusterRenderDepsAt(t, t.TempDir(), io.Discard)
				render.findTown = func() (string, error) { return "", errors.New("no town above the working directory") }
				return render
			},
			wantErr: "not in a Gas Town workspace",
		},
		{
			name: "the recorded flags are refused",
			render: func(t *testing.T) clusterRenderDeps {
				town := t.TempDir()
				path := renderFlagsPathIn(town)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("making the flags directory: %v", err)
				}
				if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
					t.Fatalf("writing the broken flags file: %v", err)
				}
				return clusterRenderDepsAt(t, town, io.Discard)
			},
			wantErr: "are refused",
		},
		{
			name: "no image pair",
			render: func(t *testing.T) clusterRenderDeps {
				d, _, town := driftTestSeams(t, nil)
				dir := driftTestFlags(t, town).dir
				if err := os.Remove(imagevalues.PathIn(dir)); err != nil {
					t.Fatalf("removing the values file: %v", err)
				}
				return d.render
			},
			wantErr: "holds no image pair",
		},
		{
			name: "no secrets manifest",
			render: func(t *testing.T) clusterRenderDeps {
				d, _, town := driftTestSeams(t, nil)
				dir := driftTestFlags(t, town).dir
				if err := os.Remove(filepath.Join(dir, secretsManifestRelPath)); err != nil {
					t.Fatalf("removing the secrets manifest: %v", err)
				}
				return d.render
			},
			wantErr: "reading the secrets manifest",
		},
		{
			name: "the build refuses",
			render: func(t *testing.T) clusterRenderDeps {
				d, _, _ := driftTestSeams(t, nil)
				render := d.render
				render.build = func(k8sdaemon.Values) (k8sdaemon.Manifests, error) {
					return k8sdaemon.Manifests{}, errors.New("the values cannot be rendered")
				}
				return render
			},
			wantErr: "cannot render the daemon namespace's manifests",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newClusterRollFixture(t, tc.render(t), func(context.Context, string, []string, string, ...string) (string, int, error) {
				t.Error("read the cluster before refusing an unreadable render")
				return "", 0, nil
			})

			err := runTownClusterRoll(f.deps)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
			}
			if len(f.events.calls) != 0 {
				t.Errorf("calls = %v, want no hold taken", f.events.calls)
			}
		})
	}
}

// TestTownClusterRollRendersOnce: one real roll builds the render once and looks
// the town up once, so the diff, the apply and the ready wait cannot read
// different renders.
func TestTownClusterRollRendersOnce(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	render := d.render
	build := render.build
	builds := 0
	render.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
		builds++
		return build(v)
	}
	findTown := render.findTown
	lookups := 0
	render.findTown = func() (string, error) {
		lookups++
		return findTown()
	}
	f := newClusterRollFixture(t, render, clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved)))

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}
	if builds != 1 {
		t.Errorf("the render was built %d times, want once", builds)
	}
	if lookups != 1 {
		t.Errorf("the town was looked up %d times, want once", lookups)
	}
}

// TestTownClusterRollApplyRefusesAnObjectItCannotEncode: a manifest the encoder
// cannot write stops the apply, and the hold is released.
func TestTownClusterRollApplyRefusesAnObjectItCannotEncode(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	render := d.render
	encode := render.encode
	render.encode = func(w io.Writer, object any) error {
		if _, ok := object.(k8sdaemon.Deployment); ok {
			return encode(w, object)
		}
		return errors.New("the object cannot be encoded")
	}
	f := newClusterRollFixture(t, render, clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved)))

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "building the persistentvolumeclaim town-state") {
		t.Fatalf("err = %v, want the unencodable claim", err)
	}
	if f.store.present {
		t.Error("the landing hold is still in place after an apply that could not encode")
	}
}

// TestTownClusterRollApplyStartFailureReleasesTheHold: an apply kubectl cannot
// start ends the roll and gives the hold back, as a refused apply does.
func TestTownClusterRollApplyStartFailureReleasesTheHold(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	answer := clusterRollAnswering(t, driftAnswering(t, m, driftGatewayProbeMoved))
	f := newClusterRollFixture(t, d.render, func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 0 && args[0] == "apply" {
			return "", 0, errors.New("exec: kubectl not found")
		}
		return answer(ctx, dir, env, name, args...)
	})

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "applying the persistentvolumeclaim town-state") {
		t.Fatalf("err = %v, want the apply kubectl could not start", err)
	}
	if f.store.present {
		t.Error("the landing hold is still in place after an apply kubectl could not start")
	}
}

// TestTownClusterRollRealRollNeedsTheHoldAndWaits: the production build wires
// neither the hold store nor the two wait reads, so a real roll refuses before
// it reads the cluster, and --dry-run is the path that runs.
func TestTownClusterRollRealRollNeedsTheHoldAndWaits(t *testing.T) {
	t.Parallel()
	d := clusterRollDeps{
		apply: &clusterRollApplier{
			kubectl: func(context.Context, string, []string, string, ...string) (string, int, error) {
				t.Error("read the cluster before refusing an unwired hold")
				return "", 0, nil
			},
			render:      clusterRenderDepsAt(t, t.TempDir(), io.Discard),
			rolloutWait: time.Minute,
		},
		signals: liveRollSignals,
		out:     io.Discard,
	}
	err := runTownClusterRoll(d)
	if err == nil || !strings.Contains(err.Error(), "landing hold store") {
		t.Fatalf("err = %v, want a refusal naming the hold store", err)
	}
}

// TestClusterRollCheckSeamsSetUpErrorRefuses: a set-up error refuses with every seam wired.
func TestClusterRollCheckSeamsSetUpErrorRefuses(t *testing.T) {
	t.Parallel()
	setUp := errors.New("the run list's repo set is empty")
	f := clusterRollFourDeployments(t)
	f.deps.err = setUp

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.HasPrefix(err.Error(), "the roll cannot be set up") || !strings.Contains(err.Error(), setUp.Error()) {
		t.Fatalf("err = %v, want \"the roll cannot be set up\" naming %q", err, setUp)
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
}

// TestClusterRollCheckSeamsSetUpErrorBeforeMissingSeams: the set-up error wins over missing seams.
func TestClusterRollCheckSeamsSetUpErrorBeforeMissingSeams(t *testing.T) {
	t.Parallel()
	setUp := errors.New("the hold path's token file is unreadable")
	f := clusterRollFourDeployments(t)
	f.deps.err, f.deps.store, f.deps.landing, f.deps.runs = setUp, nil, nil, nil

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.HasPrefix(err.Error(), "the roll cannot be set up") || !strings.Contains(err.Error(), setUp.Error()) {
		t.Fatalf("err = %v, want the set-up error %q ahead of the missing seams", err, setUp)
	}
}

// TestClusterRollCheckSeamsMissingStoreUnchanged: a nil hold store keeps its existing refusal.
func TestClusterRollCheckSeamsMissingStoreUnchanged(t *testing.T) {
	t.Parallel()
	f := clusterRollFourDeployments(t)
	f.deps.store = nil

	err := runTownClusterRoll(f.deps)
	if err == nil || !strings.Contains(err.Error(), "a real roll needs the landing hold store") {
		t.Fatalf("err = %v, want the refusal naming the landing hold store", err)
	}
	if len(f.events.calls) != 0 {
		t.Errorf("calls = %v, want no hold taken", f.events.calls)
	}
}

// TestClusterRollDepsUseTheTownTheCommandFound: the production deps hand the
// render the root the command looked up, so the roll does not search for the
// town a second time.
func TestClusterRollDepsUseTheTownTheCommandFound(t *testing.T) {
	t.Parallel()
	d := clusterRollDepsFor("/town", nil, fixedRunsSeam(), io.Discard, time.Minute, time.Minute, time.Minute, false)

	got, err := d.apply.render.findTown()
	if err != nil || got != "/town" {
		t.Errorf("the render's town = %q, %v, want the /town the command found", got, err)
	}
}

// TestClusterRollDepsForWiresThePodHoldStore: the store is built over the exec
// given, so a Create reaches that exec with the hold path under the town root.
func TestClusterRollDepsForWiresThePodHoldStore(t *testing.T) {
	t.Parallel()
	var argv []string
	fakePodExec := func(_ context.Context, got []string, _ []byte) ([]byte, int, error) {
		argv = got
		return []byte("created\n"), 0, nil
	}
	d := clusterRollDepsFor("/town", fakePodExec, fixedRunsSeam(), io.Discard, time.Minute, time.Minute, time.Minute, false)
	if d.err != nil || d.store == nil {
		t.Fatalf("deps error = %v, store nil = %t; want a store and no error", d.err, d.store == nil)
	}
	if err := d.store.Create(t.Context(), "owner furiosa\n"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !slices.Contains(argv, filepath.Join("/town", runnerroll.LandingHoldName)) {
		t.Errorf("argv %q does not name the hold path under the town root", argv)
	}
}

// TestClusterRollDepsForReadsWired: with a seam that builds, every read is wired.
func TestClusterRollDepsForReadsWired(t *testing.T) {
	t.Parallel()
	fake := &fakePodExec{stdout: landingReport(t, "", 2, true)}
	lister := &rollLister{}
	seam := runnerRollRunsSeam{
		client: func() (runnerroll.ForgejoRunLister, error) { return lister, nil },
		repos:  func(string) ([]string, error) { return []string{"acme/widgets"}, nil },
	}
	d := clusterRollDepsFor("/town", fake.exec, seam, io.Discard, time.Minute, time.Minute, time.Minute, false)
	if d.err != nil || d.store == nil || d.landing == nil || d.runs == nil {
		t.Fatalf("deps error = %v, store nil = %t, runs nil = %t; want every seam wired and no error", d.err, d.store == nil, d.runs == nil)
	}
	if err := d.checkSeams(); err != nil {
		t.Fatalf("checkSeams = %v, want nil with every seam wired", err)
	}
	if _, passes, known, err := d.landing(t.Context()); err != nil || passes != 2 || !known {
		t.Errorf("landing read = (%d, %t, %v), want (2, true, nil)", passes, known, err)
	}
	if _, err := d.runs(t.Context()); err != nil || len(lister.requests) == 0 || !strings.HasPrefix(lister.requests[0], "acme/widgets ") {
		t.Errorf("run list read asked %q, %v, want the rig repo acme/widgets", lister.requests, err)
	}
}

// assertClusterRollRefusesReads checks that the deps error, checkSeams, the run
// list read and the roll each name want, and that nothing runs in the pod or
// reads the cluster.
func assertClusterRollRefusesReads(t *testing.T, seam runnerRollRunsSeam, want string) {
	t.Helper()
	noPod := func(context.Context, []string, []byte) ([]byte, int, error) {
		t.Error("ran a pod command: the roll took the hold before refusing")
		return nil, 0, nil
	}
	d := clusterRollDepsFor("/town", noPod, seam, io.Discard, time.Minute, time.Minute, time.Minute, false)
	d.apply.kubectl = func(context.Context, string, []string, string, ...string) (string, int, error) {
		t.Error("read the cluster before refusing a set-up error")
		return "", 0, nil
	}
	_, readErr := d.runs(t.Context())
	refusals := map[string]error{
		"the deps error":    d.err,
		"checkSeams":        d.checkSeams(),
		"the run list read": readErr,
		"the roll":          runTownClusterRoll(d),
	}
	for what, err := range refusals {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %v, want it to name %q", what, err, want)
		}
	}
}

// TestClusterRollDepsForReadsRepoListFails: a rig repo list that cannot be read.
func TestClusterRollDepsForReadsRepoListFails(t *testing.T) {
	t.Parallel()
	assertClusterRollRefusesReads(t, runnerRollRunsSeam{
		client: func() (runnerroll.ForgejoRunLister, error) { return &rollLister{}, nil },
		repos:  func(string) ([]string, error) { return nil, errors.New("registry unreadable") },
	}, "registry unreadable")
}

// TestClusterRollDepsForReadsNoRepos: a town that names no rig repos.
func TestClusterRollDepsForReadsNoRepos(t *testing.T) {
	t.Parallel()
	assertClusterRollRefusesReads(t, runnerRollRunsSeam{
		client: func() (runnerroll.ForgejoRunLister, error) { return &rollLister{}, nil },
		repos:  func(string) ([]string, error) { return nil, nil },
	}, "names no Forgejo rig repos")
}

// TestClusterRollDepsForReadsClientFails: a viewer client that cannot be built.
func TestClusterRollDepsForReadsClientFails(t *testing.T) {
	t.Parallel()
	assertClusterRollRefusesReads(t, runnerRollRunsSeam{
		client: func() (runnerroll.ForgejoRunLister, error) { return nil, errors.New("no viewer token file") },
		repos:  func(string) ([]string, error) { return []string{"acme/widgets"}, nil },
	}, "no viewer token file")
}

// TestClusterRollDepsForEmptyTownRootRefuses: a town root with no hold store is the
// deps error, and a real roll refuses on it before it reads the cluster.
func TestClusterRollDepsForEmptyTownRootRefuses(t *testing.T) {
	t.Parallel()
	d := clusterRollDepsFor("", nil, fixedRunsSeam(), io.Discard, time.Minute, time.Minute, time.Minute, false)
	d.apply.kubectl = func(context.Context, string, []string, string, ...string) (string, int, error) {
		t.Error("read the cluster before refusing a set-up error")
		return "", 0, nil
	}

	err := runTownClusterRoll(d)
	if err == nil || !strings.HasPrefix(err.Error(), "the roll cannot be set up") || !strings.Contains(err.Error(), "no town root for the landing hold") {
		t.Fatalf("err = %v, want \"the roll cannot be set up\" naming the empty town root", err)
	}
}

// TestClusterRollHelpTakesTheHoldAndTheWaits pins the help sentence a real roll
// shows now the hold and waits are wired (gt-llht88): it takes the hold and
// waits, and --dry-run takes nothing.
func TestClusterRollHelpTakesTheHoldAndTheWaits(t *testing.T) {
	t.Parallel()
	// The sentence is the paragraph before the examples, which ends the help.
	paragraphs := strings.Split(townClusterRollCmd.Long, "\n\n")
	sentence := paragraphs[len(paragraphs)-2]
	if !strings.HasPrefix(sentence, "A real roll") {
		t.Fatalf("the help paragraph before the examples = %q, want the sentence on what a real roll does", sentence)
	}
	cases := []struct {
		text    string
		contain bool
	}{
		{"wires neither", false},
		{"--dry-run takes no hold", true},
		{"the landing hold", true},
		{"runs true in the daemon pod and says", true},
	}
	for _, tc := range cases {
		if got := strings.Contains(sentence, tc.text); got != tc.contain {
			t.Errorf("the sentence contains %q = %t, want %t", tc.text, got, tc.contain)
		}
	}
}

// TestTownClusterRollRefusesStaleImageValues: a real roll compares the image
// values file the render reads with the daemon pod's copy before the hold; a
// difference or a failed read refuses naming the file, equal files go on. The
// fixture records no polecat image, so these rows prove the refusal applies
// without one: the render takes the daemon and bd images from that file too.
func TestTownClusterRollRefusesStaleImageValues(t *testing.T) {
	t.Parallel()
	equal := func(_ context.Context, path string) ([]byte, error) { return os.ReadFile(path) }
	tests := []struct {
		name     string
		pod      func(context.Context, string) ([]byte, error)
		local    func(string) ([]byte, error)
		wantErr  []string
		wantHold bool
	}{
		{
			name:    "a differing file",
			pod:     func(context.Context, string) ([]byte, error) { return []byte("daemon: older\n"), nil },
			wantErr: []string{"differs", "copy the pod's file over the local one"},
		},
		{
			name:    "a failed pod read",
			pod:     func(context.Context, string) ([]byte, error) { return nil, errors.New("kubectl exited 1") },
			wantErr: []string{"in the daemon pod", "kubectl exited 1"},
		},
		{
			name: "a failed local read",
			pod:  equal,
			local: func(path string) ([]byte, error) {
				if strings.HasSuffix(path, imagevalues.DefaultRelPath) {
					return nil, errors.New("permission denied")
				}
				return os.ReadFile(path)
			},
			wantErr: []string{"permission denied"},
		},
		{name: "equal files", pod: equal, wantHold: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRollFourDeployments(t)
			// The expected path comes from the fixture's town and the recorded
			// directory, never from a value the code under test sets.
			town, err := f.deps.apply.render.findTown()
			if err != nil {
				t.Fatalf("the fixture's town: %v", err)
			}
			wantPath := imagevalues.PathIn(driftTestFlags(t, town).dir)
			f.deps.podReadFile = tc.pod
			if tc.local != nil {
				f.deps.apply.render.readFile = tc.local
			}
			err = runTownClusterRoll(f.deps)
			if tc.wantHold {
				if err != nil || !slices.Contains(f.events.calls, "hold:create") {
					t.Fatalf("roll = %v, calls = %v, want the hold taken", err, f.events.calls)
				}
				return
			}
			if err == nil || len(f.events.calls) != 0 {
				t.Fatalf("err = %v, calls = %v, want a refusal before the hold", err, f.events.calls)
			}
			for _, want := range append([]string{wantPath}, tc.wantErr...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

// TestTownClusterRollComparesRecordedFlags: a real roll compares the recorded
// render flags with the daemon pod's copy before the hold. A difference prints
// one line naming the file and the roll goes on; a failed read on either side
// refuses naming the file.
func TestTownClusterRollComparesRecordedFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fail   string // "pod" or "local" makes that read fail; empty compares
		want   string
		refuse bool
	}{
		{name: "differing flags"},
		{name: "a failed pod read", fail: "pod", want: "in the daemon pod", refuse: true},
		{name: "a failed local read", fail: "local", want: "permission denied", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := func(path string) bool { return strings.HasSuffix(path, renderFlagsRelPath) }
			f := clusterRollFourDeployments(t)
			f.deps.apply.notes = f.out
			f.deps.podReadFile = func(_ context.Context, path string) ([]byte, error) {
				if !record(path) {
					return os.ReadFile(path)
				}
				switch tc.fail {
				case "pod":
					return nil, errors.New("kubectl exited 1")
				case "local":
					return os.ReadFile(path)
				}
				return []byte("other flags\n"), nil
			}
			f.deps.apply.render.readFile = func(path string) ([]byte, error) {
				if record(path) && tc.fail == "local" {
					return nil, errors.New("permission denied")
				}
				return os.ReadFile(path)
			}
			err := runTownClusterRoll(f.deps)
			if tc.refuse {
				if err == nil || len(f.events.calls) != 0 || !strings.Contains(err.Error(), renderFlagsRelPath) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, calls = %v, want a refusal naming the recorded flags before the hold", err, f.events.calls)
				}
				return
			}
			if line := renderFlagsRelPath + " differ from the daemon pod's copy"; err != nil || !slices.Contains(f.events.calls, "hold:create") || strings.Count(f.out.String(), line) != 1 {
				t.Fatalf("err = %v, calls = %v, out = %q, want one line naming the recorded flags and the hold taken", err, f.events.calls, f.out.String())
			}
		})
	}
}

// TestClusterRollDepsForWiresTheImageValuesRead: the reader clusterRollDepsFor
// builds runs cat in the daemon pod through the exec it is given.
func TestClusterRollDepsForWiresTheImageValuesRead(t *testing.T) {
	t.Parallel()
	var argv []string
	fakeExec := func(_ context.Context, got []string, _ []byte) ([]byte, int, error) {
		argv = got
		return []byte("daemon: x\n"), 0, nil
	}
	d := clusterRollDepsFor("/town", fakeExec, fixedRunsSeam(), io.Discard, time.Minute, time.Minute, time.Minute, false)
	path := filepath.Join("/town", "gastown", imagevalues.DefaultRelPath)
	got, err := d.podReadFile(t.Context(), path)
	if err != nil || string(got) != "daemon: x\n" {
		t.Fatalf("podReadFile = %q, %v, want the exec's stdout", got, err)
	}
	want := []string{"kubectl", "exec", "-i", podRunDeployment, "-c", podRunContainer, "-n", podRunNamespace, "--", "cat", "--", path}
	if !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}
