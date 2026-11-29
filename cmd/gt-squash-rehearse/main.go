// Command gt-squash-rehearse rehearses the automated Dolt squash on a scratch restored copy (gt-b1iwpa).
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/steveyegge/gastown/internal/squashrehearsal"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run rehearses the command line under a context the first interrupt or SIGTERM
// cancels: a refused line exits 2 naming its reason on stderr without
// connecting, and Report sets an accepted run's exit code.
func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return squashrehearsal.Command(ctx, args, stdout, stderr, func(ctx context.Context, c squashrehearsal.Config) error {
		return squashrehearsal.Execute(ctx, c, squashrehearsal.LiveEnv())
	})
}
