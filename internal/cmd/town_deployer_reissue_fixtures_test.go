package cmd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"maps"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// newReissueCert returns the base64 of a PEM CERTIFICATE that is self-signed by a
// P-256 key, with subject CN=id and organization gt-deployers (gt-birds for
// gt-bird-read) and the given NotAfter. It is the form kubectl prints in
// .status.certificate.
func newReissueCert(t *testing.T, id deployercred.Identity, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	org := "gt-deployers"
	if id == deployercred.IdentityBirdRead {
		org = "gt-birds"
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: string(id), Organization: []string{org}},
		NotBefore:    notAfter.Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return []byte(base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
}

// reissueProofAnswers returns the four probe answers a correct identity gives,
// keyed by the probe's joined argument list.
func reissueProofAnswers(id deployercred.Identity) map[string]string {
	canExec, canPatch := "no", "no"
	switch id {
	case deployercred.IdentityOps:
		canExec = "yes"
	case deployercred.IdentityApply:
		canPatch = "yes"
	}
	return map[string]string{
		"auth whoami -o jsonpath={.status.userInfo.username}": string(id),
		"auth can-i get secrets -n gt":                        "no",
		"auth can-i create pods --subresource=exec -n gt":     canExec,
		"auth can-i patch deployments -n gt":                  canPatch,
	}
}

func TestReissueFixtureCert(t *testing.T) {
	t.Parallel()
	notAfter := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		id  deployercred.Identity
		org string
	}{
		{deployercred.IdentityApply, "gt-deployers"},
		{deployercred.IdentityOps, "gt-deployers"},
		{deployercred.IdentityBirdRead, "gt-birds"},
	} {
		t.Run(string(tc.id), func(t *testing.T) {
			t.Parallel()
			raw, err := base64.StdEncoding.DecodeString(string(newReissueCert(t, tc.id, notAfter)))
			if err != nil {
				t.Fatalf("decode base64: %v", err)
			}
			block, _ := pem.Decode(raw)
			if block == nil || block.Type != "CERTIFICATE" {
				t.Fatalf("PEM block: want CERTIFICATE, got none")
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatalf("parse certificate: %v", err)
			}
			if cert.Subject.CommonName != string(tc.id) {
				t.Errorf("subject CN: got %q, want %q", cert.Subject.CommonName, tc.id)
			}
			if !slices.Equal(cert.Subject.Organization, []string{tc.org}) {
				t.Errorf("organization: got %v, want [%s]", cert.Subject.Organization, tc.org)
			}
			if !cert.NotAfter.Equal(notAfter) {
				t.Errorf("NotAfter: got %v, want %v", cert.NotAfter, notAfter)
			}
		})
	}
}

func TestReissueProofAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id          deployercred.Identity
		exec, patch string
	}{
		{deployercred.IdentityOps, "yes", "no"},
		{deployercred.IdentityApply, "no", "yes"},
		{deployercred.IdentityBirdRead, "no", "no"},
	} {
		t.Run(string(tc.id), func(t *testing.T) {
			t.Parallel()
			want := map[string]string{
				"auth whoami -o jsonpath={.status.userInfo.username}": string(tc.id),
				"auth can-i get secrets -n gt":                        "no",
				"auth can-i create pods --subresource=exec -n gt":     tc.exec,
				"auth can-i patch deployments -n gt":                  tc.patch,
			}
			if got := reissueProofAnswers(tc.id); !maps.Equal(got, want) {
				t.Errorf("proof answers: got %v, want %v", got, want)
			}
		})
	}
}
