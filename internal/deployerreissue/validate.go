package deployerreissue

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/deployercred"
)

// Request is a validated signing request, for the confirmation summary.
type Request struct {
	Name         deployercred.Identity
	Organization string
	Days         int
}

type csrObject struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Request           string   `yaml:"request"`
		SignerName        string   `yaml:"signerName"`
		Usages            []string `yaml:"usages"`
		ExpirationSeconds int64    `yaml:"expirationSeconds"`
	} `yaml:"spec"`
}

// Validate refuses any signing request that is not one of the four reissue
// identities with the exact subject. The approval runs under the cluster's
// admin credential, and RBAC cannot bound the approver by subject.
func Validate(csrYAML []byte, name deployercred.Identity) (Request, error) {
	return validate(csrYAML, name, deployercred.MaxLifetime)
}

// validate is Validate with the lifetime limit passed in, so a test can drive
// the limit lookup's failure.
func validate(csrYAML []byte, name deployercred.Identity, maxLifetime func(deployercred.Identity) (time.Duration, error)) (Request, error) {
	if _, err := reissueOrganization(name); err != nil {
		return Request{}, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(csrYAML))
	var obj csrObject
	if err := dec.Decode(&obj); err != nil {
		if errors.Is(err, io.EOF) {
			return Request{}, errors.New("the signing request stream is empty")
		}
		return Request{}, fmt.Errorf("parse the signing request: %w", err)
	}
	// yaml.Unmarshal reads only the first document, so the rest of the stream
	// would reach kubectl apply unvalidated: a second document, or a read
	// error after the first, refuses the whole input.
	var rest any
	switch err := dec.Decode(&rest); {
	case err == nil:
		return Request{}, errors.New("the stream has more than one document")
	case !errors.Is(err, io.EOF):
		return Request{}, fmt.Errorf("read past the first document: %w", err)
	}
	if obj.APIVersion != "certificates.k8s.io/v1" {
		return Request{}, errors.New("apiVersion is not certificates.k8s.io/v1")
	}
	if obj.Kind != "CertificateSigningRequest" {
		return Request{}, errors.New("kind is not CertificateSigningRequest")
	}
	if obj.Metadata.Name != string(name) {
		return Request{}, fmt.Errorf("name is not %s", name)
	}
	return validateSpec(name, obj.Spec.SignerName, obj.Spec.Usages, obj.Spec.ExpirationSeconds, obj.Spec.Request, maxLifetime)
}

// ValidateSpec runs Validate's request checks over fields read from a signing
// request object, so an approver holding the object refuses what Validate does.
func ValidateSpec(name deployercred.Identity, signer string, usages []string, expirationSeconds int64, requestB64 string) (Request, error) {
	return validateSpec(name, signer, usages, expirationSeconds, requestB64, deployercred.MaxLifetime)
}

// validateSpec is ValidateSpec with the lifetime limit passed in, so validate
// can pass the limit its test drives.
func validateSpec(name deployercred.Identity, signer string, usages []string, expirationSeconds int64, requestB64 string, maxLifetime func(deployercred.Identity) (time.Duration, error)) (Request, error) {
	org, err := reissueOrganization(name)
	if err != nil {
		return Request{}, err
	}
	if signer != "kubernetes.io/kube-apiserver-client" {
		return Request{}, errors.New("signer is not kubernetes.io/kube-apiserver-client")
	}
	if len(usages) != 1 || usages[0] != "client auth" {
		return Request{}, errors.New("usages are not exactly client auth")
	}
	limit, err := maxLifetime(name)
	if err != nil {
		return Request{}, fmt.Errorf("look up the lifetime limit: %w", err)
	}
	if expirationSeconds < int64(time.Hour/time.Second) || expirationSeconds > int64(limit/time.Second) {
		return Request{}, fmt.Errorf("lifetime is not between one hour and %s", limit)
	}
	pemBytes, err := base64.StdEncoding.DecodeString(requestB64)
	block, _ := pem.Decode(pemBytes)
	if err != nil || block == nil || block.Type != "CERTIFICATE REQUEST" {
		return Request{}, errors.New("the embedded request is not a base64 PEM certificate request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return Request{}, fmt.Errorf("the embedded request does not parse: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return Request{}, fmt.Errorf("the embedded request signature does not verify: %w", err)
	}
	// The subject strings compare whole, so any field beyond CN and O differs.
	if csr.Subject.String() != (pkix.Name{CommonName: string(name), Organization: []string{org}}).String() {
		return Request{}, fmt.Errorf("the subject is not exactly CN=%s, O=%s", name, org)
	}
	if len(csr.DNSNames)+len(csr.EmailAddresses)+len(csr.IPAddresses)+len(csr.URIs) != 0 {
		return Request{}, errors.New("the request carries a subject alternative name")
	}
	if len(csr.Extensions) != 0 {
		return Request{}, errors.New("the request carries an extension")
	}
	// Rounded up, so the confirmation never understates the lifetime.
	days := (expirationSeconds + 86399) / 86400
	return Request{Name: name, Organization: org, Days: int(days)}, nil
}

// reissueOrganization returns the subject organization of a reissue identity,
// or a refusal for any other identity.
func reissueOrganization(name deployercred.Identity) (string, error) {
	switch name {
	case deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityPolicy:
		return "gt-deployers", nil
	case deployercred.IdentityBirdRead:
		return "gt-birds", nil
	default:
		return "", fmt.Errorf("%s is not a reissue identity", name)
	}
}
