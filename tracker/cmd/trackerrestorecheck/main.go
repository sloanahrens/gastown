// Command trackerrestorecheck restores a tracker dump into a scratch database,
// reads it back and drops the copy: docs/tracker-restore.md step 2.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/steveyegge/gastown/tracker/internal/restorecheck"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := restoreCheck(ctx, os.Getenv("TRACKER_DSN"), dumpArg(os.Args[1:]), os.Stdout, restorecheck.Exec{}, nil); err != nil {
		fmt.Fprintln(os.Stderr, "trackerrestorecheck:", err)
		os.Exit(1)
	}
}

func dumpArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func restoreCheck(ctx context.Context, dsn, dump string, stdout io.Writer, r restorecheck.Runner, read func(context.Context, string) error) error {
	if err := restorecheck.Check(ctx, r, restorecheck.Config{DSN: dsn, Dump: dump, Read: read}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "restore check passed: %s restored into a scratch database, read back and dropped\n", dump)
	return nil
}
