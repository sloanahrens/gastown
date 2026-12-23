package metrics

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// corpusFailedName is the record of failed corpus tables the daemon reads; it is not in corpusPublishers.
const corpusFailedName = "corpus-failed.txt"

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
	return []corpusPublisher{{Name: "snapshots.csv", Publish: publishCorpusSnapshots}, {Name: "reviews.csv", Publish: publishCorpusReviews}, {Name: "usage.csv", Publish: publishCorpusUsage}, {Name: "attention-events.csv", Publish: publishCorpusAttention}, {Name: "spans.csv", Publish: publishCorpusSpans}, {Name: "gate-runs.csv", Publish: publishCorpusGateRuns}, {Name: "dispatch.csv", Publish: publishCorpusDispatch}, {Name: "daemon-events.csv", Publish: publishCorpusDaemonEvents}}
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

// publishCorpus publishes each table in order; a failed one is one report line and one line of corpusFailedName.
func publishCorpus(env Env, dir string, reportf func(string, ...any), list []corpusPublisher) {
	var failed bytes.Buffer
	for _, p := range list {
		if err := p.Publish(env, dir); err != nil {
			reportf("analyse: %s not published, the other outputs are: %v", p.Name, err)
			fmt.Fprintf(&failed, "%s\t%s\n", p.Name, strings.TrimSpace(firstLine(err.Error())))
		}
	}
	if err := writeCorpusFailed(dir, failed.Bytes()); err != nil {
		reportf("analyse: corpus-failed.txt not written, the other outputs are: %v", err)
	}
}

// writeCorpusFailed publishes data as corpusFailedName, or removes it when data is empty.
func writeCorpusFailed(dir string, data []byte) error {
	if len(data) > 0 {
		return PublishAtomic(dir, corpusFailedName, data)
	}
	if err := os.Remove(filepath.Join(dir, corpusFailedName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
