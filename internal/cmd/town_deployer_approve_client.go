package cmd

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/csrapprove"
)

// approveClientTimeout bounds each call the approve command makes to the cluster API.
const approveClientTimeout = 30 * time.Second

// newApproveAPI returns the cluster client for the approve command. It trusts only the
// certificates in caPEM and follows no proxy; a base that is not https is refused.
func newApproveAPI(base string, caPEM []byte, token func() (string, error)) (csrapprove.API, error) {
	if !strings.HasPrefix(base, "https://") {
		return nil, errors.New("the API address must be https")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("the CA file holds no certificate")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, Proxy: nil}
	return csrapprove.Client{Base: base, Token: token, HTTP: &http.Client{Timeout: approveClientTimeout, Transport: tr}}, nil
}
