package rehearsal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"unicode/utf8"
)

const tailKeep = 8 << 10 // stderr kept: the tail of the stream, so memory stays bounded
const tailMax = 200      // RunError.Tail's byte cap

// RunError is the error ExecRun returns when a command started and failed. Cmd
// is the first two words of argv that Error names; Err is the cause. Tail is the
// last non-empty stderr line, trimmed and cut to at most tailMax bytes.
type RunError struct {
	Cmd  string
	Tail string
	Err  error
}

// Error names the command and cause as "run <Cmd>: <cause>".
func (e *RunError) Error() string { return "run " + e.Cmd + ": " + e.Err.Error() }

// Unwrap returns the cause.
func (e *RunError) Unwrap() error { return e.Err }

type stderrTail struct{ buf []byte }

func (b *stderrTail) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if n := len(b.buf) - tailKeep; n > 0 {
		copy(b.buf, b.buf[n:])
		b.buf = b.buf[:tailKeep]
	}
	return len(p), nil
}

// tailLine returns the last non-empty stderr line, trimmed and cut to at most
// tailMax bytes on a rune boundary, or "" when every line is blank.
func tailLine(stderr []byte) string {
	lines := strings.Split(string(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			for len(line) > tailMax {
				_, size := utf8.DecodeRuneInString(line)
				line = line[size:]
			}
			return line
		}
	}
	return ""
}

// ExecRun runs argv in the process's working directory, or in the directory a
// bd -C argv names (see bdDirectory), and returns its stdout alone. A command
// that started and failed gives a *RunError holding the last stderr line in
// Tail; Error carries no captured output, since output can hold a secret. A
// refusal that starts nothing (empty argv, a program not on PATH) is a plain error.
func ExecRun(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("run: empty argv")
	}
	dir, rest := bdDirectory(argv)
	var stdout bytes.Buffer
	var stderr stderrTail
	cmd := exec.CommandContext(ctx, rest[0], rest[1:]...)
	cmd.Dir = dir
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	name := strings.Join(argv[:min(len(argv), 2)], " ")
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("run %s: %w", name, err)
	}
	if err := cmd.Wait(); err != nil {
		return nil, &RunError{Cmd: name, Tail: tailLine(stderr.buf), Err: err}
	}
	return stdout.Bytes(), nil
}

// bdDirectory splits a bd -C <dir> ... argv into <dir> and bd ..., so bd runs
// in <dir>: on the Mac the wrapper ignores -C. Other argv comes back unchanged
// with an empty dir.
func bdDirectory(argv []string) (dir string, rest []string) {
	if len(argv) < 3 || argv[0] != "bd" || argv[1] != "-C" || argv[2] == "" {
		return "", argv
	}
	return argv[2], append([]string{"bd"}, argv[3:]...)
}
