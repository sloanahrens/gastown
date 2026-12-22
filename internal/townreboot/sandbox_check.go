package townreboot

import "context"

// SandboxGatewayCheck passes only when `openshell -g k8s gateway info` reads
// healthy by sandboxGatewayHealthy (gt-t0q9hs).
func SandboxGatewayCheck(run Runner) Check {
	return Check{
		Name: "10 sandbox gateway",
		Run: func(ctx context.Context) Result {
			if run == nil {
				return Result{Detail: "no runner configured"}
			}
			out, err := run(ctx, "openshell", "-g", "k8s", "gateway", "info")
			if err != nil {
				return Result{Detail: "gateway info: " + err.Error()}
			}
			if !sandboxGatewayHealthy(out) {
				return Result{Detail: "the k8s gateway is not healthy"}
			}
			return Result{OK: true, Detail: "healthy"}
		},
	}
}
