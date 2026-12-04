package tmux

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// absenceTextLimit caps the server text one AbsenceReason line carries.
const absenceTextLimit = 120

// AbsenceReason re-asks whether name exists on the server that serves it and
// names why it does not (gt-s76jzi).
func (t *Tmux) AbsenceReason(name string) string {
	// A bare list-sessions carries no session name, so it must run on the
	// client that serves name, not on t's own server.
	c := t
	if rt := t.routeFor(name); rt != nil {
		c = rt
	}
	_, stderr, err := c.absenceProbe("has-session", "-t", exactSessionTarget(name))
	if err == nil {
		return "session present on re-ask: the earlier read was wrong"
	}
	// A routed session's server runs in its sandbox, so a missing sandbox is a
	// dead server even though wrapError calls it a missing session (gt-i14g3).
	noServer := errors.Is(err, ErrNoServer) ||
		(errors.Is(err, ErrSessionNotFound) && strings.Contains(strings.ToLower(stderr), sandboxNotFoundMessage))
	if noServer {
		return "tmux server not running: " + absenceText(stderr, err, absenceTextLimit)
	}
	if errors.Is(err, ErrSessionNotFound) {
		out, listStderr, listErr := c.absenceProbe("list-sessions", "-F", "#{session_name}")
		if listErr != nil {
			return "tmux server up, session absent; list-sessions failed: " + absenceText(listStderr, listErr, 0)
		}
		return absenceSessionsLine(out)
	}
	return "probe failed: " + absenceText(stderr, err, absenceTextLimit)
}

// absenceProbe is run() that keeps stderr, which run collapses into a sentinel.
func (t *Tmux) absenceProbe(args ...string) (stdout, stderr string, err error) {
	out, errOut, runErr := t.runner()(context.Background(), "tmux", t.tmuxArgs(args)...)
	if runErr != nil {
		return "", string(errOut), t.wrapError(runErr, string(errOut), args)
	}
	return strings.TrimSpace(string(out)), "", nil
}

// absenceText is the first line of stderr, or of err when stderr is empty, cut
// to limit bytes; limit 0 leaves it whole.
func absenceText(stderr string, err error, limit int) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		s = err.Error()
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if limit > 0 && len(s) > limit {
		s = s[:limit]
	}
	return s
}

// absenceSessionsLine names the sessions the server still holds: the count
// uncut, the names at most five, then "..." (gt-s76jzi).
func absenceSessionsLine(out string) string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	line := fmt.Sprintf("tmux server up, session absent; %d other session(s)", len(names))
	if len(names) == 0 {
		return line
	}
	list := strings.Join(names[:min(len(names), 5)], ",")
	if len(names) > 5 {
		list += ",..."
	}
	return line + ": " + list
}
