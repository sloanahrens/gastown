package git

import (
	"fmt"
	"strconv"
)

// CommitsTouching returns how many commits between base and head changed at
// least one path matching pathspecs (git rev-list --count --no-merges
// base..head -- pathspecs).
//
// At least one pathspec is required: git would otherwise count every commit in
// the range, which is never what a caller asking about particular paths means.
// Merge commits are not counted, because the commits they merge carry the
// changes. A failed rev-list or output that is not a number is an error, so a
// zero means git counted no commits, never that the read failed.
func (g *Git) CommitsTouching(base, head string, pathspecs ...string) (int, error) {
	if len(pathspecs) == 0 {
		return 0, fmt.Errorf("commits touching: no pathspec given")
	}
	args := []string{"rev-list", "--count", "--no-merges", base + ".." + head, "--"}
	args = append(args, pathspecs...)
	out, err := g.run(args...)
	if err != nil {
		return 0, err
	}
	count, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("parsing commit count: %w", err)
	}
	return count, nil
}
