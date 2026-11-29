// Package imagelog splits one images job's log, the buildx output a run of
// deploy/ci/images.workflow.yml leaves, into its image builds (gt-jv3c12).
package imagelog

import (
	"fmt"
	"strings"
	"time"
)

const (
	blockStart   = "#0 building with"              // BuildKit's first line of a build.
	clientExport = "exporting to client directory" // a build that exports to a directory.
	namingTo     = "naming to "                    // the event naming an exported image.
	mango        = "mango"                         // the client-directory build's image.
)

// Line is one log line: its number, timestamp and text, the timestamp cut off.
type Line struct {
	Num   int
	Stamp time.Time
	Text  string
}

// Block is one image build: the lines from its blockStart marker to the next.
type Block struct {
	Lines []Line
	Image string // the image Blocks named for the block.
}

// Blocks splits a job log into its build blocks, naming each block's image; a
// log with no blockStart line or a block that names no image is an error.
func Blocks(log string) ([]Block, error) {
	blocks := splitBlocks(readLines(log))
	if len(blocks) == 0 {
		return nil, fmt.Errorf("imagelog: the log has no %q line, so it holds no image build", blockStart)
	}
	for i := range blocks {
		image, err := blocks[i].image()
		if err != nil {
			return nil, err
		}
		blocks[i].Image = image
	}
	return blocks, nil
}

// event cuts a BuildKit event line into its "#N" step key and the rest. It
// checks only that the first word starts with "#", so text a build step echoes
// that starts with "#" still reads as an event.
func event(text string) (key, rest string, ok bool) {
	key, rest, ok = strings.Cut(text, " ")
	if !ok || !strings.HasPrefix(key, "#") {
		return "", "", false
	}
	return key, rest, true
}

// image answers the image a block builds: mango when it exports to a client
// directory, else the repository name in its "naming to" line.
func (b Block) image() (string, error) {
	exported, name := false, ""
	for _, l := range b.Lines {
		_, rest, ok := event(l.Text)
		if !ok {
			continue
		}
		exported = exported || strings.HasPrefix(rest, clientExport)
		if name == "" && strings.HasPrefix(rest, namingTo) {
			name = repositoryName(strings.TrimPrefix(rest, namingTo))
		}
	}
	switch {
	case exported:
		return mango, nil
	case name != "":
		return name, nil
	}
	return "", fmt.Errorf("imagelog: line %d: the build block names no image: it has no %q line and no %q line", b.Lines[0].Num, namingTo, clientExport)
}

// repositoryName reads a reference down to its repository name, without tag or digest.
func repositoryName(ref string) string {
	ref, _, _ = strings.Cut(ref, " ")
	ref, _, _ = strings.Cut(ref, "@")
	name := ref[strings.LastIndexByte(ref, '/')+1:]
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	return name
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
