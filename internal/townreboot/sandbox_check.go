package townreboot

import "context"

// sandboxGatewayFix is the repair a failing sandbox gateway row names.
const sandboxGatewayFix = `read the gt-sbx control plane (docker --context colima-gt-sbx exec gt-sbx-control-plane crictl ps -a); an etcd that crash-loops needs the rebuild in docs/design/k8s-sandboxes.md, "After a rebuild"`

// SandboxGatewayCheck passes only when `openshell -g k8s gateway info` reads
// healthy by sandboxGatewayHealthy. Every failing row names
// sandboxGatewayFix.
func SandboxGatewayCheck(run Runner) Check {
	return Check{
		Name: "10 sandbox gateway",
		Run: func(ctx context.Context) Result {
			if run == nil {
				return Result{Detail: "no runner configured", Fix: sandboxGatewayFix}
			}
			out, err := run(ctx, "openshell", "-g", "k8s", "gateway", "info")
			if err != nil {
				return Result{Detail: "gateway info: " + err.Error(), Fix: sandboxGatewayFix}
			}
			if !sandboxGatewayHealthy(out) {
				return Result{Detail: "the k8s gateway is not healthy", Fix: sandboxGatewayFix}
			}
			return Result{OK: true, Detail: "healthy"}
		},
	}
}
