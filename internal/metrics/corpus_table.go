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

// publishCorpusBuilt publishes build's table as name; a failed build removes the stale file.
func publishCorpusBuilt(dir, name string, build func() ([]string, []Row, error)) error {
	header, rows, err := build()
	if err != nil {
		if rmErr := os.Remove(filepath.Join(dir, name)); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return fmt.Errorf("%w; the old file could not be removed: %v", err, rmErr)
		}
		return err
	}
	return publishCorpusTable(dir, name, header, rows)
}

// corpusPublisher is one corpus table: Name labels its report line.
type corpusPublisher struct {
	Name    string
	Publish func(env Env, dir string) error
}

// corpusPublishers lists the corpus tables RunAnalysis publishes, in order.
func corpusPublishers() []corpusPublisher {
	return []corpusPublisher{{Name: "snapshots.csv", Publish: publishCorpusSnapshots}, {Name: "reviews.csv", Publish: publishCorpusReviews}, {Name: "usage.csv", Publish: publishCorpusUsage}, {Name: "attention-events.csv", Publish: publishCorpusAttention}, {Name: "spans.csv", Publish: publishCorpusSpans}, {Name: "gate-runs.csv", Publish: publishCorpusGateRuns}}
}

// CorpusTableNames returns the names of the corpus tables RunAnalysis publishes, in order.
// The slice is new on every call, so a caller may change it.
func CorpusTableNames() []string {
	list := corpusPublishers()
	names := make([]string, 0, len(list))
	for _, p := range list {
		names = append(names, p.Name)
	}
	return names
}

// publishCorpus publishes each table in order; a failed one is one report line.
func publishCorpus(env Env, dir string, reportf func(string, ...any), list []corpusPublisher) {
	for _, p := range list {
		if err := p.Publish(env, dir); err != nil {
			reportf("analyse: %s not published, the other outputs are: %v", p.Name, err)
		}
	}
}
