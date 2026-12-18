package cmd

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/steveyegge/gastown/internal/deployercred"
	"github.com/steveyegge/gastown/internal/deployerreissue"
)

// reissueEnv is the seams of one identity's reissue. The verb that runs it for
// each identity sets CA and Server.
type reissueEnv struct {
	Maker    reissueMaker
	Kube     deployerreissue.Kube
	Confirm  deployerreissue.Confirm
	Writer   reissueWriter
	Probe    deployerreissue.Probe
	Switcher deployerreissue.Switcher
	CA       []byte
	Server   string
}

// reissueMaker makes the key and signing request for id and the directory the new files go in.
type reissueMaker interface {
	Make(ctx context.Context, id deployercred.Identity, days int, stamp string) (csrYAML []byte, newDir string, err error)
}

// reissueWriter writes the kubeconfig for id's new certificate into newDir.
type reissueWriter interface {
	Write(ctx context.Context, id deployercred.Identity, newDir string, certPEM []byte) (kubeconfig string, err error)
}

// reissueIdentity reissues id's certificate at its maximum lifetime: it makes the
// request, issues the certificate, writes the kubeconfig, proves it and switches
// to it. It returns the certificate's not-after time. A failure stops at its step.
func reissueIdentity(ctx context.Context, env reissueEnv, id deployercred.Identity, stamp string) (time.Time, error) {
	lifetime, err := deployercred.MaxLifetime(id)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: days: %w", id, err)
	}
	csrYAML, newDir, err := env.Maker.Make(ctx, id, int(lifetime/(24*time.Hour)), stamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: make: %w", id, err)
	}
	certPEM, err := deployerreissue.Issue(ctx, env.Kube, env.Confirm, id, csrYAML)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: issue: %w", id, err)
	}
	kubeconfig, err := env.Writer.Write(ctx, id, newDir, certPEM)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: write: %w", id, err)
	}
	if err := deployerreissue.Reissue(ctx, env.Probe, env.Switcher, id, newDir, kubeconfig); err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: reissue: %w", id, err)
	}
	notAfter, err := certNotAfter(certPEM)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: not-after: %w", id, err)
	}
	return notAfter, nil
}

// certNotAfter returns the not-after time of the PEM certificate certPEM.
func certNotAfter(certPEM []byte) (time.Time, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return time.Time{}, errors.New("the certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse the certificate: %w", err)
	}
	return cert.NotAfter, nil
}
