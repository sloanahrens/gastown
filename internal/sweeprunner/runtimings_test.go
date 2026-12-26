package sweeprunner

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// runTimingsBody is a timings line as cmd/sweep-run writes it.
const runTimingsBody = `{"tier":"unit","package":"a","wall_ms":12}` + "\n"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeRunTimings(t *testing.T, root, rig, run, body string) string {
	t.Helper()
	path := filepath.Join(root, rig, run, LogsDirName, tiersweep.TimingsName)
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(body), 0o644))
	return path
}

// linkAt makes root/parts's parents and puts a symlink at root/parts.
func linkAt(t *testing.T, root string, parts ...string) {
	t.Helper()
	at := filepath.Join(append([]string{root}, parts...)...)
	must(t, os.MkdirAll(filepath.Dir(at), 0o755))
	must(t, os.Symlink(filepath.Join(root, "elsewhere"), at))
}

// TestSweepRunTimingsReadsFile: a named run returns its timings bytes, an empty file included.
func TestSweepRunTimingsReadsFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, body := range []string{runTimingsBody, ""} {
		writeRunTimings(t, root, "gastown", "run-1", body)
		if got, err := ReadRunTimings(root, "gastown", "run-1"); err != nil || string(got) != body {
			t.Fatalf("ReadRunTimings = %q, %v; want %q", got, err, body)
		}
	}
}

// TestSweepRunTimingsRefusals: a bad rig or run is refused before a path is
// built, and a missing or symlinked level of the copied-out tree is an error naming that path.
func TestSweepRunTimingsRefusals(t *testing.T) {
	t.Parallel()
	const rig, run = "gastown", "run-1"
	logs := filepath.Join(rig, run, LogsDirName)
	rows := []struct {
		name     string
		rig, run string
		build    func(t *testing.T, root string)
		want     string // what the error must say: the path, or the refusal of the name
		missing  bool
	}{
		{"empty rig", "", run, nil, "not one path segment", false},
		{"rig is ..", "..", run, nil, "not one path segment", false},
		{"rig holds a separator", rig + "/../" + rig, run, nil, "not one path segment", false},
		{"run holds a separator", rig, run + "/../" + run, nil, "not one path segment", false},
		{"a symlink at the file", rig, run, func(t *testing.T, root string) { linkAt(t, root, rig, run, LogsDirName, tiersweep.TimingsName) }, filepath.Join(logs, tiersweep.TimingsName), false},
		{"a symlink at logs", rig, run, func(t *testing.T, root string) { linkAt(t, root, rig, run, LogsDirName) }, logs, false},
		{"a symlink at the run directory", rig, run, func(t *testing.T, root string) { linkAt(t, root, rig, run) }, filepath.Join(rig, run), false},
		{"no timings file", rig, run, func(t *testing.T, root string) { must(t, os.MkdirAll(filepath.Join(root, logs), 0o755)) }, filepath.Join(logs, tiersweep.TimingsName), true},
		{"no logs directory", rig, run, func(t *testing.T, root string) { must(t, os.MkdirAll(filepath.Join(root, rig, run), 0o755)) }, logs, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if row.build != nil {
				row.build(t, root)
			} else {
				// A valid tree, which a name resolved before the check would reach.
				writeRunTimings(t, root, rig, run, runTimingsBody)
			}
			got, err := ReadRunTimings(root, row.rig, row.run)
			switch {
			case err == nil || got != nil:
				t.Fatalf("ReadRunTimings(%q, %q) = %q, %v; want a refusal", row.rig, row.run, got, err)
			case !strings.Contains(err.Error(), row.want):
				t.Fatalf("error %q does not say %s", err, row.want)
			case errors.Is(err, fs.ErrNotExist) != row.missing:
				t.Fatalf("error %q: ErrNotExist = %v, want %v", err, errors.Is(err, fs.ErrNotExist), row.missing)
			}
		})
	}
}

// TestReadRunLog: ReadRunLog returns a named log file's bytes and refuses a
// name with a path separator, a symlink at the file and a missing file.
func TestReadRunLog(t *testing.T) {
	t.Parallel()
	const rig, run, name, body = "gastown", "run-1", "unit.log", "ok\n"
	write := func(t *testing.T, root string) {
		t.Helper()
		p := filepath.Join(root, rig, run, LogsDirName, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(body), 0o644))
	}
	root := t.TempDir()
	write(t, root)
	if got, err := ReadRunLog(root, rig, run, name); err != nil || string(got) != body {
		t.Fatalf("ReadRunLog = %q, %v; want %q", got, err, body)
	}
	for _, row := range []struct {
		name, file, want string
		symlink, missing bool
	}{
		{"path separator", "../unit.log", "not one path segment", false, false},
		{"symlink", name, "not a regular file", true, false},
		{"missing file", name, name, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if row.symlink {
				linkAt(t, root, rig, run, LogsDirName, name)
			} else if !row.missing {
				write(t, root)
			}
			got, err := ReadRunLog(root, rig, run, row.file)
			if err == nil || got != nil || !strings.Contains(err.Error(), row.want) || errors.Is(err, fs.ErrNotExist) != row.missing {
				t.Fatalf("ReadRunLog(%q) = %q, %v; want a refusal saying %q (ErrNotExist = %v)", row.file, got, err, row.want, row.missing)
			}
		})
	}
}

// TestSweepRunTimingsBadFile: a file over maxRunTimings is an error naming it, and so is a failed open or read.
func TestSweepRunTimingsBadFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := writeRunTimings(t, root, "gastown", "run-1", "")
	must(t, os.Truncate(path, maxRunTimings+1))
	if _, err := ReadRunTimings(root, "gastown", "run-1"); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("ReadRunTimings over the bound = %v; want an error naming %s", err, path)
	}
	boom := errors.New("boom")
	for i, open := range []func(string) (io.ReadCloser, error){
		func(string) (io.ReadCloser, error) { return nil, boom },
		func(string) (io.ReadCloser, error) { return io.NopCloser(iotest.ErrReader(boom)), nil },
	} {
		if _, err := readRunTimingsFile(path, open); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("readRunTimingsFile failing row %d = %v; want an error naming %s", i, err, path)
		}
	}
}
