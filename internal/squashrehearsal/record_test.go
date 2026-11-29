package squashrehearsal

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeRecord records each Write, counts Syncs, and fails either when set to.
type fakeRecord struct {
	lines             []string
	syncs             int
	writeErr, syncErr error
}

func (f *fakeRecord) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.lines = append(f.lines, string(p))
	return len(p), nil
}

func (f *fakeRecord) Sync() error { f.syncs++; return f.syncErr }

// TestSquashRehearseRecord holds AppendRecord to one synced JSON line per
// append and to returning its marshal, write and sync failures.
func TestSquashRehearseRecord(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 29, 16, 32, 19, 123456789, time.FixedZone("west", -3600))
	w := &fakeRecord{}
	if err := AppendRecord(w, at, "start", map[string]int{"rows": 3}); err != nil {
		t.Fatalf("first append: %v", err)
	}
	if err := AppendRecord(w, at.Add(time.Second), "end", nil); err != nil {
		t.Fatalf("second append: %v", err)
	}
	want := `{"at":"2026-11-29T17:32:19.123456789Z","kind":"start","data":{"rows":3}}` + "\n" +
		`{"at":"2026-11-29T17:32:20.123456789Z","kind":"end","data":null}` + "\n"
	if len(w.lines) != 2 || strings.Join(w.lines, "") != want || w.syncs != 2 {
		t.Fatalf("record = %q with %d syncs, want two lines %q and 2 syncs", strings.Join(w.lines, ""), w.syncs, want)
	}
	for _, tc := range []struct {
		data              any
		writeErr, syncErr error
		wantErr           string
		lines             int
	}{
		{func() {}, nil, nil, "marshal run record", 0},
		{nil, errors.New("disk full"), nil, "write run record", 0},
		{nil, nil, errors.New("storage gone"), "sync run record", 1},
	} {
		f := &fakeRecord{writeErr: tc.writeErr, syncErr: tc.syncErr}
		err := AppendRecord(f, at, "step", tc.data)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(f.lines) != tc.lines {
			t.Fatalf("AppendRecord(%v) = %v with %d lines, want error containing %q and %d lines", tc.data, err, len(f.lines), tc.wantErr, tc.lines)
		}
	}
}
