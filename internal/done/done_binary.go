package done

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/builtbinary"
	"github.com/steveyegge/gastown/internal/config"
)

// runThrowawayCheck runs reportThrowawayPaths, or the seam standing in for it.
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
			"Refusing to submit rather than risk landing an executable on %s; run `git fetch origin && git rebase %s`, then re-run gt done.", err, baseRef, baseRef)
	}
	if len(found) == 0 {
		return nil
	}
	return builtBinaryRefusalError(baseRef, found)
}

// builtBinaryRefusalError names no override flag: agents self-bypass.
func builtBinaryRefusalError(baseRef string, found []string) error {
	quoted := make([]string, len(found))
	for i, path := range found {
		quoted[i] = config.ShellQuote(path)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "refusing to submit: this branch adds %d executable file(s) to %s\n\n  %s\n",
		len(found), baseRef, strings.Join(quoted, "\n  "))
	b.WriteString("\nA built executable is a build product, not source: a later commit that deletes it does not take it off the branch, since the landing merges the commits that add it. Rebuild the branch from " + baseRef + " with only the source changes:\n\n" +
		"  git fetch origin && git checkout -B <branch> " + baseRef + "\n\n")
	fmt.Fprintf(&b, "Leave %s out and re-run gt done; confirm with `git diff --name-only %s...HEAD`.", strings.Join(quoted, " "), baseRef)
	return fmt.Errorf("%s", b.String())
}
