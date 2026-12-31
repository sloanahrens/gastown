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

// gatewayCallsReader reads the gateway's calls; GatewayPusher implements it.
type gatewayCallsReader interface {
	NewestCalls(ctx context.Context, since time.Time, limit int) (bdgateway.CallsPage, error)
	MatchingCalls(ctx context.Context, since time.Time, limit int, match string) (bdgateway.CallsPage, error)
}

// gatewayCallsMatchLimit is the cap on the newest-calls read a --match search
// makes when the gateway cannot apply the match itself.
const gatewayCallsMatchLimit = 5000

// collectGatewayCalls returns the last tail calls stamped after since that match,
// one JSON line each, oldest first. A gateway that applies match answers from one
// read at limit tail. One that ignores it answers unmatched, so the newest
// gatewayCallsMatchLimit calls are read and filtered here. notice reports that
// such a full answer held fewer than tail matches, so the caller says the search
// was not the whole window. match is tested on each raw call-log line by a gateway
// that applies it, and on the JSON line this command prints by one that does not;
// the two can differ, since the printed line is the entry encoded again.
func collectGatewayCalls(reader gatewayCallsReader, since time.Time, tail int, match string) ([]string, bool, error) {
	if tail <= 0 {
		return nil, false, fmt.Errorf("gateway calls: tail must be positive, got %d", tail)
	}
	var re *regexp.Regexp
	if match != "" {
		var err error
		if re, err = regexp.Compile(match); err != nil {
			return nil, false, fmt.Errorf("--match is not a Go regexp: %w", err)
		}
		page, err := reader.MatchingCalls(context.Background(), since, tail, match)
		if err != nil {
			return nil, false, fmt.Errorf("cannot read the gateway's calls: %w", err)
		}
		if page.Matched {
			lines, err := gatewayCallLines(page.Entries, since, tail, nil)
			return lines, false, err
		}
	}
	limit := tail
	if re != nil {
		limit = gatewayCallsMatchLimit
	}
	page, err := reader.NewestCalls(context.Background(), since, limit)
	if err != nil {
		return nil, false, fmt.Errorf("cannot read the gateway's calls: %w", err)
	}
	lines, err := gatewayCallLines(page.Entries, since, tail, re)
	if err != nil {
		return nil, false, err
	}
	return lines, re != nil && len(page.Entries) >= gatewayCallsMatchLimit && len(lines) < tail, nil
}

// gatewayCallLines returns the calls of entries stamped after since that re
// matches, as JSON lines, keeping the last tail. A nil re keeps every call.
func gatewayCallLines(entries []bdgateway.CallEntry, since time.Time, tail int, re *regexp.Regexp) ([]string, error) {
	var lines []string
	for _, e := range entries {
		at, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil {
			return nil, fmt.Errorf("gateway call has an unreadable time %q: %w", e.TS, err)
		}
		line := gatewayCallLine(e)
		if at.After(since) && (re == nil || re.MatchString(line)) {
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
--match prints only the lines a Go regexp matches, from the whole --since window.
A gateway that cannot apply --match is searched through only its newest 5000
calls. The command says so on stderr only when that search read the full 5000
calls and printed fewer than --tail lines.
--match tests each raw call-log line on a gateway that applies it, and the JSON
line printed here (the entry encoded again) on an older gateway.

The gateway reads only the last 8 MiB of each live call log, never a rotated one,
so a search reaches back no further than that, and older calls are not shown.`,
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
// most tail, to out, one JSON line each. When a gateway that ignores --match was
// searched through its newest calls and held fewer than tail matches, it writes a
// notice to errOut so a short result is not read as the whole window. A bad flag
// is refused before any read; a read error exits 1 before anything is written.
func runTownGatewayCalls(out, errOut io.Writer, reader gatewayCallsReader, now func() time.Time, since time.Duration, tail int, match string) error {
	if since <= 0 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--since must be positive, got %s", since)}
	}
	if tail < 1 || tail > 5000 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("--tail must be between 1 and 5000, got %d", tail)}
	}
	lines, notice, err := collectGatewayCalls(reader, now().Add(-since), tail, match)
	if err != nil {
		return &ExitCodeError{Code: 1, Err: err}
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return fmt.Errorf("writing the gateway calls: %w", err)
		}
	}
	if notice {
		if _, err := fmt.Fprintf(errOut, "gateway calls: only the newest %d calls of the window were searched\n", gatewayCallsMatchLimit); err != nil {
			return fmt.Errorf("writing the gateway calls notice: %w", err)
		}
	}
	return nil
}
