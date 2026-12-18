//go:build unix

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
const BreakGlassFileName = breakGlassFileName

// dirOpenFlags opens the directory; the open refuses a symlink at dir, so no
// separate check is needed.
const dirOpenFlags = os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW

var (
	errFetchFailed     = errors.New("fetching the break-glass credential failed")
	errWriteFailed     = errors.New("writing the break-glass credential failed")
	errCloseFailed     = errors.New("closing the break-glass credential failed")
	errEmptyCredential = errors.New("the fetched break-glass credential is empty")
	errPanicked        = errors.New("fetching the break-glass credential panicked")
	errDirChanged      = errors.New("the break-glass directory changed")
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

// fetchEnv is how Fetch reads dir's owner and touches the disk. Tests swap its
// fields.
type fetchEnv struct {
	uid      int
	owner    func(fs.FileInfo) (int, bool)
	statDir  func(fd *os.File) (fs.FileInfo, error)
	openRoot func(dir string) (*os.Root, error)
	create   func(root *os.Root, name string) (credFile, error)
	remove   func(root *os.Root, name string) error
}

// Fetch writes the admin kubeconfig from fetch into a new 0600 file named
// breakGlassFileName in dir, which must be a 0700 directory the running user owns.
// The directory is opened once and the file is created exclusively through that
// root before fetch is called, so an existing file is refused without a fetch
// and without overwriting it. Every failure after the create removes the file
// before returning; a panic does too, and re-panics with a fixed error, joined
// with the removal error if the removal fails, so no fetcher value leaks. A
// kill leaves the file behind: a later run refuses
// it, naming its path, so the operator removes it by hand. Fetch does not remove
// it automatically because it may be another run's credential.
func Fetch(ctx context.Context, fetch Fetcher, dir string) (*BreakGlass, error) {
	return fetchWith(ctx, osEnv(), fetch, dir)
}

func osEnv() fetchEnv {
	return fetchEnv{
		uid:      os.Getuid(),
		owner:    ownerOf,
		statDir:  (*os.File).Stat,
		openRoot: os.OpenRoot,
		create: func(root *os.Root, name string) (credFile, error) {
			return root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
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
	path := filepath.Join(dir, breakGlassFileName)
	f, cerr := env.create(root, breakGlassFileName)
	if errors.Is(cerr, fs.ErrExist) {
		_ = root.Close()
		return nil, fmt.Errorf("the break-glass credential %s already exists: refusing to overwrite it", path)
	}
	if cerr != nil {
		_ = root.Close()
		return nil, fmt.Errorf("creating the break-glass credential %s: %w", path, cerr)
	}
	keep, closed := false, false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		if keep {
			return
		}
		p := recover()
		rerr := env.remove(root, breakGlassFileName)
		_ = root.Close()
		if p != nil {
			if rerr != nil {
				panic(errors.Join(errPanicked, removeErr(path, rerr)))
			}
			panic(errPanicked)
		}
		if rerr != nil {
			err = errors.Join(err, removeErr(path, rerr))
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

// openDir opens dir with dirOpenFlags, which refuses a symlink at dir, and
// checks the opened descriptor is a 0700 directory owned by env.uid. Then it
// opens the root every later step goes through, and refuses it unless it is the
// same directory as the descriptor, so a directory swapped after the check is
// refused.
func openDir(env fetchEnv, dir string) (*os.Root, error) {
	fd, err := os.OpenFile(dir, dirOpenFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("opening the break-glass directory %s: %w", dir, err)
	}
	defer func() { _ = fd.Close() }()
	info, err := env.statDir(fd)
	if err != nil {
		return nil, fmt.Errorf("reading the break-glass directory %s: %w", dir, err)
	}
	if info.Mode().Perm() != 0o700 {
		return nil, fmt.Errorf("the break-glass directory %s has mode %04o, not 0700", dir, info.Mode().Perm())
	}
	owner, known := env.owner(info)
	if !known || owner != env.uid {
		return nil, fmt.Errorf("the break-glass directory %s is owned by uid %d, not %d", dir, owner, env.uid)
	}
	root, err := env.openRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening the break-glass root %s: %w", dir, err)
	}
	rinfo, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("reading the break-glass root %s: %w", dir, err)
	}
	if !os.SameFile(info, rinfo) {
		_ = root.Close()
		return nil, errDirChanged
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
// messages: a fetcher error may hold credential text and is never wrapped, and
// an empty credential is refused.
func writeCredential(ctx context.Context, w io.Writer, fetch Fetcher) error {
	data, err := fetch(ctx)
	if err != nil {
		return errFetchFailed
	}
	if len(data) == 0 {
		return errEmptyCredential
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

// removeErr names a failed removal of the credential at path. It carries the
// os error only, never the credential's bytes.
func removeErr(path string, err error) error {
	return fmt.Errorf("removing the break-glass credential %s: %w", path, err)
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
		return removeErr(b.path, err)
	}
	b.removed = true
	return b.root.Close()
}
