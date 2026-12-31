package presubmit

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// RedBaseMembers returns, oldest first, the first-parent commits in merge-base(base, HEAD)..HEAD whose subject starts with "land: "; an empty base, a failed merge-base, log or log line is an error.
func RedBaseMembers(run Runner, base string) ([]string, error) {
	if base == "" {
		return nil, errors.New("red-base members: empty base")
	}
	mb, err := mergeBase(run, base)
	if err != nil {
		return nil, fmt.Errorf("red-base members: %w", err)
	}
	out, err := run([]string{"log", "--first-parent", "--reverse", "--format=%H%x09%s", mb + "..HEAD"})
	if err != nil {
		return nil, fmt.Errorf("git log %s..HEAD: %w", mb, err)
	}
	var members []string
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		sep := strings.IndexAny(line, "\t\x00 ")
		if sep <= 0 {
			return nil, errors.New("red-base members: unreadable git log line")
		}
		if strings.HasPrefix(line[sep+1:], "land: ") {
			members = append(members, line[:sep])
		}
	}
	return members, nil
}

// RedBaseEachMember runs check(dir, commit+"^1") for each landing merge, writing "redbase: landing <short sha>:" before each and removing every worktree on every path; it checks every member even after one fails, joins every write, at, check and removal error, and is ok only when all checks are ok and no error occurred.
func RedBaseEachMember(members []string, at func(commit string) (dir string, remove func() error, err error), check func(dir, base string) (bool, error), out io.Writer) (bool, error) {
	ok := true
	var errs error
	for _, commit := range members {
		name := commit
		if len(name) > 8 {
			name = name[:8]
		}
		if _, err := fmt.Fprintf(out, "redbase: landing %s:\n", name); err != nil {
			return false, errors.Join(errs, err)
		}
		dir, remove, err := at(commit)
		if err != nil {
			errs, ok = errors.Join(errs, fmt.Errorf("landing %s: %w", name, err)), false
			continue
		}
		memberOK, checkErr := check(dir, commit+"^1")
		rmErr := remove()
		if checkErr != nil {
			errs, memberOK = errors.Join(errs, fmt.Errorf("landing %s: %w", name, checkErr)), false
		}
		if rmErr != nil {
			errs, memberOK = errors.Join(errs, fmt.Errorf("removing the worktree for landing %s: %w", name, rmErr)), false
		}
		ok = ok && memberOK
	}
	return ok && errs == nil, errs
}
