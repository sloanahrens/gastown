package land

import "strings"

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
