package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/doltserver"
)

// rigAddWorkspace is the gateway half of gt rig add (docs/design/bd-container.md,
// "The workspace"). With a bd gateway configured, the new rig's database is initialized
// through bd.real in a temporary workspace, and then the town copy is pushed so the
// rig is usable through the gateway from the moment it exists. Without a gateway
// it does nothing: no temporary workspace, no bd.real, no push.
type rigAddWorkspace struct {
	// gatewayURL is BD_GATEWAY_URL. Empty means no gateway is configured.
	gatewayURL string
	// push sends the town copy to the gateway and returns the manifest hash it stored.
	push func(ctx context.Context, townRoot string) (string, error)
	// bdReal runs a bd.real command with argv and loginEnv (the Dolt login variables) in dir, and stops it when ctx is done.
	bdReal func(ctx context.Context, dir string, argv, loginEnv []string) error
	// serverPort is the town's Dolt port, 0 when the town has no endpoint. The
	// init passes it as --server-port so bd.real reaches the town's server, as the
	// rig's own init does.
	serverPort func(townRoot string) int
	// doltLogin is the Dolt user and password bd.real logs in with; bd.real takes root without one.
	doltLogin func(townRoot string) (user, password string)
	// tempDir makes the workspace bd.real runs in; removeDir takes it back.
	tempDir   func() (string, error)
	removeDir func(path string) error
}

// processRigAddWorkspace is what gt rig add reads on the real machine: the gateway
// from the environment, bd.real beside the running gt, and the OS temp directory.
func processRigAddWorkspace(getenv func(string) string) rigAddWorkspace {
	url := getenv(bdgateway.WorkspaceURLEnv)
	pusher := bdgateway.GatewayPusher{URL: url, TokenFile: getenv(bdgateway.WorkspaceTokenEnv)}
	return rigAddWorkspace{
		gatewayURL: url,
		push:       pusher.Push,
		bdReal:     runBdRealInit,
		serverPort: config.ResolveDoltPort,
		doltLogin: func(townRoot string) (string, string) {
			c := doltserver.DefaultConfig(townRoot)
			return c.User, c.Password
		},
		tempDir: func() (string, error) {
			return os.MkdirTemp("", "gt-rig-workspace-")
		},
		removeDir: os.RemoveAll,
	}
}

// run initializes the rig's database through bd.real in a temporary workspace and
// then pushes the town copy. The init runs first, so the database exists before the
// gateway is sent the metadata that names it; the workspace bd writes stays in the
// temporary directory, and the database itself lives in Dolt. A failure is returned,
// naming the rig and the step. For gt rig add a failure undoes the registration
// (rigAddAfterWorkspace), so no half-made rig stays registered.
func (w rigAddWorkspace) run(ctx context.Context, townRoot, rig, prefix string) (err error) {
	if w.gatewayURL == "" {
		return nil
	}
	if w.push == nil || w.bdReal == nil || w.serverPort == nil || w.doltLogin == nil || w.tempDir == nil || w.removeDir == nil {
		return fmt.Errorf("rig %s: the bd gateway step has no %s wired; the workspace was not initialized or pushed", rig, unwiredRigAddStep(w))
	}
	dir, err := w.tempDir()
	if err != nil {
		return fmt.Errorf("rig %s: making the temporary workspace for bd.real init: %w", rig, err)
	}
	defer func() {
		if rmErr := w.removeDir(dir); rmErr != nil && err == nil {
			err = fmt.Errorf("rig %s: removing the temporary workspace %s: %w", rig, dir, rmErr)
		}
	}()
	user, password := w.doltLogin(townRoot)
	argv := rigInitArgv(rig, prefix, w.serverPort(townRoot), user)
	loginVars := []string{"BEADS_DOLT_SERVER_USER=" + user}
	if password != "" {
		loginVars = append(loginVars, "BEADS_DOLT_PASSWORD="+password)
	}
	if err := w.bdReal(ctx, dir, argv, loginVars); err != nil {
		return fmt.Errorf("rig %s: bd.real init in the temporary workspace as Dolt user %s: %w; the rig's database is not in the gateway yet, so run `bd.real %s` from an empty directory with BEADS_DIR set to that directory's .beads and BD_ALLOW_NEW_DATABASE=1, then `gt bd workspace push`", rig, user, err, strings.Join(argv, " "))
	}
	for _, key := range [][2]string{{"types.custom", constants.BeadsCustomTypes}, {"types.infra", constants.BeadsInfraTypes}} {
		cfgArgv := []string{"config", "set", key[0], key[1]}
		if err := w.bdReal(ctx, dir, cfgArgv, loginVars); err != nil {
			return fmt.Errorf("rig %s: bd.real config set %s in the temporary workspace: %w", rig, key[0], err)
		}
	}
	return w.pushWorkspace(ctx, townRoot, rig)
}

