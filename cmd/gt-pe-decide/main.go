// Command gt-pe-decide approves or refuses one proposal that people-eater holds. The operator
// key is read from a file, the held proposal is shown on the terminal, and the decision is
// posted only after the operator types yes.
package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/steveyegge/gastown/internal/peopleeater"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, realDeps(&http.Client{Timeout: 30 * time.Second}, peopleeater.OSKeyFS())))
}

// realDeps binds the decision flow to people-eater over client, and reads the operator key
// through k. The library calls set no deadline of their own, so client's timeout bounds them.
func realDeps(client *http.Client, k peopleeater.KeyFS) peopleeater.DecideDeps {
	return peopleeater.DecideDeps{
		ReadKey: k.ReadOperatorKey,
		Fetch: func(ctx context.Context, baseURL, key string) ([]peopleeater.Proposal, error) {
			return peopleeater.FetchProposals(ctx, client, baseURL, key)
		},
		Post: func(ctx context.Context, baseURL, key, id, decision string) error {
			return peopleeater.PostDecision(ctx, client, baseURL, key, id, decision)
		},
	}
}

// run is main without the process. It prepares the decision from args, which shows the held
// proposal and asks for a yes on in, and sends the decision through d only when the operator
// typed yes. It returns the process exit code.
func run(args []string, in io.Reader, out, errw io.Writer, d peopleeater.DecideDeps) int {
	ctx := context.Background()
	p, exit, ok := peopleeater.PrepareDecision(ctx, args, in, out, errw, d)
	if !ok {
		return exit
	}
	return peopleeater.SendDecision(ctx, p, out, errw, d)
}
