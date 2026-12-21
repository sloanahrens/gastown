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

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/update"
)

// planDeferKube answers the client dry run with dry (nil passes) and each auth can-i
// with can (nil denies create). Any other call is planKubectl's, which fails the test.
func planDeferKube(t *testing.T, kubeconfig string, dry func() (string, int, error), can func(string) (string, int, error)) update.RunFunc {
	t.Helper()
	kube := planKubectl(t)
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if name == "kubectl" && len(args) >= 6 && args[0] == "--kubeconfig" && args[1] == kubeconfig {
			switch {
			case args[2] == "apply" && dry != nil:
				return dry()
			case args[2] == "apply":
				return "", 0, nil
			case args[2] == "auth" && can != nil:
				return can(args[5])
			case args[2] == "auth":
				return "no", 1, nil
			}
		}
		return kube(ctx, dir, env, name, args...)
	}
}

func TestPlanDeferDryRun(t *testing.T) {
	t.Parallel()
	const kubeconfig = "/etc/kube/phase-w.yaml"
	const networkPolicy = "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: people-eater, namespace: gt}\n"
	const deployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: gt, namespace: gt}\n"
	const deferred = "server-side dry run deferred: the plan's deployer-apply Role grants networking.k8s.io/networkpolicies, applied at phase P"
	grants := map[string]bool{"networking.k8s.io/networkpolicies": true}
	w := planRecordFile{Name: "people-eater.yaml", Phase: planPhaseWorkloads}
	tests := []struct {
		name     string
		file     planRecordFile
		body     string // "" leaves the file unwritten
		grants   map[string]bool
		dry      func() (string, int, error)
		can      func(string) (string, int, error)
		wantText string // "" when not deferred
		wantErr  string
	}{
		{name: "grants cover, dry run passes, create denied", file: w, body: networkPolicy, grants: grants, wantText: deferred},
		{name: "nil grants", file: w, body: networkPolicy},
		{name: "phase P file", file: planRecordFile{Name: "people-eater.yaml", Phase: planPhaseStatic}, body: networkPolicy, grants: grants},
		{name: "kind the grants do not cover", file: w, body: networkPolicy + "---\n" + deployment, grants: grants},
		{name: "client dry run exits 1", file: w, body: networkPolicy, grants: grants, dry: func() (string, int, error) { return "invalid", 1, nil }},
		{name: "auth can-i prints yes", file: w, body: networkPolicy, grants: grants, can: func(string) (string, int, error) { return "yes", 0, nil }},
		{name: "missing file", file: w, grants: grants, wantErr: "cannot read people-eater.yaml"},
		{name: "document does not decode", file: planRecordFile{Name: "policy.yaml", Phase: planPhaseWorkloads}, body: "kind: [\n", grants: grants, wantErr: "policy.yaml: cannot read a rendered document"},
		{name: "client dry run cannot run", file: w, body: networkPolicy, grants: grants, dry: func() (string, int, error) { return "", 0, errors.New("no kubectl") }, wantErr: "the client dry run of people-eater.yaml could not run"},
		{name: "auth can-i run errors", file: w, body: networkPolicy, grants: grants, can: func(string) (string, int, error) { return "", 0, errors.New("no kubectl") }, wantErr: "networkpolicies.networking.k8s.io for people-eater.yaml could not run"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.body != "" {
				if err := os.WriteFile(filepath.Join(dir, tt.file.Name), []byte(tt.body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			text, got, err := planDeferDryRun(t.Context(), planDeferKube(t, kubeconfig, tt.dry, tt.can), kubeconfig, dir, tt.file, tt.grants)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || got || text != "" {
					t.Fatalf("planDeferDryRun() = %q, %v, %v, want an error containing %q", text, got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != (tt.wantText != "") || text != tt.wantText {
				t.Fatalf("planDeferDryRun() = %q, %v, %v, want %q, nil", text, got, err, tt.wantText)
			}
		})
	}
}

// planDeferringKube fails the server-side dry run of file, answers its client dry run
// with clientErr (nil passes) and each auth can-i with a denial, and leaves every other
// call to base. The file's dry run is deferred, or its deferral errors with clientErr.
func planDeferringKube(base update.RunFunc, file string, clientErr error) update.RunFunc {
	apply := planTestKubeconfigs.applyKubeconfig
	return func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if f, _, ok := planDryRunOf(name, args); ok && filepath.Base(f) == file {
			return "error: forbidden: cannot create", 1, nil
		}
		if name == "kubectl" && len(args) > 2 && args[0] == "--kubeconfig" && args[1] == apply {
			switch {
			case args[2] == "apply" && slices.Contains(args, "--dry-run=client"):
				return "", 0, clientErr
			case args[2] == "auth":
				return "no", 1, nil
			}
		}
		return base(ctx, dir, env, name, args...)
	}
}

// planDeferrableFile is the first phase W file the plan's deployer-apply Role grants,
// named by a plan of the fixture that passes every dry run.
func planDeferrableFile(t *testing.T) string {
	t.Helper()
	dir := planOut(t)
	if err := runTownClusterPlan(t.Context(), clusterRenderDepsAt(t, planTown(t), io.Discard), planKubectlRendered(t, dir, planStaticLiveOneDrifted(t), nil), new(bytes.Buffer), dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	var bodies [][]byte
	for _, f := range planWrittenFiles(t, dir) {
		bodies = append(bodies, f.Data)
	}
	grants, err := planApplyGrants(bodies, k8sdaemon.DefaultNamespace)
	if err != nil {
		t.Fatalf("reading the plan's grants: %v", err)
	}
	rec, _ := readPlanRecord(t, dir)
	for _, f := range rec.Files {
		if f.Phase != planPhaseWorkloads {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil {
			t.Fatal(err)
		}
		_, granted, err := planFileGrants(body, grants)
		if err != nil {
			t.Fatalf("reading %s: %v", f.Name, err)
		}
		if granted {
			return f.Name
		}
	}
	t.Fatal("the plan holds no phase W file that its deployer-apply Role grants")
	return ""
}

// TestPlanDeferredDryRunIsTheFilesResult: a phase W file whose server-side dry run fails
// is deferred to phase P when its deferral passes, and a nil grants map keeps the failure.
func TestPlanDeferredDryRunIsTheFilesResult(t *testing.T) {
	t.Parallel()
	const networkPolicy = "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: people-eater, namespace: gt}\n"
	const deferred = "server-side dry run deferred: the plan's deployer-apply Role grants networking.k8s.io/networkpolicies, applied at phase P"
	tests := []struct {
		name     string
		grants   map[string]bool
		wantText string // "" when the file fails
		wantErr  string
	}{
		{name: "grants cover the file", grants: map[string]bool{"networking.k8s.io/networkpolicies": true}, wantText: deferred},
		{name: "nil grants", wantErr: "the server-side dry run of people-eater.yaml failed: kubectl exited 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "people-eater.yaml"), []byte(networkPolicy), 0o600); err != nil {
				t.Fatal(err)
			}
			kubeconfigs := planTestKubeconfigs
			kubeconfigs.applyGrants = tt.grants
			kube := planDeferringKube(planKubectl(t), "people-eater.yaml", nil)
			results, err := planDryRuns(t.Context(), kube, dir, []planRecordFile{{Name: "people-eater.yaml", Phase: planPhaseWorkloads}}, kubeconfigs)
			if err != nil || len(results) != 1 {
				t.Fatalf("planDryRuns = %d results, %v, want the file's result", len(results), err)
			}
			r := results[0]
			if tt.wantErr != "" {
				if r.Err == nil || !strings.Contains(r.Err.Error(), tt.wantErr) || r.Deferred {
					t.Fatalf("result = %+v, want the failure %q", r, tt.wantErr)
				}
				return
			}
			if r.Err != nil || !r.Deferred || r.Output != tt.wantText || r.Change != planChangeSpec || !r.Created {
				t.Fatalf("result = %+v, want the file deferred to phase P with %q", r, tt.wantText)
			}
		})
	}
}

// TestPlanDeferredDryRunErrorEndsThePlan: a deferral that errors is that file's failed
// result, so the plan refuses and writes no plan.json.
func TestPlanDeferredDryRunErrorEndsThePlan(t *testing.T) {
	t.Parallel()
	file := planDeferrableFile(t)
	dir := planOut(t)
	kube := planDeferringKube(planKubectlRendered(t, dir, planStaticLiveOneDrifted(t), nil), file, errors.New("no kubectl"))
	err := runTownClusterPlan(t.Context(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, new(bytes.Buffer), dir, planTestKubeconfigs, atomicfile.WriteJSON)
	if err == nil || !strings.Contains(err.Error(), "the client dry run of "+file+" could not run") || !strings.Contains(err.Error(), "so no plan.json was written") {
		t.Fatalf("runTownClusterPlan = %v, want the deferral's error for %s and no plan.json", err, file)
	}
	if _, statErr := os.Stat(filepath.Join(dir, planFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("plan.json: stat = %v, want none", statErr)
	}
}

// TestPlanDeferredDryRunPrintsEachDeferredFile: the plan names each deferred file after
// the phases line, and marks only that file's record.
func TestPlanDeferredDryRunPrintsEachDeferredFile(t *testing.T) {
	t.Parallel()
	file := planDeferrableFile(t)
	dir, out := planOut(t), new(bytes.Buffer)
	kube := planDeferringKube(planKubectlRendered(t, dir, planStaticLiveOneDrifted(t), nil), file, nil)
	if err := runTownClusterPlan(t.Context(), clusterRenderDepsAt(t, planTown(t), io.Discard), kube, out, dir, planTestKubeconfigs, atomicfile.WriteJSON); err != nil {
		t.Fatalf("running the plan: %v", err)
	}
	line := "\nFile " + file + ": server-side dry run deferred until phase " + planPhaseStatic + " is applied (this plan's " + planApplyRole + " Role grants its kind)\n"
	if got := out.String(); strings.Count(got, "server-side dry run deferred") != 1 || !strings.Contains(got, line) {
		t.Fatalf("the plan printed %q, want one line for %s after the phases line", got, file)
	}
	rec, _ := readPlanRecord(t, dir)
	for _, f := range rec.Files {
		if f.DryRunDeferred != (f.Name == file) {
			t.Errorf("%s: dry_run_deferred = %v, want only %s marked", f.Name, f.DryRunDeferred, file)
		}
	}
}
