package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// metricsCorpusFailedName is the marker of failed corpus tables; corpusFailedName in internal/metrics/corpus_table.go names it.
const metricsCorpusFailedName = "corpus-failed.txt"

// corpusFailure is one table the analysis failed to publish, with the first line of its error.
type corpusFailure struct{ Table, Reason string }

// readCorpusFailed reads the marker in latestDir. A missing marker is no failures; any
// other read error is returned with its path, never read as a clean publish.
func readCorpusFailed(latestDir string) ([]corpusFailure, error) {
	path := filepath.Join(latestDir, metricsCorpusFailedName)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var failed []corpusFailure
	for _, line := range strings.Split(string(data), "\n") {
		table, reason, _ := strings.Cut(line, "\t")
		if strings.TrimSpace(line) == "" || table == "" {
			continue
		}
		failed = append(failed, corpusFailure{Table: table, Reason: reason})
	}
	return failed, nil
}
