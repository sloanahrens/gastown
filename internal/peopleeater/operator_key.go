package peopleeater

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

// operatorKeyMaxBytes is the largest operator key file ReadOperatorKey accepts: 512 bytes.
// A larger file is refused, and none of its contents are returned.
const operatorKeyMaxBytes = 512

// errOperatorKeySymlink is what KeyFS.Open returns when path is a symlink, which it does not
// follow.
var errOperatorKeySymlink = errors.New("is a symlink")

// KeyFile is an open operator key file: its Stat, and the bytes ReadOperatorKey reads from it.
type KeyFile interface {
	Stat() (fs.FileInfo, error)
	io.Reader
	io.Closer
}

// KeyFS is the filesystem ReadOperatorKey opens the key through. The seams let each refusal
// be driven by a fake; OSKeyFS is the production wiring.
type KeyFS struct {
	Open func(path string) (KeyFile, error)
	Euid func() int
}

// OSKeyFS returns the KeyFS of the real host: an open that does not follow a symlink, and
// os.Geteuid.
func OSKeyFS() KeyFS {
	return KeyFS{Open: operatorKeyOpen, Euid: os.Geteuid}
}

// ReadOperatorKey returns the operator key at path, trimmed of surrounding whitespace, only when
// the file is a regular file with mode 0600 owned by Euid; otherwise it returns an error that
// names the path and never the key.
func (k KeyFS) ReadOperatorKey(path string) (string, error) {
	f, err := k.Open(path)
	switch {
	case errors.Is(err, errOperatorKeySymlink):
		return "", fmt.Errorf("%s is a symlink, refused", path)
	case err != nil:
		return "", fmt.Errorf("%s: %w", path, err)
	case f == nil:
		return "", fmt.Errorf("%s: no file handle", path)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", path, err)
	case info == nil:
		return "", fmt.Errorf("%s: no file info", path)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file (mode %v)", path, info.Mode())
	case info.Mode() != 0o600:
		return "", fmt.Errorf("%s has mode %v, want -rw-------", path, info.Mode())
	}
	uid, ok := operatorKeyOwner(info)
	want := k.Euid()
	switch {
	case !ok:
		return "", fmt.Errorf("%s: the platform reports no owner", path)
	case uid != want:
		return "", fmt.Errorf("%s is owned by uid %d, not the running user %d", path, uid, want)
	}
	// One byte past the limit is read, so a file over the limit is seen as over it.
	data, err := io.ReadAll(io.LimitReader(f, operatorKeyMaxBytes+1))
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if len(data) > operatorKeyMaxBytes {
		return "", fmt.Errorf("%s is over the %d-byte limit", path, operatorKeyMaxBytes)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("%s holds no key after trimming whitespace", path)
	}
	return key, nil
}
