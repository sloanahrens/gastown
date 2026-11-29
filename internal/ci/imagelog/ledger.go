package imagelog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/constants"
)

// maxLedgerBytes is the size the live file may reach before Append rotates it to .1.
const maxLedgerBytes = 4 << 20

// Ledger appends one Record per images run to the town's run file,
// .runtime/imagebuilds/runs.jsonl. One process writes the ledger; a rotation replaces .1 on purpose, and maxBytes <= 0 turns rotation off.
type Ledger struct {
	path     string
	maxBytes int64
	// stat, write and closeFile are seams so a test can fail the stat, write or close, which a full disk would not arrange hermetically.
	stat      func(path string) (os.FileInfo, error)
	write     func(f *os.File, b []byte) (int, error)
	closeFile func(f *os.File) error
}

// NewLedger returns the run ledger of the town at townRoot.
func NewLedger(townRoot string) (*Ledger, error) {
	if townRoot == "" {
		return nil, errors.New("imagelog: town root is empty")
	}
	return &Ledger{
		path:      filepath.Join(constants.TownRuntimePath(townRoot), "imagebuilds", "runs.jsonl"),
		maxBytes:  maxLedgerBytes,
		stat:      os.Stat,
		write:     (*os.File).Write,
		closeFile: (*os.File).Close,
	}, nil
}

// Append writes r as one line to the ledger, making its directory when it is missing.
// A line that would push the live file past maxBytes first moves the file to .1.
func (l *Ledger) Append(r Record) error {
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("imagelog: create %s: %w", dir, err)
	}
	line := r.Line()
	if err := l.rotate(line); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("imagelog: open %s: %w", l.path, err)
	}
	// os.File reports a short write as an error, so the byte count needs no check.
	if _, err := l.write(f, line); err != nil {
		f.Close()
		return fmt.Errorf("imagelog: write %s: %w", l.path, err)
	}
	if err := l.closeFile(f); err != nil {
		return fmt.Errorf("imagelog: close %s: %w", l.path, err)
	}
	return nil
}

// Seen reports whether a record of runID is in the live file or the rotated .1
// file, and how many lines of the two it could not decode. A torn or misshapen
// line is counted and matches nothing. A file that cannot be read is an error;
// a file that does not exist holds nothing. The live file is read first, so a
// rotation between the two reads leaves the record in .1 for the second read.
func (l *Ledger) Seen(runID int64) (bool, int, error) {
	seen, torn := false, 0
	for _, path := range []string{l.path, l.path + ".1"} {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, 0, fmt.Errorf("imagelog: read %s: %w", path, err)
		}
		fileSeen, fileTorn := scanRuns(data, runID)
		seen = seen || fileSeen
		torn += fileTorn
	}
	return seen, torn, nil
}

// scanRuns reports whether a line of data records runID, and counts the
// non-empty lines that do not decode to a record with a run_id.
func scanRuns(data []byte, runID int64) (bool, int) {
	seen, torn := false, 0
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var r struct {
			RunID *int64 `json:"run_id"`
		}
		if err := json.Unmarshal(line, &r); err != nil || r.RunID == nil {
			torn++
			continue
		}
		seen = seen || *r.RunID == runID
	}
	return seen, torn
}

func (l *Ledger) rotate(line []byte) error {
	info, err := l.stat(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("imagelog: stat %s: %w", l.path, err)
	}
	if l.maxBytes > 0 && info.Size() > 0 && info.Size()+int64(len(line)) > l.maxBytes {
		if err := os.Rename(l.path, l.path+".1"); err != nil {
			return fmt.Errorf("imagelog: rotate %s: %w", l.path, err)
		}
	}
	return nil
}
