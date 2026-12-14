package specdispatch

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/taskmap"
)

// taskmapWarnText is the WARN line for a bead naming internal/cmd without naming internal/taskmap.
const taskmapWarnText = "Constraints edit internal/cmd/ and name no internal/taskmap file: no task-map entry for %s; add the task-map entry file under internal/taskmap to Constraints"

// taskmapGtRe captures the leading command words of a backticked span starting
// "gt ": lower-case letters and hyphens, not starting with a hyphen, stopping at any other token.
var taskmapGtRe = regexp.MustCompile("^`gt \\s+([a-z][a-z-]*(?:\\s+[a-z][a-z-]*)*)(?:\\s|`)")

// taskmapWarnings returns the one WARN line for new gt commands in the backticked
// spans of goal and constraints when constraints names internal/cmd and holds no
// "internal/taskmap": walk the command words from the left while the path so far
// has entries below it; a word is new when taskmap.Lookup has no entry for the
// path up to it. Advice only: the route and exit code do not change.
func taskmapWarnings(goal, constraints string) []string {
	if strings.Contains(constraints, "internal/taskmap") || !strings.Contains(constraints, "internal/cmd") {
		return nil
	}
	newCmds := map[string]bool{}
	for _, body := range []string{goal, constraints} {
		for _, span := range codeRe.FindAllString(body, -1) {
			m := taskmapGtRe.FindStringSubmatch(span)
			if m == nil {
				continue
			}
			words := strings.Fields(m[1])
			path := words[0]
			if _, ok := taskmap.Lookup(path); !ok {
				newCmds["gt "+path] = true
				continue
			}
			for _, word := range words[1:] {
				if !slices.ContainsFunc(taskmap.Search(path), func(e taskmap.Entry) bool { return strings.HasPrefix(e.Path, path+" ") }) {
					break
				}
				path += " " + word
				if _, ok := taskmap.Lookup(path); !ok {
					newCmds["gt "+path] = true
					break
				}
			}
		}
	}
	if len(newCmds) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(taskmapWarnText, strings.Join(slices.Sorted(maps.Keys(newCmds)), ", "))}
}
