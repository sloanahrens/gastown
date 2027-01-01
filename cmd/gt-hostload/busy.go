package main

import (
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/hostload"
)

// appendBusy reads the commands using the most CPU from `ps -axo pcpu=,comm=`
// and appends the line hostload.BusyLine renders to dir's procs directory. The
// read is bounded at psTimeout, so a hung ps cannot hold the sampler past its
// minute. On failure it returns the step to name on stderr.
func appendBusy(read func(timeout time.Duration, name string, args ...string) (string, error), dir string, t time.Time) (string, error) {
	text, err := read(psTimeout, "ps", "-axo", "pcpu=,comm=")
	if err != nil {
		return "ps busy", err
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
