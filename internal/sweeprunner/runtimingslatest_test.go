package sweeprunner

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/tiersweep"
)

// TestSweepLatestTimingsPicksNewest: the newest non-empty run wins, a tie goes to the bytewise last id,
// and a newer empty file, a run with no file and a newer plain file under the rig are passed over.
func TestSweepLatestTimingsPicksNewest(t *testing.T) {
	t.Parallel()
	const rig = "gastown"
	root := t.TempDir()
	base := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	at := func(run, body string, d time.Duration) {
		path := writeRunTimings(t, root, rig, run, body)
		must(t, os.Chtimes(path, base.Add(d), base.Add(d)))
	}
	at("run-old", runTimingsBody, 0)
	at("run-a", runTimingsBody, time.Hour)
	at("run-b", runTimingsBody+runTimingsBody, time.Hour)
	at("run-empty", "", 2*time.Hour)
	must(t, os.MkdirAll(filepath.Join(root, rig, "run-nofile", LogsDirName), 0o755))
	stray := filepath.Join(root, rig, "stray")
	must(t, os.WriteFile(stray, []byte("x"), 0o644))
	must(t, os.Chtimes(stray, base.Add(3*time.Hour), base.Add(3*time.Hour)))
	run, data, err := LatestRunTimings(root, rig)
	if err != nil || run != "run-b" || string(data) != runTimingsBody+runTimingsBody {
		t.Fatalf("LatestRunTimings = %q, %q, %v; want run-b with its bytes", run, data, err)
	}
}

// TestSweepLatestTimingsRefusals: a bad rig is refused before the rig is listed; a missing rig, a run with
// nothing recorded, a wrong kind at any level, or an over-bound file is an error naming its path.
func TestSweepLatestTimingsRefusals(t *testing.T) {
	t.Parallel()
	const rig, run = "gastown", "run-1"
	logs := filepath.Join(rig, run, LogsDirName)
	file := filepath.Join(logs, tiersweep.TimingsName)
	rows := []struct {
		name, rig string
		build     func(t *testing.T, root string)
		want      string // the error must name this path, or the refusal of the name
		missing   bool
	}{
		{"rig holds a separator", "gastown/../gastown", nil, "not one path segment", false},
		{"missing rig directory", rig, nil, rig, true},
		{"no run recorded", rig, func(t *testing.T, root string) { must(t, os.MkdirAll(filepath.Join(root, logs), 0o755)) }, rig, false},
		{"symlink at the run directory", rig, func(t *testing.T, root string) { linkAt(t, root, rig, "run-link") }, filepath.Join(rig, "run-link"), false},
		{"symlink at logs", rig, func(t *testing.T, root string) { linkAt(t, root, rig, run, LogsDirName) }, logs, false},
		{"logs is a regular file", rig, func(t *testing.T, root string) {
			must(t, os.MkdirAll(filepath.Join(root, rig, run), 0o755))
			must(t, os.WriteFile(filepath.Join(root, logs), nil, 0o644))
		}, logs, false},
		{"symlink at the timings file beside a readable run", rig, func(t *testing.T, root string) {
			writeRunTimings(t, root, rig, "run-0", runTimingsBody)
			linkAt(t, root, rig, run, LogsDirName, tiersweep.TimingsName)
		}, file, false},
		{"picked run over the bound", rig, func(t *testing.T, root string) {
			must(t, os.Truncate(writeRunTimings(t, root, rig, run, ""), maxRunTimings+1))
		}, file, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if row.build != nil {
				row.build(t, root)
			}
			got, data, err := LatestRunTimings(root, row.rig)
			switch {
			case err == nil || got != "" || data != nil:
				t.Fatalf("LatestRunTimings(%q) = %q, %q, %v; want a refusal", row.rig, got, data, err)
			case !strings.Contains(err.Error(), row.want):
				t.Fatalf("error %q does not name %s", err, row.want)
			case errors.Is(err, fs.ErrNotExist) != row.missing:
				t.Fatalf("error %q: ErrNotExist = %v, want %v", err, errors.Is(err, fs.ErrNotExist), row.missing)
			}
		})
	}
}

// TestSweepLatestTimingsStatFails: a stat failing for any reason but a missing logs directory or file
// is an error naming that path, even beside a readable run.
func TestSweepLatestTimingsStatFails(t *testing.T) {
	t.Parallel()
	const rig, run = "gastown", "run-1"
	boom := errors.New("boom")
	logs := filepath.Join(rig, run, LogsDirName)
	for _, rel := range []string{logs, filepath.Join(logs, tiersweep.TimingsName)} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeRunTimings(t, root, rig, run, runTimingsBody)
			writeRunTimings(t, root, rig, "run-0", runTimingsBody)
			at := filepath.Join(root, rel)
			lstat := func(p string) (fs.FileInfo, error) {
				if p == at {
					return nil, boom
				}
				return os.Lstat(p)
			}
			got, _, err := latestRunTimings(root, rig, lstat)
			if !errors.Is(err, boom) || !strings.Contains(err.Error(), at) || got != "" {
				t.Fatalf("latestRunTimings with a failing stat of %s = %q, %v; want boom naming it", at, got, err)
			}
		})
	}
}
