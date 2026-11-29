package squashrehearsal

import (
	"context"
	"os/exec"
)

// bdCommand builds the bd process for one rehearsal call with exactly the
// given program, arguments, directory and environment. A nil env becomes an
// empty environment, so the child inherits nothing from this process.
func bdCommand(ctx context.Context, path string, env []string, dir string, args []string) *exec.Cmd {
	if env == nil {
		env = []string{}
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = env
	return cmd
}
