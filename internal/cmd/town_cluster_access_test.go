package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/taskmap"
	"github.com/steveyegge/gastown/internal/update"
)

func TestClusterAccessNeeds(t *testing.T) {
	t.Parallel()
	pol, app := deployercred.IdentityPolicy, deployercred.IdentityApply
	crud := []string{"get", "create", "patch"}
	workload := []string{"get", "create", "patch", "list", "watch"}
	deployment := "kind: Deployment\nmetadata:\n  name: gt-dashboard\n  namespace: gt\nspec:\n  template:\n    spec:\n      volumes:\n      - name: dolt\n        secret:\n          secretName: gt-dolt-credentials\n"
	tests := []struct {
		name, file, phase, body string
		want                    []clusterAccessEntry
		wantErr                 string
	}{
		{name: "policy object", file: "policy.yaml", phase: planPhaseStatic, body: "kind: ValidatingAdmissionPolicy\nmetadata:\n  name: gt-update-jobs\n", want: []clusterAccessEntry{{Identity: pol, Resource: "validatingadmissionpolicies", Name: "gt-update-jobs", Verbs: crud}}},
		{name: "cluster-scoped object", file: "ns.yaml", phase: planPhaseStatic, body: "kind: Namespace\nmetadata:\n  name: gt\n", want: []clusterAccessEntry{{Identity: pol, Resource: "namespaces", Name: "gt", Verbs: crud}}},
		{name: "deployment with a mounted secret", file: "dashboard.yaml", phase: planPhaseWorkloads, body: deployment, want: []clusterAccessEntry{
			{Identity: app, Namespace: "gt", Resource: "deployments", Name: "gt-dashboard", Verbs: workload},
			{Identity: app, Namespace: "gt", Resource: "secrets", Name: "gt-dolt-credentials", Verbs: []string{"get"}},
		}},
		{name: "unknown kind", file: "in.yaml", phase: planPhaseWorkloads, body: "kind: Ingress\nmetadata:\n  name: gt\n  namespace: gt\n", wantErr: `"Ingress" has no known resource name`},
		{name: "file with no bytes", file: "gone.yaml", phase: planPhaseStatic, wantErr: "gone.yaml has no bytes"},
		{name: "file that does not parse", file: "bad.yaml", phase: planPhaseStatic, body: "kind: [\n", wantErr: "cannot read bad.yaml"},
		{name: "phase that is not a plan phase", file: "x.yaml", phase: "X", body: "kind: Namespace\nmetadata:\n  name: gt\n", wantErr: `phase "X"`},
		{name: "object with no name", file: "ns.yaml", phase: planPhaseStatic, body: "kind: Namespace\nmetadata: {}\n", wantErr: "has no name"},
		{name: "namespaced object with no namespace", file: "svc.yaml", phase: planPhaseWorkloads, body: "kind: Service\nmetadata:\n  name: gt-dashboard\n", wantErr: "names no namespace"},
		{name: "cluster-scoped object naming a namespace", file: "ns.yaml", phase: planPhaseStatic, body: "kind: Namespace\nmetadata:\n  name: gt\n  namespace: gt\n", wantErr: "names namespace"},
		{name: "deployment whose spec cannot be read", file: "d.yaml", phase: planPhaseWorkloads, body: "kind: Deployment\nmetadata:\n  name: gt-dashboard\n  namespace: gt\n", wantErr: "its spec is not an object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var bodies map[string][]byte
			if tt.body != "" {
				bodies = map[string][]byte{tt.file: []byte(tt.body)}
			}
			got, err := clusterAccessNeeds([]planRecordFile{{Name: tt.file, Phase: tt.phase}}, bodies)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("clusterAccessNeeds error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("clusterAccessNeeds: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("clusterAccessNeeds = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// clusterAccessRefusing answers no to the one "verb resource/name" it names, and yes to every other check.
func clusterAccessRefusing(refused string) update.RunFunc {
	return func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
		if args[4]+" "+args[5] == refused {
			return "no", 1, nil
		}
		return "yes", 0, nil
	}
}

func TestClusterAccessCheckPrintsRefusedEntry(t *testing.T) {
	t.Parallel()
	entries := []clusterAccessEntry{
		{Identity: deployercred.IdentityApply, Namespace: "gt", Resource: "deployments", Name: "gt-dashboard", Verbs: []string{"get", "patch"}},
		{Identity: deployercred.IdentityPolicy, Resource: "namespaces", Name: "gt", Verbs: []string{"get"}},
	}
	var out bytes.Buffer
	err := clusterAccessCheck(context.Background(), clusterAccessRefusing("patch deployments/gt-dashboard"), &out, "admin.kubeconfig", entries)
	if err == nil || out.String() != "refused: gt-deployer-apply may not patch deployments/gt-dashboard in namespace gt\n" {
		t.Errorf("clusterAccessCheck error = %v, output %q: want an error and only the refused line", err, out.String())
	}
}

func TestClusterAccessCheckPrintsRefusedClusterScopedEntry(t *testing.T) {
	t.Parallel()
	var asked []string
	kube := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
		asked = args
		return "no", 1, nil
	}
	entries := []clusterAccessEntry{{Identity: deployercred.IdentityPolicy, Resource: "namespaces", Name: "gt", Verbs: []string{"get"}}}
	var out bytes.Buffer
	err := clusterAccessCheck(context.Background(), kube, &out, "admin.kubeconfig", entries)
	want := "refused: " + string(deployercred.IdentityPolicy) + " may not get namespaces/gt\n"
	if err == nil || out.String() != want {
		t.Errorf("clusterAccessCheck error = %v, output %q: want an error and %q", err, out.String(), want)
	}
	wantArgs := []string{"--kubeconfig", "admin.kubeconfig", "auth", "can-i", "get", "namespaces/gt", "--as", string(deployercred.IdentityPolicy), "--as-group", "gt-deployers"}
	if !reflect.DeepEqual(asked, wantArgs) {
		t.Errorf("kubectl args = %q, want %q", asked, wantArgs)
	}
}

func TestClusterAccessCheckRefusesFlagShapedValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, want string
		entry      clusterAccessEntry
	}{
		{name: "flag as name", want: "--all-namespaces", entry: clusterAccessEntry{Identity: deployercred.IdentityApply, Namespace: "gt", Resource: "deployments", Name: "--all-namespaces", Verbs: []string{"get"}}},
		{name: "flag as namespace", want: "-A", entry: clusterAccessEntry{Identity: deployercred.IdentityApply, Namespace: "-A", Resource: "deployments", Name: "gt-dashboard", Verbs: []string{"get"}}},
		{name: "flag as resource", want: "-s", entry: clusterAccessEntry{Identity: deployercred.IdentityApply, Namespace: "gt", Resource: "-s", Name: "gt-dashboard", Verbs: []string{"get"}}},
		{name: "flag as verb", want: "-A", entry: clusterAccessEntry{Identity: deployercred.IdentityApply, Namespace: "gt", Resource: "deployments", Name: "gt-dashboard", Verbs: []string{"-A"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			kube := func(_ context.Context, _ string, _ []string, _ string, _ ...string) (string, int, error) {
				asked++
				return "yes", 0, nil
			}
			err := clusterAccessCheck(context.Background(), kube, io.Discard, "admin.kubeconfig", []clusterAccessEntry{tt.entry})
			if err == nil || !strings.Contains(err.Error(), tt.want) || asked != 0 {
				t.Errorf("clusterAccessCheck error = %v after %d kubectl calls: want one containing %q and no call", err, asked, tt.want)
			}
		})
	}
}

func TestClusterAccessCheckAsksByImpersonation(t *testing.T) {
	t.Parallel()
	var asked []string
	kube := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
		asked = args
		return "yes", 0, nil
	}
	entries := []clusterAccessEntry{{Identity: deployercred.IdentityApply, Namespace: "gt", Resource: "deployments", Name: "gt-dashboard", Verbs: []string{"patch"}}}
	if err := clusterAccessCheck(context.Background(), kube, io.Discard, "admin.kubeconfig", entries); err != nil {
		t.Fatalf("clusterAccessCheck: %v", err)
	}
	want := []string{"--kubeconfig", "admin.kubeconfig", "auth", "can-i", "patch", "deployments/gt-dashboard", "--as", "gt-deployer-apply", "--as-group", "gt-deployers", "-n", "gt"}
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("kubectl args = %q, want %q", asked, want)
	}
}

