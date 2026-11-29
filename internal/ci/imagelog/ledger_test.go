package imagelog

import (
	"bytes"
	"errors"
	"os"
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

// TestNewLedgerRefusesEmptyRoot: an empty town root would put the ledger under the process directory.
func TestNewLedgerRefusesEmptyRoot(t *testing.T) {
	t.Parallel()
	if _, err := NewLedger(""); err == nil {
		t.Fatal("NewLedger(\"\") returned no error; want a refusal")
	}
}
