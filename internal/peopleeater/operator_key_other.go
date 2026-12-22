//go:build !unix

package peopleeater

import (
	"errors"
	"io/fs"
)

// operatorKeyOpen refuses every path, since this platform has no O_NOFOLLOW. This file is not
// compiled on any platform the town builds.
func operatorKeyOpen(string) (KeyFile, error) {
	return nil, errors.New("this platform cannot open the key without following a symlink")
}

// operatorKeyOwner reports no owner: this platform has no Unix stat to read one from, so
// ReadOperatorKey refuses the file rather than take its owner as uid 0.
func operatorKeyOwner(fs.FileInfo) (int, bool) {
	return 0, false
}
