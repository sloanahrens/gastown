// Package openshellhome builds a writable mirror of the openshell config folder,
// which a pod mounts read-only from a Secret.
package openshellhome

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// lastSandbox is rewritten by openshell on every run, so it gets no link and
// openshell creates its own copy in the mirror.
const lastSandbox = "last_sandbox"

// mirror injects the symlink call, which a real directory cannot make fail.
type mirror struct {
	symlink func(oldname, newname string) error
}

// Prepare makes dest a writable mirror of src: directories are created under
// dest with mode 0700, and files become symlinks to their src path, so a
// rotated Secret is followed. Prepare can run again, and concurrently: a link
// already pointing at src is kept, and any other entry where a link goes (a
// wrong link or a regular file) is replaced. A non-empty directory where a link
// goes is an error. A source directory that links back to one of its ancestors
// is an error.
func Prepare(src, dest string) error {
	// Links keep src as given, so a relative src would not resolve from dest.
	if !filepath.IsAbs(src) {
		return fmt.Errorf("openshellhome: source %s is not an absolute path", src)
	}
	return mirror{symlink: os.Symlink}.prepare(src, dest, nil)
}

// prepare stats each entry, following links, so a Secret's ..data indirection is
// seen as what it points at. The link it makes keeps the src path, not the resolved one.
func (m mirror) prepare(src, dest string, ancestors []os.FileInfo) error {
	self, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("openshellhome: stat %s: %w", src, err)
	}
	for _, a := range ancestors {
		if os.SameFile(a, self) {
			return fmt.Errorf("openshellhome: source %s links back to one of its ancestors", src)
		}
	}
	ancestors = append(ancestors, self)
	if err := ensureDir(dest); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("openshellhome: read %s: %w", src, err)
	}
	for _, e := range entries {
		name := e.Name()
		// Kubernetes keeps the data in ..<timestamp> and points ..data at it.
		if strings.HasPrefix(name, "..") {
			continue
		}
		// Skipped before the stat, so a dangling last_sandbox link does not fail the run.
		if name == lastSandbox {
			continue
		}
		from := filepath.Join(src, name)
		to := filepath.Join(dest, name)
		info, err := os.Stat(from)
		if err != nil {
			return fmt.Errorf("openshellhome: stat %s: %w", from, err)
		}
		if info.IsDir() {
			if err := m.prepare(from, to, ancestors); err != nil {
				return err
			}
			continue
		}
		if err := m.link(from, to); err != nil {
			return err
		}
	}
	return nil
}

// link makes to a symlink to from. A link already pointing at from is kept. Any
// other entry at to is replaced: the link is made under a temporary name and
// renamed over to, so no reader sees to missing.
func (m mirror) link(from, to string) error {
	// Readlink fails when to is missing or not a link; either way it is replaced below.
	if target, err := os.Readlink(to); err == nil && target == from {
		return nil
	}
	tmp := to + ".tmp-" + strconv.FormatUint(rand.Uint64(), 36)
	if err := m.symlink(from, tmp); err != nil {
		return fmt.Errorf("openshellhome: link %s to %s: %w", to, from, err)
	}
	if err := os.Rename(tmp, to); err != nil {
		return errors.Join(fmt.Errorf("openshellhome: replace %s: %w", to, err), os.Remove(tmp))
	}
	return nil
}

// ensureDir creates dir with mode 0700, or accepts an existing directory.
func ensureDir(dir string) error {
	err := os.Mkdir(dir, 0700)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("openshellhome: create %s: %w", dir, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("openshellhome: stat %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("openshellhome: %s is not a directory", dir)
	}
	return nil
}
