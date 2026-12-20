package deployerreissue

import (
	"context"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// Renew submits name's signing request under its own credential and waits for the in-cluster approver; it never approves or confirms.
func Renew(ctx context.Context, kube Kube, _ Confirm, name deployercred.Identity, csrYAML []byte) ([]byte, error) {
	return RenewWith(ctx, kube, realWait, name, csrYAML, 45, 10*time.Second)
}

// RenewWith is Renew, waiting via wait between up to attempts certificate reads,
// interval apart. Only apply and ops renew; the name is refused before Validate.
func RenewWith(ctx context.Context, kube Kube, wait Wait, name deployercred.Identity, csrYAML []byte, attempts int, interval time.Duration) ([]byte, error) {
	if name != deployercred.IdentityApply && name != deployercred.IdentityOps {
		return nil, fmt.Errorf("%s does not renew itself", name)
	}
	req, err := Validate(csrYAML, name)
	if err != nil {
		return nil, fmt.Errorf("validate csr %s: %w", name, err)
	}
	run := func(step string, stdin []byte, args ...string) ([]byte, error) {
		out, err := kube(ctx, stdin, args...)
		if err != nil {
			return nil, fmt.Errorf("%s csr %s: %w", step, name, err)
		}
		return out, nil
	}
	if _, err := run("delete", nil, "delete", "csr", string(name), "--ignore-not-found"); err != nil {
		return nil, err
	}
	if _, err := run("apply", csrYAML, "apply", "-f", "-"); err != nil {
		return nil, err
	}
	return awaitCertificate(ctx, run, wait, name, req, awaitPlan{attempts: attempts, interval: interval, checkDenied: true})
}
