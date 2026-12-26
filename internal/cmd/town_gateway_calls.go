package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/gastown/internal/bdgateway"
)

// gatewayCallsReader reads the gateway's newest calls; GatewayPusher implements it.
type gatewayCallsReader interface {
	NewestCalls(ctx context.Context, since time.Time, limit int) (bdgateway.CallsPage, error)
}

// gatewayCallsMatchLimit is the gateway's cap on a newest-calls read.
const gatewayCallsMatchLimit = 5000

// gatewayCallsAnswer passes a newest-calls read through and records how many
// entries its answer held, so the caller can tell a full window from a short one.
type gatewayCallsAnswer struct {
	reader  gatewayCallsReader
	entries int
}

func (a *gatewayCallsAnswer) NewestCalls(ctx context.Context, since time.Time, limit int) (bdgateway.CallsPage, error) {
	page, err := a.reader.NewestCalls(ctx, since, limit)
	a.entries = len(page.Entries)
	return page, err
}

// collectGatewayCalls returns the last tail calls stamped after since that match,
// one JSON line each, oldest first, from one read: tail calls, or
// gatewayCallsMatchLimit when match is set, filtered and cut to the last tail.
func collectGatewayCalls(reader gatewayCallsReader, since time.Time, tail int, match *regexp.Regexp) ([]string, error) {
	if tail <= 0 {
		return nil, fmt.Errorf("gateway calls: tail must be positive, got %d", tail)
	}
	limit := tail
	if match != nil {
		limit = gatewayCallsMatchLimit
	}
	page, err := reader.NewestCalls(context.Background(), since, limit)
	if err != nil {
		return nil, fmt.Errorf("cannot read the gateway's calls: %w", err)
	}
	var lines []string
	for _, e := range page.Entries {
		at, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil {
			return nil, fmt.Errorf("gateway call has an unreadable time %q: %w", e.TS, err)
		}
		line := gatewayCallLine(e)
		if at.After(since) && (match == nil || match.MatchString(line)) {
			lines = append(lines, line)
			if len(lines) > tail {
				lines = lines[len(lines)-tail:]
			}
		}
	}
	return lines, nil
}

// gatewayCallLine is the call as one JSON line, and the key a repeat is seen by.
// It is the whole record: fmt's %#v prints a nested pointer as an address, so
// two decodes of one line would not match. A CallEntry holds only strings, numbers,
// bools and slices of strings, behind pointers for the optional ones, all of which
// Marshal accepts; a failure is a broken invariant and panics rather than return a
// line no reader can use.
func gatewayCallLine(e bdgateway.CallEntry) string {
	line, err := json.Marshal(e)
	if err != nil {
		panic(fmt.Sprintf("cmd: marshal gateway call: %v", err))
	}
	return string(line)
}

var gatewayCallsSince time.Duration
var gatewayCallsTail int
var gatewayCallsMatch string

var townGatewayCallsCmd = &cobra.Command{
	Use:   "gateway-calls",
	Short: "Print the bd gateway's recent call log",
	Long: `Print the bd gateway's recent call log, one JSON line per call, oldest first.
--since sets how far back to look (default 15m), --tail how many of the newest
calls to print (1 to 5000, default 200).
--match searches the newest 5000 calls of the window and keeps the lines a Go
regexp matches.

The gateway reads only the last 8 MiB of each live call log, never a rotated one,
so older calls are not shown.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runTownGatewayCalls(cmd.OutOrStdout(), cmd.ErrOrStderr(), gatewayPusherFromEnv(os.Getenv, nil, "", "", ""), time.Now,
			gatewayCallsSince, gatewayCallsTail, gatewayCallsMatch)
	},
}

func init() {
	townGatewayCallsCmd.Flags().DurationVar(&gatewayCallsSince, "since", 15*time.Minute, "print the calls stamped within the last DURATION")
	townGatewayCallsCmd.Flags().IntVar(&gatewayCallsTail, "tail", 200, "print at most this many of the newest calls, 1 to 5000")
	townGatewayCallsCmd.Flags().StringVar(&gatewayCallsMatch, "match", "", "print only the lines matching this Go regexp")
	townCmd.AddCommand(townGatewayCallsCmd)
}

// runTownGatewayCalls writes the calls stamped within since of now that match, at
// most tail, to out, one JSON line each. When --match searched a full answer and
// found fewer than tail matches, it writes a notice to errOut so a short result
// is not read as the whole window. A bad flag is refused before any read; a read
// error exits 1 before anything is written.
func runTownGatewayCalls(out, errOut io.Writer, reader gatewayCallsReader, now func() time.Time, since time.Duration, tail int, match string) error {
	if since <= 0 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--since must be positive, got %s", since)}
	}
	if tail < 1 || tail > 5000 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--tail must be between 1 and 5000, got %d", tail)}
	}
	var re *regexp.Regexp
	if match != "" {
		var err error
		re, err = regexp.Compile(match)
		if err != nil {
			return &ExitCodeError{Code: 1, Err: fmt.Errorf("--match is not a Go regexp: %w", err)}
		}
	}
	answer := &gatewayCallsAnswer{reader: reader}
	lines, err := collectGatewayCalls(answer, now().Add(-since), tail, re)
	if err != nil {
		return &ExitCodeError{Code: 1, Err: err}
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return fmt.Errorf("writing the gateway calls: %w", err)
		}
	}
	if re != nil && answer.entries >= gatewayCallsMatchLimit && len(lines) < tail {
		if _, err := fmt.Fprintf(errOut, "gateway calls: only the newest %d calls of the window were searched\n", gatewayCallsMatchLimit); err != nil {
			return fmt.Errorf("writing the gateway calls notice: %w", err)
		}
	}
	return nil
}
