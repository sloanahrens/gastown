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

	"github.com/steveyegge/gastown/internal/deployercred"
)

const credentialName = "gt-control.kubeconfig"

// Fetcher reads the admin kubeconfig from the control VM.
type Fetcher func(ctx context.Context) ([]byte, error)

// BreakGlass is the credential file of one reissue window.
type BreakGlass struct {
	path    string
	remove  func(name string) error
	removed bool
}

// credFile is the file the credential is written through.
type credFile interface {
	io.Writer
	io.Closer
}

// fetchEnv is what Fetch does to the disk. Tests swap its fields.
type fetchEnv struct {
	uid    int
	create func(name string) (credFile, error)
	remove func(name string) error
}

// Fetch writes the admin kubeconfig from fetch into a new 0600 file in dir,
// which must be a 0700 directory the user owns.
func Fetch(ctx context.Context, fetch Fetcher, dir string) (*BreakGlass, error) {
	return fetchWith(ctx, osEnv(), fetch, dir)
}

func osEnv() fetchEnv {
	create := func(name string) (credFile, error) {
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		return f, nil
	}
	return fetchEnv{uid: os.Getuid(), create: create, remove: os.Remove}
}

// fetchWith creates the file before the VM is read, so an existing file is
// refused without a fetch.
func fetchWith(ctx context.Context, env fetchEnv, fetch Fetcher, dir string) (*BreakGlass, error) {
	if err := checkDir(env.uid, dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, credentialName)
	f, err := env.create(path)
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("the break-glass credential %s already exists: refusing to overwrite it", path)
	}
	if err != nil {
		return nil, fmt.Errorf("creating the break-glass credential %s: %w", path, err)
	}
	err = writeCredential(ctx, f, fetch, path)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("closing the break-glass credential %s: %w", path, cerr)
	}
	if err != nil {
		if rerr := env.remove(path); rerr != nil {
			err = errors.Join(err, fmt.Errorf("removing the break-glass credential %s: %w", path, rerr))
		}
		return nil, err
	}
	return &BreakGlass{path: path, remove: env.remove}, nil
}

// writeCredential writes the whole credential to w. Its errors name the path, never the bytes.
func writeCredential(ctx context.Context, w io.Writer, fetch Fetcher, path string) error {
	data, err := fetch(ctx)
	if err != nil {
		return fmt.Errorf("fetching the break-glass credential: %w", err)
	}
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("writing the break-glass credential %s: %w", path, err)
	}
	return nil
}

// checkDir refuses dir unless it is a real directory in exactly 0700, owned by uid.
func checkDir(uid int, dir string) error {
	info, err := deployercred.Disk{}.Lstat(dir)
	switch {
	case err != nil:
		return fmt.Errorf("the break-glass directory %s: %w", dir, err)
	case info.Mode&fs.ModeSymlink != 0:
		return fmt.Errorf("the break-glass directory %s is a symlink", dir)
	case !info.Mode.IsDir():
		return fmt.Errorf("the break-glass directory %s is not a directory", dir)
	case info.Mode.Perm() != 0o700:
		return fmt.Errorf("the break-glass directory %s has mode %04o, not 0700", dir, info.Mode.Perm())
	case info.Owner != uid:
		return fmt.Errorf("the break-glass directory %s is owned by uid %d, not %d", dir, info.Owner, uid)
	}
	return nil
}

// Path is the credential file's path.
func (b *BreakGlass) Path() string { return b.path }

// Close removes the credential file. It is safe to call twice; a failed removal is retried by the next call.
func (b *BreakGlass) Close() error {
	if b.removed {
		return nil
	}
	if err := b.remove(b.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing the break-glass credential %s: %w", b.path, err)
	}
	b.removed = true
	return nil
}
