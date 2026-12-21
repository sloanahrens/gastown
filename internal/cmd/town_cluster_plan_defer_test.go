package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
