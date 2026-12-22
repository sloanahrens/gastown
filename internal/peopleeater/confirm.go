package peopleeater

import (
	"fmt"
	"io"
	"strings"
)

// maxConfirmLine caps the bytes ConfirmYes reads for one answer, so an endless line cannot
// grow it.
const maxConfirmLine = 256

// maxEmptyReads is how many Read calls in a row may return no bytes and no error before
// ConfirmYes gives up. It matches the bound bufio uses, so a reader that never progresses
// cannot hang the caller.
const maxEmptyReads = 100

// ConfirmYes writes prompt and a space to out, then reads one line from in and reports whether
// the operator typed exactly yes. The line counts only when, trimmed of surrounding whitespace,
// it is "yes" (lower case). Any other line, and end of input before any byte, return false with
// a nil error. A failed write to out or read from in returns false and the error. A line over
// maxConfirmLine bytes returns false and nil without reading the rest of it.
//
// ConfirmYes reads one byte at a time so it never consumes past the newline, which leaves the
// rest of a terminal or pipe for the next reader.
func ConfirmYes(in io.Reader, out io.Writer, prompt string) (bool, error) {
	if _, err := io.WriteString(out, prompt+" "); err != nil {
		return false, fmt.Errorf("peopleeater: write confirm prompt: %w", err)
	}
	var line []byte
	var b [1]byte
	empty := 0
	for {
		n, err := in.Read(b[:])
		if err != nil && err != io.EOF {
			return false, fmt.Errorf("peopleeater: read confirm line: %w", err)
		}
		if n == 0 {
			if err == io.EOF {
				return confirmed(line), nil
			}
			empty++
			if empty == maxEmptyReads {
				return false, fmt.Errorf("peopleeater: read confirm line: %w", io.ErrNoProgress)
			}
			continue
		}
		empty = 0
		if b[0] == '\n' {
			return confirmed(line), nil
		}
		if len(line) == maxConfirmLine {
			return false, nil
		}
		line = append(line, b[0])
	}
}

// confirmed reports whether line, trimmed of surrounding whitespace, is exactly yes.
func confirmed(line []byte) bool {
	return strings.TrimSpace(string(line)) == "yes"
}
