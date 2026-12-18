package deployerreissue

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
)

type doc struct {
	name, request, signer, usages, apiVersion, kind string
	seconds                                         int64
}

func (d doc) yaml() []byte {
	const format = "apiVersion: %s\nkind: %s\nmetadata:\n  name: %s\nspec:\n  request: %s\n  signerName: %s\n  usages: %s\n  expirationSeconds: %d\n"
	return []byte(fmt.Sprintf(format, d.apiVersion, d.kind, d.name, d.request, d.signer, d.usages, d.seconds))
}

// signed returns a base64 PEM request for subject, with an extension when ext
// is set, and its last byte flipped when corrupt is set.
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

func orgSubject(org string) pkix.Name {
	return pkix.Name{CommonName: string(deployercred.IdentityApply), Organization: []string{org}}
}

func TestValidateAccepts(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, tc := range []struct {
		id       deployercred.Identity
		lifetime time.Duration
		org      string
		days     int
	}{
		{deployercred.IdentityApply, 30 * day, "gt-deployers", 30},
		{deployercred.IdentityOps, 30 * day, "gt-deployers", 30},
		{deployercred.IdentityPolicy, day, "gt-deployers", 1},
		{deployercred.IdentityBirdRead, 90 * day, "gt-birds", 90},
		{deployercred.IdentityApply, 36 * time.Hour, "gt-deployers", 2},
		{deployercred.IdentityBirdRead, 30*day + time.Hour, "gt-birds", 31},
	} {
		t.Run(string(tc.id)+" "+tc.lifetime.String(), func(t *testing.T) {
			t.Parallel()
			_, raw, err := deployercred.NewRequest(tc.id, tc.lifetime, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Validate(raw, tc.id)
			if err != nil || got != (Request{Name: tc.id, Organization: tc.org, Days: tc.days}) {
				t.Errorf("Validate(%s) = %+v, %v; want org %s, %d days", tc.id, got, err, tc.org, tc.days)
			}
		})
	}
}

func TestValidateRefuses(t *testing.T) {
	t.Parallel()
	apply, ops, policy, hook := deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityPolicy, deployercred.IdentityHook
	base := doc{name: string(apply), request: signed(t, orgSubject("gt-deployers"), nil, false, false), signer: "kubernetes.io/kube-apiserver-client", usages: "[client auth]", apiVersion: "certificates.k8s.io/v1", kind: "CertificateSigningRequest", seconds: 30 * 24 * 3600}
	const subjectText = "the subject is not exactly CN=gt-deployer-apply, O=gt-deployers"
	limit, err := deployercred.MaxLifetime(apply)
	if err != nil {
		t.Fatal(err)
	}
	maxText := fmt.Sprintf("lifetime is not between one hour and %s", limit)
	// Attributes pkix.Name has no field for: parsed, they land only in Names.
	emailOID, dcOID := asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 1}, asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 25}
	unknownAttr := func(oid asn1.ObjectIdentifier, v string) pkix.Name {
		n := orgSubject("gt-deployers")
		n.ExtraNames = []pkix.AttributeTypeAndValue{{Type: oid, Value: v}}
		return n
	}
	rows := []struct {
		name, want, request string
		id                  deployercred.Identity
		raw                 []byte
		edit                func(*doc)
		limit               func(deployercred.Identity) (time.Duration, error)
	}{
		{name: "wrong apiVersion", want: "apiVersion is not certificates.k8s.io/v1", edit: func(d *doc) { d.apiVersion = "v1" }},
		{name: "wrong kind", want: "kind is not CertificateSigningRequest", edit: func(d *doc) { d.kind = "Certificate" }},
		{name: "wrong metadata name", want: "name is not gt-deployer-apply", edit: func(d *doc) { d.name = string(ops) }},
		{name: "wrong signer", want: "signer is not kubernetes.io/kube-apiserver-client", edit: func(d *doc) { d.signer = "example.com/other" }},
		{name: "extra usage", want: "usages are not exactly client auth", edit: func(d *doc) { d.usages = "[client auth, digital signature]" }},
		{name: "missing usage", want: "usages are not exactly client auth", edit: func(d *doc) { d.usages = "[]" }},
		{name: "over maximum lifetime", want: maxText, edit: func(d *doc) { d.seconds = 30*24*3600 + 1 }},
		{name: "under one hour lifetime", want: maxText, edit: func(d *doc) { d.seconds = 3599 }},
		{name: "system:masters organization", want: subjectText, request: signed(t, orgSubject("system:masters"), nil, false, false)},
		{name: "second organization", want: subjectText, request: signed(t, pkix.Name{CommonName: string(apply), Organization: []string{"gt-deployers", "gt-other"}}, nil, false, false)},
		{name: "extra subject field", want: subjectText, request: signed(t, pkix.Name{CommonName: string(apply), Organization: []string{"gt-deployers"}, OrganizationalUnit: []string{"ops"}}, nil, false, false)},
		{name: "emailAddress subject attribute", want: subjectText, request: signed(t, unknownAttr(emailOID, "a@example.com"), nil, false, false)},
		{name: "domainComponent subject attribute", want: subjectText, request: signed(t, unknownAttr(dcOID, "example"), nil, false, false)},
		{name: "SAN present", want: "the request carries a subject alternative name", request: signed(t, orgSubject("gt-deployers"), []string{"example.com"}, false, false)},
		{name: "extension present", want: "the request carries an extension", request: signed(t, orgSubject("gt-deployers"), nil, true, false)},
		{name: "bad request signature", want: "the embedded request signature does not verify", request: signed(t, orgSubject("gt-deployers"), nil, false, true)},
		{name: "policy two days", want: "lifetime is not between one hour and 24h0m0s", id: policy, request: signed(t, pkix.Name{CommonName: string(policy), Organization: []string{"gt-deployers"}}, nil, false, false), edit: func(d *doc) { d.name = string(policy); d.seconds = 2 * 24 * 3600 }},
		{name: "hook identity", want: "gt-deployer-hook is not a reissue identity", id: hook},
		{name: "unparsable YAML", want: "parse the signing request", raw: []byte("apiVersion: [\n")},
		{name: "empty stream", want: "the signing request stream is empty", raw: []byte{}},
		{name: "two documents", want: "the stream has more than one document", raw: append(append(base.yaml(), "---\n"...), base.yaml()...)},
		{name: "malformed second document", want: "read past the first document", raw: append(append(base.yaml(), "---\n"...), "apiVersion: [\n"...)},
		{name: "embedded request not PEM", want: "the embedded request is not a base64 PEM certificate request", request: base64.StdEncoding.EncodeToString([]byte("not a pem"))},
		{name: "embedded request does not parse", want: "the embedded request does not parse", request: base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: []byte("garbage")}))},
		{name: "lifetime limit lookup fails", want: "look up the lifetime limit: no limit", limit: func(deployercred.Identity) (time.Duration, error) { return 0, errors.New("no limit") }},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			in, lim := r.raw, r.limit
			if in == nil {
				d := base
				if r.request != "" {
					d.request = r.request
				}
				if r.edit != nil {
					r.edit(&d)
				}
				in = d.yaml()
			}
			if lim == nil {
				lim = deployercred.MaxLifetime
			}
			id := r.id
			if id == "" {
				id = apply
			}
			_, err := validate(in, id, lim)
			// A wrapped row's text is followed by the cause after ": ".
			if err == nil || (err.Error() != r.want && !strings.HasPrefix(err.Error(), r.want+": ")) {
				t.Fatalf("validate(%s) error = %v, want %q", r.name, err, r.want)
			}
		})
	}
}
