package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/deploy/k8s"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/update"
)

// TestClusterShapePlanFlagsRefuses: each refusal names its cause and returns no
// flags and no town root, so a plan cannot be built from a refused record.
func TestClusterShapePlanFlagsRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		townErr  error
		seed     func(t *testing.T, root string)
		wantText string
	}{
		{
			name:     "town not found",
			townErr:  errors.New("no town above the cwd"),
			seed:     func(t *testing.T, root string) {},
			wantText: "town not found",
		},
		{
			name: "refused record",
			seed: func(t *testing.T, root string) {
				writeRecordedFlagsFile(t, root, "{not json")
			},
			wantText: "are refused",
		},
		{
			name:     "no record",
			seed:     func(t *testing.T, root string) {},
			wantText: "no render has recorded its flags",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.seed(t, root)
			findTown := func() (string, error) { return root, tc.townErr }
			flags, gotRoot, err := planRecordedFlags(findTown, "/plan/out")
			if err == nil {
				t.Fatalf("planRecordedFlags returned no error, want one naming %q", tc.wantText)
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error = %q, want it to name %q", err, tc.wantText)
			}
			if !reflect.DeepEqual(flags, clusterRenderFlags{}) {
				t.Errorf("flags = %+v, want none returned on refusal", flags)
			}
			if gotRoot != "" {
				t.Errorf("town root = %q, want none returned on refusal", gotRoot)
			}
		})
	}
}

// TestClusterShapePlanFlagsForcesStaticAndOut: a recorded set comes back with
// the static set included and the plan's own --out, while every other flag and
// the town root come from the record and the town.
func TestClusterShapePlanFlagsForcesStaticAndOut(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	recorded := renderFlagsFixture()
	recorded.includeStatic = false
	if err := saveRenderFlags(renderFlagsPathIn(root), recorded); err != nil {
		t.Fatalf("saveRenderFlags: %v", err)
	}

	flags, gotRoot, err := planRecordedFlags(func() (string, error) { return root, nil }, "/plan/out")
	if err != nil {
		t.Fatalf("planRecordedFlags: %v", err)
	}
	if !flags.includeStatic {
		t.Error("includeStatic = false, want true: a plan always renders the static set")
	}
	if flags.out != "/plan/out" {
		t.Errorf("out = %q, want the plan's --out /plan/out, not the recorded %q", flags.out, recorded.out)
	}
	if flags.dir != recorded.dir {
		t.Errorf("dir = %q, want the recorded %q", flags.dir, recorded.dir)
	}
	if gotRoot != root {
		t.Errorf("town root = %q, want %q", gotRoot, root)
	}
}

// writeRecordedFlagsFile puts content where the render records its flags, so a
// test reads the file the production path reads.
func writeRecordedFlagsFile(t *testing.T, root, content string) {
	t.Helper()
	path := renderFlagsPathIn(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create the flags directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write the flags file: %v", err)
	}
}

// planTown is a temporary town holding the fixture's recorded render flags.
func planTown(t *testing.T) string {
	t.Helper()
	town := clusterRenderTestTown(t)
	if err := saveRenderFlags(renderFlagsPathIn(town), clusterRenderFixture(t)); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	return town
}

// planOut is a fresh plan directory under a temporary parent.
func planOut(t *testing.T) string { return filepath.Join(t.TempDir(), "plan") }

// planTestKubeconfigs are the two flags a plan holding both phases takes.
var planTestKubeconfigs = planFlags{policyKubeconfig: "/kube/policy.yaml", applyKubeconfig: "/kube/apply.yaml"}

// TestClusterShapePlanKubeconfig: phase P reads --policy-kubeconfig and phase W
// --apply-kubeconfig, no other phase has a kubeconfig, and a phase whose flag is
// missing is refused naming it, since the plan takes no other cluster identity.
func TestClusterShapePlanKubeconfig(t *testing.T) {
	t.Parallel()
	const policy, apply = "/kube/policy.yaml", "/kube/apply.yaml"
	cases := []struct {
		phase   string
		f       planFlags
		want    string
		wantErr string
	}{
		{planPhaseStatic, planTestKubeconfigs, policy, ""},
		{planPhaseWorkloads, planTestKubeconfigs, apply, ""},
		{"X", planTestKubeconfigs, "", "is not a plan phase"},
		{planPhaseStatic, planFlags{applyKubeconfig: apply}, "", "--policy-kubeconfig"},
		{planPhaseWorkloads, planFlags{policyKubeconfig: policy}, "", "--apply-kubeconfig"},
	}
	for _, tc := range cases {
		got, err := phaseKubeconfig(tc.phase, tc.f)
		if tc.wantErr == "" {
			if err != nil || got != tc.want {
				t.Errorf("phaseKubeconfig(%q) = %q, %v; want %q", tc.phase, got, err, tc.want)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != "" {
			t.Errorf("phaseKubeconfig(%q) = %q, %v; want a refusal naming %q and no kubeconfig", tc.phase, got, err, tc.wantErr)
		}
	}
}

// TestClusterShapePlanKubeconfigNeedsTheFlagOfEachPhaseWithFiles: a plan with phase
// P refuses without --policy-kubeconfig, one with W without --apply-kubeconfig, each
// naming the flag and writing no plan.json; dropping phase P needs none.
func TestClusterShapePlanKubeconfigNeedsTheFlagOfEachPhaseWithFiles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		flags   planFlags
		drifted bool
		wantErr string
	}{
		{planFlags{}, true, "--policy-kubeconfig"},
		{planFlags{policyKubeconfig: "/kube/policy.yaml"}, true, "--apply-kubeconfig"},
		{planFlags{applyKubeconfig: "/kube/apply.yaml"}, false, ""},
	}
	for _, tc := range cases {
		dir := planOut(t)
		static := planStaticLive(t)
		if tc.drifted {
			static = planStaticLiveOneDrifted(t)
		}
		kube := planKubectlReading(t, static, planRevisionAnswer(t))
		err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, &bytes.Buffer{}, dir, tc.flags, atomicfile.WriteJSON)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("flags %+v: running the plan: %v", tc.flags, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("flags %+v: runTownClusterPlan = %v, want an error naming %q", tc.flags, err, tc.wantErr)
		} else if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("flags %+v: plan.json exists (stat error %v) after a refusal, want none written", tc.flags, statErr)
		}
	}
}

// TestClusterShapePlanLiveReadKubeconfig: every live read carries the apply kubeconfig when set, else none.
func TestClusterShapePlanLiveReadKubeconfig(t *testing.T) {
	t.Parallel()
	for _, kubeconfig := range []string{planTestKubeconfigs.applyKubeconfig, ""} {
		kube := planKubectl(t)
		reads := map[string][]string{}
		recording := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
			if resource, _, ok := planGetOf(name, args); ok && reads[resource] == nil {
				reads[resource] = slices.Clone(args)
			}
			return kube(ctx, dir, env, name, args...)
		}
		flags := planFlags{policyKubeconfig: planTestKubeconfigs.policyKubeconfig, applyKubeconfig: kubeconfig}
		err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), recording, &bytes.Buffer{}, planOut(t), flags, atomicfile.WriteJSON)
		// With no apply kubeconfig the plan refuses for its phase W files, after the reads.
		if (err == nil) != (kubeconfig != "") {
			t.Fatalf("runTownClusterPlan = %v, with apply kubeconfig %q", err, kubeconfig)
		}
		role := strings.ToLower(roleKind) + "/" + updateRoleName
		var sawRole, sawDeployment bool
		for resource, args := range reads {
			sawRole = sawRole || resource == role
			sawDeployment = sawDeployment || strings.HasPrefix(resource, "deployment/")
			if kubeconfig == "" && slices.Contains(args, "--kubeconfig") ||
				kubeconfig != "" && (len(args) < 2 || args[0] != "--kubeconfig" || args[1] != kubeconfig) {
				t.Errorf("read %s args = %v, with apply kubeconfig %q", resource, args, kubeconfig)
			}
		}
		if !sawRole || !sawDeployment {
			t.Fatalf("the plan's reads were %v, want the Role and a Deployment", reads)
		}
	}
}

// TestClusterShapePlanRefusesFlagLikeApplyKubeconfig: an apply kubeconfig starting
// with '-' refuses the plan before any cluster call.
func TestClusterShapePlanRefusesFlagLikeApplyKubeconfig(t *testing.T) {
	t.Parallel()
	kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		t.Fatalf("the plan ran %s %q, want no cluster call before the refusal", name, args)
		return "", 0, nil
	}
	flags := planTestKubeconfigs
	flags.applyKubeconfig = "-x"
	err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, &bytes.Buffer{}, planOut(t), flags, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), `--kubeconfig "-x" starts with '-'`) {
		t.Fatalf("runTownClusterPlan = %v, want a refusal naming the value that is not a path", err)
	}
}

// TestClusterShapePlanDryRunKubeconfig: every listed file is sent as a server-side
// dry run from the file the render wrote, under its phase's kubeconfig (P's
// --policy-kubeconfig, W's --apply-kubeconfig).
func TestClusterShapePlanDryRunKubeconfig(t *testing.T) {
	t.Parallel()
	dir, out, dry := planOut(t), &bytes.Buffer{}, map[string]string{}
	kube := planKubectlRecording(planKubectl(t), dry)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	want, static := map[string]string{}, 0
	for _, f := range rec.Files {
		kubeconfig := planTestKubeconfigs.applyKubeconfig
		if f.Phase == planPhaseStatic {
			kubeconfig, static = planTestKubeconfigs.policyKubeconfig, static+1
		}
		want[filepath.Join(dir, f.Name)] = kubeconfig
	}
	if static == 0 || static == len(rec.Files) {
		t.Fatalf("plan.json holds %d of %d phase P files, want both phases", static, len(rec.Files))
	}
	if !reflect.DeepEqual(dry, want) {
		t.Fatalf("the dry runs carried %v, want each listed file under its phase's kubeconfig: %v", dry, want)
	}
}

// TestClusterShapePlanDryRunRefusesAKubeconfigThatIsNotAPath: a phase kubeconfig
// that reads as a flag refuses before any dry run is sent.
func TestClusterShapePlanDryRunRefusesAKubeconfigThatIsNotAPath(t *testing.T) {
	t.Parallel()
	dir, dry := planOut(t), map[string]string{}
	kube := planKubectlRecording(planKubectl(t), dry)
	kubeconfigs := planFlags{policyKubeconfig: "-x", applyKubeconfig: "/kube/apply.yaml"}
	err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, &bytes.Buffer{}, dir, kubeconfigs, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), `--kubeconfig "-x" starts with '-'`) {
		t.Fatalf("runTownClusterPlan = %v, want a refusal naming the value that is not a path", err)
	}
	if len(dry) != 0 {
		t.Errorf("the plan sent %d dry runs, want none before the refusal", len(dry))
	}
}

// TestClusterShapePlanDryRunRefusesAPhaseItCannotRead: planDryRuns refuses a file
// whose phase the plan does not hold, rather than sending it under no kubeconfig.
func TestClusterShapePlanDryRunRefusesAPhaseItCannotRead(t *testing.T) {
	t.Parallel()
	_, err := planDryRuns(context.Background(), planKubectl(t), t.TempDir(), []planRecordFile{{Name: "f", Phase: "X"}}, planTestKubeconfigs)
	if err == nil || !strings.Contains(err.Error(), "is not a plan phase") {
		t.Fatalf("planDryRuns = %v, want a refusal naming the phase", err)
	}
}

// TestClusterShapePlanDryRunFailureIsTheFilesResult: a server-side dry run that
// cannot run, or that exits non-zero, is that file's result, and every file is
// still sent. A non-zero exit carries kubectl's output after the exit code, on one
// line and cut to planDryRunOutputMax bytes; empty output adds nothing.
func TestClusterShapePlanDryRunFailureIsTheFilesResult(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		output  string
		exit    int
		runErr  error
		wantErr string
		// wantEnd is the text the error must end with, so the output is exact.
		wantEnd string
	}{
		{name: "passes", output: "deployment.apps/daemon configured (server dry run)"},
		{name: "exits non-zero", output: "error: forbidden", exit: 1, wantErr: "kubectl exited 1"},
		{name: "exits non-zero with multi-line output", output: "\n  error: forbidden\nuser cannot patch\n", exit: 1, wantErr: "kubectl exited 1", wantEnd: "kubectl exited 1: error: forbidden; user cannot patch"},
		{name: "exits non-zero with empty output", exit: 1, wantErr: "kubectl exited 1", wantEnd: "failed: kubectl exited 1"},
		// 399 bytes, then a two-byte rune that the 400-byte cut would split: the cut backs up to 399.
		{name: "exits non-zero with output over 400 bytes", output: strings.Repeat("a", 399) + "é" + strings.Repeat("b", 100), exit: 1, wantErr: "kubectl exited 1", wantEnd: ": " + strings.Repeat("a", 399)},
		{name: "cannot run", runErr: errors.New("exec: kubectl: not found"), wantErr: "could not run"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := []planRecordFile{{Name: "a.yaml", Phase: planPhaseStatic}, {Name: "b.yaml", Phase: planPhaseWorkloads}}
			var sent []string
			kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
				if _, _, ok := planDiffOf(name, args); ok {
					return "", 0, nil
				}
				file, _, ok := planDryRunOf(name, args)
				if !ok {
					t.Fatalf("the plan ran %s %q, want only a server-side dry run", name, args)
				}
				sent = append(sent, file)
				return tc.output, tc.exit, tc.runErr
			}
			results, err := planDryRuns(context.Background(), kube, t.TempDir(), files, planTestKubeconfigs)
			if err != nil {
				t.Fatalf("planDryRuns = %v, want each file's result and no refusal", err)
			}
			if len(sent) != len(files) || len(results) != len(files) {
				t.Fatalf("planDryRuns sent %d files and returned %d results, want %d of each", len(sent), len(results), len(files))
			}
			for _, r := range results {
				if tc.wantErr == "" {
					if r.Err != nil {
						t.Errorf("%s: Err = %v, want none for a passing dry run", r.Name, r.Err)
					}
					if r.Output != tc.output {
						t.Errorf("%s: Output = %q, want kubectl's %q", r.Name, r.Output, tc.output)
					}
					continue
				}
				if r.Err == nil || !strings.Contains(r.Err.Error(), tc.wantErr) || !strings.Contains(r.Err.Error(), r.Name) {
					t.Errorf("%s: Err = %v, want an error naming the file and %q", r.Name, r.Err, tc.wantErr)
				} else if !strings.HasSuffix(r.Err.Error(), tc.wantEnd) {
					t.Errorf("%s: Err = %q, want an error ending %q", r.Name, r.Err, tc.wantEnd)
				}
			}
		})
	}
}

// TestClusterShapePlanDryRunIssuesNoWriteBeyondTheDryRun: a runner that fails any
// call that is neither a get nor a server-side dry run never fails the plan, and
// the plan records no other call, so it issues no write.
func TestClusterShapePlanDryRunIssuesNoWriteBeyondTheDryRun(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	answer := planKubectl(t)
	dry := 0
	var others []string
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if _, _, ok := planDryRunOf(name, args); ok {
			dry++
			return answer(ctx, cwd, env, name, args...)
		}
		if _, _, ok := planDiffOf(name, args); ok {
			return "", 0, nil
		}
		if _, _, ok := planGetOf(name, args); ok {
			return answer(ctx, cwd, env, name, args...)
		}
		if _, _, _, ok := planSecretGetOf(name, args); ok {
			return answer(ctx, cwd, env, name, args...)
		}
		others = append(others, name+" "+strings.Join(args, " "))
		return "refused by the test", 1, errors.New("the test refuses a call that is not a read or a server-side dry run")
	}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v, want no refusal from a runner that fails every other call", err)
	}
	if len(others) != 0 {
		t.Errorf("the plan issued %d calls that are neither a read nor a server-side dry run: %q", len(others), others)
	}
	if dry == 0 {
		t.Errorf("the plan sent no server-side dry run, so the check above proves nothing")
	}
}

// TestClusterShapePlanDryRunReturnsEachFilesResult: planDryRuns returns each file's
// own kubectl output and error text, in the order the files are sent.
func TestClusterShapePlanDryRunReturnsEachFilesResult(t *testing.T) {
	t.Parallel()
	files := []planRecordFile{{Name: "a.yaml", Phase: planPhaseStatic}, {Name: "b.yaml", Phase: planPhaseWorkloads}, {Name: "c.yaml", Phase: planPhaseWorkloads}}
	answers := map[string]struct {
		output  string
		exit    int
		runErr  error
		wantErr string
	}{
		"a.yaml": {output: "deployment.apps/daemon configured (server dry run)"},
		"b.yaml": {output: "error: forbidden: cannot apply", exit: 1, wantErr: "kubectl exited 1"},
		"c.yaml": {runErr: errors.New("exec: kubectl: not found"), wantErr: "could not run"},
	}
	kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		if _, _, ok := planDiffOf(name, args); ok {
			return "", 0, nil
		}
		file, _, ok := planDryRunOf(name, args)
		if !ok {
			t.Fatalf("the plan ran %s %q, want only a server-side dry run", name, args)
		}
		answer := answers[filepath.Base(file)]
		return answer.output, answer.exit, answer.runErr
	}
	results, err := planDryRuns(context.Background(), kube, t.TempDir(), files, planTestKubeconfigs)
	if err != nil {
		t.Fatalf("planDryRuns = %v, want each file's result and no refusal", err)
	}
	if len(results) != len(files) {
		t.Fatalf("planDryRuns returned %d results, want %d", len(results), len(files))
	}
	for i, r := range results {
		want := answers[files[i].Name]
		if r.Name != files[i].Name {
			t.Errorf("result %d is for %s, want %s", i, r.Name, files[i].Name)
		}
		if r.Output != want.output {
			t.Errorf("%s: Output = %q, want kubectl's %q", r.Name, r.Output, want.output)
		}
		if want.wantErr == "" {
			if r.Err != nil {
				t.Errorf("%s: Err = %v, want none for a passing dry run", r.Name, r.Err)
			}
			continue
		}
		if r.Err == nil || !strings.Contains(r.Err.Error(), want.wantErr) || !strings.Contains(r.Err.Error(), r.Name) {
			t.Errorf("%s: Err = %v, want an error naming the file and %q", r.Name, r.Err, want.wantErr)
		}
	}
}

// TestClusterShapePlanDryRunResultIsRecordedPerFile: plan.json holds each listed
// file's own server-side dry-run output, so the record says what the cluster's dry
// run of that file said.
func TestClusterShapePlanDryRunResultIsRecordedPerFile(t *testing.T) {
	t.Parallel()
	dir := planOut(t)
	gets := planKubectl(t)
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if _, _, ok := planDiffOf(name, args); ok {
			return "", 0, nil
		}
		if file, _, ok := planDryRunOf(name, args); ok {
			return "deployment.apps/" + filepath.Base(file) + " configured (server dry run)", 0, nil
		}
		return gets(ctx, cwd, env, name, args...)
	}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	if len(rec.Files) == 0 {
		t.Fatal("plan.json lists no file, so no dry-run result was recorded")
	}
	seen := map[string]bool{}
	for _, rf := range rec.Files {
		want := "deployment.apps/" + rf.Name + " configured (server dry run)"
		if rf.DryRun != want {
			t.Errorf("plan.json dry_run for %s = %q, want its own dry run's output %q", rf.Name, rf.DryRun, want)
		}
		seen[rf.Name] = true
	}
	if len(seen) != len(rec.Files) {
		t.Fatalf("plan.json lists %d files but %d distinct names, so a result cannot be told apart", len(rec.Files), len(seen))
	}
}

// TestClusterShapePlanDryRunFailureWritesNoPlan: a server-side dry run that fails
// for any file ends the plan non-zero, prints no id and writes no plan.json.
func TestClusterShapePlanDryRunFailureWritesNoPlan(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	gets := planKubectl(t)
	failed := ""
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if file, _, ok := planDryRunOf(name, args); ok {
			if failed == "" {
				failed = filepath.Base(file)
			}
			return "error: forbidden: cannot apply", 1, nil
		}
		return gets(ctx, cwd, env, name, args...)
	}
	err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), "kubectl exited 1") || !strings.Contains(err.Error(), failed) {
		t.Fatalf("runTownClusterPlan = %v, want a failed dry run of %s naming kubectl's exit", err, failed)
	}
	if out.Len() != 0 {
		t.Errorf("a plan whose dry run failed printed %q, want no id", out.String())
	}
	if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("plan.json exists after a failed dry run (stat error %v), want none written", statErr)
	}
}

// TestClusterShapePlanDryRunLeavesAnEarlierPlanStanding: a plan.json an earlier run
// left in --out is not replaced or presented as this run's when a dry run fails.
// The plan writes plan.json last, after every dry run passed, so a failing run
// writes none and the earlier record is exactly as the earlier run left it.
func TestClusterShapePlanDryRunLeavesAnEarlierPlanStanding(t *testing.T) {
	t.Parallel()
	earlier := []byte(`{"id":"an earlier run's plan","files":[]}`)
	dir := planOut(t)
	d := clusterRenderDepsAt(t, planTown(t), io.Discard)
	write := d.writeFile
	placed := false
	// The render refuses a non-empty --out before it writes, so the earlier record
	// is placed by the render's first write: it is in the directory, as one an
	// earlier run left, while this run's dry runs run.
	d.writeFile = func(path string, data []byte) error {
		if !placed {
			placed = true
			if err := os.WriteFile(filepath.Join(dir, planFileName), earlier, 0o644); err != nil {
				return err
			}
		}
		return write(path, data)
	}
	gets := planKubectl(t)
	kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if _, _, ok := planDryRunOf(name, args); ok {
			return "error: forbidden", 1, nil
		}
		return gets(ctx, cwd, env, name, args...)
	}
	out := &bytes.Buffer{}
	err := runTownClusterPlan(context.Background(), d, kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), "kubectl exited 1") {
		t.Fatalf("runTownClusterPlan = %v, want the failed dry run's error", err)
	}
	if !placed {
		t.Fatal("the render wrote no file, so the earlier plan.json was never placed")
	}
	if out.Len() != 0 {
		t.Errorf("the failed plan printed %q, want no id", out.String())
	}
	body, readErr := os.ReadFile(filepath.Join(dir, planFileName))
	if readErr != nil {
		t.Fatalf("reading the earlier plan.json: %v", readErr)
	}
	if !bytes.Equal(body, earlier) {
		t.Fatalf("plan.json = %s, want the earlier run's record unchanged", body)
	}
}

