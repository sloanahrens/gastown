//go:build !unix

package peopleeater

import "io/fs"

// operatorKeyOwner reports no owner: this platform has no Unix stat to read one from, so
// ReadOperatorKey refuses the file rather than take its owner as uid 0.
func operatorKeyOwner(fs.FileInfo) (int, bool) {
	return 0, false
}
