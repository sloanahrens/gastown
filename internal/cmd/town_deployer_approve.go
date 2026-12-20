package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/csrapprove"
)

const (
	defaultApproveAPI    = "https://kubernetes.default.svc"
	defaultApproveToken  = "/var/run/secrets/kubernetes.io/serviceaccount/token" //nolint:gosec // G101: a file path, not a credential
	defaultApproveCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

var townDeployerApproveCmd = &cobra.Command{
	Use:   "approve",
	Short: "Approve the deployer's renewal requests from inside the pod",
	Long: `Approve the deployer's certificate renewal requests on the cluster API, as the
approver's CronJob runs it. It runs only inside a pod, where the ServiceAccount
token is mounted, and refuses on the host before it reads anything.

Examples:
  gt town deployer approve`,
	Args: cobra.NoArgs,
	RunE: runTownDeployerApprove,
}

func init() {
	townDeployerCmd.AddCommand(townDeployerApproveCmd)
	addTownDeployerApproveFlags(townDeployerApproveCmd)
}

// addTownDeployerApproveFlags registers the approve command's flags with their defaults.
func addTownDeployerApproveFlags(cmd *cobra.Command) {
	cmd.Flags().String("api", defaultApproveAPI, "the cluster API address, as https")
	cmd.Flags().String("token-file", defaultApproveToken, "the ServiceAccount token file, read on each call")
	cmd.Flags().String("ca-file", defaultApproveCAFile, "the cluster CA certificate file")
}

// townDeployerApproveFlags holds the approve command's flag values.
type townDeployerApproveFlags struct {
	api, tokenFile, caFile string
}

// townDeployerApproveHost is what the command reads about the host. newAPI is nil
// in production until the approve pass is wired.
type townDeployerApproveHost struct {
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	newAPI   func(base string, caPEM []byte, token func() (string, error)) (csrapprove.API, error)
}

func runTownDeployerApprove(cmd *cobra.Command, _ []string) error {
	flags, err := townDeployerApproveFlagsOf(cmd)
	if err != nil {
		return err
	}
	return runTownDeployerApproveIn(cmd.Context(), townDeployerApproveHost{getenv: os.Getenv, readFile: os.ReadFile}, flags, cmd.OutOrStdout())
}

// townDeployerApproveFlagsOf reads the approve command's flag values.
func townDeployerApproveFlagsOf(cmd *cobra.Command) (townDeployerApproveFlags, error) {
	var f townDeployerApproveFlags
	for _, fl := range []struct {
		name string
		dst  *string
	}{{"api", &f.api}, {"token-file", &f.tokenFile}, {"ca-file", &f.caFile}} {
		v, err := cmd.Flags().GetString(fl.name)
		if err != nil {
			return f, fmt.Errorf("reading --%s: %w", fl.name, err)
		}
		*fl.dst = v
	}
	return f, nil
}

// runTownDeployerApproveIn refuses outside a pod before any read. Inside a pod it
// refuses a canceled context and an --api that is not https, since the token is
// sent to that address, then reads the CA file and hands the base, the CA and a
// token reader to newAPI. The token is read on each call, and a seam that returns
// no approve pass is an error.
func runTownDeployerApproveIn(ctx context.Context, host townDeployerApproveHost, flags townDeployerApproveFlags, out io.Writer) error {
	if host.getenv(podEnv) == "" {
		return errors.New("gt town deployer approve runs only inside a pod, where the ServiceAccount token is mounted")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if u, err := url.Parse(flags.api); err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("--api %q is not an https address, and the ServiceAccount token is sent to it", flags.api)
	}
	ca, err := host.readFile(flags.caFile)
	if err != nil {
		return fmt.Errorf("reading the cluster CA %s: %w", flags.caFile, err)
	}
	if host.newAPI == nil {
		return errors.New("gt town deployer approve: no cluster client is wired, so no request was approved")
	}
	token := func() (string, error) {
		data, err := host.readFile(flags.tokenFile)
		if err != nil {
			return "", fmt.Errorf("reading the ServiceAccount token %s: %w", flags.tokenFile, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	if _, err := host.newAPI(flags.api, ca, token); err != nil {
		return err
	}
	return errors.New("gt town deployer approve: the approve pass is not wired yet, so no request was approved")
}
