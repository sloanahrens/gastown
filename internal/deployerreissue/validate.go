package deployerreissue

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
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

// Validate refuses any signing request that is not one of the three reissue identities with the exact subject, and returns its details for confirmation.
func Validate(csrYAML []byte, name deployercred.Identity) (Request, error) {
	max, err := deployercred.MaxLifetime(name)
	if err != nil || (name != deployercred.IdentityApply && name != deployercred.IdentityOps && name != deployercred.IdentityBirdRead) {
		return Request{}, fmt.Errorf("%q is not a reissue identity", name)
	}
	var obj csrObject
	if err := yaml.Unmarshal(csrYAML, &obj); err != nil {
		return Request{}, fmt.Errorf("parse the signing request: %w", err)
	}
	if obj.APIVersion != "certificates.k8s.io/v1" || obj.Kind != "CertificateSigningRequest" || obj.Metadata.Name != string(name) || obj.Spec.SignerName != "kubernetes.io/kube-apiserver-client" || len(obj.Spec.Usages) != 1 || obj.Spec.Usages[0] != "client auth" {
		return Request{}, fmt.Errorf("the request apiVersion, kind, name, signer or usages do not match a %s request", name)
	}
	if obj.Spec.ExpirationSeconds < 3600 || obj.Spec.ExpirationSeconds > int64(max/time.Second) {
		return Request{}, fmt.Errorf("the lifetime %ds is not between one hour and %s", obj.Spec.ExpirationSeconds, max)
	}
	pemBytes, decodeErr := base64.StdEncoding.DecodeString(obj.Spec.Request)
	block, _ := pem.Decode(pemBytes)
	if decodeErr != nil || block == nil || block.Type != "CERTIFICATE REQUEST" {
		return Request{}, errors.New("the embedded request is not a base64 PEM certificate request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return Request{}, fmt.Errorf("parse the embedded request: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return Request{}, fmt.Errorf("the embedded request signature does not verify: %w", err)
	}
	org := "gt-deployers"
	if name == deployercred.IdentityBirdRead {
		org = "gt-birds"
	}
	sub := csr.Subject
	extra := len(sub.Country) + len(sub.OrganizationalUnit) + len(sub.Locality) + len(sub.Province) + len(sub.StreetAddress) + len(sub.PostalCode) + len(sub.ExtraNames) + len(csr.Extensions) + len(csr.Attributes) + len(csr.DNSNames) + len(csr.EmailAddresses) + len(csr.IPAddresses) + len(csr.URIs)
	if len(sub.Names) != 2 || sub.CommonName != string(name) || len(sub.Organization) != 1 ||
		sub.Organization[0] != org || sub.SerialNumber != "" || extra != 0 {
		return Request{}, fmt.Errorf("the subject and extensions are not exactly CN=%s, O=%s with none", name, org)
	}
	return Request{Name: name, Organization: org, Days: int(time.Duration(obj.Spec.ExpirationSeconds) * time.Second / (24 * time.Hour))}, nil
}
