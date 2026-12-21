package cmd

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

// planGrantRole is a Role named name in namespace granting verbs on networkpolicies.
func planGrantRole(name, namespace, verbs string) []byte {
	return []byte(fmt.Sprintf("apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata: {name: %s, namespace: %s}\nrules: [{apiGroups: [networking.k8s.io], resources: [networkpolicies], verbs: [%s]}]\n", name, namespace, verbs))
}

func TestPlanApplyGrants(t *testing.T) {
	t.Parallel()
	const crud = "create, get, patch"
	tests := []struct {
		name    string
		bodies  [][]byte
		want    []string
		wantErr bool
	}{
		{name: "granted", bodies: [][]byte{planGrantRole(planApplyRole, "gt", crud)}, want: []string{"networking.k8s.io/networkpolicies"}},
		{name: "rule lacks patch", bodies: [][]byte{planGrantRole(planApplyRole, "gt", "create, get")}},
		{name: "other name", bodies: [][]byte{planGrantRole("deployer-secret-names", "gt", crud)}},
		{name: "other namespace", bodies: [][]byte{planGrantRole(planApplyRole, "gastown", crud)}},
		{name: "unreadable role", bodies: [][]byte{[]byte("kind: [\n")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := planApplyGrants(tt.bodies, "gt")
			if (err != nil) != tt.wantErr {
				t.Fatalf("planApplyGrants() error = %v, want error %v", err, tt.wantErr)
			}
			if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, tt.want) {
				t.Fatalf("planApplyGrants() grants = %v, want %v", keys, tt.want)
			}
		})
	}
}

func TestPlanFileGrants(t *testing.T) {
	t.Parallel()
	const networkPolicy = "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: people-eater, namespace: gt}\n"
	const deployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: gt, namespace: gt}\n"
	const ingressAndAccount = "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: gt, namespace: gt}\n---\napiVersion: v1\nkind: ServiceAccount\nmetadata: {name: gt, namespace: gt}\n"
	policyGranted := map[string]bool{"networking.k8s.io/networkpolicies": true}
	tests := []struct {
		name    string
		body    string
		grants  map[string]bool
		want    []planGrantedObject
		wantOK  bool
		wantErr bool
	}{
		{name: "granted network policy", body: networkPolicy, grants: policyGranted,
			want: []planGrantedObject{{"networking.k8s.io", "networkpolicies", "gt"}}, wantOK: true},
		{name: "deployment not granted", body: networkPolicy + "---\n" + deployment, grants: policyGranted,
			want: []planGrantedObject{{"networking.k8s.io", "networkpolicies", "gt"}, {"apps", "deployments", "gt"}}},
		{name: "empty file", body: "", grants: policyGranted},
		{name: "ingress and service account resolve", body: ingressAndAccount,
			grants: map[string]bool{"networking.k8s.io/ingresses": true, "/serviceaccounts": true},
			want:   []planGrantedObject{{"networking.k8s.io", "ingresses", "gt"}, {"", "serviceaccounts", "gt"}}, wantOK: true},
		{name: "second document not yaml", body: networkPolicy + "---\nkind: [\n", grants: policyGranted, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok, err := planFileGrants([]byte(tt.body), tt.grants)
			if (err != nil) != tt.wantErr {
				t.Fatalf("planFileGrants() error = %v, want error %v", err, tt.wantErr)
			}
			if ok != tt.wantOK || !slices.Equal(got, tt.want) {
				t.Fatalf("planFileGrants() = %v, %v, want %v, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
