package imagelog_test

import (
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// jobLog is an excerpt of a real images job log: two builds, so two blocks.
const jobLog = `2026-11-27T18:00:00.345678901Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00.567890123Z #1 DONE 0.0s
2026-11-27T18:00:02.234567890Z #0 building with "default" instance using docker driver
2026-11-27T18:00:02.456789012Z #1 DONE 0.0s`

// line builds the wanted Line for a numbered log line, so the tests compare
// parsed fields and never a formatted string.
func line(t *testing.T, num int, stamp, text string) imagelog.Line {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("line %d stamp %q: %v", num, stamp, err)
	}
	return imagelog.Line{Num: num, Stamp: ts, Text: text}
}

// TestBlocks drives the split over the two-build log: a joined block or a
// stamp left on Text turns a row red.
func TestBlocks(t *testing.T) {
	t.Parallel()
	blocks, err := imagelog.Blocks(jobLog)
	want := [][]imagelog.Line{
		{
			line(t, 1, "2026-11-27T18:00:00.345678901Z", `#0 building with "default" instance using docker driver`),
			line(t, 2, "2026-11-27T18:00:00.567890123Z", "#1 DONE 0.0s"),
		},
		{
			line(t, 3, "2026-11-27T18:00:02.234567890Z", `#0 building with "default" instance using docker driver`),
			line(t, 4, "2026-11-27T18:00:02.456789012Z", "#1 DONE 0.0s"),
		},
	}
	if err != nil {
		t.Fatalf("Blocks: %v", err)
	}
	if len(blocks) != len(want) {
		t.Fatalf("Blocks returned %d blocks, want %d", len(blocks), len(want))
	}
	for i, b := range blocks {
		if len(b.Lines) != len(want[i]) {
			t.Fatalf("block %d has %d lines, want %d", i, len(b.Lines), len(want[i]))
		}
		for j, got := range b.Lines {
			if w := want[i][j]; got.Num != w.Num || got.Text != w.Text || !got.Stamp.Equal(w.Stamp) {
				t.Errorf("block %d line %d = %+v, want %+v", i, j, got, w)
			}
		}
	}
}

// TestBlocksRefusesALogWithNoBuild drives the refusal: a log that never opens a
// build block is an error, not an empty block list.
func TestBlocksRefusesALogWithNoBuild(t *testing.T) {
	t.Parallel()
	_, err := imagelog.Blocks("2026-11-27T17:59:59.000000001Z ##[group]Run docker build")
	if err == nil {
		t.Fatal("Blocks accepted a log with no build block")
	}
}

// TestBlocksKeepsAnUnstampedLine drives cutStamp's fallback, both a line with
// no space and one whose first word is no timestamp: each keeps its raw text
// and a zero Stamp.
func TestBlocksKeepsAnUnstampedLine(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.345678901Z #0 building with "default" instance using docker driver

##[group]Run docker image prune`
	blocks, err := imagelog.Blocks(log)
	if err != nil {
		t.Fatalf("Blocks: %v", err)
	}
	if len(blocks) != 1 || len(blocks[0].Lines) != 3 {
		t.Fatalf("Blocks returned %d blocks, want one of 3 lines", len(blocks))
	}
	for i, want := range []string{"", "##[group]Run docker image prune"} {
		got := blocks[0].Lines[i+1]
		if !got.Stamp.IsZero() || got.Text != want {
			t.Errorf("line %d = %+v, want Text %q and no Stamp", got.Num, got, want)
		}
	}
}
