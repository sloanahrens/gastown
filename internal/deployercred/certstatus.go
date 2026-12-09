package deployercred

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"path"
	"time"

	"gopkg.in/yaml.v3"
)

// State is a client certificate's position relative to its not-after time. The
// zero value is StateUnknown, so a State nobody set never reads as healthy.
type State int

// States CertStatus reports.
const (
	StateUnknown State = iota
	StateFresh
	StateNear
	StateExpired
)

// kubeconfigUsers is the part of a kubeconfig CertStatus reads.
type kubeconfigUsers struct {
	Users []struct {
		User struct {
			ClientCertificate string `yaml:"client-certificate"`
		} `yaml:"user"`
	} `yaml:"users"`
}

// CertStatus reports whether the first user's client certificate, read through
// read, is fresh, near its not-after time, or expired. A refusal returns
// StateUnknown and a zero time, and quotes no data: yaml and read errors are
// dropped because they can quote the document or the full path.
func CertStatus(kubeconfig []byte, read func(path string) ([]byte, error), now time.Time, warn time.Duration) (State, time.Time, error) {
	if read == nil {
		return StateUnknown, time.Time{}, errors.New("the certificate reader is nil")
	}
	var doc kubeconfigUsers
	if err := yaml.Unmarshal(kubeconfig, &doc); err != nil {
		return StateUnknown, time.Time{}, errors.New("the data is not a kubeconfig")
	}
	if len(doc.Users) == 0 {
		return StateUnknown, time.Time{}, errors.New("the kubeconfig names no user")
	}
	certPath := doc.Users[0].User.ClientCertificate
	switch {
	case certPath == "":
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's first user has no client-certificate path")
	case !path.IsAbs(certPath):
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's client-certificate path is not absolute")
	case path.Clean(certPath) != certPath:
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's client-certificate path is not clean")
	}
	pemBytes, err := read(certPath)
	if err != nil {
		return StateUnknown, time.Time{}, fmt.Errorf("could not read the certificate file %s", path.Base(certPath))
	}
	var block *pem.Block
	rest := pemBytes
	for block == nil || block.Type != "CERTIFICATE" {
		block, rest = pem.Decode(rest)
		if block == nil {
			return StateUnknown, time.Time{}, fmt.Errorf("the certificate file %s holds no CERTIFICATE PEM block", path.Base(certPath))
		}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return StateUnknown, time.Time{}, fmt.Errorf("the certificate in %s does not parse", path.Base(certPath))
	}
	switch {
	case !now.Before(cert.NotAfter):
		return StateExpired, cert.NotAfter, nil
	case cert.NotAfter.Sub(now) < warn:
		return StateNear, cert.NotAfter, nil
	}
	return StateFresh, cert.NotAfter, nil
}
