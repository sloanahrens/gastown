package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	k8s "github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/runnerroll"
	"github.com/steveyegge/gastown/internal/update"
)

// clusterRollFixture is a cluster roll's dry run with its seams faked: a
// recording cluster client and a render over a temporary town. A test changes the
// field it exercises.
type clusterRollFixture struct {
	kubectl *recordingKubectl
	out     *bytes.Buffer
	deps    clusterRollDeps
}

// newClusterRollFixture builds the fixture over render, answering every cluster
// call through answer.
func newClusterRollFixture(t *testing.T, render clusterRenderDeps, answer update.RunFunc) *clusterRollFixture {
	t.Helper()
	f := &clusterRollFixture{
		kubectl: &recordingKubectl{answer: func(call recordedKubectlCall) (string, int, error) {
			return answer(context.Background(), "", nil, call.name, call.args...)
		}},
		out: &bytes.Buffer{},
	}
	f.deps = clusterRollDeps{
		apply: &clusterRollApplier{
			render:  render,
			kubectl: f.kubectl.run,
		},
		out: f.out,
	}
	return f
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
	return newClusterRollFixture(t, d.render, driftAnswering(t, m, driftGatewayProbeMoved))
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

// TestTownClusterRollIgnoresAServiceOnlyDifference: the compare covers only the
// Deployments, so a live Service that differs from the render is not seen. The
// roll reports the Deployments matching and applies nothing, which pins the stated
// limit.
func TestTownClusterRollIgnoresAServiceOnlyDifference(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, driftAnswering(t, m, driftServiceChanged))

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
	}
	if line := noDifferencesLine(t, f.out); !strings.Contains(line, "the live Deployments match the rendered Deployments") {
		t.Errorf("the empty-diff line = %q, want it to name the Deployments", line)
	}
	if got := appliedObjects(f.out); len(got) != 0 {
		t.Errorf("applied = %v, want nothing", got)
	}
}

// TestTownClusterRollRefusesStaticDocuments: a static document in the render is
// refused by kind and name before any cluster read.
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
			if len(f.kubectl.calls) != 0 {
				t.Errorf("read the cluster %d time(s) before refusing", len(f.kubectl.calls))
			}
		})
	}
}

// TestTownClusterRollDryRunPrintsTheDiffAndWritesNothing: the dry run prints the
// steps and the diff lines and makes no write call.
func TestTownClusterRollDryRunPrintsTheDiffAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := clusterRollFourDeployments(t)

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
	for _, call := range f.kubectl.calls {
		if len(call.args) == 0 || call.args[0] != "get" {
			t.Errorf("ran kubectl %v, want only the diff's reads", call.args)
		}
	}
}

// TestTownClusterRollDryRunPrintsItsStepsVerbatim pins the dry run's whole text
// for a cluster whose Deployments match: the steps' wording and bounds, byte for
// byte, so a change to either shows here.
func TestTownClusterRollDryRunPrintsItsStepsVerbatim(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, driftAnswering(t, m, nil))

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("dry run: %v\nprinted:\n%s", err, f.out.String())
	}
	want := "dry run: no hold is taken and nothing is applied; the daemon namespace is compared with the live cluster\n" +
		"step 1/5: take the landing hold (owner cluster-roll, reason \"runner roll\")\n" +
		"step 2/5: wait for the landing pass in flight to end (bound 10m0s)\n" +
		"step 3/5: wait for the gate and post-land runs to finish (bound 20m0s)\n" +
		"step 4/5: apply the daemon namespace's objects, the bd gateway first, waiting for each Deployment's rollout (bound 10m0s) and its Available condition before the next\n" +
		"step 5/5: release the landing hold\n" +
		"no differences: the live Deployments match the rendered Deployments\n"
	if f.out.String() != want {
		t.Errorf("dry run printed:\n%s\nwant:\n%s", f.out.String(), want)
	}
}

// dryRunOracle is the daemon namespace's compare run as runnerroll's dry run
// reads it: the roll printed its dry run through that code before the dry run was
// built by hand. A dry run never applies or waits, so neither method is reached.
type dryRunOracle struct {
	clusterRollTarget
}

// Apply is never reached: a dry run applies nothing.
func (*dryRunOracle) Apply(context.Context) error {
	return errors.New("the dry run applied something")
}

// WaitReady is never reached: a dry run waits for nothing.
func (*dryRunOracle) WaitReady(context.Context) error {
	return errors.New("the dry run waited for something")
}

// TestTownClusterRollDryRunOutputIsRunnerRollsDryRun: with a difference to print,
// the dry run's output is the output runnerroll.Run prints for the same target and
// steps, byte for byte.
func TestTownClusterRollDryRunOutputIsRunnerRollsDryRun(t *testing.T) {
	t.Parallel()
	f := clusterRollFourDeployments(t)
	m, err := f.deps.apply.manifests()
	if err != nil {
		t.Fatalf("manifests: %v", err)
	}
	oracle := &dryRunOracle{clusterRollTarget: clusterRollTarget{applier: f.deps.apply, manifests: m}}
	opts := runnerroll.RollOptions{LandingWait: time.Minute, RunsWait: time.Minute, DryRun: true, Step: clusterRollStep}
	var want bytes.Buffer
	if err := runnerroll.Run(t.Context(), runnerroll.RollDeps{Out: &want}, oracle, opts); err != nil {
		t.Fatalf("runnerroll dry run: %v", err)
	}

	if err := runTownClusterRoll(f.deps); err != nil {
		t.Fatalf("dry run: %v\nprinted:\n%s", err, f.out.String())
	}
	if f.out.String() != want.String() {
		t.Errorf("dry run printed:\n%s\nwant runnerroll's:\n%s", f.out.String(), want.String())
	}
}

