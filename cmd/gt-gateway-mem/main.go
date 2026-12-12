// Command gt-gateway-mem appends the gateway pod's memory rows to the metrics
// files (gt-3ht5y7, gt-17eds5).
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/resourcesampler"
)

// readTimeout bounds one gateway read, so a hung docker call cannot hold the one-shot command; a variable so a test shortens it.
var readTimeout = 25 * time.Second

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gt-gateway-mem: home: %v\n", err)
		os.Exit(1)
	}
	if err := run(filepath.Join(home, "gt", ".runtime", "metrics"), time.Now, boundedRead(func(ctx context.Context) (string, error) {
		return resourcesampler.ReadGatewayCgroup(ctx, execRun)
	})); err != nil {
		fmt.Fprintf(os.Stderr, "gt-gateway-mem: %v\n", err)
		os.Exit(1)
	}
}

// boundedRead returns when read answers or readTimeout ends, whichever is first,
// so a read that ignores its context cannot hold the one-shot command (gt-e36e5q).
// Past the bound it reports the bound whatever read returned; a cancelled parent
// reports its own error instead.
func boundedRead(read func(ctx context.Context) (string, error)) func(ctx context.Context) (string, error) {
	return func(parent context.Context) (string, error) {
		timeout := readTimeout
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		type answer struct {
			text string
			err  error
		}
		answered := make(chan answer, 1)
		go func() {
			text, err := read(ctx)
			answered <- answer{text, err}
		}()
		select {
		case a := <-answered:
			if ctx.Err() == nil {
				return a.text, a.err
			}
		case <-ctx.Done():
		}
		if err := parent.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("timed out after %s", timeout)
	}
}

// execRun runs argv and returns its standard output; argv is the fixed one resourcesampler.ReadGatewayCgroup builds (gt-e36e5q).
func execRun(ctx context.Context, argv []string) ([]byte, error) {
	return exec.CommandContext(ctx, argv[0], argv[1:]...).Output() //nolint:gosec // G204: argv is the fixed one resourcesampler.ReadGatewayCgroup builds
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
