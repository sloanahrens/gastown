// Command gt-pe-decide approves or refuses one proposal that people-eater holds. The operator
// key is read from a file, the held proposal is shown on the terminal, and the decision is
// posted only after the operator enters a fresh sudo password.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/steveyegge/gastown/internal/deployerreissue"
	"github.com/steveyegge/gastown/internal/peopleeater"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, realDeps(&http.Client{Timeout: 30 * time.Second}, peopleeater.OSKeyFS())))
}

// realDeps binds the decision flow to people-eater over client, reads the operator key through k,
// and proves a fresh sudo password on the terminal. The library calls set no deadline of their
// own, so client's timeout bounds them.
func realDeps(client *http.Client, k peopleeater.KeyFS) peopleeater.DecideDeps {
	return peopleeater.DecideDeps{
		Geteuid: os.Geteuid,
		ReadKey: k.ReadOperatorKey,
		Fetch: func(ctx context.Context, baseURL, key string) ([]peopleeater.Proposal, error) {
			return peopleeater.FetchProposals(ctx, client, baseURL, key)
		},
		Password: func() (func(), error) { return deployerreissue.FreshPassword(sudoRun) },
		Post: func(ctx context.Context, baseURL, key, id, decision string) error {
			return peopleeater.PostDecision(ctx, client, baseURL, key, id, decision)
		},
	}
}

// sudoRun runs sudo on the process's terminal, refusing any argv whose program is not /usr/bin/sudo.
func sudoRun(argv []string) error {
	if len(argv) == 0 || argv[0] != "/usr/bin/sudo" {
		return fmt.Errorf("refusing to run %q: the program must be /usr/bin/sudo", argv)
	}
	cmd := exec.Command("/usr/bin/sudo", argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// run is main without the process. It prepares the decision from args, which shows the held
// proposal and asks for a fresh sudo password on the terminal, and sends the decision through d
// only when that password was accepted. It returns the process exit code.
func run(args []string, out, errw io.Writer, d peopleeater.DecideDeps) int {
	ctx := context.Background()
	p, exit, ok := peopleeater.PrepareDecision(ctx, args, out, errw, d)
	if !ok {
		return exit
	}
	return peopleeater.SendDecision(ctx, p, out, errw, d)
}
