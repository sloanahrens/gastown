package ui

import (
	"strings"
)

// PagerOptions configures pager behavior for command output.
type PagerOptions struct {
	// NoPager disables pager for this command (--no-pager flag)
	NoPager bool
}

// shouldUsePager determines if output should be piped to a pager.
// Returns false if explicitly disabled, env var set, or stdout is not a TTY.
func (e uiEnv) shouldUsePager(opts PagerOptions) bool {
	if opts.NoPager {
		return false
	}
	if e.getenv("GT_NO_PAGER") != "" {
		return false
	}
	if !e.stdoutTTY() {
		return false
	}
	return true
}

// getPagerCommand returns the pager command to use.
// Checks GT_PAGER, then PAGER, defaults to "less".
func (e uiEnv) pagerCommand() string {
	if pager := e.getenv("GT_PAGER"); pager != "" {
		return pager
	}
	if pager := e.getenv("PAGER"); pager != "" {
		return pager
	}
	return "less"
}

// contentHeight counts the number of lines in content.
// Returns 0 if content is empty.
func contentHeight(content string) int {
	if content == "" {
		return 0
	}
	return strings.Count(content, "\n") + 1
}