func TestClusterAccessCheckRefusesUnreadableAnswer(t *testing.T) {
	t.Parallel()
	entries := []clusterAccessEntry{{Identity: deployercred.IdentityApply, Resource: "namespaces", Name: "gt", Verbs: []string{"get"}}}
	tests := []struct {
		name, output, wantErr string
		exit                  int
		err                   error
	}{
		{name: "kubectl error text", output: "error: You must be logged in", exit: 1, wantErr: "You must be logged in"},
		{name: "yes with a nonzero exit", output: "yes", exit: 1, wantErr: `"yes"`},
		{name: "neither yes nor no", output: "maybe", wantErr: `"maybe"`},
		{name: "runner error", output: "yes", err: errors.New("exec: kubectl not found"), wantErr: "not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			kube := func(_ context.Context, _ string, _ []string, _ string, _ ...string) (string, int, error) {
				return tt.output, tt.exit, tt.err
			}
			err := clusterAccessCheck(context.Background(), kube, io.Discard, "admin.kubeconfig", entries)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("clusterAccessCheck error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

// TestClusterAccessCheckRefusesUnusableInput holds an empty --kubeconfig and a plan that needs
// nothing to a refusal before kubectl is asked; without each guard the answer would read as clean.
func TestClusterAccessCheckRefusesUnusableInput(t *testing.T) {
	t.Parallel()
	entry := clusterAccessEntry{Identity: deployercred.IdentityPolicy, Resource: "namespaces", Name: "gt", Verbs: []string{"get"}}
	tests := []struct {
		name, kubeconfig, wantErr string
		entries                   []clusterAccessEntry
	}{
		{name: "empty kubeconfig", entries: []clusterAccessEntry{entry}, wantErr: "--kubeconfig is empty"},
		{name: "plan with no entries", kubeconfig: "admin.kubeconfig", wantErr: "needs no permissions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			asked := 0
			kube := func(_ context.Context, _ string, _ []string, _ string, _ ...string) (string, int, error) {
				asked++
				return "yes", 0, nil
			}
			err := clusterAccessCheck(context.Background(), kube, io.Discard, tt.kubeconfig, tt.entries)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || asked != 0 {
				t.Errorf("clusterAccessCheck = %v after %d kubectl calls, want an error containing %q and no call", err, asked, tt.wantErr)
			}
		})
	}
}

// TestRunClusterAccessRefusesUnreadablePlan holds a plan directory with no plan.json to the
// reader's error, with kubectl never asked: without the error return the empty list would pass.
func TestRunClusterAccessRefusesUnreadablePlan(t *testing.T) {
	t.Parallel()
	asked := 0
	kube := func(_ context.Context, _ string, _ []string, _ string, _ ...string) (string, int, error) {
		asked++
		return "yes", 0, nil
	}
	err := runTownClusterAccess(context.Background(), kube, io.Discard, t.TempDir(), "admin.kubeconfig")
	if err == nil || !strings.Contains(err.Error(), "the plan record cannot be read") {
		t.Fatalf("runTownClusterAccess error = %v, want one containing %q", err, "the plan record cannot be read")
	}
	if asked != 0 {
		t.Errorf("kubectl was asked %d times, want 0", asked)
	}
}

// TestClusterAccessTaskmapUseNamesTheSituation holds the task map's Use line to the situation, so it
// does not repeat the command's Long, which --help already shows.
func TestClusterAccessTaskmapUseNamesTheSituation(t *testing.T) {
	t.Parallel()
	entry, ok := taskmap.Lookup("town cluster access")
	if !ok {
		t.Fatal("the task map has no town cluster access entry")
	}
	if !strings.HasPrefix(entry.Use, "Use this when") {
		t.Errorf("Use = %q; want a line starting \"Use this when\"", entry.Use)
	}
	for _, restated := range []string{"impersonat", "exits non-zero", "changes nothing", "refused"} {
		if strings.Contains(entry.Use, restated) {
			t.Errorf("Use = %q; it repeats the Long's %q", entry.Use, restated)
		}
	}
}

func TestClusterAccessReadsPlan(t *testing.T) {
	t.Parallel()
	const ns = `{"files":[{"name":"ns.yaml","phase":"P"}]}`
	tests := []struct{ name, record, body, wantErr string }{
		{name: "namespace in the plan", record: ns, body: "kind: Namespace\nmetadata:\n  name: gt\n"},
		{name: "no plan record", wantErr: "the plan record cannot be read"},
		{name: "plan record that is not JSON", record: "{", wantErr: "is not a plan record"},
		{name: "file name with a directory", record: `{"files":[{"name":"../ns.yaml","phase":"P"}]}`, wantErr: "not a file in the plan directory"},
		{name: "file the record names is missing", record: ns, wantErr: "cannot be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, data := range map[string]string{planFileName: tt.record, "ns.yaml": tt.body} {
				if data == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readClusterAccessPlan(dir)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("readClusterAccessPlan error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			want := []clusterAccessEntry{{Identity: deployercred.IdentityPolicy, Resource: "namespaces", Name: "gt", Verbs: []string{"get", "create", "patch"}}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("readClusterAccessPlan = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
