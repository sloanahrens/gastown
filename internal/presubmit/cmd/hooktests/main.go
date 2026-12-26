// Command hooktests runs the integration test a branch's .githooks/ change requires (gt-jezdsr).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, func(args []string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	}, func(args []string, w io.Writer) error {
		cmd := exec.Command("go", args...)
		cmd.Stdout, cmd.Stderr = w, w
		return cmd.Run()
	}))
}

// run is main without the process: 0 when no hook test is needed or all pass, 1 when the branch cannot be read or a test fails, 2 on bad flags.
func run(args []string, w io.Writer, git presubmit.Runner, goRun func([]string, io.Writer) error) int {
	fs := flag.NewFlagSet("hooktests", flag.ContinueOnError)
	fs.SetOutput(w)
	base := fs.String("base", "origin/main", "ref the branch is compared against")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *base == "" {
		fmt.Fprintln(w, "hooktests: -base names the ref the branch is compared against")
		return 2
	}
	lists, err := presubmit.HookTestArgs(git, *base)
	if err != nil {
		fmt.Fprintf(w, "hooktests: cannot judge the branch: %v\n", err)
		return 1
	}
	if len(lists) == 0 {
		fmt.Fprintln(w, "hooktests: nothing under .githooks/ changed; no hook test to run")
	}
	for _, a := range lists {
		if err := goRun(a, w); err != nil {
			fmt.Fprintf(w, "hooktests: go %v: %v\n", a, err)
			return 1
		}
	}
	return 0
}
