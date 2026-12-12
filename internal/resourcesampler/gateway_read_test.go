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

// TestReadGatewayCgroup checks that a good resolve is followed by one call with
// the argv for the node and id, whose output is returned, that a failed resolve
// stops there, and that a failed or empty read is an error naming the step.
func TestReadGatewayCgroup(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("0f", 32)
	answer := "gt-node-1 containerd://" + id + "\n"
	text := "@@ memory.current @@\n1234\n@@ end @@\n"
	resolveErr := errors.New("docker: no such container")
	readErr := errors.New("docker: exit status 3")
	tests := []struct {
		name, answer, readOut string
		resolveErr, readErr   error
		wantErr               string
		carry                 error
		calls                 int
	}{
		{name: "both calls answer", answer: answer, readOut: text, calls: 2},
		{name: "resolve fails", resolveErr: resolveErr, wantErr: "find the gateway container", carry: resolveErr, calls: 1},
		{name: "read fails", answer: answer, readErr: readErr, wantErr: "read the gateway cgroup", carry: readErr, calls: 2},
		{name: "empty output", answer: answer, wantErr: "read the gateway cgroup", calls: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotArgv []string
			gotCalls := 0
			run := func(_ context.Context, argv []string) ([]byte, error) {
				gotCalls++
				if gotCalls == 1 {
					return []byte(tc.answer), tc.resolveErr
				}
				gotArgv = argv
				return []byte(tc.readOut), tc.readErr
			}
			got, err := ReadGatewayCgroup(t.Context(), run)
			switch {
			case gotCalls != tc.calls:
				t.Fatalf("calls = %d, want %d", gotCalls, tc.calls)
			case tc.calls == 2 && !slices.Equal(gotArgv, GatewayCgroupArgv("gt-node-1", id)):
				t.Fatalf("second argv = %q, want %q", gotArgv, GatewayCgroupArgv("gt-node-1", id))
			case tc.wantErr == "" && (err != nil || got != tc.readOut):
				t.Fatalf("text, err = %q, %v; want %q, nil", got, err, tc.readOut)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != ""):
				t.Fatalf("text, err = %q, %v; want an empty text and an error naming %q", got, err, tc.wantErr)
			case tc.carry != nil && !errors.Is(err, tc.carry):
				t.Fatalf("error = %v, want it to carry %v", err, tc.carry)
			}
		})
	}
}

// TestGatewayCgroupArgv checks the argv that reads the gateway container's
// cgroup files on its node: the docker exec prefix, the node, sh -c with the
// one script, and the container id as the last element.
func TestGatewayCgroupArgv(t *testing.T) {
	t.Parallel()
	const script = `d=$(find /sys/fs/cgroup -type d -name "cri-containerd-$1.scope" | head -n 1); [ -n "$d" ] || exit 3; for f in memory.current memory.peak memory.max; do echo "@@ $f @@"; cat "$d/$f"; done; echo "@@ end @@"`
	tests := []struct {
		name, node, id string
	}{
		{name: "the argv", node: "gt-node-1", id: strings.Repeat("0f", 32)},
		{name: "another node and id", node: "gt-node-2", id: strings.Repeat("a1", 32)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := []string{"docker", "--context", "colima-gt-sbx", "exec", tc.node, "sh", "-c", script, "sh", tc.id}
			if got := GatewayCgroupArgv(tc.node, tc.id); !slices.Equal(got, want) {
				t.Fatalf("argv = %q, want %q", got, want)
			}
		})
	}
}
