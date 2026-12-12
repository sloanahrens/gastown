package resourcesampler

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// GatewayExec runs argv and returns its standard output. A test passes a fake;
// production passes a process runner.
type GatewayExec func(ctx context.Context, argv []string) ([]byte, error)

// gatewayAnswer is the answer kubectl gives: a node name, one space, and the
// pod's container id as containerd:// and 64 lower-case hex digits. The node
// name never starts with a hyphen: it becomes an exec argument, so a leading
// hyphen would be read as an option.
var gatewayAnswer = regexp.MustCompile(`^([A-Za-z0-9.][A-Za-z0-9.-]*) containerd://([0-9a-f]{64})$`)

// ResolveGatewayContainer reports the node the gateway pod runs on and its
// container id. Any other answer, and a failing call, is an error with empty
// results: the name and id become exec arguments, so only the exact shape passes.
func ResolveGatewayContainer(ctx context.Context, run GatewayExec) (node, id string, err error) {
	// The jsonpath is one argument, so the space between its expressions survives without a shell.
	out, err := run(ctx, []string{"docker", "--context", "colima-gt-sbx", "exec", "gt-sbx-control-plane",
		"kubectl", "--kubeconfig", "/etc/kubernetes/admin.conf", "-n", "openshell", "get", "pod", "openshell-0",
		"-o", "jsonpath={.spec.nodeName} {.status.containerStatuses[0].containerID}"})
	if err != nil {
		return "", "", fmt.Errorf("find the gateway container: %w", err)
	}
	answer := strings.TrimRight(string(out), "\r\n")
	m := gatewayAnswer.FindStringSubmatch(answer)
	if m == nil {
		return "", "", fmt.Errorf("find the gateway container: read %q, want a node name, a space, containerd:// and 64 lower-case hex digits", answer)
	}
	return m[1], m[2], nil
}

// GatewayCgroupArgv returns the argv that reads the gateway container's cgroup
// files on node: memory.current, memory.peak and memory.max, each after a
// "@@ name @@" line, then "@@ end @@". The script exits 3 when no scope matches
// the id. It does not check node or id: ResolveGatewayContainer already did.
func GatewayCgroupArgv(node, id string) []string {
	const script = `d=$(find /sys/fs/cgroup -type d -name "cri-containerd-$1.scope" | head -n 1); [ -n "$d" ] || exit 3; for f in memory.current memory.peak memory.max; do echo "@@ $f @@"; cat "$d/$f"; done; echo "@@ end @@"`
	return []string{"docker", "--context", "colima-gt-sbx", "exec", node, "sh", "-c", script, "sh", id}
}

// ReadGatewayCgroup finds the gateway container with ResolveGatewayContainer,
// reads its cgroup files with GatewayCgroupArgv, and returns the output. A
// failed resolve is returned as it is; a failed call or no output is an error.
func ReadGatewayCgroup(ctx context.Context, run GatewayExec) (string, error) {
	node, id, err := ResolveGatewayContainer(ctx, run)
	if err != nil {
		return "", err
	}
	out, err := run(ctx, GatewayCgroupArgv(node, id))
	if err != nil {
		return "", fmt.Errorf("read the gateway cgroup: %w", err)
	}
	if len(out) == 0 {
		return "", fmt.Errorf("read the gateway cgroup: the call returned no output")
	}
	return string(out), nil
}
