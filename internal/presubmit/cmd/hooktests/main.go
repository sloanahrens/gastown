// Command hooktests runs the integration tests a branch's .githooks/ or root Makefile change requires.
package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.DirFS("."), func(args []string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Stderr = os.Stderr
		return cmd.Output()
	}, func(args []string, w io.Writer) error {
		cmd := exec.Command("go", args...)
		cmd.Stdout, cmd.Stderr = w, w
		return cmd.Run()
	}))
}

// run is main without the process: 0 when no rule's test is needed or all pass, 1 when the branch cannot be read, a rule matches no test or a test fails, 2 on bad flags.
func run(args []string, w io.Writer, repo fs.FS, git presubmit.Runner, goRun func([]string, io.Writer) error) int {
	flags := flag.NewFlagSet("hooktests", flag.ContinueOnError)
	flags.SetOutput(w)
	base := flags.String("base", "origin/main", "ref the branch is compared against")
	if err := flags.Parse(args); err != nil {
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
		fmt.Fprintln(w, "hooktests: nothing under .githooks/ changed and the Makefile did not change; no test to run")
		return 0
	}
	if err := presubmit.CheckHookTests(repo); err != nil {
		fmt.Fprintf(w, "hooktests: %v\n", err)
		return 1
	}
	for _, a := range lists {
		if err := goRun(a, w); err != nil {
			fmt.Fprintf(w, "hooktests: go %v: %v\n", a, err)
			return 1
		}
	}
	return 0
}
