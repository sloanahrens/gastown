package squashrehearsal

import (
	"fmt"
	"io"
)

// Report prints a rehearsal's outcome and gives it its exit code: a failed run
// reports the record path and its error on stderr and exits 1; a clean run
// prints "clean: record <path>" and exits 0, or 1 when that line cannot be written.
func Report(stdout, stderr io.Writer, recordPath string, runErr error) int {
	if runErr != nil {
		// stderr is the last stream: if this write fails there is nowhere left
		// to report it, so the exit code is 1 either way.
		fmt.Fprintf(stderr, "failed: record %s: %v\n", recordPath, runErr)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "clean: record %s\n", recordPath); err != nil {
		return 1
	}
	return 0
}
