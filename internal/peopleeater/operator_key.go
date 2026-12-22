package peopleeater

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// operatorKeyMaxBytes is the largest operator key file ReadOperatorKey accepts: 512 bytes.
// A larger file is refused, and none of its contents are returned.
const operatorKeyMaxBytes = 512

// KeyFS is the filesystem ReadOperatorKey reads the key through. The seams let each refusal
// be driven by a fake; OSKeyFS is the production wiring.
type KeyFS struct {
	Lstat    func(path string) (fs.FileInfo, error)
	ReadFile func(path string) ([]byte, error)
	Euid     func() int
}

// OSKeyFS returns the KeyFS of the real host: os.Lstat, os.ReadFile and os.Geteuid.
func OSKeyFS() KeyFS {
	return KeyFS{Lstat: os.Lstat, ReadFile: os.ReadFile, Euid: os.Geteuid}
}

// ReadOperatorKey returns the operator key at path, trimmed of surrounding whitespace. It
// refuses a key an agent could read or replace: the path is stat'ed without following a
// symlink, and must be a regular file with mode exactly 0600 owned by the running user, with
// contents of at most 512 bytes that are not empty after trimming. Each refusal is an error
// that names the path and never the key.
func (k KeyFS) ReadOperatorKey(path string) (string, error) {
	info, err := k.Lstat(path)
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
	data, err := k.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if len(data) > operatorKeyMaxBytes {
		return "", fmt.Errorf("%s is %d bytes, over the %d-byte limit", path, len(data), operatorKeyMaxBytes)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("%s holds no key after trimming whitespace", path)
	}
	return key, nil
}
