package deployerreissue

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// Kube runs the cluster client with the break-glass kubeconfig.
type Kube func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)

// Confirm asks the operator for a typed yes to summary.
type Confirm func(summary string) (bool, error)

// Wait delays d, returning the context's error if the context ends first.
type Wait func(ctx context.Context, d time.Duration) error

func realWait(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Issue validates name's request, submits it, confirms it, approves it and
// returns the signed certificate. After approval it waits a second between up
// to 20 reads until the cluster issues the certificate. Validate runs before
// any cluster call and approval follows the operator's typed yes.
func Issue(ctx context.Context, kube Kube, confirm Confirm, name deployercred.Identity, csrYAML []byte) (certPEM []byte, err error) {
	return IssueWith(ctx, kube, confirm, realWait, name, csrYAML)
}

// IssueWith is Issue, waiting via wait between up to 20 certificate reads.
func IssueWith(ctx context.Context, kube Kube, confirm Confirm, wait Wait, name deployercred.Identity, csrYAML []byte) (certPEM []byte, err error) {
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
	ok, err := confirm(fmt.Sprintf("reissue %s: CN=%s, O=%s, lifetime %d days", name, name, req.Organization, req.Days))
	if err != nil {
		return nil, fmt.Errorf("confirm csr %s: %w", name, err)
	}
	if !ok {
		return nil, fmt.Errorf("the reissue of csr %s was not confirmed", name)
	}
	if _, err := run("approve", nil, "certificate", "approve", string(name)); err != nil {
		return nil, err
	}
	return awaitCertificate(ctx, run, wait, name, req, awaitPlan{attempts: 20, interval: time.Second, checkDenied: false})
}

// awaitPlan bounds awaitCertificate: up to attempts certificate reads,
// interval between them, and a CSR conditions read after an empty read when
// checkDenied is set.
type awaitPlan struct {
	attempts    int
	interval    time.Duration
	checkDenied bool
}

// awaitCertificate reads name's signed certificate, waiting p.interval between
// up to p.attempts reads, and returns the PEM after checking it against req.
// With p.checkDenied, an empty read also checks the CSR's conditions and stops
// at once on Denied or Failed.
func awaitCertificate(ctx context.Context, run func(step string, stdin []byte, args ...string) ([]byte, error), wait Wait, name deployercred.Identity, req Request, p awaitPlan) ([]byte, error) {
	var out []byte
	var err error
	for attempt := 1; attempt <= p.attempts; attempt++ {
		out, err = run("get", nil, "get", "csr", string(name), "-o", "jsonpath={.status.certificate}")
		if err != nil {
			return nil, err
		}
		if len(out) > 0 {
			break
		}
		if p.checkDenied {
			conds, err := run("get", nil, "get", "csr", string(name), "-o", "jsonpath={.status.conditions[*].type}")
			if err != nil {
				return nil, err
			}
			for _, word := range []string{"Denied", "Failed"} {
				if strings.Contains(string(conds), word) {
					return nil, fmt.Errorf("the signing request was denied or failed: %s", word)
				}
			}
		}
		if attempt == p.attempts {
			return nil, fmt.Errorf("get csr %s: the certificate was not issued within %d attempts", name, p.attempts)
		}
		if err := wait(ctx, p.interval); err != nil {
			return nil, fmt.Errorf("get csr %s: wait for the certificate: %w", name, err)
		}
	}
	der, err := base64.StdEncoding.DecodeString(string(out))
	block, _ := pem.Decode(der)
	if err != nil || block == nil {
		return nil, fmt.Errorf("get csr %s: the certificate is empty or not PEM", name)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("get csr %s: parse the certificate: %w", name, err)
	}
	if cert.Subject.String() != (pkix.Name{CommonName: string(req.Name), Organization: []string{req.Organization}}).String() {
		return nil, fmt.Errorf("get csr %s: the certificate subject is not CN=%s, O=%s", name, req.Name, req.Organization)
	}
	return der, nil
}
