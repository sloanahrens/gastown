package cmd

import (
	"fmt"
	"io"

	"github.com/steveyegge/gastown/internal/style"
)

// writeDryRunHookLine writes the dry-run listing's Hook line from the safety check result.
func writeDryRunHookLine(w io.Writer, result *SafetyCheckResult) {
	switch {
	case result.HookBead == "":
		fmt.Fprintf(w, "    - Hook: %s\n", style.Success.Render("empty"))
	case result.HookStale:
		fmt.Fprintf(w, "    - Hook: %s (%s)\n", style.Warning.Render("stale"), result.HookBead)
	default:
		fmt.Fprintf(w, "    - Hook: %s (%s)\n", style.Error.Render("has work"), result.HookBead)
	}
}
