package git

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/steveyegge/gastown/internal/checkpoint"
)

// lockFileNames are the package-manager lock files whose added lines are left
// out of the added-line count while the file still counts as a file.
var lockFileNames = map[string]bool{
	"package-lock.json":   true,
	"npm-shrinkwrap.json": true,
	"yarn.lock":           true,
	"pnpm-lock.yaml":      true,
	"go.sum":              true,
	"Cargo.lock":          true,
	"uv.lock":             true,
	"poetry.lock":         true,
}

// isLockFile reports whether p's base name is a package-manager lock file.
func isLockFile(p string) bool {
	return lockFileNames[path.Base(p)]
}

// IsLockFile is isLockFile, for gitfake.
func IsLockFile(p string) bool { return isLockFile(p) }

// AddedLinesSince returns the number of lines the working tree adds over the
// merge base of base and HEAD: the added column of `git diff --numstat -z -M
// --merge-base base` (a binary file's "-" counts 0) plus the line count of
// every untracked file except lock files and throwaway paths
// (checkpoint.IsThrowawayPath), or the error of the git command that failed,
// never a partial count. Lines base deleted after the branch forked are not
// counted as added by the branch. diff --merge-base needs git 2.30 or later.
func (g *Git) AddedLinesSince(base string) (int, error) {
	// --merge-base diffs from the merge base of base and HEAD, not from base's
	// tip, so a line base deleted since the fork is not charged to the branch.
	// --end-of-options makes git refuse a base that begins with "-" instead of
	// reading it as an option: --output= would write a file, --ext-diff would
	// run a program. The call fails, so no count comes back.
	out, err := g.numstatZ("--merge-base", "--end-of-options", base)
	if err != nil {
		return 0, err
	}
	tracked, err := sumNumstatZAdded(out)
	if err != nil {
		return 0, err
	}
	untracked, err := g.addedLinesInUntrackedFiles()
	if err != nil {
		return 0, err
	}
	return tracked + untracked, nil
}

// CommittedLinesSince returns the lines HEAD's commits add over the merge base of
// base and HEAD, or the error of the git command that failed. Untracked files and
// unstaged edits add nothing.
func (g *Git) CommittedLinesSince(base string) (int, error) {
	out, err := g.numstatZ("--merge-base", "--end-of-options", base, "HEAD")
	if err != nil {
		return 0, err
	}
	return sumNumstatZAdded(out)
}

// AddedLinesBetween returns the lines head adds over the merge base of base and head, counted as CommittedLinesSince counts them (lock files add nothing), or the git error.
func (g *Git) AddedLinesBetween(base, head string) (int, error) {
	out, err := g.numstatZ("--merge-base", "--end-of-options", base, head)
	if err != nil {
		return 0, err
	}
	return sumNumstatZAdded(out)
}

// numstatZ runs `git diff --numstat -z -M` with args and returns its raw output
// for sumNumstatZAdded. -M is passed explicitly so a diff.renames setting cannot
// change the count: a pure move adds 0. -C is not passed, so a copy counts in
// full. The error names the command that failed.
func (g *Git) numstatZ(args ...string) (string, error) {
	argv := append([]string{"diff", "--numstat", "-z", "-M"}, args...)
	out, err := g.runOutput(argv...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(argv, " "), err)
	}
	return out, nil
}

// sumNumstatZAdded adds the added column of `git diff --numstat -z` output. A
// plain record is "added\tdeleted\tpath\0". A rename record has an empty third
// field, then its old and new paths as two NUL-terminated fields; git writes
// neither quoted nor in brace form, so the paths are read as they are. The
// lock-file rule reads the new path, a binary "-" adds no lines, and a record of
// any other shape is an error and no count.
func sumNumstatZAdded(out string) (int, error) {
	added := 0
	for record := 1; out != ""; record++ {
		head, rest, found := strings.Cut(out, "\x00")
		if !found {
			return 0, fmt.Errorf("parsing git diff --numstat -z record %d: no NUL terminator", record)
		}
		fields := strings.SplitN(head, "\t", 3)
		if len(fields) != 3 {
			return 0, fmt.Errorf("parsing git diff --numstat -z record %d: %d tab-separated fields, want 3", record, len(fields))
		}
		p := fields[2]
		if p == "" {
			var oldPath, newPath string
			if oldPath, rest, found = strings.Cut(rest, "\x00"); !found {
				return 0, fmt.Errorf("parsing git diff --numstat -z rename record %d: no NUL after old path", record)
			}
			if newPath, rest, found = strings.Cut(rest, "\x00"); !found {
				return 0, fmt.Errorf("parsing git diff --numstat -z rename record %d: no NUL after new path", record)
			}
			if oldPath == "" || newPath == "" {
				return 0, fmt.Errorf("parsing git diff --numstat -z rename record %d: empty old or new path", record)
			}
			p = newPath
		}
		out = rest
		if fields[1] != "-" {
			if _, err := strconv.Atoi(fields[1]); err != nil {
				return 0, fmt.Errorf("parsing deleted count of git diff --numstat -z record %d: %w", record, err)
			}
		}
		if fields[0] == "-" {
			continue
		}
		n, err := strconv.Atoi(fields[0])
		if err != nil {
			return 0, fmt.Errorf("parsing added count of git diff --numstat -z record %d: %w", record, err)
		}
		if n < 0 {
			return 0, fmt.Errorf("parsing added count of git diff --numstat -z record %d: %d is negative", record, n)
		}
		if !isLockFile(p) {
			added += n
		}
	}
	return added, nil
}

