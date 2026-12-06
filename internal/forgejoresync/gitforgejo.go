package forgejoresync

import (
	"context"
	"os/exec"
	"time"

	"github.com/steveyegge/gastown/internal/forgejoprov"
)

// forgejoGitCommand builds the process for one git call to the Forgejo remote
// without starting it. The broker token rides only in the child's environment,
// as a one-call http.<remoteURL>.extraheader credential; a token or remote URL
// GitExtraHeaderEnv refuses returns that error and no command.
func forgejoGitCommand(ctx context.Context, environ []string, remoteURL string, token forgejoprov.Secret, name string, args ...string) (*exec.Cmd, error) {
	env, err := forgejoprov.GitExtraHeaderEnv(environ, remoteURL, token)
	if err != nil {
		return nil, err
	}
	return gitCommandIn(ctx, env, name, args...), nil
}

// forgejoGitRunnerWith is gitRunnerWith whose calls build their command with
// forgejoGitCommand for remoteURL and hand it to run. A refused token or url returns
// that error and never reaches run.
func forgejoGitRunnerWith(bound time.Duration, environ func() []string, remoteURL string, token forgejoprov.Secret, run func(*exec.Cmd) ([]byte, error)) Runner {
	return gitRunnerWith(bound, func(ctx context.Context, name string, args ...string) ([]byte, error) {
		cmd, err := forgejoGitCommand(ctx, environ(), remoteURL, token, name, args...)
		if err != nil {
			return nil, err
		}
		return run(cmd)
	})
}
