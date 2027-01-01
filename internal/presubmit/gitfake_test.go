package presubmit

import (
	"fmt"
	"strings"
)

// addition is the lines one file gains in a -U0 diff, starting at line start of the new file.
type addition struct {
	path  string
	start int
	lines []string
}

// unifiedDiff writes the -U0 diff that adds each addition to its file, as git diff would.
func unifiedDiff(adds ...addition) string {
	var b strings.Builder
	for _, a := range adds {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", a.path, a.path, a.path, a.path)
		fmt.Fprintf(&b, "@@ -0,0 +%d,%d @@\n", a.start, len(a.lines))
		for _, l := range a.lines {
			b.WriteString("+" + l + "\n")
		}
	}
	return b.String()
}

// fakeGit answers the git commands the presubmit checks run, from in-memory sources: the diff it is
// given, the file contents at HEAD, and the file contents at the merge base. mergeBase is the
// commit "git merge-base" prints; empty prints nothing. A path not in the map is an error, so a
// read of a file the test did not expect fails the row.
type fakeGit struct {
	diff      string
	diffErr   error
	head      map[string]string
	showErr   error
	mergeBase string
	mergeErr  error
	atBase    map[string]string
	baseErr   error
	diffArgs  []string
}

func (g *fakeGit) run(args []string) ([]byte, error) {
	if len(args) > 0 && args[0] == "diff" {
		g.diffArgs = args
		if g.diffErr != nil {
			return nil, g.diffErr
		}
		return []byte(g.diff), nil
	}
	if len(args) > 0 && args[0] == "merge-base" {
		if g.mergeErr != nil {
			return nil, g.mergeErr
		}
		return []byte(g.mergeBase + "\n"), nil
	}
	if len(args) == 2 && args[0] == "show" {
		rev, p, _ := strings.Cut(args[1], ":")
		switch {
		case rev == "HEAD":
			if g.showErr != nil {
				return nil, g.showErr
			}
			return fileAt(g.head, p)
		case rev != "" && rev == g.mergeBase:
			if g.baseErr != nil {
				return nil, g.baseErr
			}
			return fileAt(g.atBase, p)
		}
	}
	return nil, fmt.Errorf("unexpected git %v", args)
}

// fileAt returns the content of p in files, or an error when the file is not there.
func fileAt(files map[string]string, p string) ([]byte, error) {
	src, ok := files[p]
	if !ok {
		return nil, fmt.Errorf("no %s", p)
	}
	return []byte(src), nil
}
