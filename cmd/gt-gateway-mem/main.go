// Command gt-gateway-mem appends the gateway pod's memory rows to the metrics
// files (gt-3ht5y7, gt-17eds5).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

// readTimeout bounds one gateway read so a hung docker call cannot hold the
// one-shot command (gt-e36e5q).
const readTimeout = 25 * time.Second

// waitDelay bounds how long Wait waits for the output pipe after the context
// ends, so a child of docker holding the pipe cannot keep Wait past the kill
// (gt-e36e5q).
const waitDelay = 2 * time.Second

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gt-gateway-mem: home: %v\n", err)
		os.Exit(1)
	}
	if err := run(filepath.Join(home, "gt", ".runtime", "metrics"), time.Now, boundedRead(readTimeout, func(ctx context.Context) (string, error) {
		return resourcesampler.ReadGatewayCgroup(ctx, execRun)
	})); err != nil {
		fmt.Fprintf(os.Stderr, "gt-gateway-mem: %v\n", err)
		os.Exit(1)
	}
}

// boundedRead runs read under a context that ends after timeout and returns
// "timed out after <timeout>" when it ends, whether or not read has returned, so
// a read that ignores its context cannot hold the one-shot command; the read is
// left running until the process exits. A canceled parent reports the parent's
// error instead. A read that finishes just as the bound passes may be reported
// as a timeout (gt-e36e5q).
func boundedRead(timeout time.Duration, read func(ctx context.Context) (string, error)) func(ctx context.Context) (string, error) {
	return func(parent context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		type result struct {
			text string
			err  error
		}
		done := make(chan result, 1)
		go func() {
			text, err := read(ctx)
			done <- result{text, err}
		}()
		var r result
		select {
		case r = <-done:
		case <-ctx.Done():
		}
		if parentErr := parent.Err(); parentErr != nil {
			return "", parentErr
		}
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("timed out after %s", timeout)
		}
		return r.text, r.err
	}
}

// execRun runs argv and returns its standard output; argv is the fixed one
// resourcesampler.ReadGatewayCgroup builds (gt-e36e5q). An empty argv is refused
// rather than indexing past its end.
func execRun(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("execRun: empty argv")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: argv is the fixed one resourcesampler.ReadGatewayCgroup builds
	cmd.WaitDelay = waitDelay
	return cmd.Output()
}

// run's error starts with the failing step, "read: ", "parse: " or "append: ",
// so the caller's stderr line names the step without choosing it again (gt-17eds5).
func run(dir string, now func() time.Time, read func(ctx context.Context) (string, error)) error {
	text, err := read(context.Background())
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	reading, err := resourcesampler.ParseGatewayCgroup(text)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	t := now()
	for _, row := range resourcesampler.GatewayRows(reading, t) {
		if err := resourcesampler.AppendRow(dir, row, t); err != nil {
			return fmt.Errorf("append: %w", err)
		}
	}
	return nil
}