// TestTownClusterRollDryRunStopsOnASignal: the dry run's reads run under its
// signal source's context, so a signal that cancels the roll during the pod check
// or during the compare returns that cancellation.
func TestTownClusterRollDryRunStopsOnASignal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		arm  func(f *clusterRollFixture, cancel context.CancelFunc)
	}{
		{"the pod check", func(f *clusterRollFixture, cancel context.CancelFunc) {
			f.deps.podReach = func(reachCtx context.Context) error {
				cancel()
				return reachCtx.Err()
			}
		}},
		{"the compare", func(f *clusterRollFixture, cancel context.CancelFunc) {
			f.deps.apply.kubectl = func(readCtx context.Context, _ string, _ []string, _ string, _ ...string) (string, int, error) {
				cancel()
				return "", 1, readCtx.Err()
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRollFourDeployments(t)
			ctx, cancel := context.WithCancel(context.Background())
			f.deps.signals = func() (context.Context, context.CancelFunc) { return ctx, cancel }
			tc.arm(f, cancel)

			err := runTownClusterRoll(f.deps)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want the signal's cancellation", err)
			}
		})
	}
}

// TestTownClusterRollDryRunSaysTheDeploymentsMatch: a dry run whose Deployments
// match prints the Deployments-only line, never a whole-namespace match.
func TestTownClusterRollDryRunSaysTheDeploymentsMatch(t *testing.T) {
	t.Parallel()
	d, _, town := driftFourDeploymentSeams(t)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	f := newClusterRollFixture(t, d.render, driftAnswering(t, m, nil))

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
}

// TestTownClusterRollReportsImageAndPolecatChanges: a differing container image
// or polecat annotation is one line; equal values add none; a bad annotation or
// an absent Deployment refuses.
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
			f := newClusterRollFixture(t, d.render, func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if tc.absent && len(args) > 1 && args[0] == "get" && args[1] == "deployment/"+k8sdaemon.Name {
					return "", 0, nil
				}
				return answer(ctx, dir, env, name, args...)
			})
			err := runTownClusterRoll(f.deps)
			if tc.err {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("roll: %v\nprinted:\n%s", err, f.out.String())
			}
			line := strings.Contains(f.out.String(), "deployment/"+k8sdaemon.Name+": "+tc.want)
			if line != (tc.want != "") {
				t.Errorf("diff line = %t, want %t; printed:\n%s", line, tc.want != "", f.out.String())
			}
		})
	}
}

// TestTownClusterRollRefusesWithoutAWiredApplier: a dry run with no applier, or
// one missing a seam, refuses before it reads the cluster.
func TestTownClusterRollRefusesWithoutAWiredApplier(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		applier *clusterRollApplier
		wantErr string
	}{
		{name: "no applier", wantErr: "no applier"},
		{name: "no cluster client", applier: &clusterRollApplier{}, wantErr: "no cluster client"},
		{name: "no render seams", applier: &clusterRollApplier{kubectl: func(context.Context, string, []string, string, ...string) (string, int, error) {
			return "", 0, nil
		}}, wantErr: "no render seams"},
		{name: "no inputs", applier: &clusterRollApplier{
			kubectl: func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 0, nil
			},
			render: clusterRenderDeps{
				findTown: func() (string, error) { return "/town", nil },
				build:    k8sdaemon.Build,
				encode:   k8sdaemon.YAML,
			},
		}, wantErr: "no render input seams"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := clusterRollDeps{apply: tc.applier, out: io.Discard}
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
// and outside it, before it looks the town up, and names the plan and deployer
// apply path.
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
// reachable line; a failing one prints the steps and diff, then refuses by the
// check; a failed check survives a render that fails too.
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
			if refused != (tc.reach != nil) || !strings.Contains(printed, "deployment/bd-gateway: ") {
				t.Errorf("check %v: refused = %t, err = %v; want the refusal by the check and the diff printed; printed:\n%s", tc.reach, refused, err, printed)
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
	d := clusterRollDepsFor("/town", fakeExec, io.Discard)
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

// TestTownClusterRollRefusesNowhereToPrint: a roll with nowhere to print refuses
// before it reads anything.
func TestTownClusterRollRefusesNowhereToPrint(t *testing.T) {
	t.Parallel()
	err := runTownClusterRoll(clusterRollDeps{})
	if err == nil || !strings.Contains(err.Error(), "nowhere to print") {
		t.Fatalf("err = %v, want a refusal with nowhere to print", err)
	}
}

// TestTownClusterRollRefusesAnUnreadableRender: each input the render needs, and
// its build, refuses the roll before any cluster read.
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
		})
	}
}

// TestTownClusterRollRendersOnce: the dry run builds the render once and looks the
// town up once, so the steps and the diff cannot read different renders.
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
	f := newClusterRollFixture(t, render, driftAnswering(t, m, driftGatewayProbeMoved))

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

// TestClusterRollDepsUseTheTownTheCommandFound: the production deps hand the
// render the root the command looked up, so the roll does not search for the
// town a second time.
func TestClusterRollDepsUseTheTownTheCommandFound(t *testing.T) {
	t.Parallel()
	d := clusterRollDepsFor("/town", nil, io.Discard)

	got, err := d.apply.render.findTown()
	if err != nil || got != "/town" {
		t.Errorf("the render's town = %q, %v, want the /town the command found", got, err)
	}
}

// TestClusterRollHelpTakesTheHoldAndTheWaits pins the help sentence on a real
// roll: it refuses before any hold or wait, and --dry-run takes no hold. The name
// is kept from gt-llht88, when a real roll took them.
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
