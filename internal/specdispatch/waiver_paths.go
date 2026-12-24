package specdispatch

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/revertwaiver"
)

// deletesBySpecReason names both forms the revert waiver matches.
const deletesBySpecReason = "the description names no path the revert waiver can match: name a file (README.md) or a directory with its trailing slash and at least two components (internal/old/)"

// deletesBySpecRefusal refuses a deletes-by-spec bead naming nothing
// revertwaiver.Paths matches, so the miss shows at filing (gt-5ewgov).
func deletesBySpecRefusal(description string) (Refusal, bool) {
	if namesWaivablePath(description) {
		return Refusal{}, false
	}
	return Refusal{Field: revertwaiver.Label, Reason: deletesBySpecReason}, true
}

// namesWaivablePath reports whether description holds a path an exact match
// covers: a file name with an extension, a slashed basename starting upper
// case (cmd/Makefile), one of the root files Makefile, Dockerfile or LICENSE,
// or a slashed directory at least two components deep.
func namesWaivablePath(description string) bool {
	for _, field := range strings.Fields(description) {
		token := strings.TrimRight(strings.Trim(field, ",;:()[]<>\"'`!?*"), ".")
		if strings.HasSuffix(token, "/") && strings.Contains(strings.Trim(token, "/"), "/") {
			return true
		}
		name := token[strings.LastIndexByte(token, '/')+1:]
		if dot := strings.LastIndexByte(name, '.'); dot > 0 && dot < len(name)-1 {
			return true
		}
		if strings.Contains(token, "/") && startsUpper(name) {
			return true
		}
		if token == "Makefile" || token == "Dockerfile" || token == "LICENSE" {
			return true
		}
	}
	return false
}

// startsUpper reports whether s is non-empty and starts with an ASCII capital.
func startsUpper(s string) bool { return s != "" && s[0] >= 'A' && s[0] <= 'Z' }

// directedDeletionRefusal refuses a Constraints section whose delete lists name
// paths the revert waiver would not cover (gt-b4lbxg). It reads no tree.
func directedDeletionRefusal(constraints string, labeled bool) (Refusal, bool) {
	var problems []string
	for _, raw := range strings.Split(constraints, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "- This bead removes merged code by design.") {
			if i := strings.LastIndexByte(line, ':'); i >= 0 {
				var list []string
				for _, f := range strings.Fields(line[i+1:]) {
					if t := cleanToken(f); isPathToken(t) {
						list = append(list, t)
					}
				}
				problems = append(problems, deleteListProblems(list, labeled)...)
			}
		}
		fields := strings.Fields(line)
		for i, f := range fields {
			if cleanToken(f) == "Delete" {
				problems = append(problems, deleteListProblems(deleteListAfter(fields[i+1:]), labeled)...)
			}
		}
	}
	if len(problems) == 0 {
		return Refusal{}, false
	}
	return Refusal{Field: constraintsField, Reason: strings.Join(problems, "; ")}, true
}

// deleteListAfter collects the path tokens directly after Delete, joined by
// commas, "and" or spaces, ending at the first other word.
func deleteListAfter(fields []string) []string {
	var list []string
	for _, f := range fields {
		t := cleanToken(f)
		if t == "" || t == "and" {
			continue
		}
		if !isPathToken(t) {
			break
		}
		list = append(list, t)
	}
	return list
}

func cleanToken(t string) string {
	return strings.TrimRight(strings.TrimLeft(t, "`\"'([{<*"), "`\"')]}>,.;:!?*")
}

func isPathToken(t string) bool { return strings.Contains(t, "/") || hasExt(t) }

// hasExt reports whether name ends in a file extension: a dot before a suffix
// that starts with an ASCII letter (README.md, x.go). A dotted number such as
// 1.0 is not a file extension.
func hasExt(name string) bool {
	dot := strings.LastIndexByte(name, '.')
	if dot <= 0 || dot == len(name)-1 {
		return false
	}
	ext := name[dot+1:]
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if i == 0 && !letter {
			return false
		}
		if !letter && !(c >= '0' && c <= '9') && c != '_' {
			return false
		}
	}
	return true
}

// deleteListProblems names each uncovered token and the form to write.
func deleteListProblems(list []string, labeled bool) []string {
	firstSlash, hasSlash := "", false
	for _, t := range list {
		if strings.Contains(t, "/") {
			firstSlash, hasSlash = t, true
			break
		}
	}
	var out []string
	for _, t := range list {
		switch {
		case !labeled:
			if strings.Contains(t, "/") {
				out = append(out, fmt.Sprintf("%s: add the %s label and name each deleted file from the repo root (cmd/a/x.go) or a directory two components deep with its trailing slash (internal/old/)", t, revertwaiver.Label))
			}
		case !strings.Contains(t, "/"):
			if hasSlash {
				out = append(out, fmt.Sprintf("%s: bare file name beside a slashed path, write its path from the repo root (%s) (a root file goes in its own Delete sentence)", t, firstSlash[:strings.LastIndexByte(firstSlash, '/')+1]+t))
			}
		case strings.HasSuffix(t, "/"):
			if strings.Count(strings.Trim(t, "/"), "/") < 1 {
				out = append(out, fmt.Sprintf("%s: directory less than two components deep, write a directory two components deep with its trailing slash (internal/old/)", t))
			}
		default:
			base := t[strings.LastIndexByte(t, '/')+1:]
			if !hasExt(base) && !startsUpper(base) {
				out = append(out, fmt.Sprintf("%s: no extension and no trailing slash, write a directory with its trailing slash (%s/) or a file path with its extension", t, t))
			}
		}
	}
	return out
}
