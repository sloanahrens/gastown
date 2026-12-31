package cmd

import (
	"fmt"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
)

// liveDashboardFlags is the dashboard Deployment's recorded flags: whether the
// live render carries the dashboard, its CPU and memory requests (empty when it
// has none), and its gateway URL (empty when it is the in-cluster default).
type liveDashboardFlags struct {
	dashboard              bool
	dashboardCPURequest    string
	dashboardMemoryRequest string
	bdGatewayURL           string
}

// liveDashboard reads the dashboard Deployment's flags from obj, decoded as
// kubectl -o json answers it; a nil object is a render with no dashboard.
// Piece 9 calls it.
func liveDashboard(obj map[string]any, namespace string) (liveDashboardFlags, error) {
	if obj == nil {
		return liveDashboardFlags{}, nil
	}
	container, err := liveContainer(obj, k8sdaemon.DashboardName, false)
	if err != nil {
		return liveDashboardFlags{}, err
	}
	if container == nil {
		return liveDashboardFlags{}, fmt.Errorf("the live object has no %q container, so the dashboard flags are not read", k8sdaemon.DashboardName)
	}
	var url string
	if raw, present := container["env"]; present && raw != nil {
		env, ok := raw.([]any)
		if !ok {
			return liveDashboardFlags{}, fmt.Errorf("the dashboard container's env is not a list")
		}
		for index, item := range env {
			entry, ok := item.(map[string]any)
			if !ok {
				return liveDashboardFlags{}, fmt.Errorf("the dashboard container's env[%d] is not an object", index)
			}
			if entry["name"] != k8sdaemon.BdGatewayURLEnv {
				continue
			}
			// The value is compared below and never written to an error: a
			// Deployment env can hold a credential.
			if url, ok = entry["value"].(string); !ok {
				return liveDashboardFlags{}, fmt.Errorf("the dashboard container's %s entry has no plain value", k8sdaemon.BdGatewayURLEnv)
			}
		}
	}
	if url == inClusterBdGatewayURL(namespace) {
		url = ""
	}
	request, _ := liveResource(container, "requests", "cpu")
	memoryRequest, _ := liveResource(container, "requests", "memory")
	return liveDashboardFlags{dashboard: true, dashboardCPURequest: request, dashboardMemoryRequest: memoryRequest, bdGatewayURL: url}, nil
}
