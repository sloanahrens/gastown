package sweeprunner

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// maxRunTimings bounds what ReadRunTimings and ReadRunLog load: the timings
// file holds one line per package the run started.
const maxRunTimings = 16 << 20

// ReadRunTimings returns the bytes of the timings file the run wrote,
// <root>/<rig>/<run>/logs/timings.jsonl.
func ReadRunTimings(root, rig, run string) ([]byte, error) {
	data, err := ReadRunLog(root, rig, run, tiersweep.TimingsName)
	if err != nil {
		return nil, fmt.Errorf("sweeprunner: read run timings: %w", err)
	}
	return data, nil
}

// ReadRunLog returns the bytes of one file in the run's copied logs,
// <root>/<rig>/<run>/logs/<name>, at most maxRunTimings of them. rig, run and
// name must each be one path segment, and no level of the tree or the file
// may be a symlink.
func ReadRunLog(root, rig, run, name string) ([]byte, error) {
	for _, elem := range []struct{ name, value string }{{"rig", rig}, {"run", run}, {"name", name}} {
		if !nameSegment(elem.value) {
			return nil, fmt.Errorf("sweeprunner: read run log %q: %s %q is not one path segment", name, elem.name, elem.value)
		}
	}
	// The tree comes from the runner pod, so each level is Lstat'ed: a symlink
	// or another kind there is refused, never followed (gt-u00wo).
	dir := root
	for _, elem := range []string{rig, run, LogsDirName} {
		dir = filepath.Join(dir, elem)
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, fmt.Errorf("sweeprunner: read run log %s: %w", filepath.Join(dir, name), err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("sweeprunner: read run log %s: not a directory; refusing to read it", filepath.Join(dir, name))
		}
	}
	return readRunTimingsFile(filepath.Join(dir, name), func(p string) (io.ReadCloser, error) {
		return os.OpenFile(p, os.O_RDONLY|oNoFollow|oNonBlock, 0) //nolint:gosec // G304: the caller's output root plus rig, run, LogsDirName and a one-segment name
	})
}

// readRunTimingsFile loads one file under a run's logs directory at path, at
// most maxRunTimings of it; open is a parameter so a test can make the open
// or the read fail.
func readRunTimingsFile(path string, open func(string) (io.ReadCloser, error)) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("sweeprunner: read run log %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("sweeprunner: read run log %s: not a regular file; refusing to read it", path)
	}
	f, err := open(path)
	if err != nil {
		return nil, fmt.Errorf("sweeprunner: read run log %s: %w", path, err)
	}
	// A read-only handle: the bytes are read by then, so a close error changes nothing.
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxRunTimings+1))
	if err != nil {
		return nil, fmt.Errorf("sweeprunner: read run log %s: %w", path, err)
	}
	if len(data) > maxRunTimings {
		return nil, fmt.Errorf("sweeprunner: read run log %s: larger than %d bytes; refusing to read it", path, maxRunTimings)
	}
	return data, nil
}
