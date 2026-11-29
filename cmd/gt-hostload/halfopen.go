package main

import (
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/hostload"
)

// appendHalfOpen counts netstat's SYN_SENT rows by destination and appends the
// line to dir's halfopen directory. The read is bounded at 10 seconds, so a
// hung netstat cannot hold the sampler past its minute. On failure it returns
// the step to name on stderr.
func appendHalfOpen(read func(time.Duration, string, ...string) (string, error), dir string, t time.Time) (string, error) {
	text, err := read(10*time.Second, "netstat", "-an", "-p", "tcp")
	if err != nil {
		return "netstat", err
	}
	counts, err := hostload.ParseHalfOpen(text)
	if err != nil {
		return "netstat", err
	}
	if err := hostload.Append(filepath.Join(dir, "halfopen"), t, hostload.HalfOpenLine(t, counts)); err != nil {
		return "halfopen append", err
	}
	return "", nil
}
