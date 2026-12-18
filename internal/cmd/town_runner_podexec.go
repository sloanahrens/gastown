package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/report"
)

// podExecStderrTail is how much of a failing child's stderr an error carries: the
// last bytes, scrubbed. Raw captured output in an error is the om rule's 11th
// finding, so the tail is bounded here and passed through report.Scrub.
const podExecStderrTail = 2048

// podExecStderrBuffer is how much of the end of a child's stderr is kept to scrub:
// wider than the tail, so a credential-shaped run that starts before the tail's
// first byte is seen whole and replaced before the tail is cut.
const podExecStderrBuffer = 8192

// productionPodExec is the real podExec: it runs argv with exec.CommandContext,
// stdin set from the bytes, and returns what the child printed on stdout, kept
// apart from stderr, and its exit status. A cluster-client argv outside a pod
// carries the control cluster's context first (gt-uixpds). Stderr is never parsed and never mixed
// into the reply: update.RunFunc returns both combined, and a kubectl warning
// there would corrupt the one-word replies of the landing-hold scripts. It is
// kept apart, and only its last podExecStderrTail bytes, scrubbed, reach an error.
//
// A child that exits non-zero is its status and the stdout so far with an error
// naming the command, its status and its stderr tail, so a refused hold or a
// kubectl failure says why. A command that cannot start, a child killed by the
// context and a child killed by a signal (no exit status) are errors naming the
// command, with the stderr tail when there is one. On success the stderr is
// dropped and the reply is clean.
func productionPodExec(ctx context.Context, argv []string, stdin []byte) ([]byte, int, error) {
	command, err := podExecCommand(os.Getenv, argv)
	if err != nil {
		return nil, 0, err
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Stdin = bytes.NewReader(stdin)
	return collectPodExec(ctx, cmd, command[0], (*exec.Cmd).Run)
}

// podExecCommand is the command productionPodExec would run for argv: a
// cluster-client argv is pinned through runnerKubeContextArgs (gt-uixpds), and an
// empty argv is refused. It builds no process, so a test starts none.
func podExecCommand(getenv func(string) string, argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, errors.New("no argv to run")
	}
	return append([]string{argv[0]}, runnerKubeContextArgs(getenv, argv[0], argv[1:])...), nil
}

// collectPodExec points cmd's stdout at its own buffer and stderr at a tailWriter,
// runs the child through run, and only then reads both: taking the bytes as the
// arguments to podExecOutcome before run gives an empty reply with the right
// status (gt-czrolh). It splits from productionPodExec so the read order is
// pinned by a unit row that starts no process.
func collectPodExec(ctx context.Context, cmd *exec.Cmd, name string, run func(*exec.Cmd) error) ([]byte, int, error) {
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderr := &tailWriter{max: podExecStderrBuffer}
	cmd.Stderr = stderr
	err := run(cmd)
	status := -1
	var exit interface{ ExitCode() int } // exec.ExitError, and a test's stand-in
	if errors.As(err, &exit) {
		status = exit.ExitCode()
	}
	return podExecOutcome(ctx, name, stdout.Bytes(), stderr.buf, status, err)
}

// tailWriter keeps the last max bytes written to it, so a child that writes
// without end cannot grow the daemon's memory.
type tailWriter struct {
	max int
	buf []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.max {
		w.buf = append([]byte(nil), w.buf[len(w.buf)-w.max:]...)
	}
	return len(p), nil
}

// stderrTail scrubs b (report.Scrub: credential-shaped runs replaced, line breaks
// turned to spaces) and returns the last podExecStderrTail bytes of the result,
// moved forward to a character boundary if the cut would split one. It scrubs
// first: the error text reaches logs, and a credential that starts before the cut
// would otherwise survive as a suffix the pattern no longer matches.
func stderrTail(b []byte) string {
	s := report.Scrub(string(b))
	if len(s) > podExecStderrTail {
		s = s[len(s)-podExecStderrTail:]
	}
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// podExecFailure is err with the stderr tail after it, when there is one.
func podExecFailure(stderr []byte, err error) error {
	if tail := stderrTail(stderr); tail != "" {
		return fmt.Errorf("%w: %s", err, tail)
	}
	return err
}

// podExecOutcome turns what running the child ended with into productionPodExec's
// answer. It takes the error and the exit status (-1 when the child has none) as
// values, so each branch is driven without starting a process.
func podExecOutcome(ctx context.Context, name string, stdout, stderr []byte, status int, err error) ([]byte, int, error) {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout, 0, nil
	case ctx.Err() != nil:
		return nil, 0, podExecFailure(stderr, fmt.Errorf("running %s: %w", name, ctx.Err()))
	case status > 0:
		return stdout, status, podExecFailure(stderr, fmt.Errorf("%s exited %d", name, status))
	case errors.As(err, &exit):
		return nil, 0, podExecFailure(stderr, fmt.Errorf("running %s: %w", name, err))
	default:
		return nil, 0, podExecFailure(stderr, fmt.Errorf("starting %s: %w", name, err))
	}
}
