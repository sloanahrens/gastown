package land

import "strings"

// overseerPathsFile is the repo-root file naming exact paths whose change a
// reviewed crew/ head may land on the overseer's verdict alone. It is read at
// the base side of the diff, never at the branch head, and listed paths never
// cover the list file itself.
const overseerPathsFile = ".om-overseer-paths"

// heldForgejoPaths returns the paths a landing must hold for approval, in the
// order given: each path under .forgejo/, and .forgejo itself. nil when none is.
func heldForgejoPaths(paths []string) []string {
	var held []string
	for _, p := range paths {
		if p == ".forgejo" || strings.HasPrefix(p, ".forgejo/") {
			held = append(held, p)
		}
	}
	return held
}

// overseerOnlyPaths reports whether paths is non-empty and every path is named
// in list, one exact repo-relative path a line; blank lines and lines starting
// "#" are ignored, and no glob is expanded. It is false for empty paths, an
// empty list, an unlisted path, and whenever .om-overseer-paths is itself
// among paths, even if listed.
func overseerOnlyPaths(paths []string, list string) bool {
	if len(paths) == 0 {
		return false
	}
	listed := make(map[string]bool)
	for _, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		listed[line] = true
	}
	for _, p := range paths {
		if p == overseerPathsFile || !listed[p] {
			return false
		}
	}
	return true
}
