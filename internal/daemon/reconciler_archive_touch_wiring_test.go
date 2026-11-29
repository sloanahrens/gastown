package daemon

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A clean run that wrote no commit must date the newest dolt-log file, or the reconciler repeats the same empty pass (gt-h8dkz2).

func touchWiringSetup(t *testing.T) (*Daemon, *gcFakes, string, []byte, time.Time) {
	t.Helper()
	d, _ := gcTestDaemon(t)
	f := withGCFakes(t, d)
	dir := t.TempDir()
	d.patrolConfig = archiveConfig(dir)
	path := archiveFile(dir, "gt")
	if err := appendArchiveTable(path, archiveCSVHeader, [][]string{{"old", "c", gcTestNow.Format(time.RFC3339), "m"}}); err != nil {
		t.Fatalf("seeding %s: %v", path, err)
	}
	at := gcTestNow.Add(-72 * time.Hour)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("dating %s: %v", path, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return d, f, path, before, at
}
func touchWiringTime(t *testing.T, path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s after the run: %v", path, err)
	}
	return info.ModTime()
}
func TestReconcilerArchiveTouchWiringClean(t *testing.T) {
	t.Parallel()
	d, f, path, before, _ := touchWiringSetup(t)
	withArchiveFakes(d, f, nil, nil)
	d.maintenanceArchive([]string{"gt"})
	if got, err := os.ReadFile(path); err != nil {
		t.Fatalf("reading %s after the run: %v", path, err)
	} else if !bytes.Equal(got, before) {
		t.Errorf("archive bytes changed, want the seeded bytes untouched")
	}
	if got := touchWiringTime(t, path); !got.Equal(gcTestNow) {
		t.Errorf("newest dolt-log file time = %v, want the run time %v", got, gcTestNow)
	}
}
func TestReconcilerArchiveTouchWiringSkipped(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*Daemon, *gcFakes){
		"a failed export": func(d *Daemon, f *gcFakes) {
			withArchiveFakes(d, f, nil, map[string]error{"gt": errors.New("the server went away")})
		},
		"a database left behind": func(d *Daemon, f *gcFakes) {
			one := 1
			d.patrolConfig.Patrols.ScheduledMaintenance.ArchiveEventsLimit = &one
			d.maint.archiveMaxBatches = 1
			withArchiveFakes(d, f, nil, nil)
			withEventsFake(d, []string{"id", "created_at"}, map[string][][]string{"gt": {{"1", gcTestNow.Format("2006-01-02 15:04:05")}}}, nil)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, f, path, _, at := touchWiringSetup(t)
			setup(d, f)
			if unarchived, _ := d.maintenanceArchive([]string{"gt"}); !unarchived["gt"] {
				t.Fatalf("unarchived = %v, want gt marked", unarchived)
			}
			if got := touchWiringTime(t, path); !got.Equal(at) {
				t.Errorf("archive file time = %v, want the seeded %v", got, at)
			}
		})
	}
}
func TestReconcilerArchiveTouchWiringNoFile(t *testing.T) {
	t.Parallel()
	d, logs := gcTestDaemon(t)
	f := withGCFakes(t, d)
	d.patrolConfig = archiveConfig(t.TempDir())
	withArchiveFakes(d, f, nil, nil)
	if unarchived, outcomes := d.maintenanceArchive([]string{"gt"}); len(unarchived) != 0 || outcomes["gt"].commits.archived != 0 {
		t.Errorf("clean run returned unarchived %v, archived %d; want none and 0", unarchived, outcomes["gt"].commits.archived)
	}
	if !strings.Contains(logs.String(), "holds no dolt-log file to date a run by") {
		t.Errorf("log does not carry the touch error:\n%s", logs.String())
	}
}
