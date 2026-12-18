package deployerreissue

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// Kube runs the cluster client with the break-glass kubeconfig.
type Kube func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)

// Confirm asks the operator for a typed yes to summary.
type Confirm func(summary string) (bool, error)

// Issue validates name's request, submits it, confirms it, approves it and
// returns the signed certificate. Validate runs before any cluster call and
// approval follows the operator's typed yes.
func Issue(ctx context.Context, kube Kube, confirm Confirm, name deployercred.Identity, csrYAML []byte) (certPEM []byte, err error) {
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
	out, err := run("get", nil, "get", "csr", string(name), "-o", "jsonpath={.status.certificate}")
	if err != nil {
		return nil, err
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
