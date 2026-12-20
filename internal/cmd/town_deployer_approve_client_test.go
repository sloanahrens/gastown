package cmd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/csrapprove"
)

const approveTestBase = "https://kubernetes.default.svc"

// approveCert makes a P-256 certificate for cn, valid a year either side of approveNow,
// self-signed when parent is nil. It returns the parsed certificate, its key and its PEM.
func approveCert(t *testing.T, cn string, isCA bool, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the test key: %v", err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, NotBefore: approveNow().AddDate(-1, 0, 0), NotAfter: approveNow().AddDate(1, 0, 0), BasicConstraintsValid: true, IsCA: isCA}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatalf("create the test certificate %s: %v", cn, err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse the test certificate %s: %v", cn, err)
	}
	return cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// approveNow is the time the client tests check certificates at.
func approveNow() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) }

// approveVerifies returns nil when leaf chains to a root in roots at approveNow.
func approveVerifies(leaf *x509.Certificate, roots *x509.CertPool) error {
	_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: approveNow()})
	return err
}

// approveHTTP returns the HTTP client and transport of api, failing the test when api
// is not a csrapprove.Client built on an *http.Client over an *http.Transport.
func approveHTTP(t *testing.T, api csrapprove.API) (*http.Client, *http.Transport) {
	t.Helper()
	client, _ := api.(csrapprove.Client)
	hc, _ := client.HTTP.(*http.Client)
	if hc == nil {
		t.Fatalf("client is %T, want a csrapprove.Client with an *http.Client", api)
	}
	tr, _ := hc.Transport.(*http.Transport)
	if tr == nil {
		t.Fatalf("transport is %T, want *http.Transport", hc.Transport)
	}
	return hc, tr
}

// TestTownDeployerApproveClientConfig: a valid CA and an https base give a client with a
// 30-second timeout, a TLS 1.2 minimum and no proxy, whose pool trusts the CA file only.
func TestTownDeployerApproveClientConfig(t *testing.T) {
	t.Parallel()
	ca, caKey, caPEM := approveCert(t, "cluster-ca", true, nil, nil)
	leaf, _, _ := approveCert(t, "api-server", false, ca, caKey)
	other, otherKey, _ := approveCert(t, "other-ca", true, nil, nil)
	rogue, _, _ := approveCert(t, "rogue-api", false, other, otherKey)
	api, err := newApproveAPI(approveTestBase, caPEM, nil)
	if err != nil {
		t.Fatalf("newApproveAPI: %v", err)
	}
	hc, tr := approveHTTP(t, api)
	if hc.Timeout != 30*time.Second {
		t.Fatalf("timeout = %v, want 30s", hc.Timeout)
	}
	if tr.Proxy != nil {
		t.Fatal("transport follows a proxy, want none")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("TLS minimum is not TLS 1.2")
	}
	if err := approveVerifies(leaf, tr.TLSClientConfig.RootCAs); err != nil {
		t.Fatalf("a certificate under the CA file does not verify: %v", err)
	}
	if approveVerifies(rogue, tr.TLSClientConfig.RootCAs) == nil {
		t.Fatal("a certificate from another authority verifies, want the CA file only")
	}
}

// TestTownDeployerApproveClientRefusesBadInput: each refusal returns its own error and no client.
func TestTownDeployerApproveClientRefusesBadInput(t *testing.T) {
	t.Parallel()
	_, _, caPEM := approveCert(t, "cluster-ca", true, nil, nil)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not a key")})
	for _, tc := range []struct {
		name, base string
		ca         []byte
		want       string
	}{
		{"CA text that is not PEM", approveTestBase, []byte("not a certificate"), "the CA file holds no certificate"},
		{"PEM block that is not a certificate", approveTestBase, keyPEM, "the CA file holds no certificate"},
		{"http base", "http://kubernetes.default.svc", caPEM, "the API address must be https"},
		{"empty base", "", caPEM, "the API address must be https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api, err := newApproveAPI(tc.base, tc.ca, nil)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if api != nil {
				t.Fatalf("refused, but returned client %T", api)
			}
		})
	}
}

// TestTownDeployerApproveClientPoolHoldsEveryCert: both certificates in one CA file are trusted.
func TestTownDeployerApproveClientPoolHoldsEveryCert(t *testing.T) {
	t.Parallel()
	ca1, ca1Key, ca1PEM := approveCert(t, "cluster-ca-1", true, nil, nil)
	ca2, ca2Key, ca2PEM := approveCert(t, "cluster-ca-2", true, nil, nil)
	api, err := newApproveAPI(approveTestBase, append(ca1PEM, ca2PEM...), nil)
	if err != nil {
		t.Fatalf("newApproveAPI: %v", err)
	}
	_, tr := approveHTTP(t, api)
	leaf1, _, _ := approveCert(t, "api-1", false, ca1, ca1Key)
	leaf2, _, _ := approveCert(t, "api-2", false, ca2, ca2Key)
	if err := approveVerifies(leaf1, tr.TLSClientConfig.RootCAs); err != nil {
		t.Fatalf("a certificate under the first CA in the file does not verify: %v", err)
	}
	if err := approveVerifies(leaf2, tr.TLSClientConfig.RootCAs); err != nil {
		t.Fatalf("a certificate under the second CA in the file does not verify: %v", err)
	}
}
