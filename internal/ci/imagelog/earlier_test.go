package imagelog

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeEarlierFile writes data to path, making its directory first.
func writeEarlierFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestEarlierRecords: the records of both ledger files come back, live file first; a missing file holds nothing;
// a torn line, a line naming no run and an unreadable file are each an error naming the file.
func TestEarlierRecords(t *testing.T) {
	t.Parallel()
	t.Run("records of both files come back, live file first", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		writeEarlierFile(t, l.path+".1", Record{RunID: 1}.Line())
		writeEarlierFile(t, l.path, Record{RunID: 2}.Line())
		recs, err := earlierRecords(l)
		if err != nil {
			t.Fatalf("earlierRecords: %v", err)
		}
		var got []int64
		for _, r := range recs {
			got = append(got, r.RunID)
		}
		if want := []int64{2, 1}; !reflect.DeepEqual(got, want) {
			t.Errorf("run IDs = %v, want %v", got, want)
		}
	})
	t.Run("missing files hold nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		recs, err := earlierRecords(l)
		if err != nil {
			t.Fatalf("earlierRecords with no ledger: %v", err)
		}
		if len(recs) != 0 {
			t.Errorf("records = %v, want none", recs)
		}
	})
	t.Run("a torn line is an error naming the file and the line", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		writeEarlierFile(t, l.path, append(Record{RunID: 1}.Line(), []byte("{\"run_id\":\n")...))
		recs, err := earlierRecords(l)
		if err == nil {
			t.Fatal("earlierRecords returned no error for a torn line; want an error")
		}
		if recs != nil {
			t.Errorf("records = %v with an error, want none", recs)
		}
		if !strings.Contains(err.Error(), l.path) || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("error = %q, want it to name %s and line 2", err, l.path)
		}
	})
	t.Run("a line naming no run is an error naming the file and the line", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		writeEarlierFile(t, l.path+".1", []byte("{\"commit\":\"abc\"}\n"))
		recs, err := earlierRecords(l)
		if err == nil {
			t.Fatal("earlierRecords returned no error for a line with no run_id; want an error")
		}
		if recs != nil {
			t.Errorf("records = %v with an error, want none", recs)
		}
		if !strings.Contains(err.Error(), l.path+".1") || !strings.Contains(err.Error(), "line 1") {
			t.Errorf("error = %q, want it to name %s.1 and line 1", err, l.path)
		}
	})
	t.Run("an unreadable file is an error naming it", func(t *testing.T) {
		t.Parallel()
		l, _ := newTestLedger(t)
		if err := os.MkdirAll(l.path+".1", 0o755); err != nil { // a directory cannot be read as a file
			t.Fatal(err)
		}
		_, err := earlierRecords(l)
		if err == nil {
			t.Fatal("earlierRecords returned no error for an unreadable file; want an error")
		}
		if !strings.Contains(err.Error(), l.path+".1") {
			t.Errorf("error = %q, want it to name %s.1", err, l.path)
		}
	})
}
