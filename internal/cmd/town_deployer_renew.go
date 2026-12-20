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
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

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
	allowed  func(identity string) error
	renew    func(context.Context) (time.Time, error)
	out      io.Writer
}

var renewState townDeployerRenewEnv

var townDeployerRenewCmd = &cobra.Command{Use: "renew", Short: "Renew gt-deployer-ops without the break-glass credential", Args: cobra.NoArgs, RunE: runTownDeployerRenew}

// productionRenewEnv is a renewal's production setup: process, clock, files, login and renewal.
func productionRenewEnv(identity string, ifDue bool, window time.Duration, out io.Writer) townDeployerRenewEnv {
	e := townDeployerRenewEnv{identity: identity, window: window, ifDue: ifDue, getenv: os.Getenv, home: os.UserHomeDir, now: time.Now, readFile: os.ReadFile, out: out}
	e.allowed = townDeployerRenewAllowed(user.Current)
	e.renew = townDeployerRenewClosure(e.identity, e.home, e.now, (*exec.Cmd).Run, user.Current, applyKubeconfigEnv)
	return e
}

func runTownDeployerRenew(cmd *cobra.Command, _ []string) error {
	renewState = productionRenewEnv(renewState.identity, renewState.ifDue, renewState.window, cmd.OutOrStdout())
	return runTownDeployerRenewIn(cmd.Context(), renewState)
}

// townDeployerRenewClosure is the renew seam that runTownDeployerRenew sets:
// apply renews through applyRenewIn with applyBuild, ops through opsRenewIn.
func townDeployerRenewClosure(identity string, home func() (string, error), now func() time.Time, run func(*exec.Cmd) error, current func() (*user.User, error), applyBuild func(string, func(*exec.Cmd) error, func() (*user.User, error)) (reissueEnv, error)) func(context.Context) (time.Time, error) {
	return func(ctx context.Context) (time.Time, error) {
		if identity == "apply" {
			return applyRenewIn(ctx, home, now, run, current, applyBuild)
		}
		return opsRenewIn(ctx, home, now, deployercred.Disk{}, run, current, opsRenewEnv, os.RemoveAll)
	}
}

func init() {
	townDeployerCmd.AddCommand(townDeployerRenewCmd)
	townDeployerRenewCmd.Flags().StringVar(&renewState.identity, "identity", "", "ops or apply (required)")
	townDeployerRenewCmd.Flags().BoolVar(&renewState.ifDue, "if-due", false, "renew only when the certificate is due")
	townDeployerRenewCmd.Flags().DurationVar(&renewState.window, "window", 480*time.Hour, "how close to expiry counts as due")
	_ = townDeployerRenewCmd.MarkFlagRequired("identity")
}

