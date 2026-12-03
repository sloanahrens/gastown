package main

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/steveyegge/gastown/internal/hostload"
)

// exitCoder is a failed process's exit status, such as the *exec.ExitError the
// read seam returns (gt-azuxeo).
type exitCoder interface {
	ExitCode() int
}

// lsofVM names the VM pid runs through (gt-efoycy): lsof -p pid, then VMName.
// An exit 1 with no output is a process it cannot read, such as another user's
// VM: that is the unnamed case, so it is skipped rather than an error reported
// every minute (gt-azuxeo).
func lsofVM(pid int, read func(timeout time.Duration, name string, args ...string) (string, error)) (string, error) {
	text, err := read(10*time.Second, "lsof", "-p", strconv.Itoa(pid))
	if err != nil {
		var ec exitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 && text == "" {
			return "", nil
		}
		return "", fmt.Errorf("lsof -p %d: %w", pid, err)
	}
	return hostload.VMName(text), nil
}
