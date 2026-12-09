package deployercred

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// State is a client certificate's position relative to its not-after time.
type State int

// States CertStatus reports.
const (
	StateFresh State = iota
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

// CertStatus reports whether the kubeconfig's first user's client certificate, a
// path read through read, is fresh, near its not-after time, or expired. Each
// refusal names the problem and quotes none of the data; the yaml and read errors
// are dropped because they can quote the document or the full path, so only the
// certificate path's base name is echoed.
func CertStatus(kubeconfig []byte, read func(path string) ([]byte, error), now time.Time, warn time.Duration) (State, time.Time, error) {
	if read == nil {
		return StateFresh, time.Time{}, errors.New("the certificate reader is nil")
	}
	var doc kubeconfigUsers
	if err := yaml.Unmarshal(kubeconfig, &doc); err != nil {
		return StateFresh, time.Time{}, errors.New("the data is not a kubeconfig")
	}
	if len(doc.Users) == 0 {
		return StateFresh, time.Time{}, errors.New("the kubeconfig names no user")
	}
	path := doc.Users[0].User.ClientCertificate
	if path == "" {
		return StateFresh, time.Time{}, errors.New("the kubeconfig's first user has no client-certificate path")
	}
	pemBytes, err := read(path)
	if err != nil {
		return StateFresh, time.Time{}, fmt.Errorf("could not read the certificate file %s", filepath.Base(path))
	}
	var block *pem.Block
	rest := pemBytes
	for block == nil || block.Type != "CERTIFICATE" {
		block, rest = pem.Decode(rest)
		if block == nil {
			return StateFresh, time.Time{}, fmt.Errorf("the certificate file %s holds no CERTIFICATE PEM block", filepath.Base(path))
		}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return StateFresh, time.Time{}, fmt.Errorf("the certificate in %s does not parse", filepath.Base(path))
	}
	switch {
	case !now.Before(cert.NotAfter):
		return StateExpired, cert.NotAfter, nil
	case cert.NotAfter.Sub(now) < warn:
		return StateNear, cert.NotAfter, nil
	}
	return StateFresh, cert.NotAfter, nil
}
