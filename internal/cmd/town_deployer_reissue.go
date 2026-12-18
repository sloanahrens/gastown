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
// each identity sets MaxLifetime, Issue, CA and Server.
type reissueEnv struct {
	Maker       reissueMaker
	Kube        deployerreissue.Kube
	Confirm     deployerreissue.Confirm
	Writer      reissueWriter
	Probe       deployerreissue.Probe
	Switcher    deployerreissue.Switcher
	MaxLifetime func(deployercred.Identity) (time.Duration, error)
	Issue       func(ctx context.Context, kube deployerreissue.Kube, confirm deployerreissue.Confirm, id deployercred.Identity, csrYAML []byte) ([]byte, error)
	CA          []byte
	Server      string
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
// request, issues the certificate, writes the kubeconfig, reads the certificate's
// not-after, proves it and switches to it, and returns the not-after time. A
// lifetime that is not a positive whole number of days is refused before the
// request is made; a failure stops at its step (gt-7h26on).
func reissueIdentity(ctx context.Context, env reissueEnv, id deployercred.Identity, stamp string) (time.Time, error) {
	lifetime, err := env.MaxLifetime(id)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: lifetime: %w", id, err)
	}
	if lifetime <= 0 || lifetime%(24*time.Hour) != 0 {
		return time.Time{}, fmt.Errorf("reissue %s: the lifetime %v is not a whole number of days", id, lifetime)
	}
	csrYAML, newDir, err := env.Maker.Make(ctx, id, int(lifetime/(24*time.Hour)), stamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: make: %w", id, err)
	}
	certPEM, err := env.Issue(ctx, env.Kube, env.Confirm, id, csrYAML)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: issue: %w", id, err)
	}
	kubeconfig, err := env.Writer.Write(ctx, id, newDir, certPEM)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: write: %w", id, err)
	}
	notAfter, err := certNotAfter(certPEM)
	if err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: not-after: %w", id, err)
	}
	if err := deployerreissue.Reissue(ctx, env.Probe, env.Switcher, id, newDir, kubeconfig); err != nil {
		return time.Time{}, fmt.Errorf("reissue %s: reissue: %w", id, err)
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
