package metrics

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// publishCorpusTable publishes a table into dir as name without the ScrubbedColumn
// names, so the pod never holds them. A failure removes the file a previous run
// left, so a reader finds no table rather than last run's, and the error says why.
func publishCorpusTable(dir, name string, header []string, rows []Row) error {
	kept, clean := ScrubColumns(header, rows)
	var table bytes.Buffer
	err := WriteLandings(&table, kept, clean)
	if err == nil {
		err = PublishAtomic(dir, name, table.Bytes())
	}
	if err == nil {
		return nil
	}
	if rmErr := os.Remove(filepath.Join(dir, name)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return fmt.Errorf("%w; the old file could not be removed: %v", err, rmErr)
	}
	return err
}
