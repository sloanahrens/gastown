package done

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/builtbinary"
	"github.com/steveyegge/gastown/internal/config"
)

// This file keeps a branch that ADDS an executable off the target (gt-rbhdsc,
// gt-a2g6rq), in checkBranchForSubmit's throwaway-file branch so the
// operator's --allow-throwaway-paths covers both.

// runThrowawayCheck runs reportThrowawayPaths, or the seam standing in for it:
// that check reads the real git binary, which the unit tier cannot.
func (r *doneRun) runThrowawayCheck(baseRef string) error {
	if r.checkThrowaway != nil {
		return r.checkThrowaway(r.g, baseRef)
	}
	return reportThrowawayPaths(r.g, baseRef)
}

// reportBuiltBinaries refuses a branch that adds an executable, failing closed.
func reportBuiltBinaries(r builtbinary.Reader, baseRef string) error {
	found, err := builtbinary.Find(r, baseRef, "HEAD")
	if err != nil {
		// A check that could not run must not read as a check that passed.
		return fmt.Errorf("cannot check branch for built binaries: %w\n"+
			"Refusing to submit rather than risk landing an executable on %s; "+
			"run `git fetch origin && git rebase %s`, then re-run gt done.", err, baseRef, baseRef)
	}
	if len(found) == 0 {
		return nil
	}
	return builtBinaryRefusalError(baseRef, found)
}

// builtBinaryRefusalError names no override flag: agents self-bypass.
func builtBinaryRefusalError(baseRef string, found []string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "refusing to submit: this branch adds %d executable file(s) to %s\n\n", len(found), baseRef)
	quoted := make([]string, len(found))
	for i, path := range found {
		fmt.Fprintf(&b, "  %s\n", path)
		quoted[i] = config.ShellQuote(path)
	}
	b.WriteString("\nA built executable is a build product, not source: a later commit that " +
		"deletes it does not take it off the branch, since the landing merges the commits " +
		"that add it. Rebuild the branch from " + baseRef + " with only the source changes:\n\n" +
		"  git fetch origin && git checkout -B <branch> " + baseRef + "\n\n")
	fmt.Fprintf(&b, "Leave %s out and re-run gt done; confirm with `git diff --name-only %s...HEAD`.",
		strings.Join(quoted, " "), baseRef)
	return fmt.Errorf("%s", b.String())
}
