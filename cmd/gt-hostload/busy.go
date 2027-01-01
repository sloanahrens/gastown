package main

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/hostload"
)

// appendBusy appends the busiest-commands line to dir's procs files. It returns
// the step to name on stderr on failure: "ps busy" for the read or parse, or
// "procs append" for the write.
func appendBusy(read func(timeout time.Duration, name string, args ...string) (string, error), dir string, t time.Time) (string, error) {
	text, err := read(psTimeout, "ps", "-axo", "pcpu=,comm=")
	if err != nil {
		return "ps busy", fmt.Errorf("ps -axo pcpu=,comm=: %w", err)
	}
	line, err := hostload.BusyLine(t, text)
	if err != nil {
		return "ps busy", err
	}
	if err := hostload.Append(filepath.Join(dir, "procs"), t, line); err != nil {
		return "procs append", err
	}
	return "", nil
}
