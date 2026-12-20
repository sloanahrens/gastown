package csrapprove_test

import (
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/csrapprove"
	"github.com/steveyegge/gastown/internal/deployercred"
)

// csrDoc is the part of the CertificateSigningRequest YAML a row edits.
type csrDoc struct {
	Spec struct {
		Request           string   `yaml:"request"`
		SignerName        string   `yaml:"signerName"`
		Usages            []string `yaml:"usages"`
		ExpirationSeconds int64    `yaml:"expirationSeconds"`
	} `yaml:"spec"`
}

// signedRequest returns the request deployercred.NewRequest writes for id.
// editCSR rewrites the embedded CSR with a fresh signature; editDoc edits the
// object fields.
func signedRequest(t *testing.T, id string, editCSR func(*x509.CertificateRequest), editDoc func(*csrDoc)) csrapprove.Request {
	t.Helper()
	keyPEM, raw, err := deployercred.NewRequest(deployercred.Identity(id), 24*time.Hour, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var doc csrDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if editCSR != nil {
		block, _ := pem.Decode(keyPEM)
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: id, Organization: []string{"gt-deployers"}}}
		editCSR(tmpl)
		der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
		if err != nil {
			t.Fatal(err)
		}
		doc.Spec.Request = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
	}
	if editDoc != nil {
		editDoc(&doc)
	}
	return csrapprove.Request{Name: id, Username: id, SignerName: doc.Spec.SignerName, Usages: doc.Spec.Usages, ExpirationSeconds: doc.Spec.ExpirationSeconds, Request: doc.Spec.Request}
}

func TestDecideChecksTheRequest(t *testing.T) {
	t.Parallel()
	apply, ops := string(deployercred.IdentityApply), string(deployercred.IdentityOps)
	const (
		own      = "the requester is the identity"
		notSelf  = "the requester is not the identity"
		settled  = "already settled"
		refused  = "request refused: "
		usageErr = "usages are not exactly client auth"
		lifeErr  = "lifetime is not between one hour and 720h0m0s"
	)
	wrongSubject := func(id, cn, org string) csrapprove.Request {
		return signedRequest(t, id, func(c *x509.CertificateRequest) {
			c.Subject = pkix.Name{CommonName: cn, Organization: []string{org}}
		}, nil)
	}
	flipSignature := func(doc *csrDoc) {
		b, err := base64.StdEncoding.DecodeString(doc.Spec.Request)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(b)
		block.Bytes[len(block.Bytes)-1] ^= 0xff
		doc.Spec.Request = base64.StdEncoding.EncodeToString(pem.EncodeToMemory(block))
	}
	settledWrong := wrongSubject(ops, apply, "gt-deployers")
	settledWrong.Approved = true
	wrongRequesterWrong := wrongSubject(ops, apply, "gt-deployers")
	wrongRequesterWrong.Username = apply
	for _, r := range []struct {
		name   string
		req    csrapprove.Request
		action csrapprove.Action
		reason string
	}{
		{"ops request with apply subject", wrongSubject(ops, apply, "gt-deployers"), csrapprove.ActionDeny, refused + "the subject is not exactly CN=" + ops + ", O=gt-deployers"},
		{"apply request with system masters", wrongSubject(apply, apply, "system:masters"), csrapprove.ActionDeny, refused + "the subject is not exactly CN=" + apply + ", O=gt-deployers"},
		{"request with second organization", signedRequest(t, apply, func(c *x509.CertificateRequest) { c.Subject.Organization = append(c.Subject.Organization, "other") }, nil), csrapprove.ActionDeny, refused + "the subject is not exactly CN=" + apply + ", O=gt-deployers"},
		{"request with extra OU", signedRequest(t, apply, func(c *x509.CertificateRequest) { c.Subject.OrganizationalUnit = []string{"ops"} }, nil), csrapprove.ActionDeny, refused + "the subject is not exactly CN=" + apply + ", O=gt-deployers"},
		{"request with SAN", signedRequest(t, apply, func(c *x509.CertificateRequest) { c.DNSNames = []string{"deployer.example"} }, nil), csrapprove.ActionDeny, refused + "the request carries a subject alternative name"},
		{"request with extension", signedRequest(t, apply, func(c *x509.CertificateRequest) {
			c.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 55555, 1}, Value: []byte{0x05, 0x00}}}
		}, nil), csrapprove.ActionDeny, refused + "the request carries an extension"},
		{"wrong signer", signedRequest(t, apply, nil, func(d *csrDoc) { d.Spec.SignerName = "kubernetes.io/kubelet-serving" }), csrapprove.ActionDeny, refused + "signer is not kubernetes.io/kube-apiserver-client"},
		{"client and server usages", signedRequest(t, apply, nil, func(d *csrDoc) { d.Spec.Usages = []string{"client auth", "server auth"} }), csrapprove.ActionDeny, refused + usageErr},
		{"empty usages", signedRequest(t, apply, nil, func(d *csrDoc) { d.Spec.Usages = []string{} }), csrapprove.ActionDeny, refused + usageErr},
		{"thirty days and one second", signedRequest(t, apply, nil, func(d *csrDoc) { d.Spec.ExpirationSeconds = 30*86400 + 1 }), csrapprove.ActionDeny, refused + lifeErr},
		{"fifty-nine minutes", signedRequest(t, apply, nil, func(d *csrDoc) { d.Spec.ExpirationSeconds = 59 * 60 }), csrapprove.ActionDeny, refused + lifeErr},
		{"request is not PEM", signedRequest(t, apply, nil, func(d *csrDoc) { d.Spec.Request = base64.StdEncoding.EncodeToString([]byte("not a pem")) }), csrapprove.ActionDeny, refused + "the embedded request is not a base64 PEM certificate request"},
		{"signature flipped", signedRequest(t, apply, nil, flipSignature), csrapprove.ActionDeny, refused + "the embedded request signature does not verify: x509: ECDSA verification failure"},
		{"settled with wrong subject", settledWrong, csrapprove.ActionSkip, settled},
		{"wrong requester with wrong subject", wrongRequesterWrong, csrapprove.ActionDeny, notSelf},
		{"approve apply", signedRequest(t, apply, nil, nil), csrapprove.ActionApprove, own},
		{"approve ops", signedRequest(t, ops, nil, nil), csrapprove.ActionApprove, own},
	} {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			if got := csrapprove.Decide(r.req); got != (csrapprove.Decision{Action: r.action, Reason: r.reason}) {
				t.Fatalf("Decide(%s) = %+v, want %s %q", r.name, got, r.action, r.reason)
			}
		})
	}
}
