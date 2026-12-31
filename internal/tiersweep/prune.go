package tiersweep

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// PruneMaxAge is how long a finished sweep's default log directory is kept: a
// RED run's is the only copy of its per-package logs, so a sweep deletes one
// only long after its failing names were read.
const PruneMaxAge = 48 * time.Hour

// PruneEntry is one log directory a prune would delete: its path, its age at
// the clock the prune was given, and its own size in bytes, not its contents'.
type PruneEntry struct {
	Path string
	Age  time.Duration
	Size int64
}

// PruneCandidates lists the entries under dir a sweep may delete: real
// directories, named for the default log directory pattern, older than maxAge,
// sorted by path. A symlink is never one, even when it points at a directory:
// the Lstat answer carries the link, not the target. An entry that vanished
// between the listing and its Lstat is skipped, since a concurrent sweep may
// have pruned it first (gt-xk9my).
//
// The name test decides every candidate: only the pattern followed by at least
// one character, with no path separator, so a listing can never point the prune
// outside dir. On a shared TMPDIR another user's matching directory is a
// candidate too, but the sticky bit makes its RemoveAll fail, which Prune
// reports like any other stuck directory.
func PruneCandidates(host Host, dir string, now time.Time, maxAge time.Duration) ([]PruneEntry, error) {
	return pruneCandidates(host, dir, now, maxAge, "")
}

// pruneCandidates is PruneCandidates with one path held back: the sweep's own
// log directory, which Run passes as skip. Run keeps it out by name rather than
// by age, so the rule holds however old its mtime is (gt-xk9my). An empty skip
// holds nothing back.
func pruneCandidates(host Host, dir string, now time.Time, maxAge time.Duration, skip string) ([]PruneEntry, error) {
	entries, err := host.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	skip = filepath.Clean(skip)
	var out []PruneEntry
	for _, entry := range entries {
		name := entry.Name()
		if !isLogDirName(name) {
			continue
		}
		path := filepath.Join(dir, name)
		if skip == filepath.Clean(path) {
			continue
		}
		info, err := host.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		age := now.Sub(info.ModTime())
		if age <= maxAge {
			continue
		}
		out = append(out, PruneEntry{Path: path, Age: age, Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Prune deletes the directories PruneCandidates lists and returns the paths it
// removed, in the same sorted order. Every candidate is tried even when one
// cannot be deleted: the error counts the failures and wraps the first, beside
// the removals that succeeded, so one stuck directory does not keep the rest.
func Prune(host Host, dir string, now time.Time, maxAge time.Duration) (removed []string, err error) {
	return pruneExcept(host, dir, now, maxAge, "")
}

// pruneExcept is Prune with one path held back, as pruneCandidates holds it
// back: the sweep's own log directory is never removed by a prune.
func pruneExcept(host Host, dir string, now time.Time, maxAge time.Duration, skip string) (removed []string, err error) {
	candidates, err := pruneCandidates(host, dir, now, maxAge, skip)
	if err != nil {
		return nil, err
	}
	var firstErr error
	for _, c := range candidates {
		if err := removeTree(host, c.Path); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed = append(removed, c.Path)
	}
	if firstErr != nil {
		return removed, fmt.Errorf("%d of %d could not be removed, first: %w", len(candidates)-len(removed), len(candidates), firstErr)
	}
	return removed, nil
}

// removeTree deletes path and everything under it. A failed removal is retried
// once after MakeWritable, since a Go module cache's 0555 directories cannot be
// unlinked from. A nil MakeWritable returns the first error.
func removeTree(host Host, path string) error {
	err := host.RemoveAll(path)
	if err == nil || host.MakeWritable == nil {
		return err
	}
	writeErr := host.MakeWritable(path)
	if rmErr := host.RemoveAll(path); rmErr != nil {
		return errors.Join(rmErr, writeErr)
	}
	return nil
}

// makeWritable adds the owner's write bit, through chmod, to each directory
// under root that lacks it. WalkDir follows no symlink, and files are never
// changed, so a link into another tree leaves that tree alone.
func makeWritable(root string, chmod func(string, fs.FileMode) error) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil || info.Mode().Perm()&0o200 != 0 {
			return err
		}
		return chmod(path, info.Mode()&(fs.ModePerm|fs.ModeSetgid|fs.ModeSticky)|0o200)
	})
}

// chmodDirUnder sets mode on path only while it is still a directory inside
// root: the walk and the chmod are separate calls, so a path swapped for a link
// out of the tree must not chmod its target. os.Root refuses a link that leaves
// the root, and the mode goes on the opened handle, not the name.
func chmodDirUnder(root, path string, mode fs.FileMode) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }() // read-only handle: a close error cannot undo the chmod
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.IsDir() {
		return errors.Join(errors.New(path+" is no longer a directory"), err)
	}
	return f.Chmod(mode)
}

// isLogDirName reports whether name is a default log directory's: the pattern
// followed by at least one character, and no path separator, so a listing can
// never point the prune outside dir.
func isLogDirName(name string) bool {
	rest, ok := strings.CutPrefix(name, logDirPattern)
	if !ok || rest == "" {
		return false
	}
	return !strings.ContainsAny(rest, `/\`)
}
