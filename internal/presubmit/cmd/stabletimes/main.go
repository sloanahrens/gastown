// Command stabletimes sets every tracked file and directory's modification time from its git object
// id, so a fresh checkout of unchanged content hits Go's test cache.
package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	if err := presubmit.StableTimes(gitOutput, os.Chtimes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// gitOutput runs git in the working directory. Standard error reaches the terminal; only standard
// output is returned, never echoed into an error, since captured output can hold a secret.
func gitOutput(args []string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}
