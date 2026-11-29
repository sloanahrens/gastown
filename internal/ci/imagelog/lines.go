// Package imagelog splits one images job's log, the buildx output a run of
// deploy/ci/images.workflow.yml leaves, into its image builds (gt-jv3c12).
package imagelog

import (
	"fmt"
	"strings"
	"time"
)

const blockStart = "#0 building with" // BuildKit's first line of a build.

// Line is one log line: its number, timestamp and text, the timestamp cut off.
type Line struct {
	Num   int
	Stamp time.Time
	Text  string
}

// Block is one image build: the lines from its blockStart marker to the next.
type Block struct {
	Lines []Line
}

// Blocks splits a job log into its build blocks; a log with no blockStart
// line holds no image build and is an error, never an empty answer.
func Blocks(log string) ([]Block, error) {
	blocks := splitBlocks(readLines(log))
	if len(blocks) == 0 {
		return nil, fmt.Errorf("imagelog: the log has no %q line, so it holds no image build", blockStart)
	}
	return blocks, nil
}

// Line, readLines, cutStamp and splitBlocks are the gt-zcpj74 parser's, copied
// by hand rather than cherry-picked (gt-zcpj74).
func readLines(log string) []Line {
	var lines []Line
	for i, raw := range strings.Split(log, "\n") {
		l := Line{Num: i + 1, Text: raw}
		if stamp, text, ok := cutStamp(raw); ok {
			l.Stamp, l.Text = stamp, text
		}
		lines = append(lines, l)
	}
	return lines
}

func cutStamp(line string) (time.Time, string, bool) {
	stamp, rest, ok := strings.Cut(line, " ")
	if !ok {
		return time.Time{}, line, false
	}
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, line, false
	}
	return t, rest, true
}

// splitBlocks gathers each block's lines, from a blockStart line to the next;
// lines before the first belong to none.
func splitBlocks(lines []Line) []Block {
	var blocks []Block
	for _, l := range lines {
		if strings.HasPrefix(l.Text, blockStart) {
			blocks = append(blocks, Block{Lines: []Line{l}})
		} else if n := len(blocks); n > 0 {
			blocks[n-1].Lines = append(blocks[n-1].Lines, l)
		}
	}
	return blocks
}
