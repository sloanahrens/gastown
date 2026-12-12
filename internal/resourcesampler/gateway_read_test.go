package resourcesampler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestResolveGatewayContainer checks the node and id from the call's answer.
// It also checks that every other answer, and a failing call, is refused with
// an error and empty results, and the error names the step or the read text.
func TestResolveGatewayContainer(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("0f", 32)
	boom := errors.New("docker: no such container")
	wantArgv := []string{"docker", "--context", "colima-gt-sbx", "exec", "gt-sbx-control-plane",
		"kubectl", "--kubeconfig", "/etc/kubernetes/admin.conf", "-n", "openshell", "get", "pod", "openshell-0",
		"-o", "jsonpath={.spec.nodeName} {.status.containerStatuses[0].containerID}"}
	tests := []struct {
		name, out, wantNode, wantID, wantErr string
		runErr                               error
	}{
		{name: "good answer", out: "gt-node-1 containerd://" + id + "\n", wantNode: "gt-node-1", wantID: id},
		{name: "bad node", out: "node_1 containerd://" + id, wantErr: "node_1"},
		{name: "short id", out: "gt-node-1 containerd://" + id[:10], wantErr: "containerd://" + id[:10]},
		{name: "no prefix", out: "gt-node-1 " + id, wantErr: id},
		{name: "no space", out: "gt-node-1", wantErr: "gt-node-1"},
		{name: "leading hyphen", out: "-gt-node-1 containerd://" + id, wantErr: "-gt-node-1"},
		{name: "the call fails", runErr: boom, wantErr: "find the gateway container"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotArgv []string
			run := func(_ context.Context, argv []string) ([]byte, error) {
				gotArgv = argv
				return []byte(tc.out), tc.runErr
			}
			node, gotID, err := ResolveGatewayContainer(t.Context(), run)
			if !slices.Equal(gotArgv, wantArgv) {
				t.Errorf("argv = %q, want %q", gotArgv, wantArgv)
			}
			if tc.wantErr == "" {
				if err != nil || node != tc.wantNode || gotID != tc.wantID {
					t.Fatalf("node, id, err = %q, %q, %v; want %q, %q, nil", node, gotID, err, tc.wantNode, tc.wantID)
				}
				return
			}
			switch {
			case err == nil:
				t.Fatalf("node, id = %q, %q with no error; want an error naming %q", node, gotID, tc.wantErr)
			case !strings.Contains(err.Error(), "find the gateway container") || !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error = %v, want it to name the step and %q", err, tc.wantErr)
			case tc.runErr != nil && !errors.Is(err, tc.runErr):
				t.Fatalf("error = %v, want it to carry %v", err, tc.runErr)
			case node != "" || gotID != "":
				t.Fatalf("node, id = %q, %q on error; want empty", node, gotID)
			}
		})
	}
}