// TestPlanDryRunsChangeClass: a configured file's diff names its class under the
// phase's kubeconfig; unchanged and created name theirs with no diff; a failed diff
// or an unknown verb fails the file, and its error holds no output.
func TestPlanDryRunsChangeClass(t *testing.T) {
	t.Parallel()
	const configured = "deployment.apps/daemon configured (server dry run)"
	cases := []struct {
		name, output, diff, want, wantErr, leak string
		diffExit, diffs                         int
		diffErr                                 error
	}{
		{"annotation-only", configured, planDiffAnnotation, "annotation-only", "", "", 1, 1, nil},
		{"a replicas change", configured, planDiffSpec, "spec", "", "", 1, 1, nil},
		{"unchanged", "deployment.apps/daemon unchanged (server dry run)", "", "none", "", "", 0, 0, nil},
		{"created", "deployment.apps/daemon created (server dry run)", "", "spec", "", "", 0, 0, nil},
		{"a resource named configured is unchanged", "deployment.apps/configured unchanged (server dry run)", "", "none", "", "", 0, 0, nil},
		{"a resource named created is configured", "deployment.apps/created configured (server dry run)", planDiffSpec, "spec", "", "", 1, 1, nil},
		{"a multi-line output takes the worse class", "deployment.apps/a unchanged (server dry run)\ndeployment.apps/b configured (server dry run)", planDiffAnnotation, "annotation-only", "", "", 1, 1, nil},
		{"a line that is not a kind/name and a verb", "daemon configured", "", "", "printed no verb the plan knows", "daemon", 0, 0, nil},
		{"the diff exits 2", configured, "boom: kubectl diff failed", "", "the server-side diff of a.yaml", "boom", 2, 1, nil},
		{"the diff cannot run", configured, "", "", "the server-side diff of a.yaml", "", 0, 1, errors.New("exec: kubectl: not found")},
		{"an unknown verb", "deployment.apps/daemon pruned (server dry run)", "", "", "printed no verb the plan knows", "pruned", 0, 0, nil},
		{"a missing last-applied warning before the configured line", "Warning: resource networkpolicies/x is missing the kubectl.kubernetes.io/last-applied-configuration annotation which is required by kubectl apply.\nnetworkpolicy.networking.k8s.io/x configured", planDiffAdoption, "annotation-only", "", "", 1, 1, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var diffs []string
			kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
				if _, kubeconfig, ok := planDiffOf(name, args); ok {
					diffs = append(diffs, kubeconfig)
					return tc.diff, tc.diffExit, tc.diffErr
				}
				if _, _, ok := planDryRunOf(name, args); !ok {
					t.Fatalf("the plan ran %s %q, want only a server-side dry run or a diff", name, args)
				}
				return tc.output, 0, nil
			}
			files := []planRecordFile{{Name: "a.yaml", Phase: planPhaseWorkloads}}
			results, err := planDryRuns(context.Background(), kube, t.TempDir(), files, planTestKubeconfigs)
			if err != nil || len(diffs) != tc.diffs || (tc.diffs > 0 && diffs[0] != planTestKubeconfigs.applyKubeconfig) {
				t.Fatalf("planDryRuns = %v after %d diffs %v, want %d diffs under the apply kubeconfig", err, len(diffs), diffs, tc.diffs)
			}
			r := results[0]
			if r.Output != tc.output {
				t.Errorf("a.yaml: Output = %q, want the dry run's output kept as kubectl printed it %q", r.Output, tc.output)
			}
			failed := r.Err != nil && strings.Contains(r.Err.Error(), tc.wantErr) && (tc.leak == "" || !strings.Contains(r.Err.Error(), tc.leak))
			if tc.wantErr == "" && (r.Err != nil || string(r.Change) != tc.want) || tc.wantErr != "" && (!failed || r.Change != "") {
				t.Fatalf("a.yaml: change %q with error %v, want %q, or an error holding %q and no class", r.Change, r.Err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestTownClusterPlanChangeIsRecordedAndPrinted: plan.json records each file's class
// and the printed plan names each file whose class is not none; a failed diff writes
// no plan.json.
func TestTownClusterPlanChangeIsRecordedAndPrinted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, diff, wantErr string
		exit                int
	}{
		{"the first file's diff is annotation-only", planDiffAnnotation, "", 1},
		{"the first file's diff exits 2", "boom: kubectl diff failed", "the server-side diff of ", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out, first, gets := planOut(t), &bytes.Buffer{}, "", planKubectl(t)
			kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
				if file, _, ok := planDiffOf(name, args); ok {
					if filepath.Base(file) == first {
						return tc.diff, tc.exit, nil
					}
					return "", 0, nil
				}
				if file, _, ok := planDryRunOf(name, args); ok {
					if first == "" {
						first = filepath.Base(file)
					}
					return "deployment.apps/daemon configured (server dry run)", 0, nil
				}
				return gets(ctx, cwd, env, name, args...)
			}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), "boom") {
					t.Fatalf("runTownClusterPlan = %v, want an error naming the diff and not its output", err)
				}
				if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
					t.Fatalf("plan.json exists after a failed diff (stat error %v), want none written", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			rec, _ := readPlanRecord(t, dir)
			for _, rf := range rec.Files {
				want := "none"
				if rf.Name == first {
					want = "annotation-only"
				}
				if rf.Change != want {
					t.Errorf("plan.json change for %s = %q, want %q", rf.Name, rf.Change, want)
				}
				if printed := strings.Contains(out.String(), "\n"+rf.Name+": "+want+"\n"); printed != (want != "none") {
					t.Errorf("the plan printed %q for %s, want its class line only when the class is not none", out.String(), rf.Name)
				}
			}
		})
	}
}

// TestTownClusterPlanRefusesADryRunNamingNoVerb: a dry-run output holding a
// well-formed line with a verb the plan does not know, no line at all, or only a
// kubectl Warning line, fails the plan before any diff or plan.json, naming the file
// and never echoing its output.
func TestTownClusterPlanRefusesADryRunNamingNoVerb(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, output, leak string }{
		{"an unknown verb", "deployment.apps/x patched (server dry run)", "patched"},
		{"no output", "", ""},
		{"only a warning", "Warning: resource networkpolicies/x is missing the kubectl.kubernetes.io/last-applied-configuration annotation which is required by kubectl apply.", "kubectl.kubernetes.io/last-applied-configuration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out := planOut(t), &bytes.Buffer{}
			gets := planKubectl(t)
			failed, diffs := "", 0
			kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
				if _, _, ok := planDiffOf(name, args); ok {
					diffs++
					return "", 0, nil
				}
				if file, _, ok := planDryRunOf(name, args); ok {
					if failed == "" {
						failed = filepath.Base(file)
					}
					return tc.output, 0, nil
				}
				return gets(ctx, cwd, env, name, args...)
			}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if failed == "" {
				t.Fatal("the plan sent no server-side dry run, so the refusal below proves nothing")
			}
			if err == nil || !strings.Contains(err.Error(), failed) || !strings.Contains(err.Error(), "printed no verb the plan knows") {
				t.Fatalf("runTownClusterPlan = %v, want the refusal naming %s and the unknown verb", err, failed)
			}
			if tc.leak != "" && strings.Contains(err.Error(), tc.leak) {
				t.Errorf("the refusal echoed the dry-run output %q", tc.leak)
			}
			if diffs != 0 {
				t.Errorf("the plan ran %d diffs for an output it could not class, want none", diffs)
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists after an unclassifiable dry run (stat error %v), want none written", statErr)
			}
		})
	}
}

// TestTownClusterPlanDaemonTemplate: a changed or unreadable daemon pod template
// refuses the plan with no plan.json, unless --daemon-landing-hold carries a
// non-empty statement, which admits the change and is printed and recorded; a
// strategy-only change, an absent one, or an annotation-only daemon diff plans
// with no daemon_hold even when a statement is given, and an annotation-only one
// makes no template read.
func TestTownClusterPlanDaemonTemplate(t *testing.T) {
	t.Parallel()
	v1 := planTemplateDeployment("gt-image:v1", "RollingUpdate")
	for _, tc := range []struct {
		name, dry, get, refused string
		getExit                 int
		getErr                  error
		annotation              bool
		hold, wantHold          string
	}{
		{name: "changed template", dry: planTemplateDeployment("gt-image:v2", "RollingUpdate"), get: v1, refused: "gt-update-"},
		{name: "changed template with landing hold", dry: planTemplateDeployment("gt-image:v2", "RollingUpdate"), get: v1, hold: "  alice took the hold  ", wantHold: "alice took the hold"},
		{name: "changed template with whitespace hold", dry: planTemplateDeployment("gt-image:v2", "RollingUpdate"), get: v1, hold: "   ", refused: "or state the hold with --daemon-landing-hold"},
		{name: "strategy only", dry: planTemplateDeployment("gt-image:v1", "Recreate"), get: v1},
		{name: "strategy only with landing hold", dry: planTemplateDeployment("gt-image:v1", "Recreate"), get: v1, hold: "alice took the hold"},
		{name: "absent deployment", dry: v1, get: `Error from server (NotFound): deployments.apps "daemon" not found`, getExit: 1},
		{name: "failed read", dry: v1, getErr: errors.New("no route"), refused: "get deployment daemon"},
		{name: "annotation-only diff reads no template", dry: v1, get: v1, annotation: true},
		{name: "annotation-only diff with landing hold", dry: v1, get: v1, annotation: true, hold: "alice took the hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gets := planKubectl(t)
			kube := func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
				// The daemon file's diff is a spec change, or annotation-only in its row; no other file changes.
				if file, _, ok := planDiffOf(name, args); ok && planDaemonFile(t, file) {
					if tc.annotation {
						return planDiffAnnotation, 1, nil
					}
					return planDiffSpec, 1, nil
				}
				if file, _, ok := planDryRunOf(name, args); ok && planDaemonFile(t, file) {
					return "deployment.apps/daemon configured (server dry run)", 0, nil
				}
				switch {
				// Only the phase W kubeconfig and the daemon file's read answer; the annotation-only row fails on it.
				case len(args) > 3 && args[1] == planTestKubeconfigs.applyKubeconfig && args[2] == "apply" && slices.Contains(args, "-o") && planDaemonFile(t, args[len(args)-1]):
					if tc.annotation {
						t.Fatalf("the plan read the daemon pod template for an annotation-only change: %q", args)
					}
					return tc.dry, 0, nil
				case len(args) > 4 && args[1] == planTestKubeconfigs.applyKubeconfig && args[2] == "get" && args[3] == "deployment" && args[4] == "daemon":
					return tc.get, tc.getExit, tc.getErr
				}
				return gets(ctx, cwd, env, name, args...)
			}
			flags := planTestKubeconfigs
			flags.daemonHold = tc.hold
			dir, out := planOut(t), &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, flags, atomicfile.WriteJSON)
			_, statErr := os.Stat(filepath.Join(dir, planFileName))
			if tc.refused == "" {
				if err != nil || statErr != nil {
					t.Fatalf("runTownClusterPlan = %v, plan.json stat %v; want the plan written", err, statErr)
				}
				rec, body := readPlanRecord(t, dir)
				if rec.DaemonHold != tc.wantHold {
					t.Errorf("plan.json daemon_hold = %q, want %q", rec.DaemonHold, tc.wantHold)
				}
				if hasKey := strings.Contains(string(body), `"daemon_hold"`); hasKey != (tc.wantHold != "") {
					t.Errorf("plan.json holds daemon_hold = %t, want %t", hasKey, tc.wantHold != "")
				}
				wantLine := ""
				if tc.wantHold != "" {
					wantLine = "the daemon pod template changes, so the daemon restarts at apply; landing hold stated by the operator: " + tc.wantHold
				}
				if wantLine != "" {
					if !slices.Contains(strings.Split(out.String(), "\n"), wantLine) {
						t.Errorf("the plan printed %q, want the line %q", out.String(), wantLine)
					}
				} else if strings.Contains(out.String(), "landing hold stated by the operator") {
					t.Errorf("the plan printed %q with no daemon pod-template change, want no hold line", out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refused) || strings.Contains(err.Error(), "gt-image") {
				t.Fatalf("runTownClusterPlan = %v, want a refusal naming %q and no template text", err, tc.refused)
			}
			if !errors.Is(statErr, fs.ErrNotExist) || out.Len() != 0 {
				t.Errorf("the refused plan wrote plan.json (stat error %v) or printed %q, want neither", statErr, out.String())
			}
		})
	}
}

// planDaemonFile reports whether the plan file at path holds the daemon Deployment.
func planDaemonFile(t *testing.T, path string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the planned file %s: %v", path, err)
	}
	return planWantDeployment(t, planFile{Name: filepath.Base(path), Data: data}) == "deployment/daemon"
}

// TestClusterShapePlanKubeconfigHelpSaysItDoesNotRunInTheDaemonPod: the help text
// says, beside the per-phase flags, that the command does not run inside the
// daemon pod, so an operator does not expect the plan to run there.
func TestClusterShapePlanKubeconfigHelpSaysItDoesNotRunInTheDaemonPod(t *testing.T) {
	t.Parallel()
	long := strings.Join(strings.Fields(townClusterPlanCmd.Long), " ")
	if !strings.Contains(long, "The command does not run inside the daemon pod.") {
		t.Errorf("Long text = %q, want it to say the command does not run inside the daemon pod", long)
	}
}

// TestClusterShapePlanIdPrintsTheShortId: the plan prints the phases line, then
// the 12-hex short form of planID over the files it rendered, as the last line.
func TestClusterShapePlanIdPrintsTheShortId(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	_, short := planID(planFilesIn(t, dir))
	if got := out.String(); !strings.HasSuffix(got, "\n"+short+"\n") {
		t.Fatalf("the plan printed %q, want the short id %q as its last line", got, short)
	}
}

// planStaticDocs is the bytes of each embedded static document: the bytes the
// render writes for the static set, so a rendered file whose bytes are one of them
// is one the static set holds.
func planStaticDocs(t *testing.T) map[string]bool {
	t.Helper()
	static, err := k8s.Static()
	if err != nil {
		t.Fatalf("reading the embedded static set: %v", err)
	}
	docs := make(map[string]bool, len(static))
	for _, object := range static {
		docs[string(object.Doc)] = true
	}
	return docs
}

// planFileKind reads a rendered file's kind.
func planFileKind(t *testing.T, f planFile) string {
	t.Helper()
	var head struct {
		Kind string `yaml:"kind"`
	}
	if err := yaml.Unmarshal(f.Data, &head); err != nil {
		t.Fatalf("decoding the planned file %s: %v", f.Name, err)
	}
	return head.Kind
}

