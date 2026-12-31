// Command stabletimes sets every tracked file and directory's modification time from its git object
// id, so a fresh checkout of unchanged content hits Go's test cache.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	if err := presubmit.StableTimes(gitOutput, setTimes); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// setTimes sets both of path's times to t.
func setTimes(path string, t time.Time) error { return os.Chtimes(path, t, t) }

// gitOutput runs git in the working directory. Standard error reaches the terminal; only standard
// output is returned, never echoed into an error, since captured output can hold a secret.
func gitOutput(args []string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}
