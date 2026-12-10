package cmd

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// planChange is what a `kubectl diff` of one plan file changes.
type planChange string

const (
	planChangeNone       planChange = "none"
	planChangeAnnotation planChange = "annotation-only"
	planChangeSpec       planChange = "spec"
	lastAppliedKey                  = "kubectl.kubernetes.io/last-applied-configuration:"
)

// classifyDiff names what a plan file's kubectl diff changes: exit 0 is none;
// exit 1 with changed lines that all belong to a last-applied block scalar is
// annotation-only, spec otherwise. Any other exit, invalid UTF-8 or a NUL is an
// error naming no class and never holding the output (gt-g19ulz).
func classifyDiff(exit int, out string) (planChange, error) {
	if exit != 0 && exit != 1 {
		return "", fmt.Errorf("kubectl diff exited %d, which names no change class", exit)
	}
	if exit == 0 {
		return planChangeNone, nil
	}
	if !utf8.ValidString(out) || strings.ContainsRune(out, 0) {
		return "", errors.New("kubectl diff output is not text a diff can be read from (invalid UTF-8 or a NUL)")
	}
	// kubectl prints the annotation's JSON on the block scalar's deeper changed lines; any other line ends it.
	annotationIndent, inBlock, others := -1, 0, 0
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") ||
			strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			annotationIndent = -1
			continue
		}
		text := line[1:]
		indent := len(text) - len(strings.TrimLeft(text, " \t"))
		switch {
		case annotationIndent >= 0 && indent > annotationIndent:
			inBlock++
		case strings.HasPrefix(strings.TrimSpace(text), lastAppliedKey):
			annotationIndent = indent
			inBlock++
		default:
			annotationIndent = -1
			others++
		}
	}
	if others > 0 || inBlock == 0 {
		return planChangeSpec, nil
	}
	return planChangeAnnotation, nil
}
