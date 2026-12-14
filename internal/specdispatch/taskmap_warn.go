package specdispatch

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/taskmap"
)

// taskmapWarnText is the WARN line for a bead editing internal/cmd/ without naming internal/taskmap.
const taskmapWarnText = "Constraints edit internal/cmd/ and name no internal/taskmap file: no task-map entry for %s; add the task-map entry file under internal/taskmap to Constraints"

// taskmapGtRe captures the first two command words of a backticked span starting
// "gt ": lower-case letters and hyphens, not starting with a hyphen, stopping at any other token.
var taskmapGtRe = regexp.MustCompile("^`gt \\s*([a-z][a-z-]*)(?:\\s+([a-z][a-z-]*))?(?:\\s|`)")

// taskmapWarnings returns the one WARN line for new gt commands in the backticked
// spans of goal and constraints when constraints names a file under internal/cmd/
// and holds no "internal/taskmap": a command is new when its first word has no
// entry, or its first word has subcommands and its second has none. Advice only:
// the route and exit code do not change.
func taskmapWarnings(goal, constraints string) []string {
	if strings.Contains(constraints, "internal/taskmap") ||
		!slices.ContainsFunc(constraintFilePaths(constraints), func(p string) bool { return strings.HasPrefix(p, "internal/cmd/") }) {
		return nil
	}
	newCmds := map[string]bool{}
	for _, body := range []string{goal, constraints} {
		for _, span := range codeRe.FindAllString(body, -1) {
			m := taskmapGtRe.FindStringSubmatch(span)
			if m == nil {
				continue
			}
			if _, ok := taskmap.Lookup(m[1]); !ok {
				newCmds["gt "+m[1]] = true
				continue
			}
			if m[2] == "" || !slices.ContainsFunc(taskmap.Search(m[1]), func(e taskmap.Entry) bool { return strings.HasPrefix(e.Path, m[1]+" ") }) {
				continue
			}
			if _, ok := taskmap.Lookup(m[1] + " " + m[2]); !ok {
				newCmds["gt "+m[1]+" "+m[2]] = true
			}
		}
	}
	if len(newCmds) == 0 {
		return nil
	}
	return []string{fmt.Sprintf(taskmapWarnText, strings.Join(slices.Sorted(maps.Keys(newCmds)), ", "))}
}
