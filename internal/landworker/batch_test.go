package landworker

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/land"
)

// batchLander is a Lander that also implements batcher.
type batchLander struct {
	*fakeLander
}

func (l *batchLander) LandBatch(context.Context, []land.Work) ([]land.BatchOutcome, error) {
	return nil, nil
}

func TestChunkWorks(t *testing.T) {
	t.Parallel()
	works := make([]land.Work, 5)
	for i := range works {
		works[i] = land.Work{BeadID: fmt.Sprintf("gt-%d", i)}
	}
	t.Run("five at size 3 give three and two in order", func(t *testing.T) {
		t.Parallel()
		got := chunkWorks(works, 3)
		if len(got) != 2 {
			t.Fatalf("len(chunks) = %d, want 2", len(got))
		}
		if len(got[0]) != 3 || len(got[1]) != 2 {
			t.Fatalf("chunk sizes = %d, %d, want 3, 2", len(got[0]), len(got[1]))
		}
		var ids []string
		for _, chunk := range got {
			for _, w := range chunk {
				ids = append(ids, w.BeadID)
			}
		}
		want := []string{"gt-0", "gt-1", "gt-2", "gt-3", "gt-4"}
		if !slices.Equal(ids, want) {
			t.Errorf("order = %v, want %v", ids, want)
		}
	})
	for _, size := range []int{0, 1} {
		t.Run(fmt.Sprintf("size %d gives five of one", size), func(t *testing.T) {
			t.Parallel()
			got := chunkWorks(works, size)
			if len(got) != 5 {
				t.Fatalf("len(chunks) = %d, want 5", len(got))
			}
			for i, chunk := range got {
				if len(chunk) != 1 || chunk[0].BeadID != works[i].BeadID {
					t.Errorf("chunk %d = %v, want [%s]", i, chunk, works[i].BeadID)
				}
			}
		})
	}
}

func TestBatchSize(t *testing.T) {
	t.Parallel()
	batcherLander := func() Lander { return &batchLander{fakeLander: &fakeLander{}} }
	tests := []struct {
		name string
		w    Worker
		want int
	}{
		{"nil BatchMax", Worker{Lander: batcherLander()}, 1},
		{"BatchMax under 2", Worker{Lander: batcherLander(), BatchMax: func() int { return 1 }}, 1},
		{"lander is no batcher", Worker{Lander: &fakeLander{}, BatchMax: func() int { return 3 }}, 1},
		{"draining worker", Worker{Lander: batcherLander(), BatchMax: func() int { return 3 }, Draining: func() bool { return true }}, 1},
		{"working 3", Worker{Lander: batcherLander(), BatchMax: func() int { return 3 }}, 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.w.batchSize(); got != tc.want {
				t.Errorf("batchSize() = %d, want %d", got, tc.want)
			}
		})
	}
}
