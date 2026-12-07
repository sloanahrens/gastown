package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"testing"
	"testing/fstest"
	"time"

	"github.com/steveyegge/gastown/internal/config"
)

// firstSeenProbe is the record's injected read and write: it counts the calls a
// pass makes and keeps what it was asked to write.
type firstSeenProbe struct {
	reads, writes int
	data          []byte
	readErr       error
	writeErr      error
	written       map[string]time.Time
}

func (p *firstSeenProbe) read() ([]byte, error) { p.reads++; return p.data, p.readErr }

func (p *firstSeenProbe) write(seen map[string]time.Time) error {
	p.writes, p.written = p.writes+1, seen
	return p.writeErr
}

// TestObserveDatabaseDutiesFirstSeen: a database added after the last night
// leaves the backup duty ok and its gc duty not overdue; a missing record is
// written with zero times; a corrupt record is left alone and judged strictly;
// and a failed listing touches no record.
func TestObserveDatabaseDutiesFirstSeen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)
	const root, relRoot, night = "/b", "b", "2026-11-25"
	old := now.Add(-720 * time.Hour)
	// The only night holds hq, so it is complete exactly when newrig, first
	// seen after it, is not required.
	fsys := fstest.MapFS{
		relRoot:                       {Mode: fs.ModeDir | 0o755},
		relRoot + "/" + night:         {Mode: fs.ModeDir | 0o755, ModTime: now.Add(-10 * time.Hour)},
		relRoot + "/" + night + "/hq": {Mode: fs.ModeDir | 0o755},
	}
	record := func(seen map[string]time.Time) []byte {
		data, err := json.Marshal(seen)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	readGC := func() ([]byte, error) {
		return []byte(`{"last_gc":{"hq":"` + now.Add(-3*time.Hour).Format(time.RFC3339) + `"}}`), nil
	}
	both := func(context.Context) ([]string, error) { return []string{"hq", "newrig"}, nil }
	listErr := errors.New("listing the databases failed")
	readErr := errors.New("reading the first-seen record failed")
	writeErr := errors.New("writing the first-seen record failed")
	notExist := &fs.PathError{Op: "open", Path: maintenanceFirstSeenFileName, Err: fs.ErrNotExist}
	zeroes := map[string]time.Time{"hq": {}, "newrig": {}}
	const (
		fresh  = "backup=ok gc:hq=ok gc:newrig=ok"
		strict = "backup=overdue! gc:hq=ok gc:newrig=overdue!"
	)
	tests := []struct {
		name       string
		probe      *firstSeenProbe
		list       func(context.Context) ([]string, error)
		want       string
		written    map[string]time.Time // nil: the write never ran
		wantReads  int
		wantWrites int
		wantLog    bool
	}{
		{"new rig", &firstSeenProbe{data: record(map[string]time.Time{"hq": old})}, both, fresh,
			map[string]time.Time{"hq": old, "newrig": now}, 1, 1, false},
		{"first run", &firstSeenProbe{readErr: notExist}, both, strict, zeroes, 1, 1, false},
		{"corrupt", &firstSeenProbe{data: []byte(`{"hq":`)}, both, strict, nil, 1, 0, true},
		{"not an object", &firstSeenProbe{data: []byte(`null`)}, both, strict, nil, 1, 0, true},
		{"unreadable", &firstSeenProbe{readErr: readErr}, both, strict, nil, 1, 0, true},
		{"listing failed", &firstSeenProbe{data: record(map[string]time.Time{"hq": old})},
			func(context.Context) ([]string, error) { return nil, listErr },
			"backup=unknown! gc=unknown!", nil, 0, 0, false},
		{"write failed", &firstSeenProbe{readErr: notExist, writeErr: writeErr}, both, strict, zeroes, 1, 1, true},
		{"unchanged record", &firstSeenProbe{data: record(map[string]time.Time{"hq": old, "newrig": now})},
			both, fresh, nil, 1, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs []string
			got := observeDatabaseDuties(t.Context(), now, &config.ReconcilerConfig{}, dutyInputs{
				databases: tt.list, backupRoot: root, readGCState: readGC, fsys: fsys,
				readFirstSeen: tt.probe.read, writeFirstSeen: tt.probe.write,
				logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			})
			if sig := liveSignature(got); sig != tt.want {
				t.Errorf("observeDatabaseDuties = %q, want %q", sig, tt.want)
			}
			if tt.probe.reads != tt.wantReads || tt.probe.writes != tt.wantWrites {
				t.Errorf("record read %d, written %d times; want %d, %d",
					tt.probe.reads, tt.probe.writes, tt.wantReads, tt.wantWrites)
			}
			if tt.written != nil && !maps.EqualFunc(tt.probe.written, tt.written, time.Time.Equal) {
				t.Errorf("wrote the record %v, want %v", tt.probe.written, tt.written)
			}
			if (len(logs) > 0) != tt.wantLog {
				t.Errorf("logged %q, want a line: %v", logs, tt.wantLog)
			}
		})
	}
}
