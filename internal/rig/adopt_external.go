package rig

import (
	"bytes"
	"strings"
)

// externalProjectsKey is the top-level .beads/config.yaml key naming other
// projects' .beads directories.
const externalProjectsKey = "external_projects"

// adoptBeadsFile returns the bytes a rig adopts for one tracked beads file. A
// config.yaml loses its external_projects block: its paths are relative to the
// repo's checkout, so a copy at a rig root climbs above the town and fails the
// bd gateway's check (gt-7urflo). Any other file is returned as it is.
func adoptBeadsFile(name string, data []byte) []byte {
	if name != "config.yaml" {
		return data
	}
	var kept []byte
	inBlock := false
	for _, line := range bytes.SplitAfter(data, []byte("\n")) {
		key, isKey := topLevelKey(line)
		if isKey {
			inBlock = key == externalProjectsKey
		} else if opensTopLevel(line) {
			inBlock = false
		}
		// A blank or column-zero comment line inside the block stays.
		if inBlock && (isKey || isIndented(line)) {
			continue
		}
		kept = append(kept, line...)
	}
	return kept
}

// topLevelKey returns the key of a line that opens a top-level mapping entry,
// plain or quoted.
func topLevelKey(line []byte) (string, bool) {
	if !opensTopLevel(line) {
		return "", false
	}
	if q := line[0]; q == '"' || q == '\'' {
		end := bytes.IndexByte(line[1:], q) + 1 // the closing quote's index
		if end == 0 || !bytes.HasPrefix(bytes.TrimLeft(line[end+1:], " \t"), []byte(":")) {
			return "", false
		}
		return string(line[1:end]), true
	}
	for i, c := range line {
		if c == ':' && (i+1 == len(line) || strings.IndexByte(" \t\r\n", line[i+1]) >= 0) {
			return string(bytes.TrimRight(line[:i], " \t")), true
		}
	}
	return "", false
}

// opensTopLevel reports whether line has non-comment content at column zero.
func opensTopLevel(line []byte) bool {
	return len(line) > 0 && strings.IndexByte(" \t#\r\n", line[0]) < 0
}

// isIndented reports whether line starts with a space or a tab.
func isIndented(line []byte) bool {
	return len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
}
