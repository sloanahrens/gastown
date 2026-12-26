package deployercred_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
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

// kubeconfigFor is the kubeconfig the production writer writes for a certificate at certPath.
func kubeconfigFor(t *testing.T, certPath string) []byte {
	t.Helper()
	out, err := deployercred.Kubeconfig("https://127.0.0.1:6443", testCAPEM(t), certPath, "/cred/secret/apply.key", "gt-deployer-apply")
	if err != nil {
		t.Fatalf("the writer refused the fixture: %v", err)
	}
	return out
}

func TestStateZeroValueIsUnknown(t *testing.T) {
	t.Parallel()
	if deployercred.State(0) != deployercred.StateUnknown {
		t.Fatalf("State(0) = %d, want StateUnknown (%d)", deployercred.State(0), deployercred.StateUnknown)
	}
}

func TestCertStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	warn := 30 * day
	const certPath = "/cred/secret/apply.crt"
	serve := func(b []byte) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return b, nil }
	}
	badPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("garbage")})
	keyBlock := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")})
	for _, tc := range []struct {
		name       string
		kubeconfig []byte
		read       func(string) ([]byte, error)
		notAfter   time.Time
		want       deployercred.State
		wantErr    string
		noRead     bool
		dir        string
		wantPath   string
	}{
		{"fresh", kubeconfigFor(t, certPath), serve(certFor(t, now.Add(60*day))), now.Add(60 * day), deployercred.StateFresh, "", false, "", ""},
		{"near", kubeconfigFor(t, certPath), serve(certFor(t, now.Add(10*day))), now.Add(10 * day), deployercred.StateNear, "", false, "", ""},
		{"expired", kubeconfigFor(t, certPath), serve(certFor(t, now.Add(-time.Hour))), now.Add(-time.Hour), deployercred.StateExpired, "", false, "", ""},
		{"exactly at not-after", kubeconfigFor(t, certPath), serve(certFor(t, now)), now, deployercred.StateExpired, "", false, "", ""},
		// Hand-written: Kubeconfig would never write or accept these documents.
		{"not yaml", []byte("users: not a list\n"), serve(nil), time.Time{}, deployercred.StateUnknown, "the data is not a kubeconfig", false, "", ""},
		{"no user", []byte("apiVersion: v1\nkind: Config\n"), serve(nil), time.Time{}, deployercred.StateUnknown, "the kubeconfig names no user", false, "", ""},
		{"no client-certificate path", []byte("users:\n- name: deployer\n  user:\n    client-key: /cred/secret/apply.key\n"), serve(nil), time.Time{}, deployercred.StateUnknown, "the kubeconfig's first user has no client-certificate path", true, "", ""},
		{"relative path", []byte("users:\n- name: deployer\n  user:\n    client-certificate: apply.crt\n"), serve(nil), time.Time{}, deployercred.StateUnknown, "the kubeconfig's client-certificate path is not absolute", true, "", ""},
		{"relative path with a relative dir", []byte("users:\n- name: deployer\n  user:\n    client-certificate: apply.crt\n"), serve(nil), time.Time{}, deployercred.StateUnknown, "the kubeconfig's client-certificate path is not absolute", true, "cred/secret", ""},
		{"relative path resolved against dir", []byte("users:\n- name: deployer\n  user:\n    client-certificate: certs/apply.crt\n"), serve(certFor(t, now.Add(60*day))), now.Add(60 * day), deployercred.StateFresh, "", false, "/cred/secret", "/cred/secret/certs/apply.crt"},
		{"unclean path", kubeconfigFor(t, "/cred/secret/../secret/apply.crt"), serve(nil), time.Time{}, deployercred.StateUnknown, "the kubeconfig's client-certificate path is not clean", true, "", ""},
		{"unreadable certificate", kubeconfigFor(t, certPath), func(string) ([]byte, error) { return nil, errors.New("denied") }, time.Time{}, deployercred.StateUnknown, "could not read the certificate file apply.crt", false, "", ""},
		{"no CERTIFICATE block", kubeconfigFor(t, certPath), serve([]byte("no block")), time.Time{}, deployercred.StateUnknown, "the certificate file apply.crt holds no CERTIFICATE PEM block", false, "", ""},
		{"a non-certificate block", kubeconfigFor(t, certPath), serve(keyBlock), time.Time{}, deployercred.StateUnknown, "the certificate file apply.crt holds no CERTIFICATE PEM block", false, "", ""},
		{"does not parse", kubeconfigFor(t, certPath), serve(badPEM), time.Time{}, deployercred.StateUnknown, "the certificate in apply.crt does not parse", false, "", ""},
		{"nil reader", kubeconfigFor(t, certPath), nil, time.Time{}, deployercred.StateUnknown, "the certificate reader is nil", false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			var gotPath string
			var read func(string) ([]byte, error)
			if tc.read != nil {
				read = func(p string) ([]byte, error) { reads++; gotPath = p; return tc.read(p) }
			}
			state, notAfter, err := deployercred.CertStatus(tc.kubeconfig, tc.dir, read, now, warn)
			if tc.noRead && reads != 0 {
				t.Fatalf("CertStatus read the certificate %d times; the refusal must come before any read", reads)
			}
			if tc.wantPath != "" && gotPath != tc.wantPath {
				t.Fatalf("CertStatus read %q, want %q", gotPath, tc.wantPath)
			}
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr || state != deployercred.StateUnknown || !notAfter.IsZero() {
					t.Fatalf("CertStatus = %d, %v, %v; want StateUnknown, a zero time and the error %q", state, notAfter, err, tc.wantErr)
				}
				return
			}
			if err != nil || state != tc.want || !notAfter.Equal(tc.notAfter) {
				t.Fatalf("CertStatus = %d, %v, %v; want %d, %v", state, notAfter, err, tc.want, tc.notAfter)
			}
		})
	}
}

