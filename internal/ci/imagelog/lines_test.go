package imagelog_test

import (
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/ci/imagelog"
)

// jobLog is an excerpt of a real images job log: two builds, so two blocks,
// each naming its image.
const jobLog = `2026-11-27T18:00:00.345678901Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00.567890123Z #1 DONE 0.0s
2026-11-27T18:00:00.600000001Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done
2026-11-27T18:00:02.234567890Z #0 building with "default" instance using docker driver
2026-11-27T18:00:02.456789012Z #1 DONE 0.0s
2026-11-27T18:00:02.600000003Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done`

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
			line(t, 3, "2026-11-27T18:00:00.600000001Z", "#2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done"),
		},
		{
			line(t, 4, "2026-11-27T18:00:02.234567890Z", `#0 building with "default" instance using docker driver`),
			line(t, 5, "2026-11-27T18:00:02.456789012Z", "#1 DONE 0.0s"),
			line(t, 6, "2026-11-27T18:00:02.600000003Z", "#2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done"),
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
		if b.Image != "gastown-daemon" {
			t.Errorf("block %d image = %q, want %q", i, b.Image, "gastown-daemon")
		}
	}
}

// TestBlockImage drives the naming over a log with a repository export and a
// client export: skipping a naming line, or missing the client export, turns a row red.
func TestBlockImage(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.345678901Z #0 building with "default" instance using docker driver
2026-11-27T18:00:03.456789012Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done
2026-11-27T18:00:10.345678901Z #0 building with "default" instance using docker driver
2026-11-27T18:00:12.456789012Z #4 exporting to client directory`
	blocks, err := imagelog.Blocks(log)
	if err != nil {
		t.Fatalf("Blocks: %v", err)
	}
	want := []string{"gastown-daemon", "mango"}
	if len(blocks) != len(want) {
		t.Fatalf("Blocks returned %d blocks, want %d", len(blocks), len(want))
	}
	for i, w := range want {
		if blocks[i].Image != w {
			t.Errorf("block %d image = %q, want %q", i, blocks[i].Image, w)
		}
	}
}

// TestBlockImageRefusesABlockThatNamesNone drives the refusal: a block with no
// naming line and no client export is an error naming its first line, never an
// empty image.
func TestBlockImageRefusesABlockThatNamesNone(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.345678901Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00.567890123Z #1 DONE 0.0s`
	blocks, err := imagelog.Blocks(log)
	if err == nil {
		t.Fatalf("Blocks answered %d blocks for a block that names no image", len(blocks))
	}
	if want := "line 1"; !strings.Contains(err.Error(), want) {
		t.Errorf("Blocks error = %q, want it to name %q", err, want)
	}
}

// TestBlockImageNamesEdgeForms drives the repository name out of each reference
// shape a naming line can carry: a host with a port, a host-less tag, a bare
// name, a digest and a tag with a digest. Each block names one image; a cut
// that keeps the tag or the digest, or that keeps the owner, turns its row red.
func TestBlockImageNamesEdgeForms(t *testing.T) {
	t.Parallel()
	const log = `2026-11-27T18:00:00.000000001Z #0 building with "default" instance using docker driver
2026-11-27T18:00:00.000000002Z #2 naming to forgejo:3000/bot-registry/alpha:green-abc 0.0s done
2026-11-27T18:00:01.000000001Z #0 building with "default" instance using docker driver
2026-11-27T18:00:01.000000002Z #2 naming to beta:green-abc 0.0s done
2026-11-27T18:00:02.000000001Z #0 building with "default" instance using docker driver
2026-11-27T18:00:02.000000002Z #2 naming to bot-registry/gamma 0.0s done
2026-11-27T18:00:03.000000001Z #0 building with "default" instance using docker driver
2026-11-27T18:00:03.000000002Z #2 naming to forgejo:3000/bot-registry/delta@sha256:abc123 0.0s done
2026-11-27T18:00:04.000000001Z #0 building with "default" instance using docker driver
2026-11-27T18:00:04.000000002Z #2 naming to forgejo:3000/bot-registry/epsilon:green-abc@sha256:abc123 0.0s done`
	blocks, err := imagelog.Blocks(log)
	if err != nil {
		t.Fatalf("Blocks: %v", err)
	}
	want := []string{"alpha", "beta", "gamma", "delta", "epsilon"}
	if len(blocks) != len(want) {
		t.Fatalf("Blocks returned %d blocks, want %d", len(blocks), len(want))
	}
	for i, w := range want {
		if blocks[i].Image != w {
			t.Errorf("block %d image = %q, want %q", i, blocks[i].Image, w)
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

##[group]Run docker image prune
2026-11-27T18:00:01.000000001Z #2 naming to forgejo:3000/bot-registry/gastown-daemon:green-abc 0.0s done`
	blocks, err := imagelog.Blocks(log)
	if err != nil {
		t.Fatalf("Blocks: %v", err)
	}
	if len(blocks) != 1 || len(blocks[0].Lines) != 4 {
		t.Fatalf("Blocks returned %d blocks, want one of 4 lines", len(blocks))
	}
	for i, want := range []string{"", "##[group]Run docker image prune"} {
		got := blocks[0].Lines[i+1]
		if !got.Stamp.IsZero() || got.Text != want {
			t.Errorf("line %d = %+v, want Text %q and no Stamp", got.Num, got, want)
		}
	}
	if blocks[0].Image != "gastown-daemon" {
		t.Errorf("block image = %q, want %q", blocks[0].Image, "gastown-daemon")
	}
}
