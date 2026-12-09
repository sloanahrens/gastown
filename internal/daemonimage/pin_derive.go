package daemonimage

import "strings"

// derivedInputPaths turns the output of `go list -deps -f '{{.Dir}}'` (one
// absolute directory per line) into the module-relative directories the image
// builds from, in order without duplicates (gt-j3354t). root is the module root
// in the same path form go list prints. A directory that is not root or under
// it is dropped: the standard library, another module, and a sibling whose path
// only starts with root's text (/src/devopsx is not under /src/devops).
func derivedInputPaths(out, root string) []string {
	var paths []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		rel, ok := moduleRelative(strings.TrimSpace(line), root)
		if !ok || seen[rel] {
			continue
		}
		seen[rel] = true
		paths = append(paths, rel)
	}
	return paths
}

// missingFromInputList returns, in order, each derived directory that neither
// PinInputPaths("devops") nor extra covers, and nil when they cover them all, so
// the guard can name the directory a static list lacks (gt-tjfeqp). extra is the
// directories the closure walk found; no caller passes any yet (gt-ee9y96 does).
func missingFromInputList(derived, extra []string) []string {
	paths := PinInputPaths("devops")
	var missing []string
	for _, dir := range derived {
		if !coveredBy(paths, dir) && !coveredBy(extra, dir) {
			missing = append(missing, dir)
		}
	}
	return missing
}

// gapDirs returns each gap's Dir once in the walk's order, nil for no gaps; no caller uses it yet (gt-ee9y96 does).
func gapDirs(gaps []importGap) []string {
	var dirs []string
	seen := make(map[string]bool)
	for _, gap := range gaps {
		if seen[gap.Dir] {
			continue
		}
		seen[gap.Dir] = true
		dirs = append(dirs, gap.Dir)
	}
	return dirs
}

// moduleRelative returns dir relative to root, with the root itself as ".", and
// false when dir is neither root nor under it.
func moduleRelative(dir, root string) (string, bool) {
	if dir == root {
		return ".", true
	}
	return strings.CutPrefix(dir, root+"/")
}
