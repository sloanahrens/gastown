package imagelog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/constants"
)

// Ledger appends one Record per images run to the town's run file,
// .runtime/imagebuilds/runs.jsonl.
type Ledger struct {
	path string
	// write and closeFile are seams so a test can fail the write or the close, which a full disk would not arrange hermetically.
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
		write:     (*os.File).Write,
		closeFile: (*os.File).Close,
	}, nil
}

// Append writes r as one line to the ledger, making its directory when it is missing.
func (l *Ledger) Append(r Record) error {
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("imagelog: create %s: %w", dir, err)
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("imagelog: open %s: %w", l.path, err)
	}
	line := r.Line()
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
