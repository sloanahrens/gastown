package cmd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/deployercred"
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
