package deployerreissue_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

type doc struct {
	name, request, signer, usages, apiVersion, kind string
	seconds                                         int64
}

func (d doc) yaml() []byte {
	const format = "apiVersion: %s\nkind: %s\nmetadata:\n  name: %s\nspec:\n  request: %s\n  signerName: %s\n  usages: %s\n  expirationSeconds: %d\n"
	return []byte(fmt.Sprintf(format, d.apiVersion, d.kind, d.name, d.request, d.signer, d.usages, d.seconds))
}
func signed(t *testing.T, subject pkix.Name, dns []string, ext, corrupt bool) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.CertificateRequest{Subject: subject, DNSNames: dns}
	if ext {
		tmpl.ExtraExtensions = []pkix.Extension{{Id: []int{1, 2, 3, 4}, Value: []byte{5, 0}}}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		t.Fatal(err)
	}
	if corrupt {
		der[len(der)-1] ^= 0xff
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}
func orgSubject(orgs ...string) pkix.Name {
	return pkix.Name{CommonName: string(deployercred.IdentityApply), Organization: orgs}
}
func TestValidateAccepts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id   deployercred.Identity
		org  string
		days int
	}{{deployercred.IdentityApply, "gt-deployers", 30}, {deployercred.IdentityOps, "gt-deployers", 30}, {deployercred.IdentityBirdRead, "gt-birds", 90}} {
		t.Run(string(tc.id), func(t *testing.T) {
			t.Parallel()
			_, raw, err := deployercred.NewRequest(tc.id, time.Duration(tc.days)*24*time.Hour, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			got, err := deployerreissue.Validate(raw, tc.id)
			if err != nil || got != (deployerreissue.Request{Name: tc.id, Organization: tc.org, Days: tc.days}) {
				t.Errorf("Validate(%s) = %+v, %v; want org %s, %d days", tc.id, got, err, tc.org, tc.days)
			}
		})
	}
}
func TestValidateRefuses(t *testing.T) {
	t.Parallel()
	apply, ops, policy, hook := deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityPolicy, deployercred.IdentityHook
	base := doc{name: string(apply), request: signed(t, orgSubject("gt-deployers"), nil, false, false), signer: "kubernetes.io/kube-apiserver-client", usages: "[client auth]", apiVersion: "certificates.k8s.io/v1", kind: "CertificateSigningRequest", seconds: int64(30*24*time.Hour) / int64(time.Second)}
	rows := []struct {
		name, want, request string
		id                  deployercred.Identity
		edit                func(d *doc)
	}{
		{"wrong apiVersion", "apiVersion", "", "", func(d *doc) { d.apiVersion = "v1" }},
		{"wrong kind", "kind", "", "", func(d *doc) { d.kind = "Certificate" }},
		{"wrong metadata name", "name, signer or usages", "", "", func(d *doc) { d.name = string(ops) }},
		{"wrong signer", "name, signer or usages", "", "", func(d *doc) { d.signer = "example.com/other" }},
		{"extra usage", "name, signer or usages", "", "", func(d *doc) { d.usages = "[client auth, digital signature]" }},
		{"missing usage", "name, signer or usages", "", "", func(d *doc) { d.usages = "[]" }},
		{"over maximum lifetime", "lifetime", "", "", func(d *doc) { d.seconds = int64(30*24*time.Hour)/int64(time.Second) + 1 }},
		{"under one hour lifetime", "lifetime", "", "", func(d *doc) { d.seconds = 3599 }},
		{"system:masters organization", "subject", signed(t, orgSubject("system:masters"), nil, false, false), "", nil},
		{"second organization", "subject", signed(t, orgSubject("gt-deployers", "gt-other"), nil, false, false), "", nil},
		{"extra subject field", "subject", signed(t, pkix.Name{CommonName: string(apply), Organization: []string{"gt-deployers"}, OrganizationalUnit: []string{"ops"}}, nil, false, false), "", nil},
		{"SAN present", "subject", signed(t, orgSubject("gt-deployers"), []string{"example.com"}, false, false), "", nil},
		{"extension present", "subject", signed(t, orgSubject("gt-deployers"), nil, true, false), "", nil},
		{"bad request signature", "signature", signed(t, orgSubject("gt-deployers"), nil, false, true), "", nil},
		{"policy identity", "reissue identity", "", policy, nil},
		{"hook identity", "reissue identity", "", hook, nil},
		{"unparsable YAML", "parse the signing request", "", "", func(d *doc) { d.name = "[" }},
		{"unparsable embedded request", "base64 PEM", base64.StdEncoding.EncodeToString([]byte("not a pem")), "", nil},
		{"unparsable embedded request DER", "parse the embedded", base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: []byte("garbage")})), "", nil},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			d := base
			if r.request != "" {
				d.request = r.request
			}
			if r.edit != nil {
				r.edit(&d)
			}
			id := r.id
			if id == "" {
				id = apply
			}
			_, err := deployerreissue.Validate(d.yaml(), id)
			if err == nil || !strings.Contains(err.Error(), r.want) {
				t.Fatalf("Validate(%s) error = %v, want containing %q", r.name, err, r.want)
			}
		})
	}
}
