// Command testwaits fails a branch that adds a test wait with no bound, one of `make presubmit`'s checks
// (gt-4ndz7z). The Makefile hands it the branch's own diff against PRESUBMIT_BASE; internal/presubmit judges
// the added test lines, so a polecat learns of the unbounded wait in its own presubmit rather than from om.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr, gitOutput))
}

// run is main without the process: 0 means every added test line waits within a bound, 1 that one does not or
// that the branch could not be read, 2 that the flags could not be read.
func run(args []string, w io.Writer, git presubmit.Runner) int {
	fs := flag.NewFlagSet("testwaits", flag.ContinueOnError)
	fs.SetOutput(w)
	base := fs.String("base", "origin/main", "ref the branch is compared against")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *base == "" {
		fmt.Fprintln(w, "testwaits: -base names the ref the branch is compared against")
		return 2
	}
	diff, err := presubmit.ReadDiff(git, *base)
	if err != nil {
		fmt.Fprintf(w, "testwaits: cannot read the branch: %v\n", err)
		return 1
	}
	// Files are read at HEAD, the commit the diff ends at, so the diff's line numbers are the ones parsed.
	res, err := presubmit.JudgeTestWaits(bytes.NewReader(diff), func(p string) ([]byte, error) {
		return git([]string{"show", "HEAD:" + p})
	})
	if err != nil {
		fmt.Fprintf(w, "testwaits: %v\n", err)
		return 1
	}
	// The judged count prints on every run, so a run that judged no added test
	// line reads as that rather than as a clean branch.
	fmt.Fprintf(w, "testwaits: judged %d added test line(s), %d with a wait with no bound\n", res.Judged, len(res.Findings))
	for _, f := range res.Findings {
		fmt.Fprintf(w, "%s:%d: added wait with no bound: %s\n", f.Path, f.Line, f.Text)
		if f.TestContextDone {
			fmt.Fprintf(w, "%s:%d: the test context's Done (t.Context().Done(), or a context derived from it) is not a bound: it is canceled only after the test ends, and inside t.Cleanup it is already canceled\n", f.Path, f.Line)
		}
	}
	if len(res.Findings) == 0 {
		return 0
	}
	// A test-context Done arm is named above; the hint names the two forms that do bound the wait (gt-13rkmi).
	if slices.ContainsFunc(res.Findings, func(f presubmit.TestWaitFinding) bool { return f.TestContextDone }) {
		fmt.Fprintln(w, "testwaits: a bound is a case on a timer or a clock (a time.After hang guard annotated //testpolicy:allow no-sleep, as in buildsrc_test.go), or synctest.Wait inside a synctest bubble")
	}
	fmt.Fprintln(w, "testwaits: bound each wait with a select case on a timer or clock (a time.After arm needs //testpolicy:allow no-sleep), a loop condition, a synctest bubble joined with synctest.Wait, or a non-select form; a select of only data channels and the test's own context counts as no bound")
	return 1
}

// gitOutput runs git in the working directory. Standard error reaches the
// terminal so git's own message is visible; only standard output is returned,
// never echoed into an error, since captured output can hold a secret.
func gitOutput(args []string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}
