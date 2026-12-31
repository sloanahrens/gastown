package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gtBinaryOnce guards the single build of the gt binary that the CLI-level
// tests in this package share.
//
// Why a sync.Once and not just a cached string: linking ./cmd/gt
// pulls in the whole dependency tree, dolt included, and Go does not cache
// the link step — measured 2026-09-19 at ~100-120s per invocation on a loaded
// host, warm build cache and identical inputs included. A bare `var` cache
// let concurrent t.Parallel callers each start their own `go build` against
// the same output path, so the package paid the link more than once; and
// because a failure left the cache empty, every caller after a failed build
// retried it from scratch. One build, one result — success or failure — per
// test process.
var (
	gtBinaryOnce sync.Once
	gtBinaryPath string
	gtBinaryErr  error
	gtBinaryDir  string // this process's private build dir; see removeBuiltGT
)

// removeBuiltGT deletes the directory buildGT linked into. TestMain calls it
// after m.Run, so each test process that exits normally leaves no binary
// behind; one killed first (timeout panic, SIGTERM, SIGKILL) is cleaned up by
// the next process's sweepStaleGTBinaries.
func removeBuiltGT() {
	if gtBinaryDir != "" {
		_ = os.RemoveAll(gtBinaryDir)
	}
}

// gtBinaryDirPrefix names a test process's build directory; the owning pid
// follows it, so a sweep can tell a live owner from a dead one.
const gtBinaryDirPrefix = "gt-test-bin-"

// legacyGTBinaryPrefix is the per-checkout-path binary name buildGTBinary used
// before 539a156. Checkouts of older revisions still create and exec it, so
// only a file untouched for legacyGTBinaryMaxAge (far past any test binary's
// timeout) is taken to be abandoned.
const (
	legacyGTBinaryPrefix = "gt-integration-test-"
	legacyGTBinaryMaxAge = time.Hour
)

// sweepStaleGTBinaries removes gt build directories whose owning test process
// is gone, and abandoned legacy per-path binaries (~180MB each). Both
// TestMains call it on entry. Errors are ignored: this is housekeeping, and a
// directory that cannot be removed now is retried by the next run.
func sweepStaleGTBinaries() {
	tmp := os.TempDir()
	dirs, _ := filepath.Glob(filepath.Join(tmp, gtBinaryDirPrefix+"*"))
	for _, dir := range dirs {
		rest := strings.TrimPrefix(filepath.Base(dir), gtBinaryDirPrefix)
		pidStr, _, ok := strings.Cut(rest, "-")
		pid, err := strconv.Atoi(pidStr)
		if !ok || err != nil || pid <= 0 {
			// Pre-pid name (gt-test-bin-<random>): no owner to check, and no
			// current code creates one, so it is abandoned.
			_ = os.RemoveAll(dir)
			continue
		}
		// The directories are this user's, so their owner is never another user's.
		if pid != os.Getpid() && !isProcessRunning(pid) {
			_ = os.RemoveAll(dir)
		}
	}
	legacy, _ := filepath.Glob(filepath.Join(tmp, legacyGTBinaryPrefix+"*"))
	for _, path := range legacy {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > legacyGTBinaryMaxAge {
			_ = os.Remove(path)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
