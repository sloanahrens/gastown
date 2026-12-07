// Command forgejo-registry-secret stores the REGISTRY_TOKEN Actions secret on an app
// repository of the town's forge.owner (--town-root, or the setting's default when no
// town is named) without any person seeing the token. The auth broker runs it per app
// repository. The site-admin token comes from $GT_AUTH_FORGEJO_TOKEN or
// $FORGEJO_ADMIN_TOKEN, or else from --admin-token-file, and
// forgejoprov.StoreRegistryToken mints the write:package token and stores it. --dry-run
// prints the plan and sends nothing. The exit codes are 0 when the secret is stored or a
// dry run finishes, 1 when the mint or the store fails, and 2 when the command line is
// refused.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/forgejoprov"
)

const (
	secretName      = "REGISTRY_TOKEN"
	registryAccount = forgejoprov.DefaultBotPrefix + "registry"
	tokenNamePrefix = "registry-secret-"
	tokenNameLayout = "20060102-150405"
)

// repoName is the shape of an app repository name, checked before any token is minted.
var repoName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// env is what the command reads: the clock the token name is taken from, the environment
// and the file the admin token comes from, and the HTTP client Forgejo is reached through.
type env struct {
	Now      func() time.Time
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
	HTTP     *http.Client
}

// options is the parsed command line.
type options struct {
	Repo, APIURL, AdminTokenFile, TownRoot string
	DryRun                                 bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], env{Now: time.Now, Getenv: os.Getenv, ReadFile: os.ReadFile}, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the process minus os.Exit: a test hands it a command line, the env seam and the
// streams, and reads the code the process would have exited with.
func run(ctx context.Context, args []string, env env, stdout, stderr io.Writer) int {
	opts, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return forgejoprov.ExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "forgejo-registry-secret: %v\n", err)
		return forgejoprov.ExitUsage
	}
	owner, err := config.ResolveForgeOwner(opts.TownRoot)
	if err != nil {
		fmt.Fprintf(stderr, "forgejo-registry-secret: reading forge.owner for --town-root %q: %v\n", opts.TownRoot, err)
		return forgejoprov.ExitUsage
	}
	secret, err := forgejoprov.ResolveAdminToken(env.Getenv, env.ReadFile, opts.AdminTokenFile)
	if errors.Is(err, forgejoprov.ErrNoAdminToken) && opts.AdminTokenFile == "" {
		fmt.Fprintf(stderr, "forgejo-registry-secret: no admin token: set $%s (the auth broker sets it), or pass --admin-token-file <file>\n", forgejoprov.BrokerTokenEnv)
		return forgejoprov.ExitUsage
	}
	if err != nil {
		fmt.Fprintf(stderr, "forgejo-registry-secret: %v\n", err)
		return forgejoprov.ExitFailure
	}
	name := tokenNamePrefix + opts.Repo + "-" + env.Now().UTC().Format(tokenNameLayout)
	if opts.DryRun {
		fmt.Fprintln(stdout, "dry run: nothing is minted or stored")
		fmt.Fprintf(stdout, "account: %s\nscope: write:package\ntoken name: %s\ntarget: %s/%s secret %s\n", registryAccount, name, owner, opts.Repo, secretName)
		return forgejoprov.ExitOK
	}
	admin := &forgejoprov.Client{API: opts.APIURL, HTTP: env.HTTP, Token: secret, Ctx: ctx}
	if err := admin.StoreRegistryToken(ctx, owner, opts.Repo, name); err != nil {
		fmt.Fprintf(stderr, "forgejo-registry-secret: could not store %s on %s/%s: %v\n", secretName, owner, opts.Repo, err)
		return forgejoprov.ExitFailure
	}
	fmt.Fprintf(stdout, "RESULT: stored %s on %s/%s\n", secretName, owner, opts.Repo)
	return forgejoprov.ExitOK
}

// parseOptions reads the command line. --repo is required and must be a repository name;
// "." and ".." match the name shape, so they are refused apart.
func parseOptions(args []string, stderr io.Writer) (options, error) {
	var opts options
	fs := flag.NewFlagSet("forgejo-registry-secret", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.Repo, "repo", "", "app repository of the owner that gets "+secretName+" (required)")
	fs.StringVar(&opts.APIURL, "api-url", forgejoprov.DefaultAPIURL, "Forgejo API root")
	fs.StringVar(&opts.AdminTokenFile, "admin-token-file", "", "file holding FORGEJO_ADMIN_TOKEN=...; optional when $"+forgejoprov.BrokerTokenEnv+" or $FORGEJO_ADMIN_TOKEN is set")
	fs.StringVar(&opts.TownRoot, "town-root", "", "town whose forge.owner names the repository owner; empty uses "+config.DefaultForgeOwner)
	fs.BoolVar(&opts.DryRun, "dry-run", false, "print the plan; mint and store nothing")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	switch {
	case fs.NArg() > 0:
		return options{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case opts.Repo == "":
		return options{}, errors.New("--repo is required")
	case !repoName.MatchString(opts.Repo) || opts.Repo == "." || opts.Repo == "..":
		return options{}, fmt.Errorf("--repo %q is not a repository name", opts.Repo)
	}
	return opts, nil
}
