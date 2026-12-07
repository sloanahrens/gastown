package rehearsal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ExecRun runs argv in the process's working directory, or in the directory a
// bd -C argv names (see bdDirectory), and returns its stdout alone; stderr is
// discarded. A failed command gives an error that names the first two words of
// argv and wraps the cause with %w. The error carries no captured output, since
// a command's output can hold a secret. An empty argv is an error and runs nothing.
func ExecRun(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("run: empty argv")
	}
	dir, rest := bdDirectory(argv)
	var stdout bytes.Buffer
	cmd := exec.CommandContext(ctx, rest[0], rest[1:]...)
	cmd.Dir = dir
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("run %s: %w", strings.Join(argv[:min(len(argv), 2)], " "), err)
	}
	return stdout.Bytes(), nil
}

// bdDirectory splits a bd -C <dir> ... argv into <dir> and bd ..., so bd runs
// in <dir>: on the Mac the wrapper ignores -C. Other argv comes back unchanged
// with an empty dir.
func bdDirectory(argv []string) (dir string, rest []string) {
	if len(argv) < 3 || argv[0] != "bd" || argv[1] != "-C" || argv[2] == "" {
		return "", argv
	}
	return argv[2], append([]string{"bd"}, argv[3:]...)
}