// pushWorkspace sends the town copy to the bd gateway, so the rig is served by it.
// A failed push is returned naming the rig and the retry command; gt rig adopt
// calls it too (gt-w47f4a).
func (w rigAddWorkspace) pushWorkspace(ctx context.Context, townRoot, rig string) error {
	if w.gatewayURL == "" {
		return nil
	}
	if w.push == nil {
		return fmt.Errorf("rig %s: the bd gateway step has no pusher wired; the workspace was not pushed", rig)
	}
	if _, err := w.push(ctx, townRoot); err != nil {
		return fmt.Errorf("rig %s: pushing the workspace to the bd gateway: %w; retry it with `gt bd workspace push` once the gateway answers", rig, err)
	}
	return nil
}

// runWithIdentity runs the gateway workspace step and then create, returning each
// error separately. A nil create skips the bead step, for a rig with no prefix.
// The bead step runs after the workspace step whether or not it succeeded, so a
// failed bead never hides a failed push and a failed push never skips the bead.
func (w rigAddWorkspace) runWithIdentity(ctx context.Context, townRoot, rig, prefix string, create func() (*beads.Issue, error)) (gatewayErr, identityErr error) {
	gatewayErr = w.run(ctx, townRoot, rig, prefix)
	if create == nil {
		return gatewayErr, nil
	}
	if _, identityErr = create(); identityErr == nil {
		fmt.Printf("  Created rig identity bead: %s\n", beads.RigBeadIDWithPrefix(prefix, rig))
	}
	return gatewayErr, identityErr
}

// unwiredRigAddStep names the first nil seam, so the refusal says what is missing.
func unwiredRigAddStep(w rigAddWorkspace) string {
	switch {
	case w.push == nil:
		return "pusher"
	case w.bdReal == nil:
		return "bd.real runner"
	case w.serverPort == nil:
		return "server port"
	case w.doltLogin == nil:
		return "Dolt login"
	case w.tempDir == nil:
		return "temp directory"
	default:
		return "temp directory remover"
	}
}

// rigInitArgv is bd init for one rig's database, with the flags the rig's own init
// in AddRig uses. port is the town's Dolt port, 0 for none: bd then takes its
// endpoint from the environment. user is the Dolt user, passed as --server-user:
// bd init reads its user only from that flag, not from BEADS_DOLT_SERVER_USER, and
// takes root when it is empty, so an empty user adds no flag.
func rigInitArgv(rig, prefix string, port int, user string) []string {
	argv := []string{"init"}
	if prefix != "" {
		argv = append(argv, "--prefix", prefix)
	}
	argv = append(argv, "--database", rig, "--server")
	if port > 0 {
		argv = append(argv, "--server-port", strconv.Itoa(port))
	}
	if user != "" {
		argv = append(argv, "--server-user", user)
	}
	return append(argv, "--force", "--skip-agents")
}

// rigInitBdRealTimeout bounds one bd.real command, so a hung bd.real cannot hold up gt rig add.
const rigInitBdRealTimeout = 5 * time.Minute

// runBdRealInit runs a bd.real command beside the running gt binary, in dir, with BEADS_DIR
// pinned to dir/.beads. It is stopped when ctx is done. It opts in to creating the
// database, which bd refuses otherwise on a server that already carries databases
// (gt-89d3p). bd's output goes to the terminal; the error names the command and
// never carries that output.
func runBdRealInit(ctx context.Context, dir string, argv, loginEnv []string) error {
	return bdRealInit(ctx, os.Executable, func(cmd *exec.Cmd) error { return cmd.Run() }, os.Environ(), dir, argv, loginEnv)
}

// bdRealInit is runBdRealInit for any bd.real verb, with the locator of the running gt and the runner
// injected, so its failure paths are tested without starting bd.real. A ctx that
// is already done stops it before anything starts.
// The parent environment is injected too, so tests can supply an inherited login.
// It runs only on the database rig add itself created just before, so it sets
// BD_ALLOW_REMOTE_MIGRATE=1: bd may then migrate that database to the current schema.
func bdRealInit(ctx context.Context, locate func() (string, error), run func(*exec.Cmd) error, environ []string, dir string, argv, loginEnv []string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("bd.real %s not started: %w", argv[0], err)
	}
	exe, err := locate()
	if err != nil {
		return fmt.Errorf("finding gt to locate bd.real: %w", err)
	}
	env := beads.StripEnvKey(environ, "BEADS_DIR")
	env = beads.StripEnvKey(env, "BD_ALLOW_NEW_DATABASE")
	// bd.real's login comes only from loginEnv, never an inherited password.
	env = beads.StripEnvKey(env, "BEADS_DOLT_PASSWORD")
	env = beads.StripEnvKey(env, "BD_ALLOW_REMOTE_MIGRATE")
	env = append(env, "BEADS_DIR="+filepath.Join(dir, ".beads"), "BD_ALLOW_NEW_DATABASE=1", "BD_ALLOW_REMOTE_MIGRATE=1")
	env = append(env, loginEnv...)
	ctx, cancel := context.WithTimeout(ctx, rigInitBdRealTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(exe), "bd.real"), argv...) //nolint:gosec // bd.real beside this binary, argv is built here
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := run(cmd); err != nil {
		return fmt.Errorf("bd.real %s: %w", argv[0], err)
	}
	return nil
}
