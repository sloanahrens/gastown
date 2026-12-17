package cmd

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// shapeServerSideRoleDoc is a named Role the cluster lacks, the object the plan
// dry-runs server-side.
var shapeServerSideRoleDoc = []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: planted-role\n  namespace: gt\nrules: [{verbs: [get], resources: [configmaps]}]\n")

// shapeServerSideBindingDoc is an ordinary RoleBinding, applied client-side.
var shapeServerSideBindingDoc = []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata:\n  name: planted-rolebinding\n  namespace: gt\nroleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: planted-role}\nsubjects: [{kind: ServiceAccount, name: daemon, namespace: gt}]\n")

// TestClusterShapeApplyServerSideForNewRole: a file the plan recorded server_side
// is applied with --server-side and no other file is. The fake refuses the Role's
// apply when it lacks the flag, as the server refuses a create that carries no
// name, so a Role recorded client-side stops the apply and names the file.
func TestClusterShapeApplyServerSideForNewRole(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		serverSide bool
		wantCalls  int
		wantErr    string
	}{
		{name: "a Role recorded server_side is applied with the flag", serverSide: true, wantCalls: 2},
		{name: "a Role recorded client-side is refused and the partial apply reported", serverSide: false, wantCalls: 1, wantErr: "the apply of planted-role.yaml failed, a partial apply: applied nothing and not applied planted-role.yaml, planted-rolebinding.yaml"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeReadFile(t, filepath.Join(dir, "planted-role.yaml"), shapeServerSideRoleDoc)
			writeReadFile(t, filepath.Join(dir, "planted-rolebinding.yaml"), shapeServerSideBindingDoc)
			writeReadFile(t, filepath.Join(dir, planFileName), readPlanJSON(
				planRecordFile{Name: "planted-role.yaml", Phase: planPhaseStatic, SHA256: clusterApplyFileSHA(shapeServerSideRoleDoc), Absent: true, ServerSide: tc.serverSide},
				planRecordFile{Name: "planted-rolebinding.yaml", Phase: planPhaseStatic, SHA256: clusterApplyFileSHA(shapeServerSideBindingDoc), Absent: true},
			))
			approvalPath := filepath.Join(dir, "approval.json")
			writeReadFile(t, approvalPath, readApprovalOK)
			var calls [][]string
			kube := func(ctx context.Context, _ string, _ []string, _ string, args ...string) (string, int, error) {
				if !slices.Contains(args, "apply") {
					return "", 0, nil
				}
				calls = append(calls, args)
				if bytes.Equal(runStdinOf(ctx), shapeServerSideRoleDoc) && !slices.Contains(args, "--server-side") {
					return "", 1, nil
				}
				return "", 0, nil
			}
			var verified int
			err := runTownClusterApply(context.Background(), kube, io.Discard, dir, approvalPath, shapeFlags, shapeVerifier(&verified, nil))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("runTownClusterApply returned %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runTownClusterApply returned %v, want an error naming %q", err, tc.wantErr)
			}
			if len(calls) != tc.wantCalls {
				t.Fatalf("runTownClusterApply made %d apply calls %v, want %d", len(calls), calls, tc.wantCalls)
			}
			if got := slices.Contains(calls[0], "--server-side"); got != tc.serverSide {
				t.Errorf("the Role's apply carries --server-side %t, want %t: %v", got, tc.serverSide, calls[0])
			}
			if tc.wantCalls == 2 && slices.Contains(calls[1], "--server-side") {
				t.Errorf("the RoleBinding's apply carries --server-side, want none: %v", calls[1])
			}
		})
	}
}
