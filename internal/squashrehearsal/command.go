package squashrehearsal

import (
	"context"
	"io"
)

// Command parses args into a Config and runs it: a refused line writes its
// reason to stderr and exits 2 without running anything, an accepted one goes
// to execute, and Report prints the outcome and returns the exit code.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, execute func(context.Context, Config) error) int {
	cfg, ok := parseCommand(args, stderr)
	if !ok {
		return 2
	}
	return Report(stdout, stderr, cfg.RecordPath, execute(ctx, cfg))
}
