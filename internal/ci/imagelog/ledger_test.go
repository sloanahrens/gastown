package imagelog

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/constants"
)

func newTestLedger(t *testing.T) (*Ledger, string) {
	t.Helper()
	town := t.TempDir()
	l, err := NewLedger(town)
	if err != nil {
		t.Fatal(err)
	}
	return l, town
}

// TestLedgerAppend: two appends leave the two encoder lines in order, and a refused write is an error.
func TestLedgerAppend(t *testing.T) {
	t.Parallel()
	t.Run("one record per line, in order", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		first, second := Record{RunID: 1}, Record{RunID: 2}
		for _, r := range []Record{first, second} {
			if err := l.Append(r); err != nil {
				t.Fatalf("Append(%d): %v", r.RunID, err)
			}
		}
		data, err := os.ReadFile(l.path)
		if err != nil {
			t.Fatal(err)
		}
		if want := append(first.Line(), second.Line()...); !bytes.Equal(data, want) {
			t.Errorf("ledger = %q, want %q", data, want)
		}
	})
	t.Run("refused write is an error", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		l.write = func(*os.File, []byte) (int, error) { return 0, errors.New("write refused") }
		if err := l.Append(Record{RunID: 1}); err == nil {
			t.Fatal("Append returned no error after a refused write; want an error")
		}
	})
}

// TestLedgerAppendRefusals: each failure Append can meet comes back as an error.
func TestLedgerAppendRefusals(t *testing.T) {
	t.Parallel()
	t.Run("directory cannot be created", func(t *testing.T) {
		t.Parallel()
		l, town := newTestLedger(t)
		if err := os.WriteFile(constants.TownRuntimePath(town), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(Record{RunID: 1}); err == nil {
			t.Fatal("Append returned no error; want the directory failure")
		}
	})
	t.Run("ledger path is a directory", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		if err := os.MkdirAll(l.path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(Record{RunID: 1}); err == nil {
			t.Fatal("Append returned no error; want the open failure")
		}
	})
	t.Run("refused close is an error naming the ledger", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		l.closeFile = func(f *os.File) error {
			f.Close()
			return errors.New("close refused")
		}
		err := l.Append(Record{RunID: 1})
		if err == nil {
			t.Fatal("Append returned no error after a refused close; want an error")
		}
		if !strings.Contains(err.Error(), l.path) {
			t.Errorf("error = %q, want it to name %s", err, l.path)
		}
	})
}

// TestLedgerRotate: a line that would push the live file past the limit moves the
// file to .1 before the line starts a new one, and a refused rotation appends nothing.
func TestLedgerRotate(t *testing.T) {
	t.Parallel()
	t.Run("a file past the limit moves to .1 and the record starts a new one", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		old := Record{RunID: 1}
		if err := l.Append(old); err != nil {
			t.Fatalf("Append(old): %v", err)
		}
		l.maxBytes = int64(len(old.Line())) - 1 // the live file now sits past the limit
		r := Record{RunID: 2}
		if err := l.Append(r); err != nil {
			t.Fatalf("Append after the limit: %v", err)
		}
		rotated, err := os.ReadFile(l.path + ".1")
		if err != nil {
			t.Fatalf("rotation file: %v", err)
		}
		if !bytes.Equal(rotated, old.Line()) {
			t.Errorf("rotation = %q, want the old record %q", rotated, old.Line())
		}
		live, err := os.ReadFile(l.path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(live, r.Line()) {
			t.Errorf("live ledger = %q, want only the new record %q", live, r.Line())
		}
	})
	t.Run("a refused rotation is an error and appends nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		old := Record{RunID: 1}
		if err := l.Append(old); err != nil {
			t.Fatalf("Append(old): %v", err)
		}
		l.maxBytes = int64(len(old.Line())) - 1              // the live file now sits past the limit
		if err := os.Mkdir(l.path+".1", 0o755); err != nil { // a directory blocks the rename
			t.Fatal(err)
		}
		if err := l.Append(Record{RunID: 2}); err == nil {
			t.Fatal("Append returned no error after a refused rotation; want an error")
		}
		live, err := os.ReadFile(l.path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(live, old.Line()) {
			t.Errorf("live ledger = %q after a refused rotation, want it unchanged %q", live, old.Line())
		}
	})
	t.Run("a stat failure is an error and leaves the live file unchanged", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		if err := l.Append(Record{RunID: 1}); err != nil {
			t.Fatalf("Append(old): %v", err)
		}
		l.stat = func(string) (os.FileInfo, error) { return nil, errors.New("stat refused") }
		if err := l.Append(Record{RunID: 2}); err == nil {
			t.Fatal("Append returned no error after a refused stat; want an error")
		}
		if live, err := os.ReadFile(l.path); err != nil || !bytes.Equal(live, Record{RunID: 1}.Line()) {
			t.Errorf("live ledger = %q (%v) after a refused stat, want it unchanged", live, err)
		}
	})
}

