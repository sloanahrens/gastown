package bdgateway

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"time"
)

// heapProfileKeep is how many heap-*.pprof files a directory keeps.
const heapProfileKeep = 5

// WriteHeapProfile writes pprof's heap profile to dir as heap-<UTC stamp>.pprof
// and removes the oldest heap-*.pprof files so at most five remain; other files
// are left alone.
func WriteHeapProfile(dir string) error {
	return writeHeapProfile(dir, time.Now, os.ReadDir, os.Remove, writeHeapFile)
}

// writeHeapProfile is WriteHeapProfile with the clock, lister, remover and
// profile writer injected for tests.
func writeHeapProfile(dir string, now func() time.Time, list func(string) ([]os.DirEntry, error), remove func(string) error, write func(dir, name string) error) error {
	name := "heap-" + now().UTC().Format("20060102T150405Z") + ".pprof"
	if err := write(dir, name); err != nil {
		return fmt.Errorf("bdgateway: write heap profile %s: %w", name, err)
	}
	entries, err := list(dir)
	if err != nil {
		return fmt.Errorf("bdgateway: list heap profiles in %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && strings.HasPrefix(n, "heap-") && strings.HasSuffix(n, ".pprof") {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	for _, old := range names[:max(0, len(names)-heapProfileKeep)] {
		if err := remove(filepath.Join(dir, old)); err != nil {
			return fmt.Errorf("bdgateway: remove heap profile %s: %w", old, err)
		}
	}
	return nil
}

// writeHeapFile writes pprof's heap profile to a temporary file in dir and
// renames it to name, so a half file never carries a profile name.
func writeHeapFile(dir, name string) error {
	f, err := os.CreateTemp(dir, ".heap-*.tmp")
	if err == nil {
		tmp := f.Name()
		err = pprof.WriteHeapProfile(f)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp, filepath.Join(dir, name))
		}
		if err != nil {
			os.Remove(tmp)
		}
	}
	return err
}
