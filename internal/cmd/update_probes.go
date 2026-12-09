package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/update"
	"github.com/steveyegge/gastown/internal/version"
)

const (
	// updateProbeImageRepo is the sandbox image repository the installer
	// publishes to, tagged with the short commit.
	updateProbeImageRepo = "gastown-polecat"

	// updateProbeImageSHALen is how many characters of the commit the image
	// tag carries.
	updateProbeImageSHALen = 9
)

// updateProbeEnv is the real state the plan probes read and the seams that let
// a test replace it. A nil field takes its production value in
// newUpdateProbes.
type updateProbeEnv struct {
	TownRoot, RepoRoot string
	Run                update.RunFunc // runs git and docker
	Commit             func() string  // the running gt's commit
}

// newUpdateProbes returns the plan's probes over env, filling each nil seam
// with the real one. It never fetches and never writes.
func newUpdateProbes(env updateProbeEnv) *updateProbes {
	if env.Run == nil {
		env.Run = update.ExecRun
	}
	if env.Commit == nil {
		env.Commit = version.BuildCommit
	}
	return &updateProbes{env: env}
}

// updateProbes answers the plan's questions about the host through env.
type updateProbes struct {
	env updateProbeEnv
}

// InstalledSHA is the commit the running gt was built from. An empty answer is
// an error: the plan compares it with main, and a blank would name no build.
func (p *updateProbes) InstalledSHA(context.Context) (string, error) {
	sha := p.env.Commit()
	if strings.TrimSpace(sha) == "" {
		return "", errors.New("the installed build named no commit")
	}
	return sha, nil
}

// MainSHA is the tip of origin's main, read with ls-remote through the rig's
// bare repository under the town root. It never fetches: nothing in the town's
// checkouts fetches except the installer. The source checkout is not read, so
// a checkout that lags or is not a repository cannot change the answer.
func (p *updateProbes) MainSHA(ctx context.Context) (string, error) {
	return update.RemoteMainSHA(ctx, p.env.Run, constants.RigBareRepoPath(filepath.Join(p.env.TownRoot, "gastown")))
}

// ImagePublished reports whether the sandbox image for sha exists in the local
// Docker engine. Exit 0 is present, exit 1 is absent, anything else is an
// error. It says nothing about the registry: publishing is the installer's job.
func (p *updateProbes) ImagePublished(ctx context.Context, sha string) (bool, error) {
	image := updateProbeImageRepo + ":" + shortUpdateSHA(sha)
	_, exit, err := p.env.Run(ctx, "", nil, "docker", "image", "inspect", image)
	if err != nil {
		return false, fmt.Errorf("running docker image inspect %s: %w", image, err)
	}
	switch exit {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("docker image inspect %s exited %d", image, exit)
	}
}

// shortUpdateSHA is the first updateProbeImageSHALen characters of sha, or the
// whole sha when it is shorter. The image tag carries the short commit.
func shortUpdateSHA(sha string) string {
	if len(sha) <= updateProbeImageSHALen {
		return sha
	}
	return sha[:updateProbeImageSHALen]
}