// TestLedgerSeen: a run is seen in the live file or the rotated .1 file, an unknown run is not,
// a torn or misshapen line is counted and matches nothing without hiding its neighbours,
// a file that cannot be read is an error, and a missing ledger holds nothing.
func TestLedgerSeen(t *testing.T) {
	t.Parallel()
	t.Run("a record in the rotated file is seen and an unknown run id is not", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		old := Record{RunID: 1}
		if err := l.Append(old); err != nil {
			t.Fatalf("Append(old): %v", err)
		}
		l.maxBytes = int64(len(old.Line())) - 1 // the next append moves the old record to .1
		if err := l.Append(Record{RunID: 2}); err != nil {
			t.Fatalf("Append(new): %v", err)
		}
		for _, tc := range []struct {
			runID int64
			want  bool
		}{{1, true}, {2, true}, {3, false}} {
			seen, torn, err := l.Seen(tc.runID)
			if err != nil || seen != tc.want || torn != 0 {
				t.Errorf("Seen(%d) = %v, %d torn, %v; want %v, 0 torn, nil", tc.runID, seen, torn, err, tc.want)
			}
		}
	})
	t.Run("a missing ledger holds nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		seen, torn, err := l.Seen(1)
		if err != nil || seen || torn != 0 {
			t.Errorf("Seen on a missing ledger = %v, %d torn, %v; want false, 0 torn, nil", seen, torn, err)
		}
	})
	t.Run("a torn line is counted and skipped without hiding its neighbours", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		data := append(Record{RunID: 1}.Line(), `{"run_id":2,"commit":"4ea7`+"\n"...)
		data = append(data, Record{RunID: 3}.Line()...)
		if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			runID int64
			want  bool
		}{{1, true}, {2, false}, {3, true}} {
			seen, torn, err := l.Seen(tc.runID)
			if err != nil || seen != tc.want || torn != 1 {
				t.Errorf("Seen(%d) = %v, %d torn, %v; want %v, 1 torn, nil", tc.runID, seen, torn, err, tc.want)
			}
		}
	})
	t.Run("a line with no run id matches nothing, not even run 0", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		data := []byte("{}\nnull\n{\"run_id\":\"4\"}\n")
		if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, runID := range []int64{0, 4} {
			seen, torn, err := l.Seen(runID)
			if err != nil || seen || torn != 3 {
				t.Errorf("Seen(%d) = %v, %d torn, %v; want false, 3 torn, nil", runID, seen, torn, err)
			}
		}
	})
	t.Run("an unreadable file is an error that names it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, suffix string }{{"live file", ""}, {"rotated file", ".1"}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				l, _ := newTestLedger(t)
				path := l.path + tc.suffix
				if err := os.MkdirAll(path, 0o755); err != nil { // a directory cannot be read as a file
					t.Fatal(err)
				}
				seen, torn, err := l.Seen(1)
				if err == nil || !strings.Contains(err.Error(), path) || seen || torn != 0 {
					t.Errorf("Seen = %v, %d torn, %v; want false, 0 torn, and an error naming %s", seen, torn, err, path)
				}
			})
		}
	})
}

// TestNewLedgerRefusesEmptyRoot: an empty town root would put the ledger under the process directory.
func TestNewLedgerRefusesEmptyRoot(t *testing.T) {
	t.Parallel()
	if _, err := NewLedger(""); err == nil {
		t.Fatal("NewLedger(\"\") returned no error; want a refusal")
	}
}
