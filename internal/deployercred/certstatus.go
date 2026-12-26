package deployercred

import (
	"crypto/x509"
	"encoding/base64"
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
			ClientCertificate     string `yaml:"client-certificate"`
			ClientCertificateData string `yaml:"client-certificate-data"`
		} `yaml:"user"`
	} `yaml:"users"`
}

// The two ways leafCertificate refuses; each caller words its own error.
var (
	errNoCertificateBlock = errors.New("no CERTIFICATE PEM block")
	errCertificateParse   = errors.New("certificate does not parse")
)

// CertStatus reports whether the first user's client certificate is fresh, near
// its not-after time, or expired. Embedded client-certificate-data wins over the
// path, as kubectl does, so read is not called; otherwise the path is read
// through read. A relative path is joined to dir, the kubeconfig's folder, as
// kubectl resolves it, and is refused when dir is empty or not absolute; an
// absolute path must be clean. A refusal returns StateUnknown and a zero time,
// and quotes no data: yaml and read errors are dropped because they can quote
// the document or the full path.
func CertStatus(kubeconfig []byte, dir string, read func(path string) ([]byte, error), now time.Time, warn time.Duration) (State, time.Time, error) {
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
	user := doc.Users[0].User
	if user.ClientCertificateData != "" {
		return judgeEmbedded(user.ClientCertificateData, now, warn)
	}
	certPath := user.ClientCertificate
	switch {
	case certPath == "":
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's first user has no client-certificate path")
	case !path.IsAbs(certPath):
		if dir == "" || !path.IsAbs(dir) {
			return StateUnknown, time.Time{}, errors.New("the kubeconfig's client-certificate path is not absolute")
		}
		certPath = path.Join(dir, certPath)
	case path.Clean(certPath) != certPath:
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's client-certificate path is not clean")
	}
	pemBytes, err := read(certPath)
	if err != nil {
		return StateUnknown, time.Time{}, fmt.Errorf("could not read the certificate file %s", path.Base(certPath))
	}
	cert, err := leafCertificate(pemBytes)
	switch {
	case errors.Is(err, errNoCertificateBlock):
		return StateUnknown, time.Time{}, fmt.Errorf("the certificate file %s holds no CERTIFICATE PEM block", path.Base(certPath))
	case err != nil:
		return StateUnknown, time.Time{}, fmt.Errorf("the certificate in %s does not parse", path.Base(certPath))
	}
	return judge(cert, now, warn)
}

// judgeEmbedded judges the base64 PEM in client-certificate-data; with no file
// there is no path to name, so its refusals name the field.
func judgeEmbedded(data string, now time.Time, warn time.Duration) (State, time.Time, error) {
	pemBytes, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's client-certificate-data is not base64")
	}
	cert, err := leafCertificate(pemBytes)
	switch {
	case errors.Is(err, errNoCertificateBlock):
		return StateUnknown, time.Time{}, errors.New("the kubeconfig's client-certificate-data holds no CERTIFICATE PEM block")
	case err != nil:
		return StateUnknown, time.Time{}, errors.New("the certificate in client-certificate-data does not parse")
	}
	return judge(cert, now, warn)
}

// leafCertificate parses the first CERTIFICATE block in pemBytes; other blocks,
// such as a key beside it in the same file, are skipped.
func leafCertificate(pemBytes []byte) (*x509.Certificate, error) {
	var block *pem.Block
	rest := pemBytes
	for block == nil || block.Type != "CERTIFICATE" {
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, errNoCertificateBlock
		}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errCertificateParse
	}
	return cert, nil
}

// judge places cert against now: expired at or after not-after, near within warn.
func judge(cert *x509.Certificate, now time.Time, warn time.Duration) (State, time.Time, error) {
	switch {
	case !now.Before(cert.NotAfter):
		return StateExpired, cert.NotAfter, nil
	case cert.NotAfter.Sub(now) < warn:
		return StateNear, cert.NotAfter, nil
	}
	return StateFresh, cert.NotAfter, nil
}
