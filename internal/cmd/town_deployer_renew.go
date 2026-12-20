package cmd

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/deployercred"
)

type townDeployerRenewEnv struct {
	identity string
	window   time.Duration
	ifDue    bool
	getenv   func(string) string
	home     func() (string, error)
	now      func() time.Time
	readFile func(string) ([]byte, error)
	renew    func(context.Context) (time.Time, error)
	out      io.Writer
}

var renewState townDeployerRenewEnv

var townDeployerRenewCmd = &cobra.Command{Use: "renew", Short: "Renew gt-deployer-ops without the break-glass credential", Args: cobra.NoArgs, RunE: runTownDeployerRenew}

func runTownDeployerRenew(cmd *cobra.Command, _ []string) error {
	renewState.getenv, renewState.home, renewState.now, renewState.readFile, renewState.out = os.Getenv, os.UserHomeDir, time.Now, os.ReadFile, cmd.OutOrStdout()
	renewState.renew = func(ctx context.Context) (time.Time, error) {
		return opsRenewIn(ctx, renewState.home, renewState.now, deployercred.Disk{}, (*exec.Cmd).Run, user.Current, opsRenewEnv, os.RemoveAll)
	}
	return runTownDeployerRenewIn(cmd.Context(), renewState)
}

func init() {
	townDeployerCmd.AddCommand(townDeployerRenewCmd)
	townDeployerRenewCmd.Flags().StringVar(&renewState.identity, "identity", "", "ops (required)")
	townDeployerRenewCmd.Flags().BoolVar(&renewState.ifDue, "if-due", false, "renew only when the certificate is due")
	townDeployerRenewCmd.Flags().DurationVar(&renewState.window, "window", 480*time.Hour, "how close to expiry counts as due")
	_ = townDeployerRenewCmd.MarkFlagRequired("identity")
}

func runTownDeployerRenewIn(ctx context.Context, env townDeployerRenewEnv) error {
	if env.getenv(podEnv) != "" {
		return fmt.Errorf("gt town deployer renew refuses inside a pod, where %s is set", podEnv)
	}
	if env.identity != "ops" {
		return fmt.Errorf("--identity %q is not ops: apply renews in the deployer runner and the other identities never renew themselves", env.identity)
	}
	limit := deployercred.OpsMaxLifetime
	if env.window < 24*time.Hour || env.window > limit {
		return fmt.Errorf("--window %s is not between 24h and %s", env.window, limit)
	}
	home, err := env.home()
	if err != nil {
		return fmt.Errorf("finding the home directory: %w", err)
	}
	path := home + "/.config/gt/deployer-certs/gt-deployer-ops.crt"
	certPEM, err := env.readFile(path)
	if err != nil {
		return fmt.Errorf("reading the gt-deployer-ops certificate %s: %w", path, err)
	}
	notAfter, due, err := certDue(certPEM, env.now(), env.window)
	if err != nil {
		return fmt.Errorf("reading the gt-deployer-ops certificate %s: %w", path, err)
	}
	if env.ifDue && !due {
		_, err = fmt.Fprintf(env.out, "gt-deployer-ops not due until %s\n", notAfter.UTC().Format("2006-01-02"))
		return err
	}
	if env.renew == nil {
		return fmt.Errorf("the renewal is not wired")
	}
	renewed, err := env.renew(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(env.out, "renewed gt-deployer-ops until %s\n", renewed.UTC().Format("2006-01-02"))
	return err
}

func certDue(certPEM []byte, now time.Time, window time.Duration) (notAfter time.Time, due bool, err error) {
	for {
		block, rest := pem.Decode(certPEM)
		if block == nil {
			return time.Time{}, false, fmt.Errorf("the file holds no certificate")
		}
		certPEM = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("the certificate does not parse: %w", err)
		}
		return cert.NotAfter, cert.NotAfter.Sub(now) <= window, nil
	}
}
