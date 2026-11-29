package imagelog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/constants"
)

// maxLedgerBytes is the size the live file may reach before Append rotates it to .1.
const maxLedgerBytes = 4 << 20

// Ledger appends one Record per images run to the town's run file,
// .runtime/imagebuilds/runs.jsonl.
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

// rotate moves a non-empty live file that line would push past maxBytes to .1.
// A missing file, an empty file, or one that still fits is left in place.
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
