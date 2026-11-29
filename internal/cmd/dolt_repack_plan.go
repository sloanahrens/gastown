package cmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/daemon"
)

// runDoltRepackPlan prints the bounded repack plan for one archive repository.
// It reads through count-objects only and never runs the repack: a reader
// error returns before anything is written.
func runDoltRepackPlan(w io.Writer, repo string, run func(argv ...string) ([]byte, error)) error {
	plan, err := daemon.ReadRepackPlan(repo, run)
	if err != nil {
		return err
	}
	return printRepackPlan(w, repo, plan)
}

// printRepackPlan writes the plan a person reads before the repack; it runs nothing.
// A due plan's command line quotes each word so a person can paste it into a shell.
func printRepackPlan(w io.Writer, repo string, plan daemon.RepackPlan) error {
	due := "no"
	if plan.Due {
		due = "yes"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "due: %s\nreason: %s\n", due, plan.Reason)
	if plan.Due {
		argv := append([]string{"git", "-C", repo}, plan.Args...)
		quoted := make([]string, len(argv))
		for i, word := range argv {
			quoted[i] = config.ShellQuote(word)
		}
		fmt.Fprintf(&b, "%s\n", strings.Join(quoted, " "))
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("write repack plan: %w", err)
	}
	return nil
}
