package deployerreissue

import (
	"context"
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// Probe runs the cluster client with kubeconfig and returns its stdout.
type Probe func(ctx context.Context, kubeconfig string, args ...string) (string, error)

// Switcher makes the new files under newDir the live ones for id.
type Switcher interface {
	Switch(ctx context.Context, id deployercred.Identity, newDir string) error
}

// Prove runs four checks with the new kubeconfig, in order, and refuses id on
// the first one that does not answer as id should. The policy identity runs a
// fifth check after them, that it can escalate its own cluster role.
func Prove(ctx context.Context, probe Probe, id deployercred.Identity, kubeconfig string) error {
	exec, patch := "no", "no"
	switch id {
	case deployercred.IdentityApply:
		patch = "yes"
	case deployercred.IdentityOps:
		exec = "yes"
	case deployercred.IdentityBirdRead, deployercred.IdentityPolicy:
	default:
		return fmt.Errorf("%s is not a reissue identity", id)
	}
	checks := []struct{ cmd, want string }{
		{"auth whoami -o jsonpath={.status.userInfo.username}", string(id)},
		{"auth can-i get secrets -n gt", "no"},
		{"auth can-i create pods --subresource=exec -n gt", exec},
		{"auth can-i patch deployments -n gt", patch},
	}
	if id == deployercred.IdentityPolicy {
		checks = append(checks, struct{ cmd, want string }{"auth can-i escalate clusterrole/deployer-policy", "yes"})
	}
	for _, c := range checks {
		out, err := probe(ctx, kubeconfig, strings.Fields(c.cmd)...)
		if err != nil {
			return fmt.Errorf("prove %s: %s: %w", id, c.cmd, err)
		}
		if strings.TrimSpace(out) != c.want {
			return fmt.Errorf("prove %s: %s does not answer %s", id, c.cmd, c.want)
		}
	}
	return nil
}

// Reissue switches to the new files for id only when Prove passes.
func Reissue(ctx context.Context, probe Probe, sw Switcher, id deployercred.Identity, newDir, kubeconfig string) error {
	if err := Prove(ctx, probe, id, kubeconfig); err != nil {
		return err
	}
	if err := sw.Switch(ctx, id, newDir); err != nil {
		return fmt.Errorf("switch %s: %w", id, err)
	}
	return nil
}
