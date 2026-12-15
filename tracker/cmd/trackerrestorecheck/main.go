// Command trackerrestorecheck restores a tracker dump into a scratch database,
// reads it back and drops the copy: docs/tracker-restore.md step 2.
package main

import (
	"context"
	"errors"
	"flag"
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
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr, restorecheck.Exec{}, nil); err != nil {
		fmt.Fprintln(os.Stderr, "trackerrestorecheck:", err)
		os.Exit(1)
	}
}

// run parses the flags and refuses a bad invocation before restoreCheck runs
// any client command, so a missing dump or DSN never reaches the cluster.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, r restorecheck.Runner, read func(context.Context, string) error) error {
	fs := flag.NewFlagSet("trackerrestorecheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dump := fs.String("dump", "", "dump file to restore into a scratch database")
	pgBin := fs.String("pg-bin", "", "directory holding createdb, pg_restore and dropdb; empty uses PATH")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dump == "" {
		return errors.New("-dump is empty: name the dump file to restore")
	}
	dsn := getenv("TRACKER_DSN")
	if dsn == "" {
		return errors.New("TRACKER_DSN is not set (a Postgres connection string)")
	}
	return restoreCheck(ctx, dsn, *dump, *pgBin, stdout, r, read)
}

func restoreCheck(ctx context.Context, dsn, dump, pgBin string, stdout io.Writer, r restorecheck.Runner, read func(context.Context, string) error) error {
	if err := restorecheck.Check(ctx, r, restorecheck.Config{DSN: dsn, Dump: dump, PGBin: pgBin, Read: read}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "restore check passed: %s restored into a scratch database, read back and dropped\n", dump)
	return nil
}
