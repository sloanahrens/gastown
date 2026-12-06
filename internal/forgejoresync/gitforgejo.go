package forgejoresync

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// NewExecGitForForgejo returns the Git a run holding the broker token uses,
// running under ctx: ForgejoURL's calls carry the token as a one-call header
// through ForgejoRun, every other call stays on Run, and no process starts until
// a call does.
func NewExecGitForForgejo(ctx context.Context, forgejoURL string, token forgejoprov.Secret) ExecGit {
	return ExecGit{
		Context:    ctx,
		Run:        RunExec,
		ForgejoURL: forgejoURL,
		ForgejoRun: maskRunnerErrors(token, forgejoGitRunnerWith(gitTimeout, os.Environ, forgejoURL, token, func(cmd *exec.Cmd) ([]byte, error) {
			return cmd.Output()
		})),
	}
}

// maskRunnerErrors is inner with the token scrubbed out of every error it returns:
// git, a proxy or the OS can echo a header or URL into an error, and the run logs
// each stage error. On success the result is returned untouched. An error whose text
// holds nothing Scrub masks wraps the original with %w, so errors.Is and errors.As
// still find it. An error that does hold the token wraps no cause: the cause's text
// would carry the token, so the new error is plain text.
func maskRunnerErrors(token forgejoprov.Secret, inner Runner) Runner {
	return func(ctx context.Context, argv []string) ([]byte, error) {
		out, err := inner(ctx, argv)
		if err == nil {
			return out, nil
		}
		msg := err.Error()
		masked := token.Scrub(msg)
		if masked == msg {
			return out, fmt.Errorf("%w", err)
		}
		return out, errors.New(masked)
	}
}