// NumstatSize reads `git diff --numstat --no-renames` output: added is the
// added column summed, files is one count per line. A binary file's "-" adds
// no lines and still counts as a file, and a path git quotes (a name with a
// space or a non-ASCII character) stays one tab-separated field, so it counts
// once, unquoted before the lock-file check. A lock file's added lines are
// left out and the file still counts. A line that is not three tab-separated
// fields, whose added count is neither "-" nor an integer, or whose quoted
// path does not unquote is an error and no size, never a partial sum.
func NumstatSize(out string) (added, files int, err error) {
	for i, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			return 0, 0, fmt.Errorf("parsing git diff --numstat line %d: %d tab-separated fields, want 3", i+1, len(fields))
		}
		if fields[0] != "-" {
			n, err := strconv.Atoi(fields[0])
			if err != nil {
				return 0, 0, fmt.Errorf("parsing added count of git diff --numstat line %d: %w", i+1, err)
			}
			p := fields[2]
			if strings.HasPrefix(p, `"`) {
				if p, err = strconv.Unquote(p); err != nil {
					return 0, 0, fmt.Errorf("parsing path of git diff --numstat line %d: %w", i+1, err)
				}
			}
			if !isLockFile(p) {
				added += n
			}
		}
		files++
	}
	return added, files, nil
}

// addedLinesInUntrackedFiles counts the lines of the files git reports as
// untracked, leaving out untracked lock files and throwaway paths
// (checkpoint.IsThrowawayPath). A clone with no untracked file adds nothing,
// and git grep is not run: with no path it would search the worktree.
func (g *Git) addedLinesInUntrackedFiles() (int, error) {
	// Raw output, not run's trimmed: a path may begin or end with a space, and
	// TrimSpace would eat it. -z keeps a name that holds a space, a quote or a
	// newline from being quoted or split.
	out, err := g.runOutput("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return 0, fmt.Errorf("git ls-files --others --exclude-standard: %w", err)
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" && !isLockFile(p) && !checkpoint.IsThrowawayPath(p) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return 0, nil
	}

	total := 0
	for _, batch := range batchPaths(paths) {
		n, err := g.linesInUntrackedBatch(batch)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// grepBatchPaths and grepBatchBytes bound one git grep argv. A worktree can
// hold thousands of untracked files, and all their names on one argv can
// exceed the platform's limit (macOS caps a process at 256 KiB), which fails
// the call in place of counting the files.
const (
	grepBatchPaths = 256
	grepBatchBytes = 32 << 10
)

// batchPaths splits paths into runs of at most grepBatchPaths names and
// grepBatchBytes bytes. A name over the byte bound travels in a batch alone.
func batchPaths(paths []string) [][]string {
	var batches [][]string
	start, size := 0, 0
	for i, p := range paths {
		if i > start && (i-start == grepBatchPaths || size+len(p)+1 > grepBatchBytes) {
			batches = append(batches, paths[start:i])
			start, size = i, 0
		}
		size += len(p) + 1 // the separator the argv puts after it
	}
	if start < len(paths) {
		batches = append(batches, paths[start:])
	}
	return batches
}

// linesInUntrackedBatch counts the lines of one batch of untracked paths.
func (g *Git) linesInUntrackedBatch(paths []string) (int, error) {
	// -z separates a path from its count with NUL and prints the path verbatim,
	// so a name holding a space, a colon or a newline still parses; the empty
	// pattern matches every line. --literal-pathspecs makes git read each path
	// as itself: as pathspecs, a name holding * ? or [ would instead glob and
	// count other files.
	args := append([]string{"--literal-pathspecs", "grep", "--no-index", "-c", "-z", "", "--"}, paths...)
	out, err := g.runOutput(args...)
	if err != nil {
		if isGrepNoMatch(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("git grep --no-index -c for untracked files: %w", err)
	}
	return sumGrepCounts(out)
}

// isGrepNoMatch reports whether err is git grep's "no line matched" status:
// exit 1 with nothing on either stream, which is what a batch of empty files
// produces. Exit 1 carrying a message, or an exit 1 that is not a git exit, is
// a failure of the command and must not be read as a zero count.
func isGrepNoMatch(err error) bool {
	if exitCode(err) != 1 {
		return false
	}
	var gitErr *GitError
	if !errors.As(err, &gitErr) {
		return false
	}
	return gitErr.Stdout == "" && gitErr.Stderr == ""
}

// sumGrepCounts adds the counts in `git grep -c -z` output: one
// "path<NUL>count" record per matching file, each ending in a newline. A path
// is cut at the NUL, since a name cannot hold one, but it may hold a newline,
// so the count is read from after the NUL to the newline that ends the record.
// A file git grep leaves out (no lines) adds nothing.
func sumGrepCounts(out string) (int, error) {
	total := 0
	record := 0
	for out != "" {
		record++
		path, rest, found := strings.Cut(out, "\x00")
		if !found || path == "" {
			return 0, fmt.Errorf("parsing git grep --count record %d: no path and count separated by NUL", record)
		}
		count, rest, _ := strings.Cut(rest, "\n")
		out = rest
		n, err := strconv.Atoi(count)
		if err != nil {
			return 0, fmt.Errorf("parsing count of git grep --count record %d: %w", record, err)
		}
		total += n
	}
	return total, nil
}
