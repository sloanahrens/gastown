// Package deployerreissue holds the monthly certificate reissue's steps. This
// file is the break-glass credential: the control cluster's admin kubeconfig,
// on disk only from Fetch until Close.
package deployerreissue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const breakGlassFileName = "gt-control.kubeconfig"

var (
	errFetchFailed = errors.New("fetching the break-glass credential failed")
	errWriteFailed = errors.New("writing the break-glass credential failed")
	errCloseFailed = errors.New("closing the break-glass credential failed")
)

// Fetcher reads the admin kubeconfig from the control VM.
type Fetcher func(ctx context.Context) ([]byte, error)

// BreakGlass is the credential file of one reissue window.
type BreakGlass struct {
	path    string
	root    *os.Root
	remove  func(root *os.Root, name string) error
	removed bool
}

// credFile is the file the credential is written through.
type credFile interface {
	io.Writer
	io.Closer
}

// fetchEnv is what Fetch does to the disk and which uid owns dir. Tests swap
// its fields.
type fetchEnv struct {
	uid      int
	openRoot func(dir string) (*os.Root, error)
	create   func(root *os.Root, name string) (credFile, error)
	remove   func(root *os.Root, name string) error
}

// Fetch writes the admin kubeconfig from fetch into a new 0600 file named
// breakGlassFileName in dir, which must be a 0700 directory the running user owns.
// The directory is opened once and the file is created exclusively through that
// root before fetch is called, so an existing file is refused without a fetch
// and without overwriting it. Every failure after the create, and a panic,
// removes the file before returning. A kill leaves the file behind: a later run
// refuses it, naming its path, so the operator removes it by hand. Fetch does
// not remove it automatically because it may be another run's credential.
func Fetch(ctx context.Context, fetch Fetcher, dir string) (*BreakGlass, error) {
	return fetchWith(ctx, osEnv(), fetch, dir)
}

func osEnv() fetchEnv {
	return fetchEnv{
		uid:      os.Getuid(),
		openRoot: os.OpenRoot,
		create: func(root *os.Root, name string) (credFile, error) {
			return root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		},
		remove: func(root *os.Root, name string) error {
			return root.Remove(name)
		},
	}
}

// fetchWith opens dir once, creates the file through that root, and removes the
// file on every failure and on a panic.
func fetchWith(ctx context.Context, env fetchEnv, fetch Fetcher, dir string) (bg *BreakGlass, err error) {
	root, err := openDir(env, dir)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = root.Close()
		}
	}()
	path := filepath.Join(dir, breakGlassFileName)
	f, cerr := env.create(root, breakGlassFileName)
	if errors.Is(cerr, fs.ErrExist) {
		return nil, fmt.Errorf("the break-glass credential %s already exists: refusing to overwrite it", path)
	}
	if cerr != nil {
		return nil, fmt.Errorf("creating the break-glass credential %s: %w", path, cerr)
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		if !keep {
			if rerr := env.remove(root, breakGlassFileName); rerr != nil && err != nil {
				err = errors.Join(err, fmt.Errorf("removing the break-glass credential %s: %w", path, rerr))
			}
		}
	}()
	werr := writeCredential(ctx, f, fetch)
	closed = true
	if cerr := f.Close(); werr == nil && cerr != nil {
		werr = errCloseFailed
	}
	if werr != nil {
		return nil, werr
	}
	keep = true
	return &BreakGlass{path: path, root: root, remove: env.remove}, nil
}

// openDir opens dir once and checks that the opened root is a directory in
// exactly 0700 owned by env.uid. Every later step goes through the root, so the
// directory cannot be swapped between the check and the create. A symlink at
// dir is refused before the open; the opened root's own Stat(".") carries the
// mode and owner that are checked.
func openDir(env fetchEnv, dir string) (*os.Root, error) {
	link, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("the break-glass directory %s: %w", dir, err)
	}
	if link.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("the break-glass directory %s is a symlink", dir)
	}
	root, err := env.openRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening the break-glass directory %s: %w", dir, err)
	}
	info, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("reading the break-glass directory %s: %w", dir, err)
	}
	if info.Mode().Perm() != 0o700 {
		_ = root.Close()
		return nil, fmt.Errorf("the break-glass directory %s has mode %04o, not 0700", dir, info.Mode().Perm())
	}
	owner, known := ownerOf(info)
	if !known || owner != env.uid {
		_ = root.Close()
		return nil, fmt.Errorf("the break-glass directory %s is owned by uid %d, not %d", dir, owner, env.uid)
	}
	return root, nil
}

// ownerOf is the uid that owns fi; known is false when the platform reports no
// owner, which is never read as a matching uid.
func ownerOf(fi fs.FileInfo) (uid int, known bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}

// writeCredential writes the whole credential to w. Its errors are fixed
// messages: a fetcher error may hold credential text and is never wrapped.
func writeCredential(ctx context.Context, w io.Writer, fetch Fetcher) error {
	data, err := fetch(ctx)
	if err != nil {
		return errFetchFailed
	}
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return errWriteFailed
	}
	return nil
}

// Path is the credential file's path.
func (b *BreakGlass) Path() string { return b.path }

// Close removes the credential file and closes the directory handle. It is safe
// to call twice; a failed removal keeps the handle open for the next call.
func (b *BreakGlass) Close() error {
	if b.removed {
		return nil
	}
	if err := b.remove(b.root, breakGlassFileName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing the break-glass credential %s: %w", b.path, err)
	}
	b.removed = true
	return b.root.Close()
}