func runTownDeployerRenewIn(ctx context.Context, env townDeployerRenewEnv) error {
	if env.getenv(podEnv) != "" {
		return fmt.Errorf("gt town deployer renew refuses inside a pod, where %s is set", podEnv)
	}
	if env.identity != "ops" && env.identity != "apply" {
		return fmt.Errorf("--identity %q is not ops or apply: apply renews in the deployer runner and the other identities never renew themselves", env.identity)
	}
	limit := deployercred.OpsMaxLifetime
	if env.window < 24*time.Hour || env.window > limit {
		return fmt.Errorf("--window %s is not between 24h and %s", env.window, limit)
	}
	if env.allowed == nil {
		return fmt.Errorf("the login check is not wired")
	}
	if err := env.allowed(env.identity); err != nil {
		return err
	}
	home, err := env.home()
	if err != nil {
		return fmt.Errorf("finding the home directory: %w", err)
	}
	name, path := "gt-deployer-ops", home+"/.config/gt/deployer-certs/gt-deployer-ops.crt"
	if env.identity == "apply" {
		name = "gt-deployer-apply"
		if path, err = applyCertPath(env.readFile); err != nil {
			return err
		}
	}
	certPEM, err := env.readFile(path)
	if err != nil {
		return fmt.Errorf("reading the %s certificate %s: %w", name, path, err)
	}
	notAfter, due, err := certDue(certPEM, env.now(), env.window)
	if err != nil {
		return fmt.Errorf("reading the %s certificate %s: %w", name, path, err)
	}
	if env.ifDue && !due {
		_, err = fmt.Fprintf(env.out, "%s not due until %s\n", name, notAfter.UTC().Format("2006-01-02"))
		return err
	}
	if env.renew == nil {
		return fmt.Errorf("the renewal is not wired")
	}
	renewed, err := env.renew(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(env.out, "renewed %s until %s\n", name, renewed.UTC().Format("2006-01-02"))
	return err
}

// applyCertPath returns the client certificate that the apply kubeconfig names as
// users[0].user.client-certificate. Errors name the file, never its content.
func applyCertPath(readFile func(string) ([]byte, error)) (string, error) {
	body, err := readFile(reissueApplyKubeconfig)
	if err != nil {
		return "", fmt.Errorf("reading the gt-deployer-apply kubeconfig %s: %w", reissueApplyKubeconfig, err)
	}
	var kc struct {
		Users []struct {
			User struct {
				Cert string `yaml:"client-certificate"`
			} `yaml:"user"`
		} `yaml:"users"`
	}
	if err := yaml.Unmarshal(body, &kc); err != nil {
		return "", fmt.Errorf("parsing the gt-deployer-apply kubeconfig %s", reissueApplyKubeconfig)
	}
	if len(kc.Users) == 0 || kc.Users[0].User.Cert == "" {
		return "", fmt.Errorf("the gt-deployer-apply kubeconfig %s names no client-certificate", reissueApplyKubeconfig)
	}
	cert := kc.Users[0].User.Cert
	if !filepath.IsAbs(cert) {
		return "", fmt.Errorf("the gt-deployer-apply kubeconfig %s names a client-certificate that is not an absolute path", reissueApplyKubeconfig)
	}
	return filepath.Clean(cert), nil
}

// applyRenewIn renews gt-deployer-apply as the deployer account (gt-xxpur6). The
// stamp is to the minute, so a retry after a failed attempt gets a new directory.
// A failed attempt leaves its directory: it holds an unsigned key and request.
func applyRenewIn(ctx context.Context, home func() (string, error), now func() time.Time, run func(*exec.Cmd) error, current func() (*user.User, error), build func(string, func(*exec.Cmd) error, func() (*user.User, error)) (reissueEnv, error)) (time.Time, error) {
	h, err := home()
	if err != nil {
		return time.Time{}, fmt.Errorf("finding the home directory: %w", err)
	}
	env, err := build(h, run, current)
	if err != nil {
		return time.Time{}, err
	}
	return reissueIdentity(ctx, env, deployercred.IdentityApply, now().UTC().Format("0102-1504"))
}

// townDeployerRenewAllowed is the login check for each identity, run before any
// file is read or the due check: ops refuses the deployer account, and apply
// accepts only the deployer account.
func townDeployerRenewAllowed(current func() (*user.User, error)) func(string) error {
	return func(identity string) error {
		switch identity {
		case "ops":
			return opsRenewAllowed(current)
		case "apply":
			return applyLoginAllowed(current)
		}
		return fmt.Errorf("--identity %q has no login check", identity)
	}
}

// opsRenewAllowed refuses ops in the deployer account, which renews gt-deployer-apply only.
func opsRenewAllowed(current func() (*user.User, error)) error {
	u, err := current()
	if err != nil {
		return fmt.Errorf("reading the running login: %w", err)
	}
	if u == nil {
		return fmt.Errorf("reading the running login: the login is not known")
	}
	if u.Username == reissueDeployerUser {
		return fmt.Errorf("gt-deployer-ops does not renew as the deployer account %q: that account renews gt-deployer-apply only", u.Username)
	}
	return nil
}

// applyLoginAllowed refuses any running login but the deployer account: apply
// renews only as that account, in its own home (gt-xxpur6).
func applyLoginAllowed(current func() (*user.User, error)) error {
	u, err := current()
	if err != nil {
		return fmt.Errorf("reading the running login: %w", err)
	}
	if u == nil {
		return fmt.Errorf("reading the running login: the login is not known")
	}
	if u.Username != reissueDeployerUser {
		return fmt.Errorf("gt-deployer-apply renews only as the deployer account: the running login is %q", u.Username)
	}
	return nil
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
