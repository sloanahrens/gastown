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

// TestNewLedgerRefusesEmptyRoot: an empty town root would put the ledger under the process directory.
func TestNewLedgerRefusesEmptyRoot(t *testing.T) {
	t.Parallel()
	if _, err := NewLedger(""); err == nil {
		t.Fatal("NewLedger(\"\") returned no error; want a refusal")
	}
}
