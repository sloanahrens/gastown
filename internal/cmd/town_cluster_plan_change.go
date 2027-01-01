package cmd

import (
	"errors"
	"fmt"
	"regexp"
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
// exit 1 with changed lines that all belong to a last-applied block scalar, or to
// the added annotations map that holds only it, is annotation-only, spec otherwise.
// Any other exit, invalid UTF-8 or a NUL is an error naming no class and never
// holding the output.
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
	lines := strings.Split(out, "\n")
	annotationIndent, inBlock, others := -1, 0, 0
	for i, line := range lines {
		if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") ||
			strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			annotationIndent = -1
			continue
		}
		text := line[1:]
		indent := leadingSpace(text)
		switch {
		case addsOnlyLastAppliedMap(lines, i):
			// The map an adopted object gains holds only the last-applied block: no change of its own.
			annotationIndent = -1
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

// planImageChanges returns the added and removed image lines of a diff, trimmed
// and signed + or -, in diff order. A line counts only when its YAML key is image
// (also a `- image:` list item) and its value is one word holding a colon, a tag
// or digest, so a config or data key named image never reaches the record. No
// other line is kept: values can carry tokens.
func planImageChanges(diff string) []string {
	var changes []string
	for _, line := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") ||
			strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		text := strings.TrimSpace(line[1:])
		key, value, ok := strings.Cut(strings.TrimPrefix(text, "- "), ":")
		if !ok || strings.TrimSpace(key) != "image" {
			continue
		}
		if fields := strings.Fields(value); len(fields) != 1 || !strings.Contains(fields[0], ":") {
			continue
		}
		changes = append(changes, line[:1]+" "+text)
	}
	return changes
}

// planResourceQuantity matches a Kubernetes quantity: digits, an optional decimal
// part, and an optional suffix m, k, M, G, T, Ki, Mi, Gi or Ti.
var planResourceQuantity = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(m|k|M|G|T|Ki|Mi|Gi|Ti)?$`)

// planResourceChanges returns the added and removed resource quantity lines of a
// diff, trimmed and signed + or -, in diff order. A line counts only when its YAML
// key is exactly cpu, memory, ephemeral-storage or storage and its value, with
// surrounding double quotes removed, is a Kubernetes quantity, so an env value or a
// word named memory never reaches the record. No other line is kept: values can
// carry tokens.
func planResourceChanges(diff string) []string {
	var changes []string
	for _, line := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") ||
			strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		text := strings.TrimSpace(line[1:])
		key, value, ok := strings.Cut(strings.TrimPrefix(text, "- "), ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "cpu", "memory", "ephemeral-storage", "storage":
		default:
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		if !planResourceQuantity.MatchString(value) {
			continue
		}
		changes = append(changes, line[:1]+" "+text)
	}
	return changes
}

// addsOnlyLastAppliedMap reports whether lines[i] is an added `annotations:` header
// whose next line is an added, deeper-indented last-applied key: the map then holds
// that block and nothing else, which is what adopting an object with no annotations adds.
func addsOnlyLastAppliedMap(lines []string, i int) bool {
	if i+1 >= len(lines) {
		return false
	}
	header, ok := addedText(lines[i])
	if !ok || strings.TrimSpace(header) != "annotations:" {
		return false
	}
	key, ok := addedText(lines[i+1])
	return ok && leadingSpace(key) > leadingSpace(header) && strings.HasPrefix(strings.TrimSpace(key), lastAppliedKey)
}

// addedText is the text of an added diff line, and false for any other line.
func addedText(line string) (string, bool) {
	if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
		return "", false
	}
	return line[1:], true
}

// leadingSpace counts the spaces and tabs a diff line's text is indented by.
func leadingSpace(text string) int { return len(text) - len(strings.TrimLeft(text, " \t")) }
