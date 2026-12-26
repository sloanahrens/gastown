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

// collectGatewayCalls returns the last tail calls stamped after since that match,
// one JSON line each, oldest first. A nil match keeps every call; it is applied to
// the line. Pages are read at tailGatewayLimit, each resuming at the newest stamp
// seen.
func collectGatewayCalls(reader tailGatewayReader, since time.Time, tail int, match *regexp.Regexp) ([]string, error) {
	if tail <= 0 {
		return nil, fmt.Errorf("gateway calls: tail must be positive, got %d", tail)
	}
	var lines []string
	newest := since
	// seen holds the calls read at newest's whole second, matching or not. The
	// request carries whole seconds, so each page repeats that second and its
	// repeats are dropped.
	seen := map[string]bool{}
	for {
		page, err := reader.Calls(context.Background(), newest, tailGatewayLimit)
		if err != nil {
			return nil, fmt.Errorf("cannot read the gateway's calls: %w", err)
		}
		fresh := 0
		for _, e := range page.Entries {
			at, err := time.Parse(time.RFC3339Nano, e.TS)
			if err != nil {
				return nil, fmt.Errorf("gateway call has an unreadable time %q: %w", e.TS, err)
			}
			if !at.After(since) || at.Before(newest.Truncate(time.Second)) {
				continue
			}
			line := gatewayCallLine(e)
			if seen[line] {
				continue
			}
			fresh++
			if at.After(newest) {
				if at.Unix() != newest.Unix() {
					seen = map[string]bool{}
				}
				newest = at
			}
			if at.Unix() == newest.Unix() {
				seen[line] = true
			}
			if match != nil && !match.MatchString(line) {
				continue
			}
			lines = append(lines, line)
			if len(lines) > tail {
				lines = lines[len(lines)-tail:]
			}
		}
		if len(page.Entries) < tailGatewayLimit {
			return lines, nil
		}
		if fresh == 0 {
			return nil, fmt.Errorf("gateway calls: a full page of %d added no new calls after %s", tailGatewayLimit, newest.Format(time.RFC3339Nano))
		}
	}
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
calls to print (1 to 5000, default 200), --match keeps the lines a Go regexp matches.

The gateway reads only the last 8 MiB of each live call log, never a rotated one,
so older calls are not shown.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return runTownGatewayCalls(cmd.OutOrStdout(), gatewayPusherFromEnv(os.Getenv, nil, "", "", ""), time.Now,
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
// most tail, to out, one JSON line each. A bad flag is refused before any read;
// a read error exits 1 before anything is written.
func runTownGatewayCalls(out io.Writer, reader tailGatewayReader, now func() time.Time, since time.Duration, tail int, match string) error {
	if since <= 0 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--since must be positive, got %s", since)}
	}
	if tail < 1 || tail > 5000 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--tail must be between 1 and 5000, got %d", tail)}
	}
	re, err := regexp.Compile(match)
	if err != nil {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--match is not a Go regexp: %w", err)}
	}
	lines, err := collectGatewayCalls(reader, now().Add(-since), tail, re)
	if err != nil {
		return &ExitCodeError{Code: 1, Err: err}
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return fmt.Errorf("writing the gateway calls: %w", err)
		}
	}
	return nil
}
