package deployercred_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// certFor returns a self-signed CERTIFICATE PEM expiring at notAfter.
func certFor(t *testing.T, notAfter time.Time) []byte {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate the key: %v", err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: notAfter.Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatalf("create the certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// kubeconfigAt names path as Kubeconfig writes the first user's certificate.
func kubeconfigAt(path string) []byte {
	return []byte("users:\n- name: deployer\n  user:\n    client-certificate: " + path + "\n")
}

func TestCertStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	warn := 30 * 24 * time.Hour
	path := "/cred/secret/apply.crt"
	serve := func(b []byte) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return b, nil }
	}
	badPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("garbage")})
	for _, tc := range []struct {
		name       string
		kubeconfig []byte
		read       func(string) ([]byte, error)
		notAfter   time.Time
		want       deployercred.State
		wantErr    string
	}{
		{"fresh", kubeconfigAt(path), serve(certFor(t, now.Add(60*24*time.Hour))), now.Add(60 * 24 * time.Hour), deployercred.StateFresh, ""},
		{"near", kubeconfigAt(path), serve(certFor(t, now.Add(10*24*time.Hour))), now.Add(10 * 24 * time.Hour), deployercred.StateNear, ""},
		{"expired", kubeconfigAt(path), serve(certFor(t, now.Add(-time.Hour))), now.Add(-time.Hour), deployercred.StateExpired, ""},
		{"exactly at not-after", kubeconfigAt(path), serve(certFor(t, now)), now, deployercred.StateExpired, ""},
		{"not yaml", []byte("users: not a list\n"), serve(nil), time.Time{}, 0, "not a kubeconfig"},
		{"no user", []byte("apiVersion: v1\nkind: Config\n"), serve(nil), time.Time{}, 0, "names no user"},
		{"no client-certificate path", kubeconfigAt(""), serve(nil), time.Time{}, 0, "no client-certificate path"},
		{"unreadable certificate", kubeconfigAt(path), func(string) ([]byte, error) { return nil, errors.New("denied") }, time.Time{}, 0, "could not read the certificate file"},
		{"no CERTIFICATE block", kubeconfigAt(path), serve([]byte("no block")), time.Time{}, 0, "no CERTIFICATE PEM block"},
		{"a non-certificate block", kubeconfigAt(path), serve(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")})), time.Time{}, 0, "no CERTIFICATE PEM block"},
		{"does not parse", kubeconfigAt(path), serve(badPEM), time.Time{}, 0, "does not parse"},
		{"nil reader", kubeconfigAt(path), nil, time.Time{}, 0, "reader is nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, notAfter, err := deployercred.CertStatus(tc.kubeconfig, tc.read, now, warn)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !notAfter.IsZero() {
					t.Fatalf("CertStatus = %d, %v, %v; want the error %q", state, notAfter, err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "-----BEGIN") || strings.Contains(err.Error(), string(tc.kubeconfig)) || strings.Contains(err.Error(), path) {
					t.Fatalf("the error quotes the input: %q", err)
				}
				return
			}
			if err != nil || state != tc.want || !notAfter.Equal(tc.notAfter) {
				t.Fatalf("CertStatus = %d, %v, %v; want %d, %v", state, notAfter, err, tc.want, tc.notAfter)
			}
		})
	}
}
