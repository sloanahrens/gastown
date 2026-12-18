package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/update"
)

// planTemplateDeployment is a daemon Deployment whose pod template runs image; the
// strategy sits outside spec.template.
func planTemplateDeployment(image, strategy string) string {
	return fmt.Sprintf(`{"metadata":{"name":"daemon","namespace":"gt"},"spec":{"strategy":{"type":%q},"template":{"spec":{"containers":[{"name":"daemon","image":%q}]}}}}`, strategy, image)
}

func TestTownClusterPlanDaemonTemplateChanges(t *testing.T) {
	t.Parallel()
	v1 := planTemplateDeployment("gt-image:v1", "RollingUpdate")
	v2 := planTemplateDeployment("gt-image:v2", "RollingUpdate")
	absent := `Error from server (NotFound): deployments.apps "daemon" not found`
	tests := []struct {
		name       string
		serverSide bool
		dry, get   string
		dryExit    int
		getExit    int
		getErr     error
		want       bool
		wantErr    string
	}{
		{name: "equal template", dry: v1, get: v1},
		{name: "changed image", dry: v2, get: v1, want: true},
		{name: "changed image server-side", serverSide: true, dry: v2, get: v1, want: true},
		{name: "strategy only", dry: planTemplateDeployment("gt-image:v1", "Recreate"), get: v1},
		{name: "absent deployment", dry: v1, get: absent, getExit: 1},
		{name: "failed dry run", dry: v1, dryExit: 1, wantErr: "apply --dry-run=server"},
		{name: "failed get", dry: v1, getErr: errors.New("no route"), wantErr: "get deployment daemon"},
		{name: "get exit without NotFound", dry: v1, get: "Unable to connect", getExit: 1, wantErr: "get deployment daemon"},
		{name: "unparsable dry run", dry: "not json", get: v1, wantErr: "apply --dry-run=server"},
		{name: "unparsable live template", dry: v1, get: `{"spec":{}}`, wantErr: "get deployment daemon"},
		{name: "dry run names no namespace", dry: `{"spec":{"template":{}}}`, get: v1, wantErr: "apply --dry-run=server"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			kube := func(_ context.Context, _ string, _ []string, name string, args ...string) (string, int, error) {
				calls = append(calls, args)
				if name != "kubectl" || len(args) < 3 || args[0] != "--kubeconfig" {
					t.Fatalf("%s %v: a template call with no --kubeconfig", name, args)
				}
				if args[2] == "get" {
					return tt.get, tt.getExit, tt.getErr
				}
				return tt.dry, tt.dryExit, nil
			}
			file := planRecordFile{Name: "daemon.json", ServerSide: tt.serverSide}
			got, err := planDaemonTemplateChanges(t.Context(), update.RunFunc(kube), "/kube", "/plan", file)
			wantDry := []string{"--kubeconfig", "/kube", "apply", "--dry-run=server"}
			if tt.serverSide {
				wantDry = append(wantDry, "--server-side")
			}
			wantDry = append(wantDry, "-o", "json", "-f", filepath.Join("/plan", file.Name))
			if len(calls) == 0 || !reflect.DeepEqual(calls[0], wantDry) {
				t.Errorf("dry run args = %v, want %v", calls, wantDry)
			}
			wantGet := []string{"--kubeconfig", "/kube", "get", "deployment", "daemon", "-n", "gt", "-o", "json"}
			if len(calls) == 2 && !reflect.DeepEqual(calls[1], wantGet) {
				t.Errorf("get args = %v, want %v", calls[1], wantGet)
			}
			if tt.wantErr != "" {
				if got || err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("planDaemonTemplateChanges() = %t, %v; want false and an error naming %q", got, err, tt.wantErr)
				}
				if strings.Contains(err.Error(), "gt-image") {
					t.Errorf("error holds template text: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("planDaemonTemplateChanges() error: %v", err)
			}
			if got != tt.want {
				t.Errorf("planDaemonTemplateChanges() = %t, want %t", got, tt.want)
			}
		})
	}
}
