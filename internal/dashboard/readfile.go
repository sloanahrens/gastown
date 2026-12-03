package dashboard

import (
	"errors"
	"os"
	"strings"
	"unicode"
)

// errReportsOversize is a file over the size a reader will read, refused before
// it is read into memory.
var errReportsOversize = errors.New("reports: report over the size cap")

// errReportsNotFile is an entry the reader refuses to read as a report: a
// symlink or anything else that is not a regular file.
var errReportsNotFile = errors.New("reports: not a regular file")

// reportsText is a report's text as the page may show it: every control
// character but a newline and a tab is gone — those two carry the report's
// shape, and a carriage return would only double the break its newline already
// makes — along with the invisible format characters, which can reorder what
// the operator reads.
func reportsText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// readReportsFile reads path when it is a regular file no larger than max. The
// stat is a Lstat so a symlink named like a report is refused rather than
// followed: the writer's own output is the only thing a report may be.
func readReportsFile(path string, max int64) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errReportsNotFile
	}
	if fi.Size() > max {
		return nil, errReportsOversize
	}
	return os.ReadFile(path)
}