// embeddedKubeconfigFor is a kubeconfig whose first user names certPath and embeds data; an empty certPath leaves the path blank.
func embeddedKubeconfigFor(data, certPath string) []byte {
	return []byte(fmt.Sprintf("users:\n- name: gt-deployer-apply\n  user:\n    client-certificate: %s\n    client-certificate-data: %q\n", certPath, data))
}

func TestCertStatusEmbedded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	warn := 30 * day
	const certPath = "/cred/secret/apply.crt"
	for _, tc := range []struct {
		name       string
		kubeconfig []byte
		file       []byte // what the named path would read; the embedded data must win, so it is never read
		notAfter   time.Time
		want       deployercred.State
	}{
		{"fresh", embeddedKubeconfigFor(base64.StdEncoding.EncodeToString(certFor(t, now.Add(60*day))), ""), nil, now.Add(60 * day), deployercred.StateFresh},
		{"near", embeddedKubeconfigFor(base64.StdEncoding.EncodeToString(certFor(t, now.Add(10*day))), ""), nil, now.Add(10 * day), deployercred.StateNear},
		{"expired", embeddedKubeconfigFor(base64.StdEncoding.EncodeToString(certFor(t, now.Add(-time.Hour))), ""), nil, now.Add(-time.Hour), deployercred.StateExpired},
		{"exactly at not-after", embeddedKubeconfigFor(base64.StdEncoding.EncodeToString(certFor(t, now)), ""), nil, now, deployercred.StateExpired},
		{"both fields judged by the embedded data", embeddedKubeconfigFor(base64.StdEncoding.EncodeToString(certFor(t, now.Add(-time.Hour))), certPath), certFor(t, now.Add(60*day)), now.Add(-time.Hour), deployercred.StateExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func(string) ([]byte, error) { reads++; return tc.file, nil }
			state, notAfter, err := deployercred.CertStatus(tc.kubeconfig, "", read, now, warn)
			if reads != 0 {
				t.Fatalf("CertStatus read the certificate file %d times; embedded client-certificate-data must not be read", reads)
			}
			if err != nil || state != tc.want || !notAfter.Equal(tc.notAfter) {
				t.Fatalf("CertStatus = %d, %v, %v; want %d, %v", state, notAfter, err, tc.want, tc.notAfter)
			}
		})
	}
}

func TestCertStatusEmbeddedRefuses(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	warn := 30 * 24 * time.Hour
	noBlock := base64.StdEncoding.EncodeToString([]byte("no block"))
	badPEM := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("garbage")}))
	for _, tc := range []struct {
		name    string
		data    string
		wantErr string
	}{
		{"not base64", "!!!", "the kubeconfig's client-certificate-data is not base64"},
		{"no CERTIFICATE block", noBlock, "the kubeconfig's client-certificate-data holds no CERTIFICATE PEM block"},
		{"does not parse", badPEM, "the certificate in client-certificate-data does not parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func(string) ([]byte, error) { reads++; return nil, nil }
			state, notAfter, err := deployercred.CertStatus(embeddedKubeconfigFor(tc.data, ""), "", read, now, warn)
			if reads != 0 {
				t.Fatalf("CertStatus read the certificate file %d times; embedded client-certificate-data must not be read", reads)
			}
			if err == nil || err.Error() != tc.wantErr || state != deployercred.StateUnknown || !notAfter.IsZero() {
				t.Fatalf("CertStatus = %d, %v, %v; want StateUnknown, a zero time and the error %q", state, notAfter, err, tc.wantErr)
			}
		})
	}
}
