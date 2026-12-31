package landworker

import (
	"context"

	"github.com/steveyegge/gastown/internal/land"
)

// batcher lands several waiting works in one pass.
type batcher interface {
	LandBatch(ctx context.Context, works []land.Work) ([]land.BatchOutcome, error)
}

// batchSize is how many works one pass may land together: BatchMax's answer
// when it is at least 2 and Lander can batch, else 1; draining lands one.
func (w *Worker) batchSize() int {
	if w.draining() || w.BatchMax == nil {
		return 1
	}
	n := w.BatchMax()
	if n < 2 {
		return 1
	}
	if _, ok := w.Lander.(batcher); !ok {
		return 1
	}
	return n
}

// chunkWorks cuts works into consecutive chunks of at most size, keeping order; a size under 2 gives one each.
func chunkWorks(works []land.Work, size int) [][]land.Work {
	if size < 2 {
		size = 1
	}
	chunks := make([][]land.Work, 0, (len(works)+size-1)/size)
	for start := 0; start < len(works); start += size {
		chunks = append(chunks, works[start:min(start+size, len(works))])
	}
	return chunks
}