// planFileHead reads a rendered file's kind, namespace and name.
func planFileHead(t *testing.T, f planFile) (kind, namespace, name string) {
	t.Helper()
	var head struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Namespace string `yaml:"namespace"`
			Name      string `yaml:"name"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(f.Data, &head); err != nil {
		t.Fatalf("decoding the planned file %s: %v", f.Name, err)
	}
	return head.Kind, head.Metadata.Namespace, head.Metadata.Name
}

// planOmittedKind reports whether the plan leaves a kind out of plan.json: a
// Secret, which apply refuses in either phase, and a Pod, which the render writes
// for by-hand use.
func planOmittedKind(kind string) bool { return kind == secretKind || kind == "Pod" }

// planWantPhase is the phase plan.json records for a rendered file: P for an
// embedded static document other than a ServiceAccount and for any document of a
// kind phase P holds, W for every other planned file, and "" for a file the plan
// leaves out, a Secret, a Pod or a static ServiceAccount outside the render's
// namespace, which phase W may not write.
func planWantPhase(t *testing.T, static map[string]bool, f planFile) string {
	kind, namespace, _ := planFileHead(t, f)
	switch {
	case planOmittedKind(kind):
		return ""
	case static[string(f.Data)] && kind == serviceAccountKind && namespace != k8sdaemon.DefaultNamespace:
		return ""
	case static[string(f.Data)] && kind == serviceAccountKind:
		return planPhaseWorkloads
	case static[string(f.Data)] || planPhasePKind(kind):
		return planPhaseStatic
	}
	return planPhaseWorkloads
}

// planWantPlanned returns the files plan.json lists from the files the render
// wrote, in apply order: a Secret and a Pod are left out, and a phase P document
// only when differs says a document the compare reads differs.
func planWantPlanned(t *testing.T, written []planFile, differs bool) []planFile {
	t.Helper()
	static := planStaticDocs(t)
	var planned []planFile
	for _, f := range written {
		if phase := planWantPhase(t, static, f); phase != "" && (phase != planPhaseStatic || differs) {
			planned = append(planned, f)
		}
	}
	return planned
}

// planOmittedSecretLine is the line the plan prints for the reviewed static
// Secret, which it leaves out of the plan although it compares it.
const planOmittedSecretLine = "Secret gt-sweeps/sweep-runner-token is not planned and is applied by hand"

// planOmittedSweepRunnerLine is the line the plan prints for the static
// ServiceAccount outside the render's namespace, which it leaves to the hand
// apply although it compares it.
const planOmittedSweepRunnerLine = "ServiceAccount gt-sweeps/sweep-runner is not planned and is applied by hand"

// planNotPlannedLines is the not planned line the plan prints for each StaticExcluded row, in the list's order.
func planNotPlannedLines() string {
	var b strings.Builder
	for _, row := range k8s.StaticExcluded {
		fmt.Fprintf(&b, "not planned: %s (%s): %s\n", row.File, row.Owner, row.Reason)
	}
	return b.String()
}

// planStaticServiceAccounts counts the static set's ServiceAccounts: inRender are
// phase W, and elsewhere are the hand apply's, so neither is phase P.
func planStaticServiceAccounts(t *testing.T) (inRender, elsewhere int) {
	t.Helper()
	static, err := k8s.Static()
	if err != nil {
		t.Fatalf("reading the embedded static set: %v", err)
	}
	for _, object := range static {
		switch {
		case object.Kind != serviceAccountKind:
		case object.Namespace == k8sdaemon.DefaultNamespace:
			inRender++
		default:
			elsewhere++
		}
	}
	return inRender, elsewhere
}

// TestClusterShapePlanPhases: plan.json gives every planned file its phase, P for
// the static set but the Secret and the ServiceAccounts and for the render's own
// documents of a phase P kind, and W for the workloads and the static
// ServiceAccounts in the render's namespace; no Deployment is P. The
// output names P then W, in that order, the omitted ServiceAccount and Secret,
// the one static difference, then the plan id. One static object differs
// (planStaticLiveOneDrifted), so both phases stay, in plan.json, in the id and in
// the output.
func TestClusterShapePlanPhases(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectlRendered(t, dir, planStaticLiveOneDrifted(t), nil), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	files := planFilesIn(t, dir)
	if len(rec.Files) != len(files) {
		t.Fatalf("plan.json lists %d files, want the %d the plan holds", len(rec.Files), len(files))
	}
	static := planStaticDocs(t)
	counts := map[string]int{}
	for i, f := range files {
		want := planWantPhase(t, static, f)
		if rec.Files[i].Phase != want {
			t.Errorf("plan.json phase for %s = %q, want %q", f.Name, rec.Files[i].Phase, want)
		}
		if planWantDeployment(t, f) != "" && rec.Files[i].Phase != planPhaseWorkloads {
			t.Errorf("plan.json phase for the Deployment %s = %q, want %q", f.Name, rec.Files[i].Phase, planPhaseWorkloads)
		}
		counts[rec.Files[i].Phase]++
	}
	// The embedded static set less the one reviewed Secret and the
	// ServiceAccounts, which are phase W in the render's namespace or the hand
	// apply's, and the render's own documents of a phase P kind.
	inRender, elsewhere := planStaticServiceAccounts(t)
	if wantP := len(static) - 1 - inRender - elsewhere + len(planRenderedLive(t)); counts[planPhaseStatic] != wantP {
		t.Fatalf("plan.json holds %d phase P files, want the %d embedded static documents less the Secret and the ServiceAccounts and the rendered phase P documents", counts[planPhaseStatic], wantP)
	}
	if counts[planPhaseWorkloads] == 0 {
		t.Fatal("plan.json holds no phase W file, so the workloads are missing from the plan")
	}
	_, short := planID(files)
	want := fmt.Sprintf("Phases in apply order: P (static, %d files), then W (workloads, %d files)\n%s\n%s\n%s%s\n%s\n",
		counts[planPhaseStatic], counts[planPhaseWorkloads], planOmittedSweepRunnerLine, planOmittedSecretLine, planNotPlannedLines(), planPriorityClassLine(), short)
	if got := out.String(); got != want {
		t.Fatalf("the plan printed %q, want the phases in order P then W, the omitted ServiceAccount and Secret, the static difference and the short id:\n%s", got, want)
	}
}

// TestClusterShapePlanPhasesPOmitted: when no phase P document differs from the
// cluster's, plan.json lists no phase P file, though the render wrote the static
// documents and its own phase P documents beside it. The id and the short id
// printed cover exactly the listed W files in apply order, and the output names
// only W.
func TestClusterShapePlanPhasesPOmitted(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectlRendered(t, dir, planStaticLive(t), nil), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	for _, rf := range rec.Files {
		if rf.Phase != planPhaseWorkloads {
			t.Errorf("plan.json lists %s as phase %q, want no phase P file when no phase P document differs", rf.Name, rf.Phase)
		}
	}
	listed := planListedFiles(t, dir)
	static := planStaticDocs(t)
	var workloads []planFile
	for _, f := range planFilesIn(t, dir) {
		if planWantPhase(t, static, f) == planPhaseWorkloads {
			workloads = append(workloads, f)
		}
	}
	inRender, _ := planStaticServiceAccounts(t)
	if written := len(planWrittenFiles(t, dir)) - len(workloads); written != len(static)-inRender+len(planRenderedLive(t)) {
		t.Fatalf("the render wrote %d files outside the workloads, want the %d embedded static documents less the %d phase W ServiceAccounts and the %d rendered phase P documents it must still write", written, len(static), inRender, len(planRenderedLive(t)))
	}
	if len(listed) != len(workloads) {
		t.Fatalf("plan.json lists %d files, want the %d workload files the render wrote", len(listed), len(workloads))
	}
	for i := range listed {
		if listed[i].Name != workloads[i].Name {
			t.Fatalf("plan.json file %d = %s, want %s in apply order", i, listed[i].Name, workloads[i].Name)
		}
	}
	full, short := planID(listed)
	if rec.ID != full {
		t.Fatalf("plan.json id = %q, want the id of the listed files %q", rec.ID, full)
	}
	want := fmt.Sprintf("Phases in apply order: W (workloads, %d files)\n%s\n%s\n%s%s\n", len(listed), planOmittedSweepRunnerLine, planOmittedSecretLine, planNotPlannedLines(), short)
	if got := out.String(); got != want {
		t.Fatalf("the plan printed %q, want only the W phase, the omitted Secret and the short id:\n%s", got, want)
	}
}

// TestClusterShapePlanStaticExcluded: the plan prints one not planned line per
// StaticExcluded row, with its file, owner and reason, in the list's order, and the
// short id stays the last line.
func TestClusterShapePlanStaticExcluded(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectlRendered(t, dir, planStaticLive(t), nil), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	_, short := planID(planListedFiles(t, dir))
	got := out.String()
	if !strings.Contains(got, planNotPlannedLines()) {
		t.Fatalf("the plan printed %q, want a not planned line for each StaticExcluded row, in the list's order:\n%s", got, planNotPlannedLines())
	}
	if !strings.HasSuffix(got, "\n"+short+"\n") {
		t.Fatalf("the plan printed %q, want the short id %q as the last line", got, short)
	}
}

// TestClusterShapePlanServiceAccounts: a static ServiceAccount in the render's
// namespace is phase W, where the deployer-apply certificate writes
// ServiceAccounts; the sweep-runner one in gt-sweeps is in no phase, sent no dry
// run, and printed as not planned; and a differing ServiceAccount alone prints
// its line and leaves phase P unlisted.
func TestClusterShapePlanServiceAccounts(t *testing.T) {
	t.Parallel()
	dir, out, dry := planOut(t), &bytes.Buffer{}, map[string]string{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectlRecording(planKubectlStaticEqual(t), dry), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	phases := map[string]string{}
	for _, rf := range rec.Files {
		body, err := os.ReadFile(filepath.Join(dir, rf.Name))
		if err != nil {
			t.Fatalf("reading the planned file %s: %v", rf.Name, err)
		}
		kind, namespace, name := planFileHead(t, planFile{Name: rf.Name, Data: body})
		phases[kind+" "+namespace+"/"+name] = rf.Phase
	}
	for _, want := range []string{"ServiceAccount gt/gt-update", "ServiceAccount gt/mac-watch"} {
		if phases[want] != planPhaseWorkloads {
			t.Errorf("plan.json phase for %s = %q, want %q", want, phases[want], planPhaseWorkloads)
		}
	}
	const sweep = "ServiceAccount gt-sweeps/sweep-runner"
	if phase, ok := phases[sweep]; ok {
		t.Errorf("plan.json lists %s in phase %q, want it in no phase", sweep, phase)
	}
	for _, f := range planWrittenFiles(t, dir) {
		if kind, namespace, name := planFileHead(t, f); kind+" "+namespace+"/"+name == sweep {
			if _, ok := dry[filepath.Join(dir, f.Name)]; ok {
				t.Errorf("the plan sent a dry run of %s, the ServiceAccount it leaves to the hand apply", f.Name)
			}
		}
	}
	if !strings.Contains(out.String(), planOmittedSweepRunnerLine+"\n") {
		t.Errorf("the plan printed %q, want the line %q", out.String(), planOmittedSweepRunnerLine)
	}
	// A ServiceAccount's difference alone prints its line and leaves phase P
	// unlisted: its kind is phase W's in the render's namespace, never P's.
	live := planStaticLive(t)
	key := planStaticKey(serviceAccountKind, "mac-watch", k8sdaemon.DefaultNamespace)
	var doc map[string]any
	if err := json.Unmarshal([]byte(live[key]), &doc); err != nil {
		t.Fatalf("decoding the live %s: %v", key, err)
	}
	planObjectField(t, doc, "metadata")["name"] = "planted"
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encoding the live %s: %v", key, err)
	}
	live[key] = string(body)
	dir, out = planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectlReading(t, live, planRevisionAnswer(t)), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan with a differing ServiceAccount: %v", err)
	}
	rec, _ = readPlanRecord(t, dir)
	for _, rf := range rec.Files {
		if rf.Phase == planPhaseStatic {
			t.Errorf("plan.json lists %s in phase P for a ServiceAccount's difference alone", rf.Name)
		}
	}
	if !strings.Contains(out.String(), "serviceaccount/mac-watch: ") {
		t.Errorf("the plan printed %q, want the differing ServiceAccount's line", out.String())
	}
	if strings.Contains(out.String(), "P (static, ") {
		t.Errorf("the plan printed %q, want no phase P for a ServiceAccount's difference alone", out.String())
	}
}

// planPlantedRole is a rendered Role the static builder cannot make a target of:
// it names no rules to compare.
const planPlantedRole = "\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: planted-role\n  namespace: gt\n"

// TestClusterShapePlanRenderedPhaseP: the render's own documents of a phase P kind
// are phase P and compared the way the static set's are. With only the sweep-reader
// ClusterRoleBinding differing, phase P is listed and holds every one of them; with
// nothing differing, none is listed. A RoleBinding the cluster does not hold prints
// its difference line; a read that fails refuses the plan, and so does a Role the
// builder cannot make a target of, each with no plan.json.
func TestClusterShapePlanRenderedPhaseP(t *testing.T) {
	t.Parallel()
	crbName := k8sdaemon.Name + "-" + k8sdaemon.SweepReaderRole
	crb := planStaticKey(clusterRoleBindingKind, crbName, "")
	crbLine := strings.ToLower(clusterRoleBindingKind) + "/" + crbName + ": "
	rbName := k8sdaemon.Name + "-" + k8sdaemon.SweepRole
	rbKey := planStaticKey(roleBindingKind, rbName, k8sdaemon.SweepNamespace)
	rbLine := strings.ToLower(roleBindingKind) + "/" + rbName + ": "
	cases := []struct {
		name     string
		live     func(t *testing.T, live map[string]string) // nil: every object is in step
		kube     func(update.RunFunc) update.RunFunc
		render   func(io.Writer, k8sdaemon.Manifests) error
		wantP    bool
		wantLine string
		wantErr  string
	}{
		{name: "the ClusterRoleBinding differs", wantP: true, wantLine: crbLine, live: func(t *testing.T, live map[string]string) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(live[crb]), &doc); err != nil {
				t.Fatalf("decoding the live %s: %v", crb, err)
			}
			doc["subjects"] = []any{map[string]any{"kind": "Group", "name": "planted"}}
			body, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("encoding the live %s: %v", crb, err)
			}
			live[crb] = string(body)
		}},
		{name: "nothing differs"},
		{name: "an absent RoleBinding", wantP: true, wantLine: rbLine,
			live: func(_ *testing.T, live map[string]string) { delete(live, rbKey) }},
		{name: "a RoleBinding that cannot be read", wantErr: "could not be read", kube: func(base update.RunFunc) update.RunFunc {
			return func(ctx context.Context, dir string, env []string, binary string, args ...string) (string, int, error) {
				if got, namespace, ok := planGetOf(binary, args); ok && planStaticResourceKey(got, namespace) == rbKey {
					return "", 1, nil
				}
				return base(ctx, dir, env, binary, args...)
			}
		}},
		{name: "a Role the builder cannot make a target of", wantErr: "has no rules to compare",
			render: func(w io.Writer, m k8sdaemon.Manifests) error {
				if err := k8sdaemon.Render(w, m); err != nil {
					return err
				}
				_, err := io.WriteString(w, planPlantedRole)
				return err
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			live := planStaticLive(t)
			if tc.live != nil {
				tc.live(t, live)
			}
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			if tc.render != nil {
				d.render = tc.render
			}
			dir, out := planOut(t), &bytes.Buffer{}
			runner := planKubectlRendered(t, dir, live, nil)
			if tc.kube != nil {
				runner = tc.kube(runner)
			}
			err := runTownClusterPlan(context.Background(), d, runner, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("runTownClusterPlan = %v, want a refusal holding %q", err, tc.wantErr)
				}
				if out.Len() != 0 {
					t.Fatalf("a refused plan printed %q, want nothing", out.String())
				}
				if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
					t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			printed := out.String()
			if got := strings.Contains(printed, "P (static, "); got != tc.wantP {
				t.Errorf("the plan printed %q, want phase P listed %v", printed, tc.wantP)
			}
			if tc.wantLine != "" && !strings.Contains(printed, "\n"+tc.wantLine) {
				t.Errorf("the plan printed %q, want the difference line %q", printed, tc.wantLine)
			}
			rec, _ := readPlanRecord(t, dir)
			listed := map[string]string{}
			for _, rf := range rec.Files {
				listed[rf.Name] = rf.Phase
			}
			for _, f := range planWrittenFiles(t, dir) {
				phase, kind := listed[f.Name], planFileKind(t, f)
				if planPhasePKind(kind) && tc.wantP && phase != planPhaseStatic {
					t.Errorf("plan.json lists the rendered %s %s in phase %q, want phase P", kind, f.Name, phase)
				}
				if !tc.wantP && phase == planPhaseStatic {
					t.Errorf("plan.json lists %s in phase P, want no phase P file", f.Name)
				}
			}
		})
	}
}

// planTownWithByHandPods is a town whose recorded render writes the seed helper
// and the tracker dump's reader, the Pods the plan leaves out, beside the static
// Secret.
func planTownWithByHandPods(t *testing.T) string {
	t.Helper()
	town := clusterRenderTestTown(t)
	f := clusterRenderFixture(t)
	f.withHelper = true
	f.tracker = true
	f.trackerDSNSecret = "gt-trackerd-dsn"
	f.proxyImage = clusterRenderDaemonDigest
	f.hostGateway = "192.168.64.1"
	f.trackerBackup = true
	f.trackerBackupImage = clusterRenderDaemonDigest
	if err := saveRenderFlags(renderFlagsPathIn(town), f); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	return town
}

// TestClusterShapePlanLeavesOutSecretsAndPods: a render that writes the reviewed
// static Secret and the by-hand Pods plans none of them: plan.json lists no Secret
// and no Pod, no dry run names one, and the plan prints each as not planned and
// applied by hand.
func TestClusterShapePlanLeavesOutSecretsAndPods(t *testing.T) {
	t.Parallel()
	dir, out, dry := planOut(t), &bytes.Buffer{}, map[string]string{}
	kube := planKubectlRecording(planKubectl(t), dry)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithByHandPods(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	kinds := map[string]bool{}
	for _, f := range planWrittenFiles(t, dir) {
		kind := planFileKind(t, f)
		if !planOmittedKind(kind) {
			continue
		}
		kinds[kind] = true
		for _, rf := range rec.Files {
			if rf.Name == f.Name {
				t.Errorf("plan.json lists %s, a file the plan must leave out", f.Name)
			}
		}
		if _, ok := dry[filepath.Join(dir, f.Name)]; ok {
			t.Errorf("the plan sent a dry run of %s, a file it leaves out", f.Name)
		}
	}
	if !kinds[secretKind] || !kinds["Pod"] {
		t.Fatalf("the render wrote omitted kinds %v, want both a Secret and a Pod", kinds)
	}
	for _, line := range []string{planOmittedSecretLine,
		"Pod gt/" + k8sdaemon.HelperName + " is not planned and is applied by hand",
		"Pod gt/" + k8sdaemon.TrackerBackupReaderName + " is not planned and is applied by hand"} {
		if !strings.Contains(out.String(), line+"\n") {
			t.Errorf("the plan printed %q, want the line %q", out.String(), line)
		}
	}
}

// planFilesIn reads the files of the plan in dir, in apply order, leaving out
// plan.json and the files the plan must not list: a Secret, a Pod and a static
// ServiceAccount outside the render's namespace.
func planFilesIn(t *testing.T, dir string) []planFile {
	t.Helper()
	static := planStaticDocs(t)
	var files []planFile
	for _, f := range planWrittenFiles(t, dir) {
		if planWantPhase(t, static, f) == "" {
			continue
		}
		files = append(files, f)
	}
	return files
}

// planWrittenFiles reads every file the render wrote in dir, in apply order, with
// plan.json left out: the files a plan chooses from, a Secret and a Pod among them.
// The forgejo runner objects and the Forgejo server's Deployment are left out too.
func planWrittenFiles(t *testing.T, dir string) []planFile {
	t.Helper()
	runners, err := planRunnerAndForgejoFiles()
	if err != nil {
		t.Fatalf("rendering the runner and Forgejo files: %v", err)
	}
	entries, err := os.ReadDir(dir) // sorted by name, and the render numbers its files in apply order
	if err != nil {
		t.Fatalf("reading the plan directory: %v", err)
	}
	files := make([]planFile, 0, len(entries))
	for _, e := range entries {
		if e.Name() == planFileName {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("reading the planned file %s: %v", e.Name(), err)
		}
		if slices.ContainsFunc(runners, func(r planRunnerFile) bool { return bytes.Equal(r.Body, body) }) {
			continue
		}
		files = append(files, planFile{Name: e.Name(), Data: body})
	}
	return files
}

// readPlanRecord decodes the plan.json in dir and returns it with its bytes.
func readPlanRecord(t *testing.T, dir string) (planRecord, []byte) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, planFileName))
	if err != nil {
		t.Fatalf("reading %s: %v", planFileName, err)
	}
	var rec planRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("decoding %s: %v", planFileName, err)
	}
	return rec, body
}

// planListedFiles reads the files plan.json lists in dir, in the order it lists
// them: the files the plan id names. A phase P file the plan omits is on disk
// beside them but not listed.
func planListedFiles(t *testing.T, dir string) []planFile {
	t.Helper()
	rec, _ := readPlanRecord(t, dir)
	files := make([]planFile, 0, len(rec.Files))
	for _, rf := range rec.Files {
		body, err := os.ReadFile(filepath.Join(dir, rf.Name))
		if err != nil {
			t.Fatalf("reading the listed file %s: %v", rf.Name, err)
		}
		files = append(files, planFile{Name: rf.Name, Data: body})
	}
	return files
}

// TestClusterShapePlanIdWritesTheFullIdAndPrintsTheShortOne: plan.json holds the
// full id and each file's name and SHA-256 in apply order, the output prints the
// 12-hex short form of that id, and the same inputs write the same plan.json.
func TestClusterShapePlanIdWritesTheFullIdAndPrintsTheShortOne(t *testing.T) {
	t.Parallel()
	town := planTown(t)
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, town, io.Discard), planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	files := planFilesIn(t, dir)
	full, _ := planID(files)
	rec, body := readPlanRecord(t, dir)
	if rec.ID != full || len(rec.ID) != 64 {
		t.Fatalf("plan.json id = %q, want the full 64-hex id %q", rec.ID, full)
	}
	if got := out.String(); !strings.HasSuffix(got, "\n"+rec.ID[:12]+"\n") {
		t.Fatalf("the plan printed %q, want the 12-hex short id %q as its last line", got, rec.ID[:12])
	}
	if len(rec.Files) != len(files) {
		t.Fatalf("plan.json lists %d files, want the %d the plan holds", len(rec.Files), len(files))
	}
	static := planStaticDocs(t)
	for i, f := range files {
		sum := sha256.Sum256(f.Data)
		want := planRecordFile{Name: f.Name, Phase: planWantPhase(t, static, f), SHA256: hex.EncodeToString(sum[:]), Revision: planWantRevision(t, f), ResourceVersion: planWantResourceVersion(t, f), DryRun: "deployment.apps/daemon configured (server dry run)", Change: "none"}
		if !reflect.DeepEqual(rec.Files[i], want) {
			t.Errorf("plan.json file %d = %+v, want %+v", i, rec.Files[i], want)
		}
	}
	again := planOut(t)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, town, io.Discard), planKubectl(t), &bytes.Buffer{}, again, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan again: %v", err)
	}
	if _, againBody := readPlanRecord(t, again); !bytes.Equal(body, againBody) {
		t.Fatalf("the same inputs wrote a different plan.json:\n%s\nwant:\n%s", againBody, body)
	}
}

// TestClusterShapePlanIdWritesNoPlanJSONOnARefusalOrRenderError: a refusal, a
// render error and a failed plan.json write each return an error, print no id
// and leave no plan.json, so the file's presence always means the plan is whole.
func TestClusterShapePlanIdWritesNoPlanJSONOnARefusalOrRenderError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T) (clusterRenderDeps, string, func(string, any) error)
		want  string
	}{
		{"the town cannot be found", func(t *testing.T) (clusterRenderDeps, string, func(string, any) error) {
			d := clusterRenderDepsAt(t, t.TempDir(), io.Discard)
			d.findTown = func() (string, error) { return "", errors.New("no workspace") }
			return d, planOut(t), atomicfile.WriteJSON
		}, "town not found"},
		{"the --out holds another apply set", func(t *testing.T) (clusterRenderDeps, string, func(string, any) error) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "taken"), nil, 0o644); err != nil {
				t.Fatalf("filling --out: %v", err)
			}
			return clusterRenderDepsAt(t, planTown(t), io.Discard), dir, atomicfile.WriteJSON
		}, "is not empty"},
		{"a file fails after another was written", func(t *testing.T) (clusterRenderDeps, string, func(string, any) error) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			writes := 0
			d.writeFile = func(path string, data []byte) error {
				writes++
				if writes == 2 {
					return errors.New("disk full")
				}
				return os.WriteFile(path, data, 0o644)
			}
			return d, planOut(t), atomicfile.WriteJSON
		}, "disk full"},
		{"the set cannot be built", func(t *testing.T) (clusterRenderDeps, string, func(string, any) error) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			d.build = func(k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				return k8sdaemon.Manifests{}, errors.New("planted build error")
			}
			return d, planOut(t), atomicfile.WriteJSON
		}, "planted build error"},
		{"plan.json cannot be written", func(t *testing.T) (clusterRenderDeps, string, func(string, any) error) {
			writeJSON := func(string, any) error { return errors.New("plan.json: disk full") }
			return clusterRenderDepsAt(t, planTown(t), io.Discard), planOut(t), writeJSON
		}, "disk full"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir, writeJSON := tc.setup(t)
			out := &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), d, planKubectl(t), out, dir, planTestKubeconfigs, writeJSON)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan(%q) = %v, want an error holding %q", dir, err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("a failed plan printed %q, want nothing", out.String())
			}
			if _, err := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", err)
			}
		})
	}
}

// TestClusterShapePlanIdMakesOnlyReadCalls: a runner that fails every helm call
// but `helm template`, the render's one read, never fails the plan. Every call
// the helm runner sees is that read.
func TestClusterShapePlanIdMakesOnlyReadCalls(t *testing.T) {
	t.Parallel()
	var calls []string
	d := clusterRenderDepsAt(t, planTown(t), io.Discard)
	d.runHelm = func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := strings.Join(append([]string{name}, args...), " ")
		calls = append(calls, call)
		if len(args) == 0 || args[0] != "template" {
			return nil, errors.New("planted non-read call: " + call)
		}
		return []byte(sbxEngineHelmOutput), nil
	}
	if err := runTownClusterPlan(context.Background(), d, planKubectl(t), &bytes.Buffer{}, planOut(t), planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("the plan failed under a runner that fails every non-read call: %v", err)
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "helm template ") {
			t.Errorf("the plan ran %q, want only the read helm template", c)
		}
	}
}

// TestClusterShapePlanIdRefusesAndFailsClosed: the refusals the plan makes, the
// render's among them, each end non-zero and print no id, so an id on the screen
// always names a rendered set.
func TestClusterShapePlanIdRefusesAndFailsClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T) (clusterRenderDeps, string)
		want  string
	}{
		{"the town cannot be found", func(t *testing.T) (clusterRenderDeps, string) {
			d := clusterRenderDepsAt(t, t.TempDir(), io.Discard)
			d.findTown = func() (string, error) { return "", errors.New("no workspace") }
			return d, planOut(t)
		}, "town not found"},
		{"the --out holds another apply set", func(t *testing.T) (clusterRenderDeps, string) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "taken"), nil, 0o644); err != nil {
				t.Fatalf("filling --out: %v", err)
			}
			return clusterRenderDepsAt(t, planTown(t), io.Discard), dir
		}, "is not empty"},
		{"a manifest cannot be written", func(t *testing.T) (clusterRenderDeps, string) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			d.writeFile = func(string, []byte) error { return errors.New("disk full") }
			return d, planOut(t)
		}, "disk full"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, dir := tc.setup(t)
			out := &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), d, planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan(%q) = %v, want an error holding %q", dir, err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
		})
	}
}

// townSnapshot maps every entry under root, by its path relative to root, to its
// kind and, for a regular file, the hex SHA-256 of its bytes. Two snapshots are
// equal only if nothing under root was created, removed or rewritten between them.
func townSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			snap[rel] = d.Type().String()
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		snap[rel] = "file " + hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotting the town %s: %v", root, err)
	}
	return snap
}

// TestClusterShapePlanIdWritesNothingOutsideOut: a plan writes into --out and
// nothing else, so every entry and file hash under the town is the same after it,
// and the running values file the live render writes is not touched.
func TestClusterShapePlanIdWritesNothingOutsideOut(t *testing.T) {
	t.Parallel()
	town := planTown(t)
	before := townSnapshot(t, town)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, town, io.Discard), planKubectl(t), &bytes.Buffer{}, planOut(t), planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	if after := townSnapshot(t, town); !reflect.DeepEqual(after, before) {
		t.Fatalf("the plan changed the town outside --out:\nbefore %v\nafter  %v", before, after)
	}
}

// TestClusterShapePlanIdIncludesTheStaticSet: the recorded run left the static
// set out, and the plan still renders it, so one of the planned files is the
// PriorityClass document. The kind is read from each file's YAML, not its name.
func TestClusterShapePlanIdIncludesTheStaticSet(t *testing.T) {
	t.Parallel()
	town := clusterRenderTestTown(t)
	recorded := clusterRenderFixture(t)
	recorded.includeStatic = false
	if err := saveRenderFlags(renderFlagsPathIn(town), recorded); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	dir := planOut(t)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, town, io.Discard), planKubectl(t), &bytes.Buffer{}, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	for _, f := range planFilesIn(t, dir) {
		var head struct {
			Kind string `yaml:"kind"`
		}
		if err := yaml.Unmarshal(f.Data, &head); err != nil {
			t.Fatalf("decoding the planned file %s: %v", f.Name, err)
		}
		if head.Kind == "PriorityClass" {
			return
		}
	}
	t.Fatalf("the plan wrote no PriorityClass document, so the static set is missing from it")
}

// TestClusterShapePlanIdRefusesAnEmptyOut: a plan given no --out is refused by
// the render's --out check before any write, so the error names the missing
// --out, no id is printed, and the town is as it was.
func TestClusterShapePlanIdRefusesAnEmptyOut(t *testing.T) {
	t.Parallel()
	town := planTown(t)
	before := townSnapshot(t, town)
	out := &bytes.Buffer{}
	err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, town, io.Discard), planKubectl(t), out, "", planTestKubeconfigs, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), "--out is required") {
		t.Fatalf("runTownClusterPlan with an empty --out = %v, want the --out is required refusal", err)
	}
	if out.Len() != 0 {
		t.Fatalf("a refused plan printed %q, want nothing", out.String())
	}
	if after := townSnapshot(t, town); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused plan changed the town:\nbefore %v\nafter  %v", before, after)
	}
}

// TestClusterShapePlanStaticRefuses: a static object the plan cannot build into a
// target refuses the plan, which prints no id and writes no plan.json.
func TestClusterShapePlanStaticRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T) (clusterRenderDeps, update.RunFunc)
		want  string
	}{
		{"a static document that names another object", func(t *testing.T) (clusterRenderDeps, update.RunFunc) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			build := d.build
			d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				m, err := build(v)
				if err != nil {
					return m, err
				}
				for i := range m.Static {
					if m.Static[i].Kind == namespaceKind {
						m.Static[i].Name = "planted"
						break
					}
				}
				return m, nil
			}
			return d, planKubectl(t)
		}, "holds a document named"},
		{"a Secret document that names another object", func(t *testing.T) (clusterRenderDeps, update.RunFunc) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			build := d.build
			d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				m, err := build(v)
				if err != nil {
					return m, err
				}
				for i := range m.Static {
					if m.Static[i].Kind == secretKind {
						m.Static[i].Name = "planted"
						break
					}
				}
				return m, nil
			}
			return d, planKubectl(t)
		}, "holds a document named"},
		{"a static Secret that carries data", func(t *testing.T) (clusterRenderDeps, update.RunFunc) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			build := d.build
			d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				m, err := build(v)
				if err != nil {
					return m, err
				}
				for i := range m.Static {
					if m.Static[i].Kind == secretKind {
						m.Static[i].SecretNoData = false
						break
					}
				}
				return m, nil
			}
			// Any cluster read fails, so a plan that read the Secret before
			// refusing would report the read's cause instead of the guard's.
			return d, func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 1, nil
			}
		}, "carries data and was not read"},
		{"a static set that holds one object twice", func(t *testing.T) (clusterRenderDeps, update.RunFunc) {
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			build := d.build
			d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				m, err := build(v)
				if err != nil {
					return m, err
				}
				m.Static = append(m.Static, m.Static[0])
				return m, nil
			}
			// Any cluster read fails, so a plan that read the objects before
			// refusing would report the read's cause instead of the guard's.
			return d, func(context.Context, string, []string, string, ...string) (string, int, error) {
				return "", 1, nil
			}
		}, "compared twice"},
		{"a static object the cluster cannot be read", func(t *testing.T) (clusterRenderDeps, update.RunFunc) {
			kube := planKubectl(t)
			return clusterRenderDepsAt(t, planTown(t), io.Discard), func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if resource, _, ok := planGetOf(name, args); ok && !strings.HasPrefix(resource, "deployment/") {
					return "", 1, nil
				}
				return kube(ctx, dir, env, name, args...)
			}
		}, "could not be read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, kube := tc.setup(t)
			dir, out := planOut(t), &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), d, kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan = %v, want an error holding %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
			}
		})
	}
}

// TestClusterShapePlanStaticGetsOnce: with every static object equal to the
// cluster's, the plan makes one get of each static object, and prints the short id.
func TestClusterShapePlanStaticGetsOnce(t *testing.T) {
	t.Parallel()
	want := map[string]int{}
	for key := range planStaticLive(t) {
		if planOutOfNamespaceSecretOrSA(key) {
			continue
		}
		want[key] = 1
	}
	got := map[string]int{}
	kube := planKubectlStaticEqual(t)
	counting := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if resource, namespace, ok := planGetOf(name, args); ok && !strings.HasPrefix(resource, "deployment/") {
			if _, runner := planRunnerLive(t, resource, namespace); !runner {
				got[planStaticResourceKey(resource, namespace)]++
			}
		}
		return kube(ctx, dir, env, name, args...)
	}
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), counting, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's static gets = %v, want %v", got, want)
	}
	_, short := planID(planListedFiles(t, dir))
	if printed := out.String(); !strings.HasSuffix(printed, "\n"+short+"\n") {
		t.Fatalf("the plan printed %q, want the short id %q last", printed, short)
	}
}

// planLiveAnswer is the live Deployment kubectl prints, with revision annotated
// and resourceVersion set to rv-<revision>, which planWantResourceVersion expects.
// Its pod template spec is an empty object, so the plan can read the live images'
// shape and keeps none; a row that needs a live image to keep answers from the
// rendered file instead (planKubectlRendered).
func planLiveAnswer(t planFailer, resource, revision string) string {
	t.Helper()
	name := strings.TrimPrefix(resource, "deployment/")
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"name":            name,
		"resourceVersion": "rv-" + revision,
		"annotations":     map[string]string{"deployment.kubernetes.io/revision": revision},
	}, "spec": map[string]any{"template": map[string]any{"spec": map[string]any{}}}})
	if err != nil {
		t.Fatalf("encoding the live answer: %v", err)
	}
	return string(body)
}

// planStaticKey is how the fake cluster keys the answer to a static object's get:
// its resource, kind in lower case then /name, and its namespace, empty for a
// cluster-scoped kind.
func planStaticKey(kind, name, namespace string) string {
	return planStaticResourceKey(strings.ToLower(kind)+"/"+name, namespace)
}

// planStaticResourceKey is a static read's resource, kind/name as the drift read
// names it, with its namespace, empty for a cluster-scoped kind.
func planStaticResourceKey(resource, namespace string) string {
	return resource + " " + namespace
}

// planObjectField is doc's field as an object, failing the test when the document
// holds something else there.
func planObjectField(t planFailer, doc map[string]any, key string) map[string]any {
	t.Helper()
	field, ok := doc[key].(map[string]any)
	if !ok {
		t.Fatalf("%q is %T, want an object", key, doc[key])
		return nil
	}
	return field
}

// planStaticLiveOneDrifted is planStaticLive with the live value of the gt-ci
// PriorityClass changed from its rendered 100, so exactly one static object differs.
func planStaticLiveOneDrifted(t *testing.T) map[string]string {
	t.Helper()
	live := planStaticLive(t)
	key := planStaticKey(priorityClassKind, "gt-ci", "")
	var doc map[string]any
	if err := json.Unmarshal([]byte(live[key]), &doc); err != nil {
		t.Fatalf("decoding the live %s: %v", key, err)
	}
	doc["value"] = 101
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encoding the live %s: %v", key, err)
	}
	live[key] = string(body)
	return live
}

// planKubectlAnswering is the plan's cluster read: a get of one Deployment gives
// answer's output and exit, and a get of one static object gives its document as
// planStaticLiveOneDrifted holds it, so one static object differs and the plan
// keeps phase P.
func planKubectlAnswering(t *testing.T, answer func(resource string) (string, int, error)) update.RunFunc {
	t.Helper()
	return planKubectlReading(t, planStaticLiveOneDrifted(t), answer)
}

// planFailer is the part of *testing.T the shared plan fake refuses a non-get
// call through, so a row can drive that refusal with a recording reporter.
type planFailer interface {
	Helper()
	Fatalf(format string, args ...any)
}

// planKubectlReading is the plan's cluster read with static as the answer to each
// static object's get, keyed as planStaticLive keys it. A server-side dry run
// succeeds; a client dry run and an auth can-i answer as a cluster that allows the
// apply; any other call fails the test.
func planKubectlReading(t planFailer, static map[string]string, answer func(resource string) (string, int, error)) update.RunFunc {
	t.Helper()
	return func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
		if _, _, ok := planDryRunOf(name, args); ok {
			return "deployment.apps/daemon configured (server dry run)", 0, nil
		}
		if _, _, ok := planDiffOf(name, args); ok {
			return "", 0, nil
		}
		if planClientDryRunOf(name, args) {
			return "", 0, nil
		}
		if planCanIOf(name, args) {
			return "yes", 0, nil
		}
		if _, _, secret, ok := planSecretGetOf(name, args); ok {
			return planSecretTable(secret), 0, nil
		}
		resource, namespace, ok := planGetOf(name, args)
		if !ok {
			t.Fatalf("the plan ran %s %q, want only a get or a server-side dry run", name, args)
			return "", 0, nil // a recording reporter returns where *testing.T does not
		}
		if live, ok := planRunnerLive(t, resource, namespace); ok {
			return live, 0, nil
		}
		// Any other ConfigMap or claim, or a runner object outside forgejo, is refused, never answered absent.
		if _, runner := planRunnerLive(t, resource, planRunnerNamespace); runner || strings.HasPrefix(resource, "configmap/") || strings.HasPrefix(resource, "persistentvolumeclaim/") {
			t.Fatalf("the plan read %s in namespace %q, which is no forgejo runner object", resource, namespace)
			return "", 0, nil
		}
		if strings.HasPrefix(resource, "deployment/") {
			return answer(resource)
		}
		return static[planStaticResourceKey(resource, namespace)], 0, nil
	}
}

// planSecretTable is a held Secret's get answer: the metadata table naming it.
func planSecretTable(name string) string {
	return "NAME   TYPE     DATA   AGE\n" + name + "   Opaque   1      1d\n"
}

// planSecretGetOf reads a call as the plan's Secret get: kubeconfig, namespace
// and name; ok is false for any other.
func planSecretGetOf(name string, args []string) (kubeconfig, namespace, secret string, ok bool) {
	if name != "kubectl" || len(args) != 7 || args[0] != "--kubeconfig" ||
		args[2] != "-n" || args[4] != "get" || args[5] != "secret" {
		return "", "", "", false
	}
	return args[1], args[3], args[6], true
}

// planKubectlRecording is kube with every server-side dry run's file and
// kubeconfig recorded in dry, answered as a success.
func planKubectlRecording(kube update.RunFunc, dry map[string]string) update.RunFunc {
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if file, kubeconfig, ok := planDryRunOf(name, args); ok {
			dry[file] = kubeconfig
			return "deployment.apps/daemon configured (server dry run)", 0, nil
		}
		if _, _, ok := planDiffOf(name, args); ok {
			return "", 0, nil
		}
		return kube(ctx, dir, env, name, args...)
	}
}

// planDryRunOf reads a call as the plan's server-side dry run of a file, and the
// kubeconfig it carries; ok is false for any other call. --server-side may follow
// --dry-run=server.
func planDryRunOf(name string, args []string) (file, kubeconfig string, ok bool) {
	if name != "kubectl" || (len(args) != 6 && len(args) != 7) || args[0] != "--kubeconfig" ||
		args[2] != "apply" || args[3] != "--dry-run=server" {
		return "", "", false
	}
	rest := args[4:]
	if len(rest) == 3 && rest[0] == "--server-side" {
		rest = rest[1:]
	}
	if len(rest) != 2 || rest[0] != "-f" {
		return "", "", false
	}
	return rest[1], args[1], true
}

// planDiffOf reads a call as the plan's server-side diff of a file, and the
// kubeconfig it carries; ok is false for any other call.
func planDiffOf(name string, args []string) (file, kubeconfig string, ok bool) {
	if name != "kubectl" || len(args) != 5 || args[0] != "--kubeconfig" || args[2] != "diff" || args[3] != "-f" {
		return "", "", false
	}
	return args[4], args[1], true
}

// planClientDryRunOf reads a call as the plan's client dry run of a file; false for
// any other call.
func planClientDryRunOf(name string, args []string) bool {
	return name == "kubectl" && len(args) == 6 && args[0] == "--kubeconfig" && args[2] == "apply" &&
		args[3] == "--dry-run=client" && args[4] == "-f"
}

// planCanIOf reads a call as the plan's auth can-i create check on a resource in a
// namespace; false for any other call.
func planCanIOf(name string, args []string) bool {
	return name == "kubectl" && len(args) == 8 && args[0] == "--kubeconfig" && args[2] == "auth" &&
		args[3] == "can-i" && args[4] == "create" && args[6] == "-n"
}

// planDiffAnnotation is a diff that changes only a Deployment's last-applied
// annotation, planDiffAdoption one that adds an annotations map holding only that
// annotation to an object with none, and planDiffSpec one that changes its replicas.
const (
	planDiffAnnotation = "-    kubectl.kubernetes.io/last-applied-configuration: |\n-      {\"rev\":\"1\"}\n+    kubectl.kubernetes.io/last-applied-configuration: |\n+      {\"rev\":\"2\"}"
	planDiffAdoption   = "+  annotations:\n+    kubectl.kubernetes.io/last-applied-configuration: |\n+      {\"rev\":\"2\"}"
	planDiffSpec       = "-  replicas: 1\n+  replicas: 2"
)

// planGuardCall passes a get (with or without a leading --kubeconfig), a Secret get,
// a server-side dry run or a diff; any other call is reported through report and refused.
func planGuardCall(report func(format string, args ...any), name string, args []string) error {
	_, _, dry := planDryRunOf(name, args)
	_, _, diff := planDiffOf(name, args)
	_, _, _, secret := planSecretGetOf(name, args)
	_, _, get := planGetOf(name, args)
	if dry || diff || secret || get {
		return nil
	}
	call := strings.Join(append([]string{name}, args...), " ")
	report("the plan made cluster call %q, want only a get, a server-side dry run or a diff", call)
	return errors.New("planted non-get call: " + call)
}

// planGetOf reads a call as the drift read's get: its resource and namespace, empty
// when cluster-scoped. ok is false for any other call, which the fake fails on.
func planGetOf(name string, args []string) (resource, namespace string, ok bool) {
	// A read may name its kubeconfig before the verb; the resource is the same.
	if name == "kubectl" && len(args) >= 2 && args[0] == "--kubeconfig" {
		args = args[2:]
	}
	if name != "kubectl" || len(args) < 2 || args[0] != "get" {
		return "", "", false
	}
	cluster, known := planKindScope(args[1])
	switch {
	case known && cluster && len(args) == 5 && args[2] == "--ignore-not-found" && args[3] == "-o" && args[4] == "json":
		return args[1], "", true
	case known && !cluster && len(args) == 7 && args[2] == "-n" && args[4] == "--ignore-not-found" && args[5] == "-o" && args[6] == "json":
		return args[1], args[3], true
	}
	return "", "", false
}

// planKindScope is whether a kind/name resource is cluster-scoped, and whether its kind is one the reads name.
func planKindScope(resource string) (cluster, known bool) {
	kind, _, named := strings.Cut(resource, "/")
	// A Secret is namespaced, and the plan reads it although the drift compare's
	// static kinds do not name it.
	if named && kind == strings.ToLower(secretKind) {
		return false, true
	}
	for k, scoped := range staticTargetKinds {
		if named && strings.ToLower(k) == kind {
			return scoped, true
		}
	}
	// A Deployment, a CronJob, a ConfigMap and a claim are the drift read's other gets,
	// besides the static objects: each is namespaced, and the fake answers them from its
	// own answer, not the static set.
	return false, named && (kind == "deployment" || kind == "cronjob" || kind == "configmap" || kind == "persistentvolumeclaim")
}

// TestClusterShapePlanStaticDiffersKeepsPhasePFakeShape: the fake fails any call but the drift read's get.
func TestClusterShapePlanStaticDiffersKeepsPhasePFakeShape(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		args      []string
		ok        bool
		namespace string
	}{
		{"a cluster-scoped get", []string{"get", "priorityclass/gt-ci", "--ignore-not-found", "-o", "json"}, true, ""},
		{"a namespaced get", []string{"get", "role/gt-update", "-n", "gt", "--ignore-not-found", "-o", "json"}, true, "gt"},
		{"a namespaced deployment get", []string{"get", "deployment/daemon", "-n", "gt", "--ignore-not-found", "-o", "json"}, true, "gt"},
		{"a kind the compare does not read", []string{"get", "pod/x", "-n", "gt", "--ignore-not-found", "-o", "json"}, false, ""},
		{"a namespaced get with --namespace", []string{"get", "role/gt-update", "--namespace", "gt", "--ignore-not-found", "-o", "json"}, false, ""},
		{"a namespaced get with no namespace", []string{"get", "role/gt-update", "--ignore-not-found", "-o", "json"}, false, ""},
		{"a cluster-scoped get with a namespace", []string{"get", "priorityclass/gt-ci", "-n", "gt", "--ignore-not-found", "-o", "json"}, false, ""},
		{"a get with yaml output", []string{"get", "priorityclass/gt-ci", "--ignore-not-found", "-o", "yaml"}, false, ""},
	}
	for _, tc := range cases {
		_, namespace, ok := planGetOf("kubectl", tc.args)
		if ok != tc.ok || namespace != tc.namespace {
			t.Errorf("%s: planGetOf = namespace %q, ok %v; want namespace %q, ok %v", tc.name, namespace, ok, tc.namespace, tc.ok)
		}
	}
}

// planFatalRecorder records the fake's refusal instead of ending the test.
type planFatalRecorder struct{ msg string }

func (*planFatalRecorder) Helper() {}

func (r *planFatalRecorder) Fatalf(format string, args ...any) { r.msg = fmt.Sprintf(format, args...) }

// TestClusterShapePlanStaticDiffersKeepsPhasePFakeRefusesNonGet: the shared fake
// fails a call that is neither the drift read's get nor a server-side dry run, so
// a plan reaching the cluster any other way cannot pass the tests built on it.
func TestClusterShapePlanStaticDiffersKeepsPhasePFakeRefusesNonGet(t *testing.T) {
	t.Parallel()
	rec := &planFatalRecorder{}
	kube := planKubectlReading(rec, planStaticLive(t), planRevisionAnswer(t))
	out, code, err := kube(context.Background(), "", nil, "kubectl", "apply", "-f", "-")
	if want := `the plan ran kubectl ["apply" "-f" "-"], want only a get or a server-side dry run`; rec.msg != want {
		t.Fatalf("the fake refused with %q, want %q", rec.msg, want)
	}
	if out != "" || code != 0 || err != nil {
		t.Fatalf("a refused call answered %q, exit %d, err %v; want no answer", out, code, err)
	}
}

// TestPlanKubectlReadingAnswersTheDeferralProbes: the fake answers a client dry run and an auth can-i create as a cluster that allows the apply, and records a --dry-run=none apply as a refused call.
func TestPlanKubectlReadingAnswersTheDeferralProbes(t *testing.T) {
	t.Parallel()
	kube := planKubectl(t)
	ctx := context.Background()
	if out, code, err := kube(ctx, "", nil, "kubectl", "--kubeconfig", "/kube/apply.yaml", "apply", "--dry-run=client", "-f", "x"); out != "" || code != 0 || err != nil {
		t.Fatalf("a client dry run answered %q, exit %d, err %v; want no output, exit 0, no error", out, code, err)
	}
	if out, code, err := kube(ctx, "", nil, "kubectl", "--kubeconfig", "/kube/apply.yaml", "auth", "can-i", "create", "deployments", "-n", "forgejo"); out != "yes" || code != 0 || err != nil {
		t.Fatalf("an auth can-i create answered %q, exit %d, err %v; want yes, exit 0, no error", out, code, err)
	}
	rec := &planFatalRecorder{}
	refused := planKubectlReading(rec, planStaticLive(t), planRevisionAnswer(t))
	refused(ctx, "", nil, "kubectl", "--kubeconfig", "/kube/apply.yaml", "apply", "--dry-run=none", "-f", "x")
	if want := `the plan ran kubectl ["--kubeconfig" "/kube/apply.yaml" "apply" "--dry-run=none" "-f" "x"], want only a get or a server-side dry run`; rec.msg != want {
		t.Fatalf("the fake refused %q, want %q", rec.msg, want)
	}
}

// TestClusterShapePlanKindScopeKnowsConfigMapAndClaim: a ConfigMap and a claim are namespaced kinds the fake knows.
func TestClusterShapePlanKindScopeKnowsConfigMapAndClaim(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"configmap/forgejo-runner-config", "persistentvolumeclaim/forgejo-runner-dind"} {
		if cluster, known := planKindScope(resource); cluster || !known {
			t.Errorf("planKindScope(%q) = cluster %v, known %v; want namespaced and known", resource, cluster, known)
		}
	}
}

// TestClusterShapePlanRunnerLiveAnswersEachObject: planRunnerLive answers each of the eight runner objects and the Forgejo server's Deployment as unchanged.
func TestClusterShapePlanRunnerLiveAnswersEachObject(t *testing.T) {
	t.Parallel()
	for _, resource := range []string{"deployment/forgejo-runner", "deployment/forgejo-runner-aux", "configmap/forgejo-runner-config", "configmap/forgejo-runner-aux-config", "persistentvolumeclaim/forgejo-runner-dind", "persistentvolumeclaim/forgejo-runner-data", "persistentvolumeclaim/forgejo-runner-aux-dind", "persistentvolumeclaim/forgejo-runner-aux-data", "deployment/forgejo"} {
		live, ok := planRunnerLive(t, resource, planRunnerNamespace)
		if !ok {
			t.Errorf("planRunnerLive refused %s, want its answer", resource)
			continue
		}
		var got struct {
			Metadata struct{ Annotations map[string]string } `json:"metadata"`
		}
		if err := json.Unmarshal([]byte(live), &got); err != nil {
			t.Fatalf("decoding the live %s: %v", resource, err)
		}
		name := resource[strings.Index(resource, "/")+1:]
		if rev := got.Metadata.Annotations[planRevisionAnnotation]; strings.HasPrefix(resource, "deployment/") && rev != planRevisionOf(name) {
			t.Errorf("planRunnerLive answered %s at revision %q, want %q", resource, rev, planRevisionOf(name))
		}
	}
}

// TestClusterShapePlanRunnerLiveRefusesUnknownAndWrongNamespace: planRunnerLive refuses an unknown name and a runner object outside namespace forgejo.
func TestClusterShapePlanRunnerLiveRefusesUnknownAndWrongNamespace(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, resource, namespace string }{
		{"an unknown Deployment", "deployment/forgejo-runner-other", planRunnerNamespace},
		{"an unknown ConfigMap", "configmap/forgejo-runner-other", planRunnerNamespace},
		{"an unknown claim", "persistentvolumeclaim/forgejo-runner-other", planRunnerNamespace},
		{"a runner ConfigMap in namespace gt", "configmap/forgejo-runner-config", "gt"},
		{"a runner Deployment with no namespace", "deployment/forgejo-runner", ""},
	}
	for _, tc := range cases {
		if live, ok := planRunnerLive(t, tc.resource, tc.namespace); ok {
			t.Errorf("%s: planRunnerLive answered %q, want a refusal", tc.name, live)
		}
	}
}

// TestClusterShapePlanFakesRenderOnce: two reads through each cached helper leave its render count at one.
func TestClusterShapePlanFakesRenderOnce(t *testing.T) {
	t.Parallel()
	for i := 0; i < 2; i++ {
		planRunnerLive(t, "configmap/forgejo-runner-config", planRunnerNamespace)
		planRenderedLive(t)
		planStaticLive(t)
	}
	if n := planRunnerRuns.Load(); n != 1 {
		t.Errorf("planRunnerLive rendered the runners %d times, want once", n)
	}
	if n := planRenderedRuns.Load(); n != 1 {
		t.Errorf("planRenderedLive rendered the fixture %d times, want once", n)
	}
	if n := planStaticRuns.Load(); n != 1 {
		t.Errorf("planStaticLive decoded the static set %d times, want once", n)
	}
	files, filesErr := planRunnerAndForgejoFiles()
	answers, err := planRunnerAnswers()
	if filesErr != nil || err != nil || len(answers) != len(files) {
		t.Errorf("%d answers for %d rendered runner objects (errors %v, %v), want one each: a repeated key hides an object", len(answers), len(files), filesErr, err)
	}
}

// TestClusterShapePlanRunnerLiveFailsItsCallerOnAnError: a render or decode error reaches the caller as a refusal, never an empty answer.
func TestClusterShapePlanRunnerLiveFailsItsCallerOnAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{"render error", "", "planted render failure"},
		{"decode error", "a: [b", "decoding the rendered runner object bad.yaml"},
		{"metadata not an object", "kind: ConfigMap\nmetadata: 5\n", "want an object"},
		{"encode error", "kind: ConfigMap\nmetadata:\n  name: bad\nvalue: .nan\n", "encoding the live configmap/bad"},
	} {
		load := func() ([]planRunnerFile, error) {
			return []planRunnerFile{{Name: "bad.yaml", Body: []byte(tc.body)}}, nil
		}
		if tc.body == "" {
			load = func() ([]planRunnerFile, error) { return nil, errors.New("planted render failure") }
		}
		rec := &planFatalRecorder{}
		answers := func() (map[string]string, error) { return planRunnerAnswersLoad(load) }
		if live, ok := planRunnerLiveIn(answers, rec, "configmap/forgejo-runner-config", planRunnerNamespace); ok || live != "" || !strings.Contains(rec.msg, tc.want) {
			t.Errorf("%s: live %q, ok %v, refusal %q; want a refusal naming %q", tc.name, live, ok, rec.msg, tc.want)
		}
	}
}

// TestClusterShapePlanRenderedLiveCopiesItsMap: a caller that changes its map does not change the next caller's, and the static cache builds once with equal maps per caller.
func TestClusterShapePlanRenderedLiveCopiesItsMap(t *testing.T) {
	t.Parallel()
	first := planRenderedLive(t)
	key := slices.Sorted(maps.Keys(first))[0] // the fixture renders phase P documents
	want := first[key]
	first[key] = "changed"
	if got := planRenderedLive(t)[key]; got != want {
		t.Errorf("the next call answered %s as %q, want %q: a caller changed the cached map", key, got, want)
	}
	staticFirst, staticSecond := planStaticLive(t), planStaticLive(t)
	if !maps.Equal(staticFirst, staticSecond) {
		t.Errorf("two calls to planStaticLive answered %d and %d entries with different values, want equal maps", len(staticFirst), len(staticSecond))
	}
	staticKey := slices.Sorted(maps.Keys(staticFirst))[0] // the static set adds documents
	staticWant := staticFirst[staticKey]
	staticFirst[staticKey] = "changed"
	if got := planStaticLive(t)[staticKey]; got != staticWant {
		t.Errorf("the next planStaticLive call answered %s as %q, want %q: a caller changed the cached map", staticKey, got, staticWant)
	}
	if n := planStaticRuns.Load(); n != 1 {
		t.Errorf("planStaticLive decoded the static set %d times, want once", n)
	}
}

// TestClusterShapePlanRenderedCacheKeepsAFailure: a failed render is not run again, and a later caller is told it failed.
func TestClusterShapePlanRenderedCacheKeepsAFailure(t *testing.T) {
	t.Parallel()
	var cache planRenderedCache[map[string]string]
	runs := 0
	render := func() map[string]string {
		runs++
		panic("planted render failure")
	}
	func() {
		defer func() {
			if got := recover(); got != "planted render failure" {
				t.Errorf("the first call recovered %v, want the planted failure", got)
			}
		}()
		cache.get(&planFatalRecorder{}, render, maps.Clone)
	}()
	rec := &planFatalRecorder{}
	if live := cache.get(rec, render, maps.Clone); live != nil || runs != 1 || !strings.Contains(rec.msg, "failed in an earlier call") {
		t.Errorf("the next call: live %v, %d renders, refusal %q; want no map, one render and the cached failure", live, runs, rec.msg)
	}
}

// TestClusterShapePlanRunnerReadAnswersOrRefuses: the fake answers a runner read in namespace forgejo and refuses any other ConfigMap, claim or runner name, and answers the Forgejo server's Deployment in namespace forgejo only.
func TestClusterShapePlanRunnerReadAnswersOrRefuses(t *testing.T) {
	t.Parallel()
	static := planStaticLive(t)
	cases := []struct {
		resource, namespace string
		refused             bool
	}{
		{"configmap/forgejo-runner-config", planRunnerNamespace, false},
		{"persistentvolumeclaim/forgejo-runner-aux-data", planRunnerNamespace, false},
		{"deployment/forgejo-runner", planRunnerNamespace, false},
		{"deployment/forgejo", planRunnerNamespace, false},
		{"configmap/forgejo-runner-other", planRunnerNamespace, true},
		{"configmap/forgejo-runner-config", "gt", true},
		{"deployment/forgejo-runner", "gt", true},
		{"deployment/forgejo", "gt", true},
	}
	for _, tc := range cases {
		rec := &planFatalRecorder{}
		kube := planKubectlReading(rec, static, planRevisionAnswer(t))
		out, code, err := kube(context.Background(), "", nil, "kubectl", "get", tc.resource, "-n", tc.namespace, "--ignore-not-found", "-o", "json")
		if refused := rec.msg != ""; refused != tc.refused || (!refused && (out == "" || code != 0 || err != nil)) {
			t.Errorf("%s in %s: the fake refused %q or answered %q, exit %d, err %v; want refused %v", tc.resource, tc.namespace, rec.msg, out, code, err, tc.refused)
		}
	}
}

// planKubeReplaces is kube with the get of resource answered by answer and exit.
func planKubeReplaces(kube update.RunFunc, resource, answer string, exit int) update.RunFunc {
	return func(ctx context.Context, cwd string, env []string, name string, args ...string) (string, int, error) {
		if got, _, ok := planGetOf(name, args); ok && got == resource {
			return answer, exit, nil
		}
		return kube(ctx, cwd, env, name, args...)
	}
}

// planRunnerImageLive is planRunnerLive's answer for the gate runner Deployment
// with its runner container's image replaced by image (empty makes it unreadable).
func planRunnerImageLive(t *testing.T, image string) string {
	t.Helper()
	live, _ := planRunnerLive(t, "deployment/"+forgejorunner.Name, planRunnerNamespace)
	old := `"image":"` + forgejorunner.Image + `"`
	if !strings.Contains(live, old) {
		t.Fatal("the live runner Deployment holds no runner image")
	}
	return strings.Replace(live, old, `"image":"`+image+`"`, 1)
}

// TestClusterPlanRunnerListsChangedObjectsOnly: runner ConfigMaps and the gate
// runner Deployment the cluster holds with other data or image are listed in phase
// W, the gate's before the aux's, in namespace forgejo, and are not refused as an
// image roll; the runner objects the cluster holds as rendered are not listed.
func TestClusterPlanRunnerListsChangedObjectsOnly(t *testing.T) {
	t.Parallel()
	dir := planOut(t)
	kube := planKubectlRendered(t, dir, planStaticLive(t), nil)
	for _, resource := range []string{"configmap/" + runnerConfigMapName, "configmap/forgejo-runner-aux-config"} {
		kube = planKubeReplaces(kube, resource, `{"data":{}}`, 0)
	}
	kube = planKubeReplaces(kube, "deployment/"+forgejorunner.Name, planRunnerImageLive(t, "registry.example.test/changed:1"), 0)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	runners, err := planRunnerFiles(forgejorunner.Build, forgejorunner.YAML)
	if err != nil {
		t.Fatalf("rendering the forgejo runners: %v", err)
	}
	var want, got []string
	for _, r := range runners {
		kind, namespace, name := planFileHead(t, planFile{Name: r.Name, Data: r.Body})
		if kind != "ConfigMap" && (kind != "Deployment" || name != forgejorunner.Name) {
			continue
		}
		if namespace != planRunnerNamespace {
			t.Errorf("the runner %s %s is in namespace %q, want %q", kind, r.Name, namespace, planRunnerNamespace)
		}
		want = append(want, r.Name)
	}
	for _, f := range rec.Files {
		if !slices.ContainsFunc(runners, func(r planRunnerFile) bool { return r.Name == f.Name }) {
			continue
		}
		if f.Phase != planPhaseWorkloads {
			t.Errorf("plan.json phase for the runner object %s = %q, want %q", f.Name, f.Phase, planPhaseWorkloads)
		}
		got = append(got, f.Name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("plan.json lists the runner objects %v, want the changed ConfigMaps and gate Deployment %v in gate then aux order", got, want)
	}
}

// TestClusterPlanForgejoListedOnlyWhenChanged: the Forgejo server's Deployment
// joins phase W as 99-forgejo.yaml only when its image or a rendered field differs.
func TestClusterPlanForgejoListedOnlyWhenChanged(t *testing.T) {
	t.Parallel()
	rendered, err := planForgejoFileFromHosts(k8s.ControlHostsYAML)
	if err != nil {
		t.Fatalf("planForgejoFileFromHosts: %v", err)
	}
	var renderedDoc map[string]any
	if err := yaml.Unmarshal(rendered.Body, &renderedDoc); err != nil {
		t.Fatalf("decoding the rendered 99-forgejo.yaml: %v", err)
	}
	renderedImages, err := planContainerImages(renderedDoc)
	if err != nil {
		t.Fatalf("reading the rendered Forgejo server's images: %v", err)
	}
	renderedImage := renderedImages["containers/forgejo"]
	live, ok := planRunnerLive(t, "deployment/forgejo", planRunnerNamespace)
	if !ok || renderedImage == "" {
		t.Fatalf("the fake or the render answers no deployment/forgejo: answer %v, image %q", ok, renderedImage)
	}
	for _, tc := range []struct {
		name, old, new string
		listed         bool
	}{
		{"unchanged", "", "", false},
		{"the image differs", renderedImage, "registry.example.test/forgejo:changed", true},
		{"a rendered field differs", `"replicas":1`, `"replicas":3`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := planOut(t)
			kube := planKubectlRendered(t, dir, planStaticLive(t), nil)
			if tc.old != "" {
				if !strings.Contains(live, tc.old) {
					t.Fatalf("the live deployment/forgejo holds no %q", tc.old)
				}
				kube = planKubeReplaces(kube, "deployment/forgejo", strings.Replace(live, tc.old, tc.new, 1), 0)
			}
			if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			rec, _ := readPlanRecord(t, dir)
			listed := false
			for _, rf := range rec.Files {
				if rf.Name != "99-forgejo.yaml" {
					continue
				}
				listed = true
				if rf.Phase != planPhaseWorkloads {
					t.Errorf("99-forgejo.yaml phase = %q, want %q", rf.Phase, planPhaseWorkloads)
				}
			}
			if listed != tc.listed {
				t.Fatalf("plan.json lists 99-forgejo.yaml = %v, want %v", listed, tc.listed)
			}
			if !tc.listed {
				return
			}
			for _, f := range planListedFiles(t, dir) {
				if f.Name != "99-forgejo.yaml" {
					continue
				}
				var doc map[string]any
				if err := yaml.Unmarshal(f.Data, &doc); err != nil {
					t.Fatalf("decoding the planned 99-forgejo.yaml: %v", err)
				}
				images, err := planContainerImages(doc)
				if err != nil {
					t.Fatalf("reading the planned Forgejo server's images: %v", err)
				}
				if got := images["containers/forgejo"]; got != renderedImage {
					t.Errorf("the planned 99-forgejo.yaml runs %q, want the rendered image %q", got, renderedImage)
				}
			}
		})
	}
}

// TestClusterPlanRunnerRefusesBeforePlanJSON: a Forbidden or empty runner read, an
// image-less runner Deployment, a failing planRunnerFiles and an unwritable runner
// object each refuse the plan, and no plan.json is written.
func TestClusterPlanRunnerRefusesBeforePlanJSON(t *testing.T) {
	t.Parallel()
	runners, err := planRunnerFiles(forgejorunner.Build, forgejorunner.YAML)
	if err != nil {
		t.Fatalf("rendering the forgejo runners: %v", err)
	}
	for _, tc := range []struct {
		name, resource, answer string
		exit                   int
		deps                   func(clusterRenderDeps) clusterRenderDeps
	}{
		{"a Forbidden runner read", "configmap/" + runnerConfigMapName, "Error from server (Forbidden)", 1, nil},
		{"a runner read with no live object", "configmap/" + runnerConfigMapName, "{}", 0, nil},
		{"a runner Deployment with no image to compare", "deployment/" + forgejorunner.Name, planRunnerImageLive(t, ""), 0, nil},
		{"a failing planRunnerFiles", "", "", 0, func(d clusterRenderDeps) clusterRenderDeps {
			d.runners = func() ([]planRunnerFile, error) { return nil, errors.New("the runner values are unreadable") }
			return d
		}},
		{"a runner object the plan cannot write", "", "", 0, func(d clusterRenderDeps) clusterRenderDeps {
			write := d.writeFile
			d.writeFile = func(path string, data []byte) error {
				if filepath.Base(path) == runners[0].Name {
					return errors.New("disk full")
				}
				return write(path, data)
			}
			return d
		}},
	} {
		dir := planOut(t)
		deps := clusterRenderDepsAt(t, planTown(t), io.Discard)
		if tc.deps != nil {
			deps = tc.deps(deps)
		}
		kube := planKubectlRendered(t, dir, planStaticLive(t), nil)
		if tc.resource != "" {
			kube = planKubeReplaces(kube, tc.resource, tc.answer, tc.exit)
		}
		if err := runTownClusterPlan(context.Background(), deps, kube, io.Discard, dir, planTestKubeconfigs, atomicfile.WriteJSON); err == nil {
			t.Errorf("%s: the plan ran, want a refusal", tc.name)
		}
		if _, err := os.Stat(filepath.Join(dir, planFileName)); !os.IsNotExist(err) {
			t.Errorf("%s: plan.json exists or cannot be checked (%v), want none written", tc.name, err)
		}
	}
}

// TestClusterShapePlanStaticDiffersKeepsPhasePObjectField: a row that changes a
// live object fails the test, not panics, when the field it changes is no object.
func TestClusterShapePlanStaticDiffersKeepsPhasePObjectField(t *testing.T) {
	t.Parallel()
	rec := &planFatalRecorder{}
	if got, want := planObjectField(rec, map[string]any{"metadata": "planted"}, "metadata"), `"metadata" is string, want an object`; got != nil || rec.msg != want {
		t.Fatalf("a string field = %v, refused with %q; want nil and %q", got, rec.msg, want)
	}
	rec.msg = ""
	if got, want := planObjectField(rec, map[string]any{}, "metadata"), `"metadata" is <nil>, want an object`; got != nil || rec.msg != want {
		t.Fatalf("a missing field = %v, refused with %q; want nil and %q", got, rec.msg, want)
	}
}

// TestClusterShapePlanStaticDiffersKeepsPhaseP: a static object that differs from
// the cluster's, of any phase P kind the compare reads, or one it does not hold,
// keeps phase P; a ServiceAccount's difference is its own case.
func TestClusterShapePlanStaticDiffersKeepsPhaseP(t *testing.T) {
	t.Parallel()
	plantedRules := func(_ *testing.T, doc map[string]any) {
		doc["rules"] = []any{map[string]any{"verbs": []any{"planted"}}}
	}
	cases := []struct {
		name, kind, object, namespace string
		change                        func(t *testing.T, doc map[string]any) // nil: the cluster does not hold the object
	}{
		{"a PriorityClass value", priorityClassKind, "gt-ci", "", func(_ *testing.T, doc map[string]any) { doc["value"] = 101 }},
		{"a Namespace name", namespaceKind, "gt-sweeps", "", func(t *testing.T, doc map[string]any) { planObjectField(t, doc, "metadata")["name"] = "planted" }},
		{"a Role's rules", roleKind, "gt-update", "gt", plantedRules},
		{"a ClusterRole's rules", clusterRoleKind, "gt-drift-reader", "", plantedRules},
		{"a ValidatingAdmissionPolicy's spec", validatingPolicyKind, "gt-update-jobs", "", func(t *testing.T, doc map[string]any) { planObjectField(t, doc, "spec")["failurePolicy"] = "Ignore" }},
		{"a PriorityClass the cluster does not hold", priorityClassKind, "gt-ci", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := planStaticKey(tc.kind, tc.object, tc.namespace)
			live := planStaticLive(t)
			if tc.change == nil {
				delete(live, key)
			} else {
				var doc map[string]any
				if err := json.Unmarshal([]byte(live[key]), &doc); err != nil {
					t.Fatalf("decoding the live %s: %v", key, err)
				}
				tc.change(t, doc)
				body, err := json.Marshal(doc)
				if err != nil {
					t.Fatalf("encoding the live %s: %v", key, err)
				}
				live[key] = string(body)
			}
			dir, out := planOut(t), &bytes.Buffer{}
			kube := planKubectlRendered(t, dir, live, nil)
			if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			rec, _ := readPlanRecord(t, dir)
			planned := planWantPlanned(t, planWrittenFiles(t, dir), tc.kind != secretKind)
			if len(rec.Files) != len(planned) {
				t.Fatalf("plan.json lists %d files, want the %d the plan holds", len(rec.Files), len(planned))
			}
			static, counts := planStaticDocs(t), map[string]int{}
			for i, f := range planned {
				want := planWantPhase(t, static, f)
				counts[want]++
				if rec.Files[i].Name != f.Name || rec.Files[i].Phase != want {
					t.Errorf("plan.json file %d = %s in phase %q, want %s in phase %q", i, rec.Files[i].Name, rec.Files[i].Phase, f.Name, want)
				}
			}
			_, short := planID(planned)
			got, resource := out.String(), strings.ToLower(tc.kind)+"/"+tc.object
			phases := fmt.Sprintf("Phases in apply order: W (workloads, %d files)\n", counts[planPhaseWorkloads])
			if counts[planPhaseStatic] > 0 {
				phases = fmt.Sprintf("Phases in apply order: P (static, %d files), then W (workloads, %d files)\n", counts[planPhaseStatic], counts[planPhaseWorkloads])
			}
			if !strings.HasPrefix(got, phases) || !strings.HasSuffix(got, "\n"+short+"\n") || !strings.Contains(got, resource+": ") {
				t.Fatalf("the plan printed %q, want the phases line %q, the compare's line for the changed %s, then the short id %q", got, phases, resource, short)
			}
		})
	}
}

// TestClusterShapePlanDiff: the plan prints the drift compare's line for a
// rendered Deployment field the live object carries differently, after the phases
// and before the short id. spec.replicas is on the compare's reviewed print list,
// so the line carries each side's value.
func TestClusterShapePlanDiff(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	kube := planKubectlRendered(t, dir, planStaticLive(t), func(t *testing.T, doc map[string]any) {
		planObjectField(t, doc, "spec")["replicas"] = 3
	})
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	_, short := planID(planListedFiles(t, dir))
	want := fmt.Sprintf("deployment/%s: spec.replicas: rendered 1, observed 3", k8sdaemon.Name)
	if got := out.String(); !strings.HasPrefix(got, "Phases in apply order: ") || !strings.HasSuffix(got, "\n"+short+"\n") || !strings.Contains(got, "\n"+want+"\n") {
		t.Fatalf("the plan printed %q, want the phases line, then the compare's line %q, then the short id %q", got, want, short)
	}
}

// TestClusterShapePlanDiffRefuses: a get that fails for a Deployment or for a
// static object refuses the plan, naming the object it could not read, printing
// nothing and writing no plan.json.
func TestClusterShapePlanDiffRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fails func(resource string) bool
	}{
		{"a Deployment's read fails", func(resource string) bool { return strings.HasPrefix(resource, "deployment/") }},
		{"a static object's read fails", func(resource string) bool { return !strings.HasPrefix(resource, "deployment/") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out, failed := planOut(t), &bytes.Buffer{}, ""
			rendered := planKubectlRendered(t, dir, planStaticLive(t), nil)
			kube := func(ctx context.Context, name string, env []string, binary string, args ...string) (string, int, error) {
				if resource, _, ok := planGetOf(binary, args); ok && tc.fails(resource) {
					if failed == "" {
						failed = resource
					}
					return "", 1, nil
				}
				return rendered(ctx, name, env, binary, args...)
			}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if err == nil || failed == "" || !strings.Contains(err.Error(), failed) {
				t.Fatalf("runTownClusterPlan = %v, want an error naming the unread %s", err, failed)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
			}
		})
	}
}

// TestClusterShapePlanOutOfNamespaceNotRead: the static Secret and ServiceAccount in
// gt-sweeps, outside the render's namespace, are never read, and each is printed
// once as not planned. The plan lists no phase P file for them.
func TestClusterShapePlanOutOfNamespaceNotRead(t *testing.T) {
	t.Parallel()
	reads := map[string]int{}
	kube := planKubectlStaticEqual(t)
	counting := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if resource, namespace, ok := planGetOf(name, args); ok {
			reads[planStaticResourceKey(resource, namespace)]++
		}
		return kube(ctx, dir, env, name, args...)
	}
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), counting, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	for _, key := range []string{
		planStaticKey(secretKind, "sweep-runner-token", "gt-sweeps"),
		planStaticKey(serviceAccountKind, "sweep-runner", "gt-sweeps"),
	} {
		if n := reads[key]; n != 0 {
			t.Errorf("the plan read %s %d times, want no read of a Secret or ServiceAccount outside the render's namespace", key, n)
		}
	}
	for _, line := range []string{planOmittedSecretLine, planOmittedSweepRunnerLine} {
		if n := strings.Count(out.String(), line+"\n"); n != 1 {
			t.Errorf("the plan printed %q %d times, want it once", line, n)
		}
	}
	rec, _ := readPlanRecord(t, dir)
	for _, rf := range rec.Files {
		if rf.Phase == planPhaseStatic {
			t.Errorf("plan.json lists %s as phase P, want no phase P file for the out-of-namespace objects", rf.Name)
		}
	}
}

// planOutOfNamespaceSecretOrSA reports whether a fake cluster key is a Secret or a
// ServiceAccount outside the render's namespace, the objects the plan never reads.
func planOutOfNamespaceSecretOrSA(key string) bool {
	resource, namespace, _ := strings.Cut(key, " ")
	kind, _, _ := strings.Cut(resource, "/")
	return (kind == "secret" || kind == "serviceaccount") && namespace != k8sdaemon.DefaultNamespace
}

// planStaticLive is the answer the fake cluster gives each static object and each
// of the render's own documents of a phase P kind, keyed by resource and
// namespace: the document as JSON, every declared field in step with the render.
// The Secret is answered too, as its document alone.
func planStaticLive(t *testing.T) map[string]string {
	t.Helper()
	return planStatic.get(t, func() map[string]string { return planBuildStaticLive(t) }, maps.Clone)
}

// planBuildStaticLive builds planStaticLive's map once, adding the decoded static set to the rendered answers.
func planBuildStaticLive(t *testing.T) map[string]string {
	t.Helper()
	planStaticRuns.Add(1)
	static := driftStaticSet(t)
	live := planRenderedLive(t)
	for _, object := range static {
		var doc map[string]any
		if err := yaml.Unmarshal(object.Doc, &doc); err != nil {
			t.Fatalf("decoding the static %s: %v", object.Name, err)
		}
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encoding the static %s: %v", object.Name, err)
		}
		live[planStaticKey(object.Kind, object.Name, object.Namespace)] = string(body)
	}
	return live
}

// planRunnerRuns, planRenderedRuns and planStaticRuns count the builds behind the fake's three caches.
var planRunnerRuns, planRenderedRuns, planStaticRuns atomic.Int32

// planRenderedCache runs a build at most once and keeps a failed one, so a later caller is told and nothing builds again.
type planRenderedCache[T any] struct {
	once     sync.Once
	value    T
	rendered bool
}

// get returns a clone of the built value. A build that did not return refuses every later caller.
func (c *planRenderedCache[T]) get(t planFailer, build func() T, clone func(T) T) T {
	t.Helper()
	c.once.Do(func() {
		c.value = build()
		c.rendered = true
	})
	var zero T
	if !c.rendered {
		t.Fatalf("the fixture build failed in an earlier call and is cached, not run again: see the first failure in this log")
		return zero
	}
	return clone(c.value)
}

var planRendered planRenderedCache[map[string]string]

// planStatic holds planStaticLive's map, built once and cloned to each caller.
var planStatic planRenderedCache[map[string]string]

// planRenderedLive is the answer the fake cluster gives each document of a phase P
// kind the render writes itself, keyed as planStaticKey keys it: the fixture's
// rendered document, so the compare finds nothing.
func planRenderedLive(t *testing.T) map[string]string {
	t.Helper()
	return planRendered.get(t, func() map[string]string { return planRenderRenderedLive(t) }, maps.Clone)
}

// planRenderRenderedLive renders the fixture and keys each phase P document it wrote, as JSON, the way planStaticKey does.
func planRenderRenderedLive(t *testing.T) map[string]string {
	t.Helper()
	planRenderedRuns.Add(1)
	f := clusterRenderFixture(t)
	if err := runClusterRender(clusterRenderTestDeps(t, io.Discard), f); err != nil {
		t.Fatalf("rendering the fixture for the fake cluster: %v", err)
	}
	live := map[string]string{}
	for _, file := range writtenFiles(t, f.out) {
		kind, rest, _ := strings.Cut(file.key, "/")
		namespace, name, _ := strings.Cut(rest, "/")
		if !planPhasePKind(kind) {
			continue
		}
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(file.body), &doc); err != nil {
			t.Fatalf("decoding the rendered %s: %v", file.key, err)
		}
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encoding the rendered %s: %v", file.key, err)
		}
		live[planStaticKey(kind, name, namespace)] = string(body)
	}
	return live
}

// planRevisionOf is the revision the fake cluster holds for a Deployment: a positive
// whole number, as the controller stamps, with a value of its own for each name.
func planRevisionOf(name string) string {
	return strconv.Itoa(int(crc32.ChecksumIEEE([]byte(name))%1000) + 1)
}

// planKubectl answers each Deployment with the revision planRevisionOf gives its
// name, which planWantRevision expects for the rendered Deployment. One static
// object differs, so the plan keeps phase P.
func planKubectl(t *testing.T) update.RunFunc {
	t.Helper()
	return planKubectlAnswering(t, planRevisionAnswer(t))
}

// planKubectlStaticEqual is planKubectl over a cluster whose static objects and
// rendered phase P documents all equal the set, so none differs and the plan omits
// phase P.
func planKubectlStaticEqual(t *testing.T) update.RunFunc {
	t.Helper()
	return planKubectlReading(t, planStaticLive(t), planRevisionAnswer(t))
}

// planKubectlRendered answers each Deployment's read with the Deployment the plan
// rendered into dir, as the cluster reports it: the rendered fields, the revision
// planRevisionOf stamps and rv-<revision>, so the compare finds nothing. Each
// static object's read is answered from static, and mutate changes what a row
// needs to differ.
func planKubectlRendered(t *testing.T, dir string, static map[string]string, mutate func(t *testing.T, doc map[string]any)) update.RunFunc {
	t.Helper()
	return planKubectlReading(t, static, func(resource string) (string, int, error) {
		for _, f := range planFilesIn(t, dir) {
			if planWantDeployment(t, f) != resource {
				continue
			}
			var doc map[string]any
			if err := yaml.Unmarshal(f.Data, &doc); err != nil {
				t.Fatalf("decoding the planned Deployment %s: %v", f.Name, err)
			}
			metadata := planObjectField(t, doc, "metadata")
			revision := planRevisionOf(strings.TrimPrefix(resource, "deployment/"))
			metadata["resourceVersion"] = "rv-" + revision
			if annotations, ok := metadata["annotations"].(map[string]any); ok {
				annotations[planRevisionAnnotation] = revision
			} else {
				metadata["annotations"] = map[string]any{planRevisionAnnotation: revision}
			}
			if mutate != nil {
				mutate(t, doc)
			}
			body, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("encoding the live %s: %v", resource, err)
			}
			return string(body), 0, nil
		}
		t.Fatalf("the plan rendered no %s", resource)
		return "", 0, nil
	})
}

// planPriorityClassLine is the line the compare prints for the fake's one static
// difference: the gt-ci PriorityClass's value, 101 live against the render's 100.
// The path is not on the compare's reviewed print list, so each side prints as the
// first twelve hex digits of the SHA-256 of its JSON and the line says the values
// are hidden.
func planPriorityClassLine() string {
	return "priorityclass/gt-ci: value: rendered sha256:ad5736686512, observed sha256:16dc368a89b4 (values hidden: path not on the reviewed list)"
}

// planRevisionAnswer answers a Deployment's get with the revision planRevisionOf
// gives its name.
func planRevisionAnswer(t *testing.T) func(resource string) (string, int, error) {
	return func(resource string) (string, int, error) {
		return planLiveAnswer(t, resource, planRevisionOf(strings.TrimPrefix(resource, "deployment/"))), 0, nil
	}
}

// planRunnerNamespace is the namespace the forgejo runner's objects are read in.
const planRunnerNamespace = "forgejo"

// planRunnerLive is the cluster's answer to a get of one forgejo runner object or
// the Forgejo server's Deployment in namespace forgejo: each object as
// planRunnerAndForgejoFiles renders it, a Deployment at the revision and resourceVersion the plan expects.
func planRunnerLive(t planFailer, resource, namespace string) (string, bool) {
	return planRunnerLiveIn(planRunnerAnswers, t, resource, namespace)
}

// planRunnerLiveIn is planRunnerLive over the given answers, so an error row can pass failing ones.
func planRunnerLiveIn(answers func() (map[string]string, error), t planFailer, resource, namespace string) (string, bool) {
	t.Helper()
	live, err := answers()
	if err != nil {
		t.Fatalf("%v", err)
		return "", false
	}
	body, ok := live[planStaticResourceKey(resource, namespace)]
	return body, ok
}

// planRunnerAnswers holds the fake's runner answers, rendered once per test binary and only read after that.
var planRunnerAnswers = sync.OnceValues(func() (map[string]string, error) {
	planRunnerRuns.Add(1)
	return planRunnerAnswersLoad(planRunnerAndForgejoFiles)
})

// planRunnerAnswersLoad keys every rendered runner object and the Forgejo server's Deployment as the fake reads it. It decodes them all, so one bad object fails every caller; the nine object names differ, so no key repeats.
func planRunnerAnswersLoad(files func() ([]planRunnerFile, error)) (map[string]string, error) {
	rendered, err := files()
	if err != nil {
		return nil, fmt.Errorf("rendering the forgejo runners: %w", err)
	}
	live := map[string]string{}
	for _, f := range rendered {
		var doc map[string]any
		if err := yaml.Unmarshal(f.Body, &doc); err != nil {
			return nil, fmt.Errorf("decoding the rendered runner object %s: %w", f.Name, err)
		}
		metadata, ok := doc["metadata"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%q is %T, want an object", "metadata", doc["metadata"])
		}
		kind, name := strings.ToLower(fmt.Sprint(doc["kind"])), fmt.Sprint(metadata["name"])
		if kind == "deployment" {
			revision := planRevisionOf(name)
			metadata["resourceVersion"] = "rv-" + revision
			metadata["annotations"] = map[string]any{planRevisionAnnotation: revision}
		}
		body, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("encoding the live %s: %w", kind+"/"+name, err)
		}
		live[planStaticResourceKey(kind+"/"+name, planRunnerNamespace)] = string(body)
	}
	return live, nil
}

// planWantDeployment is the resource a rendered file names when it is a Deployment,
// and none for any other kind.
func planWantDeployment(t *testing.T, f planFile) string {
	t.Helper()
	var head struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(f.Data, &head); err != nil {
		t.Fatalf("decoding the planned file %s: %v", f.Name, err)
	}
	if head.Kind != "Deployment" {
		return ""
	}
	return "deployment/" + head.Metadata.Name
}

// planWantRevision is the revision plan.json records for a rendered file: the
// revision planRevisionOf gives a Deployment's name, and none for any other kind.
func planWantRevision(t *testing.T, f planFile) string {
	t.Helper()
	resource := planWantDeployment(t, f)
	if resource == "" {
		return ""
	}
	return planRevisionOf(strings.TrimPrefix(resource, "deployment/"))
}

// planWantResourceVersion is the resourceVersion plan.json records for a rendered
// file: rv-<revision> for a Deployment, the revision planWantRevision gives it.
func planWantResourceVersion(t *testing.T, f planFile) string {
	t.Helper()
	rev := planWantRevision(t, f)
	if rev == "" {
		return ""
	}
	return "rv-" + rev
}

// TestClusterShapePlanLiveResourceVersion: plan.json records each rendered
// Deployment's resourceVersion beside its revision, and a non-Deployment file
// records none.
func TestClusterShapePlanLiveResourceVersion(t *testing.T) {
	t.Parallel()
	dir := planOut(t)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectl(t), &bytes.Buffer{}, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	files := planFilesIn(t, dir)
	if len(rec.Files) != len(files) {
		t.Fatalf("plan.json lists %d files, want the %d the plan holds", len(rec.Files), len(files))
	}
	recorded := 0
	for i, f := range files {
		want := planWantResourceVersion(t, f)
		if rec.Files[i].ResourceVersion != want {
			t.Errorf("plan.json resourceVersion for %s = %q, want %q", f.Name, rec.Files[i].ResourceVersion, want)
		}
		if want != "" {
			recorded++
			if rec.Files[i].Revision == "" {
				t.Errorf("plan.json records resourceVersion %q for %s with no revision beside it", want, f.Name)
			}
		}
	}
	if recorded == 0 {
		t.Fatal("the plan rendered no Deployment, so no resourceVersion was recorded")
	}
}

// TestClusterShapePlanLiveRevisions: plan.json records each rendered Deployment's
// revision as the cluster reads it, one get per Deployment and no other call.
func TestClusterShapePlanLiveRevisions(t *testing.T) {
	t.Parallel()
	var reads []string
	kube := planKubectlAnswering(t, func(resource string) (string, int, error) {
		reads = append(reads, resource)
		return planLiveAnswer(t, resource, planRevisionOf(strings.TrimPrefix(resource, "deployment/"))), 0, nil
	})
	dir := planOut(t)
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, &bytes.Buffer{}, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	files := planFilesIn(t, dir)
	if len(rec.Files) != len(files) {
		t.Fatalf("plan.json lists %d files, want the %d the plan holds", len(rec.Files), len(files))
	}
	var deployments []string
	for i, f := range files {
		want := planWantRevision(t, f)
		if rec.Files[i].Revision != want {
			t.Errorf("plan.json revision for %s = %q, want %q", f.Name, rec.Files[i].Revision, want)
		}
		if want != "" {
			deployments = append(deployments, planWantDeployment(t, f))
		}
	}
	if len(deployments) == 0 {
		t.Fatal("the plan rendered no Deployment, so no revision was recorded")
	}
	if !reflect.DeepEqual(reads, deployments) {
		t.Fatalf("the plan read %v from the cluster, want one get per rendered Deployment %v", reads, deployments)
	}
}

// TestClusterShapePlanLiveRefusesAndWritesNoPlan: each unreadable, absent or
// revisionless Deployment refuses the plan, which prints no id and writes no plan.json.
func TestClusterShapePlanLiveRefusesAndWritesNoPlan(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		answer func(resource string) (string, int, error)
		want   string
	}{
		{"the live read exits nonzero", func(string) (string, int, error) { return "", 1, nil }, "could not be read"},
		{"the live answer is an empty object", func(string) (string, int, error) { return `{}`, 0, nil }, "has no fields, so it was not read"},
		{"the live object has no revision", func(string) (string, int, error) { return `{"metadata":{}}`, 0, nil }, "has no revision annotation"},
		{"the live object has no resourceVersion", func(string) (string, int, error) {
			return `{"metadata":{"annotations":{"deployment.kubernetes.io/revision":"1"}}}`, 0, nil
		}, "has no resourceVersion"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := planOut(t)
			out := &bytes.Buffer{}
			kube := planKubectlAnswering(t, tc.answer)
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan = %v, want an error holding %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, err := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", err)
			}
		})
	}
	t.Run("a rendered file has no readable kind", func(t *testing.T) {
		t.Parallel()
		_, err := planLiveVersions(context.Background(), planKubectl(t), []byte("kind: ["))
		if err == nil || !strings.Contains(err.Error(), "cannot read a rendered file's kind") {
			t.Fatalf("planLiveVersions = %v, want the unreadable-kind refusal", err)
		}
	})
	t.Run("a rendered file's kind is not a string", func(t *testing.T) {
		t.Parallel()
		_, err := planLiveVersions(context.Background(), planKubectl(t), []byte("kind: {a: b}"))
		if err == nil || !strings.Contains(err.Error(), "has no kind to read") {
			t.Fatalf("planLiveVersions = %v, want the unreadable-kind refusal", err)
		}
	})
}

// TestClusterShapePlanRevisionRefuses: a live Deployment whose revision annotation
// is zero, negative, not a whole number, or missing refuses the plan. The refusal
// names the Deployment the plan read and the value, prints no id and writes no
// plan.json.
func TestClusterShapePlanRevisionRefuses(t *testing.T) {
	t.Parallel()
	annotated := func(revision string) func(string) (string, int, error) {
		return func(resource string) (string, int, error) { return planLiveAnswer(t, resource, revision), 0, nil }
	}
	cases := []struct {
		name   string
		answer func(resource string) (string, int, error)
		want   string
	}{
		{"the revision is zero", annotated("0"), `revision "0", which is not a positive whole number`},
		{"the revision is negative", annotated("-3"), `revision "-3", which is not a positive whole number`},
		{"the revision is not a number", annotated("three"), `revision "three", which is not a positive whole number`},
		{"the revision is a fraction", annotated("1.5"), `revision "1.5", which is not a positive whole number`},
		{"the annotation is missing", func(string) (string, int, error) {
			return `{"metadata":{"resourceVersion":"rv-1"}}`, 0, nil
		}, "has no revision annotation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads []string
			kube := planKubectlAnswering(t, func(resource string) (string, int, error) {
				reads = append(reads, resource)
				return tc.answer(resource)
			})
			dir := planOut(t)
			out := &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if len(reads) == 0 {
				t.Fatal("the plan read no Deployment, so the refusal was never reached")
			}
			if err == nil || !strings.Contains(err.Error(), reads[0]) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan = %v, want an error naming %s and holding %q", err, reads[0], tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
			}
		})
	}
}

// TestClusterShapePlanLiveAbsent: a Deployment the cluster does not hold is a normal
// plan, recorded absent with no revision and no resourceVersion. The read answers
// absent with no output at exit 0; a get that exits nonzero or errors with no
// output is not absent and still refuses.
func TestClusterShapePlanLiveAbsent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		answer  func(resource string) (string, int, error)
		wantErr string
	}{
		{"every Deployment is absent", func(string) (string, int, error) { return "", 0, nil }, ""},
		{"the get exits nonzero with no output", func(string) (string, int, error) { return "", 1, nil }, "could not be read"},
		{"the get errors with no output", func(string) (string, int, error) { return "", 0, errors.New("connection refused") }, "reading the live"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := planOut(t)
			out := &bytes.Buffer{}
			kube := planKubectlAnswering(t, tc.answer)
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("runTownClusterPlan = %v, want an error holding %q", err, tc.wantErr)
				}
				if out.Len() != 0 {
					t.Fatalf("a refused plan printed %q, want nothing", out.String())
				}
				if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
					t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			if strings.TrimSpace(out.String()) == "" {
				t.Fatal("the plan printed no id, want the short id")
			}
			rec, _ := readPlanRecord(t, dir)
			files := planFilesIn(t, dir)
			if len(rec.Files) != len(files) {
				t.Fatalf("plan.json lists %d files, want the %d the plan holds", len(rec.Files), len(files))
			}
			absent := 0
			for i, f := range files {
				got := rec.Files[i]
				if planWantRevision(t, f) == "" {
					if got.Absent || got.Revision != "" || got.ResourceVersion != "" {
						t.Errorf("plan.json for non-Deployment %s = %+v, want no absent mark and no live versions", f.Name, got)
					}
					continue
				}
				absent++
				if !got.Absent || got.Revision != "" || got.ResourceVersion != "" {
					t.Errorf("plan.json for absent Deployment %s = %+v, want absent with no revision and no resourceVersion", f.Name, got)
				}
			}
			if absent == 0 {
				t.Fatal("the plan rendered no Deployment, so no absent record was checked")
			}
		})
	}
}

// TestClusterShapePlanLiveGetOrDryRun: every cluster call the plan makes is a get
// or a server-side dry run, and the runner fails any that is neither, so an apply,
// a patch or a delete would be caught. A Deployment present, absent or unreadable
// makes no other call, and each ends with the outcome its read names.
func TestClusterShapePlanLiveGetOrDryRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		answer  func(resource string) (string, int, error)
		wantErr string
	}{
		{"the Deployment is present", func(resource string) (string, int, error) {
			return planLiveAnswer(t, resource, planRevisionOf(strings.TrimPrefix(resource, "deployment/"))), 0, nil
		}, ""},
		{"the Deployment is absent", func(string) (string, int, error) { return "", 0, nil }, ""},
		{"the Deployment is unreadable", func(string) (string, int, error) { return "", 1, nil }, "could not be read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
				calls = append(calls, strings.Join(append([]string{name}, args...), " "))
				if err := planGuardCall(t.Errorf, name, args); err != nil {
					return "", 1, err
				}
				if _, _, ok := planDryRunOf(name, args); ok {
					return "deployment.apps/daemon configured (server dry run)", 0, nil
				}
				if _, _, ok := planDiffOf(name, args); ok {
					return "", 0, nil
				}
				if _, _, secret, ok := planSecretGetOf(name, args); ok {
					return planSecretTable(secret), 0, nil
				}
				resource, _, _ := planGetOf(name, args)
				return tc.answer(resource)
			}
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			d.runHelm = func(_ context.Context, name string, args ...string) ([]byte, error) {
				if len(args) == 0 || args[0] != "template" {
					return nil, errors.New("planted non-read helm call: " + name + " " + strings.Join(args, " "))
				}
				return []byte(sbxEngineHelmOutput), nil
			}
			err := runTownClusterPlan(context.Background(), d, kube, &bytes.Buffer{}, planOut(t), planTestKubeconfigs, atomicfile.WriteJSON)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("runTownClusterPlan = %v, want an error holding %q", err, tc.wantErr)
			}
			if len(calls) == 0 {
				t.Fatal("the plan made no cluster call, so the read was never exercised")
			}
		})
	}
}

// TestClusterShapePlanLiveGuardRefusesStrayCalls: the guard reports and refuses a
// stray apply or delete, with or without --kubeconfig, and passes a get.
func TestClusterShapePlanLiveGuardRefusesStrayCalls(t *testing.T) {
	t.Parallel()
	get := []string{"get", "deployment/gt-gateway", "-n", "gt", "--ignore-not-found", "-o", "json"}
	for _, tc := range []struct {
		args      []string
		wantStray bool
	}{
		{[]string{"apply", "-f", "x.yaml"}, true},
		{[]string{"--kubeconfig", "/kube/apply.yaml", "apply", "-f", "x.yaml"}, true},
		{[]string{"delete", "deployment/gt-gateway"}, true},
		{[]string{"--kubeconfig", "/kube/apply.yaml", "delete", "deployment/gt-gateway"}, true},
		{get, false},
		{[]string{"--kubeconfig", "/kube/apply.yaml", "diff", "-f", "x.yaml"}, false},
		{append([]string{"--kubeconfig", "/kube/apply.yaml"}, get...), false},
	} {
		var reported []string
		report := func(format string, args ...any) { reported = append(reported, fmt.Sprintf(format, args...)) }
		err := planGuardCall(report, "kubectl", tc.args)
		if (len(reported) > 0) != tc.wantStray || (err != nil) != tc.wantStray {
			t.Errorf("planGuardCall(%v) reported %v, error %v; want reported and refused %t", tc.args, reported, err, tc.wantStray)
		}
	}
}

// TestClusterShapePlanLongText: the command's help says the plan reads the
// cluster's Deployments, the static objects and its own phase P documents with get
// only and writes nothing to any cluster, says it prints the drift compare's lines
// after the phases, says a failed dry run writes no plan.json, says a phase P file
// is listed only when a document other than the static Secret differs, says a
// Secret is compared on its declared fields and never on its data, and no longer
// says that no cluster is contacted.
func TestClusterShapePlanLongText(t *testing.T) {
	t.Parallel()
	long := strings.Join(strings.Fields(townClusterPlanCmd.Long), " ")
	if !strings.Contains(long, "reads the cluster's Deployments, the static objects and its own admission, RBAC, priority class and Namespace documents with get only and writes nothing to any cluster") {
		t.Errorf("Long text = %q, want it to say the plan reads the cluster's Deployments, the static objects and its own admission, RBAC, priority class and Namespace documents with get only and writes nothing to any cluster", long)
	}
	if !strings.Contains(long, "After the phases, the plan prints, in the drift command's form, the compare's lines for the Deployments and the documents that differ from the live cluster") {
		t.Errorf("Long text = %q, want it to say the plan prints the compare's lines for what differs after the phases", long)
	}
	if strings.Contains(long, "never either value") {
		t.Errorf("Long text = %q, says no value is printed, but the compare prints a reviewed path's value", long)
	}
	if !strings.Contains(long, "A dry run that fails for any file ends the plan non-zero, and no plan.json is written") {
		t.Errorf("Long text = %q, want it to say a failed dry run writes no plan.json", long)
	}
	if !strings.Contains(long, "phase P file is listed only when a document other than the static Secret or a ServiceAccount differs") {
		t.Errorf("Long text = %q, want it to say a phase P file is listed only when a document other than the static Secret or a ServiceAccount differs", long)
	}
	if !strings.Contains(long, "A static ServiceAccount in the render's namespace is phase W, whose certificate writes ServiceAccounts there; one in another namespace is left out of plan.json, the id, the phase counts and the dry runs, as a rendered Secret or Pod is. The plan prints one line per omitted object saying it is not planned and is applied by hand") {
		t.Errorf("Long text = %q, want it to say a static ServiceAccount in the render's namespace is phase W and one in another namespace is left out and printed as not planned", long)
	}
	if !strings.Contains(long, "Secret is compared on the fields its document declares and never on its data, which the cluster fills") {
		t.Errorf("Long text = %q, want it to say a Secret is compared on the fields its document declares and never on its data, which the cluster fills", long)
	}
	if strings.Contains(long, "no cluster is contacted") {
		t.Errorf("Long text = %q, still says no cluster is contacted", long)
	}
	if !strings.Contains(long, "a plan that creates an object is not refused as an image roll") {
		t.Errorf("Long text = %q, want it to say a plan that creates an object is not refused as an image roll", long)
	}
}

// TestClusterShapePlanRefuseSecretDocument: a plan holding a Secret document
// deploy/k8s does not review refuses, naming the document, printing nothing and
// writing no plan.json. A Secret reusing the reviewed name with a declared field
// the operator never reviewed refuses too, and one carrying data or stringData
// refuses naming the key and never a value, whatever the shape of that key. The
// reviewed Secret itself, which carries neither, plans.
func TestClusterShapePlanRefuseSecretDocument(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		plant  func(t *testing.T, m *k8sdaemon.Manifests)
		refuse string
		// key is the carried key the refusal must name, and value a planted value
		// it must never name. Both are empty for a refusal that names no key.
		key   string
		value string
	}{
		{
			name: "a Secret document deploy/k8s does not review",
			plant: func(_ *testing.T, m *k8sdaemon.Manifests) {
				m.Static = append(m.Static, k8s.StaticObject{
					APIVersion:   "v1",
					Kind:         secretKind,
					Name:         "planted-secret",
					Namespace:    "gt",
					SecretNoData: true,
					Doc:          []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: planted-secret\n  namespace: gt\ntype: Opaque\n"),
				})
			},
			refuse: "Secret gt/planted-secret",
		},
		{
			name: "the reviewed Secret with a field the operator never reviewed",
			plant: func(t *testing.T, m *k8sdaemon.Manifests) {
				plantReviewedSecretField(t, m, "type", "Opaque")
			},
			refuse: "Secret gt-sweeps/sweep-runner-token",
		},
		{
			name: "the reviewed Secret carrying data the operator never reviewed",
			plant: func(t *testing.T, m *k8sdaemon.Manifests) {
				plantReviewedSecretField(t, m, "data", map[string]any{"token": "ZGVjbGFyZWQ="})
			},
			refuse: "Secret gt-sweeps/sweep-runner-token",
			key:    `data key "token"`,
			value:  "ZGVjbGFyZWQ=",
		},
		{
			name: "the reviewed Secret carrying stringData the operator never reviewed",
			plant: func(t *testing.T, m *k8sdaemon.Manifests) {
				plantReviewedSecretField(t, m, "stringData", map[string]any{"token": "planted-string-data-value"})
			},
			refuse: "Secret gt-sweeps/sweep-runner-token",
			key:    `stringData key "token"`,
			value:  "planted-string-data-value",
		},
		{
			name: "the reviewed Secret whose data is not a name-to-string map",
			plant: func(t *testing.T, m *k8sdaemon.Manifests) {
				plantReviewedSecretField(t, m, "data", "planted-data-not-a-map")
			},
			refuse: "Secret gt-sweeps/sweep-runner-token",
			key:    "carrying data",
			value:  "planted-data-not-a-map",
		},
		{
			name: "the reviewed Secret whose stringData is not a name-to-string map",
			plant: func(t *testing.T, m *k8sdaemon.Manifests) {
				plantReviewedSecretField(t, m, "stringData", []any{"planted-list-value"})
			},
			refuse: "Secret gt-sweeps/sweep-runner-token",
			key:    "carrying stringData",
			value:  "planted-list-value",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := clusterRenderDepsAt(t, planTown(t), io.Discard)
			build := d.build
			d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
				m, err := build(v)
				if err != nil {
					return m, err
				}
				tc.plant(t, &m)
				return m, nil
			}
			dir, out := planOut(t), &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), d, planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if err == nil || !strings.Contains(err.Error(), tc.refuse) || !strings.Contains(err.Error(), "Secrets stay operator-created") {
				t.Fatalf("runTownClusterPlan = %v, want a refusal naming %s and the operator-created rule", err, tc.refuse)
			}
			if tc.key != "" && !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("runTownClusterPlan = %v, want the refusal to name %s", err, tc.key)
			}
			if tc.value != "" && strings.Contains(err.Error(), tc.value) {
				t.Fatalf("the refusal names the value %q, want the key only", tc.value)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
			}
		})
	}
	t.Run("the reviewed Secret itself plans", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
			t.Fatalf("running the plan with the reviewed Secret: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, planFileName)); statErr != nil {
			t.Fatalf("the reviewed Secret's plan wrote no plan.json: %v", statErr)
		}
	})
}

// plantReviewedSecretField sets field to value in the reviewed static Secret's
// document, as a render that reintroduced a field or a value the operator never
// reviewed would. The object keeps SecretNoData true, so only the plan's Secret
// guard can refuse it: the target builder reads it as the cluster-filled Secret.
func plantReviewedSecretField(t *testing.T, m *k8sdaemon.Manifests, field string, value any) {
	t.Helper()
	for i := range m.Static {
		if m.Static[i].Kind != secretKind || m.Static[i].Name != "sweep-runner-token" {
			continue
		}
		var doc map[string]any
		if err := yaml.Unmarshal(m.Static[i].Doc, &doc); err != nil {
			t.Fatalf("decoding the reviewed Secret: %v", err)
		}
		doc[field] = value
		body, err := yaml.Marshal(doc)
		if err != nil {
			t.Fatalf("encoding the changed Secret: %v", err)
		}
		m.Static[i].Doc = body
		return
	}
	t.Fatalf("the render holds no reviewed Secret sweep-runner-token to plant %q on", field)
}

// TestClusterShapePlanRefuseSecretDocAcceptsReviewed: the reviewed static Secret
// carries no data and declares the reviewed fields, so the guard accepts it and
// the plan runs; the plan leaves the Secret out of plan.json and prints it as not
// planned and applied by hand.
func TestClusterShapePlanRefuseSecretDocAcceptsReviewed(t *testing.T) {
	t.Parallel()
	dir, out := planOut(t), &bytes.Buffer{}
	if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	for _, rf := range rec.Files {
		body, err := os.ReadFile(filepath.Join(dir, rf.Name))
		if err != nil {
			t.Fatalf("reading the planned file %s: %v", rf.Name, err)
		}
		if strings.Contains(string(body), "name: sweep-runner-token") {
			t.Errorf("plan.json lists the reviewed Secret as %s, want it left out of the plan", rf.Name)
		}
	}
	if !strings.Contains(out.String(), planOmittedSecretLine) {
		t.Fatalf("the plan printed %q, want %q, so the guard's acceptance was exercised and the Secret named", out.String(), planOmittedSecretLine)
	}
}

// TestClusterShapePlanRefuseSecretDocUnreadableSet: a plan that cannot read the
// static set deploy/k8s reviews refuses, naming the read, printing nothing and
// writing no plan.json: no Secret can be shown reviewed, so the plan fails closed
// rather than pass one.
func TestClusterShapePlanRefuseSecretDocUnreadableSet(t *testing.T) {
	t.Parallel()
	d := clusterRenderDepsAt(t, planTown(t), io.Discard)
	d.reviewedStatic = func() ([]k8s.StaticObject, error) {
		return nil, errors.New("planted: the embedded set cannot be read")
	}
	dir, out := planOut(t), &bytes.Buffer{}
	err := runTownClusterPlan(context.Background(), d, planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), "cannot read the static documents deploy/k8s reviews") {
		t.Fatalf("runTownClusterPlan = %v, want a refusal naming the unreadable reviewed set", err)
	}
	if out.Len() != 0 {
		t.Fatalf("a refused plan printed %q, want nothing", out.String())
	}
	if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
	}
}

// TestClusterShapePlanRefuseSecretDocJudgesDocumentKind: the guard reads the kind
// a document declares, not the object's Kind field: a Secret document labeled
// ConfigMap refuses as a Secret, and the reviewed Secret labeled ConfigMap still
// passes.
func TestClusterShapePlanRefuseSecretDocJudgesDocumentKind(t *testing.T) {
	t.Parallel()
	reviewedDoc := []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: sweep-runner-token\n  namespace: gt-sweeps\ntype: Opaque\n")
	plantedDoc := []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: planted-secret\n  namespace: gt\ntype: Opaque\n")
	reviewed := k8s.StaticObject{Kind: secretKind, Name: "sweep-runner-token", Namespace: "gt-sweeps", Doc: reviewedDoc}
	reviewedAsConfigMap := reviewed
	reviewedAsConfigMap.Kind = "ConfigMap"
	cases := []struct {
		name     string
		static   k8s.StaticObject
		reviewed k8s.StaticObject
		want     string
	}{
		{"a Secret document labeled ConfigMap refuses as a Secret", k8s.StaticObject{Kind: "ConfigMap", Name: "planted-secret", Namespace: "gt", Doc: plantedDoc}, reviewed, "Secret gt/planted-secret"},
		{"a Secret-labeled unreadable document still refuses", k8s.StaticObject{Kind: secretKind, Name: "planted-secret", Namespace: "gt", Doc: []byte("kind: [")}, reviewed, "Secret gt/planted-secret"},
		{"the reviewed Secret labeled ConfigMap still passes", reviewed, reviewedAsConfigMap, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := planUnreviewedStaticSecret([]k8s.StaticObject{tc.static}, func() ([]k8s.StaticObject, error) {
				return []k8s.StaticObject{tc.reviewed}, nil
			})
			if err != nil || got != tc.want {
				t.Fatalf("planUnreviewedStaticSecret = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

// plantMountedSecret answers the render with the daemon Deployment mounting one
// more of the render's own Secrets and returns a reader of its name.
func plantMountedSecret(t *testing.T, d clusterRenderDeps) (clusterRenderDeps, func() string) {
	t.Helper()
	planted := ""
	build := d.build
	d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
		m, err := build(v)
		if err != nil {
			return m, err
		}
		planted = m.Secrets[0].Metadata.Name
		m.Deployment.Spec.Template.Spec.Volumes = append(m.Deployment.Spec.Template.Spec.Volumes,
			k8sdaemon.Volume{Name: "planted-mount", Secret: &k8sdaemon.SecretVolumeSource{SecretName: planted}})
		return m, nil
	}
	return d, func() string { return planted }
}

// TestClusterShapePlanRefuseSecretMissing: a Secret the rendered Deployments mount
// that the cluster does not hold refuses the plan by name, printing nothing and
// writing no plan.json; a get the check could not judge is an error naming it.
func TestClusterShapePlanRefuseSecretMissing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		output string
		exit   int
		runErr error
		want   string
		noRole bool
	}{
		{"the cluster lacks it", "Error from server (NotFound): secrets not found", 1, nil, "does not hold", false},
		{"a get that could not run", "", 0, errors.New("exec: kubectl: not found"), "checking the Secrets", false},
		{"a forbidden get", "Error from server (Forbidden): forbidden", 1, nil, "checking the Secrets", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, planted := plantMountedSecret(t, clusterRenderDepsAt(t, planTown(t), io.Discard))
			if tc.noRole {
				d = planRoleNamesNothing(d)
			}
			base := planKubectl(t)
			var gets [][]string
			kube := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if _, _, secret, ok := planSecretGetOf(name, args); ok {
					gets = append(gets, append([]string(nil), args...))
					if secret == planted() {
						return tc.output, tc.exit, tc.runErr
					}
					return planSecretTable(secret), 0, nil
				}
				return base(ctx, dir, env, name, args...)
			}
			dir, out := planOut(t), &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), d, kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if err == nil || !strings.Contains(err.Error(), planted()) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTownClusterPlan = %v, want a refusal naming %s and %q", err, planted(), tc.want)
			}
			if strings.Contains(err.Error(), "missing") || (tc.want != "does not hold" && strings.Contains(err.Error(), "does not hold")) {
				t.Fatalf("the refusal = %v, want a missing Secret and a Secret it could not judge told apart", err)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
			}
			want := []string{"--kubeconfig", planTestKubeconfigs.applyKubeconfig, "-n", k8sdaemon.DefaultNamespace, "get", "secret"}
			if !slices.ContainsFunc(gets, func(args []string) bool {
				return len(args) == 7 && slices.Equal(args[:6], want) && args[6] == planted()
			}) {
				t.Fatalf("the Secret gets = %q, want the mounted Secret read as %q with no output flag", gets, want)
			}
			if tc.want == "does not hold" && (strings.Contains(err.Error(), "kubectl") || strings.Contains(err.Error(), "--from-file")) {
				t.Fatalf("the refusal = %v, want no per-Secret command line for the person to run", err)
			}
		})
	}
}

// TestClusterShapePlanRefuseSecretMissingRefusals: the mount scan refuses each
// body, spec, volume or Secret name it cannot read, at the plan too; the preflight
// refuses no --apply-kubeconfig or one that is not a path.
func TestClusterShapePlanRefuseSecretMissingRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, doc, want string }{
		{"an unreadable body", "kind: [", "cannot read a rendered file"},
		{"a spec that is not an object", "kind: Deployment\nspec: unreadable", "its spec is not an object"},
		{"volumes that are not a list", "kind: Deployment\nspec:\n  template:\n    spec:\n      volumes: unreadable", "volumes is not a list"},
		{"a volume that is not an object", "kind: Deployment\nspec:\n  template:\n    spec:\n      volumes:\n        - unreadable", "entry is not an object"},
		{"a secret that is not an object", "kind: Deployment\nspec:\n  template:\n    spec:\n      volumes:\n        - secret: unreadable", "secret is not an object"},
		{"a secret naming no Secret", "kind: Deployment\nspec:\n  template:\n    spec:\n      volumes:\n        - secret:\n            optional: true", "names no Secret"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := planMountedSecrets([][]byte{[]byte(tc.doc)}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("planMountedSecrets = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
	t.Run("the walk refuses the plan", func(t *testing.T) {
		t.Parallel()
		d := clusterRenderDepsAt(t, planTown(t), io.Discard)
		render := d.render
		d.render = func(w io.Writer, m k8sdaemon.Manifests) error {
			if err := render(w, m); err != nil {
				return err
			}
			_, err := io.WriteString(w, "\n---\nkind: Deployment\nmetadata:\n  name: planted-unreadable\n  namespace: gt\nspec: unreadable\n")
			return err
		}
		if err := runTownClusterPlan(context.Background(), d, planKubectl(t), &bytes.Buffer{}, planOut(t), planTestKubeconfigs, atomicfile.WriteJSON); err == nil || !strings.Contains(err.Error(), "planted-unreadable") {
			t.Fatalf("runTownClusterPlan = %v, want the unreadable-Deployment refusal", err)
		}
	})
	_, err := planSecretPreflight(context.Background(), planKubectl(t), "", []planMountedSecret{{namespace: "gt", name: "gt-secret"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "--apply-kubeconfig") {
		t.Fatalf("planSecretPreflight with no kubeconfig = %v, want a refusal naming --apply-kubeconfig", err)
	}
	if _, err := planSecretPreflight(context.Background(), planKubectl(t), "-x", []planMountedSecret{{namespace: "gt", name: "gt-secret"}}, nil); err == nil || !strings.Contains(err.Error(), "starts with '-'") {
		t.Fatalf("planSecretPreflight with a kubeconfig that is not a path = %v, want the refusal", err)
	}
}

// planRoleNamesNothing is d with the deployer-secret-names Role naming no Secret.
func planRoleNamesNothing(d clusterRenderDeps) clusterRenderDeps {
	build := d.build
	d.build = func(v k8sdaemon.Values) (k8sdaemon.Manifests, error) {
		m, err := build(v)
		if err == nil {
			m.SecretNamesRole.Rules[0].ResourceNames = nil
		}
		return m, err
	}
	return d
}

// TestClusterShapePlanDefersSecretGrantedByItsRole: a Forbidden Secret the plan's
// deployer-secret-names Role grants is deferred, recorded and printed; a held Secret
// defers nothing, so plan.json has no deferred_secrets key.
func TestClusterShapePlanDefersSecretGrantedByItsRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, output string }{
		{"granted", "Error from server (Forbidden): secrets is forbidden"},
		{"held", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, planted := plantMountedSecret(t, clusterRenderDepsAt(t, planTown(t), io.Discard))
			kube := func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
				if _, _, secret, ok := planSecretGetOf(name, args); ok && secret == planted() && tc.output != "" {
					return tc.output, 1, nil
				}
				return planKubectl(t)(ctx, dir, env, name, args...)
			}
			dir, out := planOut(t), &bytes.Buffer{}
			if err := runTownClusterPlan(context.Background(), d, kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			rec, body := readPlanRecord(t, dir)
			if tc.output == "" {
				if bytes.Contains(body, []byte("deferred_secrets")) {
					t.Fatalf("plan.json = %s, want no deferred_secrets key when no Secret is deferred", body)
				}
				return
			}
			line := fmt.Sprintf("Secret %s in namespace %s: not verified until phase P is applied (this plan's deployer-secret-names Role grants its read)\n", planted(), k8sdaemon.DefaultNamespace)
			if want := []planDeferredSecret{{k8sdaemon.DefaultNamespace, planted()}}; !reflect.DeepEqual(rec.DeferredSecrets, want) || !strings.Contains(out.String(), line) {
				t.Fatalf("plan.json deferred_secrets = %+v and the plan printed %q, want %+v and the line %q", rec.DeferredSecrets, out.String(), want, line)
			}
		})
	}
}

// TestClusterShapePlanGrantedSecretNames: the plan's own deployer-secret-names Role grants
// its named Secrets for get in its namespace only; an unreadable document is an error.
func TestClusterShapePlanGrantedSecretNames(t *testing.T) {
	t.Parallel()
	const grant = "rules:\n  - apiGroups: [\"\"]\n    resources: [secrets]\n    verbs: [get]\n    resourceNames: [gt-b, gt-a]\n"
	role := func(name, namespace, rules string) []byte {
		return []byte("kind: Role\nmetadata:\n  name: " + name + "\n  namespace: " + namespace + "\n" + rules)
	}
	for _, tc := range []struct {
		name   string
		bodies [][]byte
		want   []string
		err    bool
	}{
		{"named", [][]byte{role("deployer-secret-names", "gt", grant)}, []string{"gt-a", "gt-b"}, false},
		{"another namespace", [][]byte{role("deployer-secret-names", "other", grant)}, nil, false},
		{"no get", [][]byte{role("deployer-secret-names", "gt", strings.Replace(grant, "[get]", "[list]", 1))}, nil, false},
		{"unreadable", [][]byte{[]byte("kind: [")}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := planGrantedSecretNames(tc.bodies, "gt")
			if (err != nil) != tc.err || !slices.Equal(got, tc.want) {
				t.Fatalf("planGrantedSecretNames = %q, %v, want %q and an error %t", got, err, tc.want, tc.err)
			}
		})
	}
}

// planTownWithPolecatImage is planTown with a recorded render that carries the
// polecat-image annotation, so a row compares one and rolls it.
func planTownWithPolecatImage(t *testing.T) string {
	t.Helper()
	town := clusterRenderTestTown(t)
	flags := clusterRenderFixture(t)
	flags.polecatImage = clusterRenderPolecatDigest
	if err := saveRenderFlags(renderFlagsPathIn(town), flags); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	return town
}

// planTownWithDashboardImage is planTownWithPolecatImage with the dashboard
// enabled, so the render writes two Deployments and a row can leave one absent
// while the other rolls.
func planTownWithDashboardImage(t *testing.T) string {
	t.Helper()
	town := clusterRenderTestTown(t)
	flags := clusterRenderFixture(t)
	flags.polecatImage = clusterRenderPolecatDigest
	flags.dashboard = true
	if err := saveRenderFlags(renderFlagsPathIn(town), flags); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	return town
}

// planOldImageDigest and planOldPolecatDigest are the images a cluster one roll
// behind the render reports: distinct from the render's, so only an image roll
// differs.
const (
	planOldImageDigest   = "registry.example.test/gastown/daemon@sha256:" + "2222222222222222222222222222222222222222222222222222222222222222"
	planOldPolecatDigest = "registry.example.test/gastown/polecat@sha256:" + "3333333333333333333333333333333333333333333333333333333333333333"
)

// planLiveContainer is the entry named name in the live Deployment document's
// pod template list, failing the test when the document holds none.
func planLiveContainer(t *testing.T, doc map[string]any, list, name string) map[string]any {
	t.Helper()
	pod := planObjectField(t, planObjectField(t, planObjectField(t, doc, "spec"), "template"), "spec")
	entries, ok := pod[list].([]any)
	if !ok {
		t.Fatalf("the live Deployment's %s is %T, want a list", list, pod[list])
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if ok && entry["name"] == name {
			return entry
		}
	}
	t.Fatalf("the live Deployment holds no %s entry %q", list, name)
	return nil
}

// planRollLiveImage changes the live daemon container's image, as a cluster one
// image roll behind the render reports it.
func planRollLiveImage(t *testing.T, doc map[string]any) {
	t.Helper()
	planLiveContainer(t, doc, "containers", k8sdaemon.Name)["image"] = planOldImageDigest
}

// planRollDaemonImage is planRollLiveImage for a render holding more than one
// Deployment: only the daemon's image moves, since the others name no container
// called daemon.
func planRollDaemonImage(t *testing.T, doc map[string]any) {
	t.Helper()
	if metadata, ok := doc["metadata"].(map[string]any); !ok || metadata["name"] != k8sdaemon.Name {
		return
	}
	planRollLiveImage(t, doc)
}

// planRollLivePolecatImage changes the live pod template's polecat-image
// annotation alone, as a live object the render no longer matches reports it.
func planRollLivePolecatImage(t *testing.T, doc map[string]any) {
	t.Helper()
	template := planObjectField(t, planObjectField(t, doc, "spec"), "template")
	metadata := planObjectField(t, template, "metadata")
	annotations, ok := metadata["annotations"].(map[string]any)
	if !ok {
		annotations = map[string]any{}
		metadata["annotations"] = annotations
	}
	annotations[k8sdaemon.PolecatImageAnnotation] = planOldPolecatDigest
}

// planChangeLiveEnv changes the live daemon container's town-root env var, a
// field the drift compare reads, so the plan holds a difference that is not an
// image roll.
func planChangeLiveEnv(t *testing.T, doc map[string]any) {
	t.Helper()
	container := planLiveContainer(t, doc, "containers", k8sdaemon.Name)
	entries, ok := container["env"].([]any)
	if !ok {
		t.Fatalf("the live daemon container's env is %T, want a list", container["env"])
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok || entry["name"] != k8sdaemon.TownRootEnv {
			continue
		}
		entry["value"] = "/planted/town"
		return
	}
	t.Fatalf("the live daemon container names no %s env var", k8sdaemon.TownRootEnv)
}

// TestClusterShapePlanRefuseImageOnly: a plan whose only differences are container
// image digests and the gastown.dev/polecat-image annotation is an image roll the
// update Job owns, so it is refused naming the Job and the Role that runs it,
// printing nothing and writing no plan.json. A plan that also differs in an env
// var, whose images are in step, or that holds a static difference plans: the
// refusal covers an image roll alone.
func TestClusterShapePlanRefuseImageOnly(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(t *testing.T, doc map[string]any)
		refuse bool
	}{
		{"only the image digests differ", planRollLiveImage, true},
		{"only the polecat annotation differs", planRollLivePolecatImage, true},
		{"the images and the polecat annotation differ", func(t *testing.T, doc map[string]any) {
			planRollLiveImage(t, doc)
			planRollLivePolecatImage(t, doc)
		}, true},
		{"an env var also differs", func(t *testing.T, doc map[string]any) {
			planRollLiveImage(t, doc)
			planChangeLiveEnv(t, doc)
		}, false},
		{"the images are in step", func(*testing.T, map[string]any) {}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out := planOut(t), &bytes.Buffer{}
			kube := planKubectlRendered(t, dir, planStaticLive(t), tc.mutate)
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if !tc.refuse {
				if err != nil {
					t.Fatalf("running the plan: %v", err)
				}
				if _, statErr := os.Stat(filepath.Join(dir, planFileName)); statErr != nil {
					t.Fatalf("the plan wrote no plan.json: %v", statErr)
				}
				return
			}
			switch {
			case err == nil:
				t.Fatalf("runTownClusterPlan = nil, want an image-roll refusal naming the gt-update Job")
			case !strings.Contains(err.Error(), "gt-update Job"):
				t.Fatalf("the refusal = %v, want it to name the gt-update Job", err)
			case !strings.Contains(err.Error(), "Role gt-update"):
				t.Fatalf("the refusal = %v, want it to name the Role that runs the Job", err)
			}
			if out.Len() != 0 {
				t.Fatalf("a refused plan printed %q, want nothing", out.String())
			}
			if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
			}
		})
	}
	t.Run("one Deployment is absent while another rolls", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		base := planKubectlRendered(t, dir, planStaticLive(t), planRollDaemonImage)
		kube := func(ctx context.Context, workdir string, env []string, name string, args ...string) (string, int, error) {
			if resource, _, ok := planGetOf(name, args); ok && resource == "deployment/"+k8sdaemon.DashboardName {
				return "", 0, nil
			}
			return base(ctx, workdir, env, name, args...)
		}
		if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithDashboardImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
			t.Fatalf("running the plan with an absent Deployment and an image roll: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, planFileName)); statErr != nil {
			t.Fatalf("the plan wrote no plan.json: %v", statErr)
		}
	})
	t.Run("a static object also differs", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		kube := planKubectlRendered(t, dir, planStaticLiveOneDrifted(t), planRollLiveImage)
		if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
			t.Fatalf("running the plan with a static difference and an image roll: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, planFileName)); statErr != nil {
			t.Fatalf("the plan wrote no plan.json: %v", statErr)
		}
	})
}

// TestClusterShapePlanCreatedObjectIsNoImageRoll: an image-only plan whose listed
// non-Deployment file the dry run reports created proceeds, keeping the live image
// and writing plan.json; a failed dry run or missing kubeconfig refuses and writes none.
func TestClusterShapePlanCreatedObjectIsNoImageRoll(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		flags     planFlags
		output    string
		exit      int
		runErr    error
		proceed   bool
		wantError string
	}{
		{"the claim is created", planTestKubeconfigs, "persistentvolumeclaim/" + k8sdaemon.TownStateClaim + " created (server dry run)", 0, nil, true, ""},
		{"the claim's dry run fails", planTestKubeconfigs, "error: forbidden", 1, nil, false, "server-side dry run"},
		{"no apply kubeconfig", planFlags{policyKubeconfig: "/kube/policy.yaml"}, "", 0, nil, false, "--apply-kubeconfig"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, out := planOut(t), &bytes.Buffer{}
			base := planKubectlRendered(t, dir, planStaticLive(t), planRollLiveImage)
			kube := func(ctx context.Context, workdir string, env []string, name string, args ...string) (string, int, error) {
				if file, _, ok := planDryRunOf(name, args); ok && strings.Contains(filepath.Base(file), "persistentvolumeclaim") {
					return tc.output, tc.exit, tc.runErr
				}
				return base(ctx, workdir, env, name, args...)
			}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard), kube, out, dir, tc.flags, atomicfile.WriteJSON)
			_, statErr := os.Stat(filepath.Join(dir, planFileName))
			if tc.proceed {
				if err != nil || statErr != nil || !strings.Contains(out.String(), planOldImageDigest) {
					t.Fatalf("runTownClusterPlan = %v, plan.json %v, output %q; want the plan with the kept live image and plan.json", err, statErr, out.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || out.Len() != 0 || !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("runTownClusterPlan = %v, printing %q, plan.json stat %v; want the error %q, no output and no plan.json", err, out.String(), statErr, tc.wantError)
			}
		})
	}
}

// TestClusterShapePlanPlansLiveImages: a plan holding a second difference keeps the
// live image the daemon Deployment runs, in the file it lists and plan.json's digest,
// and prints the kept line before the differences; an image-only plan is refused
// before any file is rewritten, and a failed kept-image write writes no plan.json.
func TestClusterShapePlanPlansLiveImages(t *testing.T) {
	t.Parallel()
	rollAndDiffer := func(t *testing.T, doc map[string]any) {
		planRollLiveImage(t, doc)
		planChangeLiveEnv(t, doc)
	}
	t.Run("a kept image with a second difference", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		kube := planKubectlRendered(t, dir, planStaticLive(t), rollAndDiffer)
		if err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
			t.Fatalf("running the plan: %v", err)
		}
		rec, _ := readPlanRecord(t, dir)
		kept := fmt.Sprintf(planKeptImageFormat, "Deployment", k8sdaemon.DefaultNamespace, k8sdaemon.Name, "containers/"+k8sdaemon.Name, planOldImageDigest)
		for i, f := range planListedFiles(t, dir) {
			if planWantDeployment(t, f) != "deployment/"+k8sdaemon.Name {
				continue
			}
			sum := sha256.Sum256(f.Data)
			if !bytes.Contains(f.Data, []byte(planOldImageDigest)) || rec.Files[i].SHA256 != hex.EncodeToString(sum[:]) {
				t.Errorf("plan.json's %s digest %q does not carry the live image %s", f.Name, rec.Files[i].SHA256, planOldImageDigest)
			}
			if at := strings.Index(out.String(), kept); at < 0 || at > strings.Index(out.String(), "deployment/"+k8sdaemon.Name+": ") {
				t.Errorf("the plan printed %q, want the kept line %q before the differences", out.String(), kept)
			}
			return
		}
		t.Fatalf("plan.json lists no daemon Deployment, so no kept image was planned")
	})
	t.Run("an image-only plan is still refused", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		kube := planKubectlRendered(t, dir, planStaticLive(t), planRollLiveImage)
		err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
		if err == nil || !strings.Contains(err.Error(), "gt-update Job") || out.Len() != 0 {
			t.Fatalf("runTownClusterPlan = %v, printing %q; want the image-roll refusal and no output", err, out.String())
		}
		for _, f := range planWrittenFiles(t, dir) {
			if planWantDeployment(t, f) == "deployment/"+k8sdaemon.Name && bytes.Contains(f.Data, []byte(planOldImageDigest)) {
				t.Errorf("the refused plan rewrote %s with the live image", f.Name)
			}
		}
		if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
		}
	})
	t.Run("a failed kept-image write writes no plan.json", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		d := clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard)
		write := d.writeFile
		d.writeFile = func(path string, data []byte) error {
			if bytes.Contains(data, []byte(planOldImageDigest)) {
				return errors.New("disk full")
			}
			return write(path, data)
		}
		kube := planKubectlRendered(t, dir, planStaticLive(t), rollAndDiffer)
		err := runTownClusterPlan(context.Background(), d, kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
		if err == nil || !strings.Contains(err.Error(), "disk full") || out.Len() != 0 {
			t.Fatalf("runTownClusterPlan = %v, printing %q; want the failed kept-image write and no output", err, out.String())
		}
		if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
		}
	})
}

// TestClusterShapePlanRefuseImageOnlyRefusals: an image the compare cannot read
// refuses the plan through the plan run itself, so an unreadable image never
// passes as a match.
func TestClusterShapePlanRefuseImageOnlyRefusals(t *testing.T) {
	t.Parallel()
	t.Run("a live container whose image cannot be read", func(t *testing.T) {
		t.Parallel()
		dir, out := planOut(t), &bytes.Buffer{}
		kube := planKubectlRendered(t, dir, planStaticLive(t), func(t *testing.T, doc map[string]any) {
			delete(planLiveContainer(t, doc, "containers", k8sdaemon.Name), "image")
		})
		err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, planTownWithPolecatImage(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
		if err == nil || !strings.Contains(err.Error(), "cannot compare the images") {
			t.Fatalf("runTownClusterPlan = %v, want the unreadable-image refusal", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
		}
	})
}

// TestClusterShapePlanPolecatImage: the plan renders the polecat reference the
// image values file names as the roll does, refusing a recorded reference the values cannot resolve.
func TestClusterShapePlanPolecatImage(t *testing.T) {
	t.Parallel()
	older := "registry.example.test/gastown/polecat@sha256:" + strings.Repeat("9", 64)
	newer := "registry.example.test/gastown/polecat@sha256:" + strings.Repeat("4", 64)
	newPair := imagevalues.Values{Daemon: clusterRenderDaemonDigest, Polecat: newer, Commit: strings.Repeat("a", 40)}
	townFor := func(t *testing.T, recorded string, emptyDir bool) (string, string) {
		t.Helper()
		town, flags := clusterRenderTestTown(t), clusterRenderFixture(t)
		flags.polecatImage = recorded
		dir := flags.dir
		if emptyDir {
			flags.dir, dir = "", filepath.Join(town, "gastown")
			writeClusterRenderManifest(t, dir, clusterRenderSecretsManifest)
		}
		if err := imagevalues.Write(imagevalues.PathIn(dir), newPair); err != nil {
			t.Fatalf("writing the values file: %v", err)
		}
		if err := saveRenderFlags(renderFlagsPathIn(town), flags); err != nil {
			t.Fatalf("recording the render flags: %v", err)
		}
		return town, dir
	}
	remove := func(dir string) error { return os.Remove(imagevalues.PathIn(dir)) }
	writeNoPolecat := func(dir string) error {
		return os.WriteFile(imagevalues.PathIn(dir), []byte("daemon: "+clusterRenderDaemonDigest+"\ncommit: "+strings.Repeat("a", 40)+"\n"), 0o600)
	}
	cases := []struct {
		name, recorded, want string
		emptyDir, refuse     bool
		damage               func(string) error
	}{
		{"a stale recorded reference", older, newer, false, false, nil},
		{"no recorded reference", "", "", false, false, nil},
		{"an empty recorded directory reads town/gastown", older, newer, true, false, nil},
		{"the image values cannot be read", older, "", false, true, remove},
		{"the image values name no polecat image", older, "", false, true, writeNoPolecat},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			town, valuesDir := townFor(t, tc.recorded, tc.emptyDir)
			if tc.damage != nil {
				if err := tc.damage(valuesDir); err != nil {
					t.Fatalf("damaging the image values: %v", err)
				}
			}
			dir, out := planOut(t), &bytes.Buffer{}
			err := runTownClusterPlan(context.Background(), clusterRenderDepsAt(t, town, io.Discard), planKubectl(t), out, dir, planTestKubeconfigs, atomicfile.WriteJSON)
			if tc.refuse {
				if err == nil || !strings.Contains(err.Error(), tc.recorded) || out.Len() != 0 {
					t.Fatalf("runTownClusterPlan = %v, printing %q; want a refusal naming %s and no output", err, out.String(), tc.recorded)
				}
				if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, fs.ErrNotExist) {
					t.Fatalf("plan.json exists or cannot be checked (%v), want none written", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("running the plan: %v", err)
			}
			if !slices.ContainsFunc(planListedFiles(t, dir), func(f planFile) bool {
				return planWantDeployment(t, f) == "deployment/"+k8sdaemon.Name
			}) {
				t.Fatalf("plan.json lists no daemon Deployment")
			}
			annotations := deploymentAnnotations(t, dir)
			if got, ok := annotations[k8sdaemon.PolecatImageAnnotation]; tc.want == "" && ok || tc.want != "" && (!ok || got != tc.want) {
				t.Errorf("daemon annotations = %v, want polecat-image %q", annotations, tc.want)
			}
		})
	}
}
