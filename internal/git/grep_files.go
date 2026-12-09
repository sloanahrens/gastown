package git

import (
	"fmt"
	"slices"
	"strings"
)

// GrepFilesAtRev lists the tracked files of rev holding any needle as a fixed
// string, sorted and without duplicates, in one `git grep -l -z -F` with each
// needle the argument of its own -e. The rev is the last argument before "--",
// which ends the revisions so a rev that is also a path is never read as one.
// It refuses before git runs on an empty rev, a rev beginning with "-", no
// needle, an empty needle, and a needle holding a newline or NUL: git grep does
// not honor --end-of-options (gt-uc1aan), so the rev guard is what keeps a
// dash-prefixed rev from reading as an option. Exit status 1 is git grep's
// "no match" and yields an empty list; any other failure is an error naming the
// command and wrapping the cause.
func (g *Git) GrepFilesAtRev(rev string, needles ...string) ([]string, error) {
	if rev == "" {
		return nil, fmt.Errorf("git grep: no revision given")
	}
	if strings.HasPrefix(rev, "-") {
		return nil, fmt.Errorf("git grep: revision %q begins with -", rev)
	}
	if len(needles) == 0 {
		return nil, fmt.Errorf("git grep: no needle given")
	}
	args := []string{"grep", "-l", "-z", "-F"}
	for _, needle := range needles {
		if needle == "" {
			return nil, fmt.Errorf("git grep: empty needle")
		}
		if strings.ContainsAny(needle, "\n\x00") {
			return nil, fmt.Errorf("git grep: needle holds a newline or NUL")
		}
		args = append(args, "-e", needle)
	}
	out, err := g.runOutput(append(args, rev, "--")...)
	if err != nil {
		if exitCode(err) == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("git grep -l -z -F %s: %w", rev, err)
	}
	return parseGrepFiles([]byte(out), rev)
}

// parseGrepFiles reads a -z listing of "<rev>:<path>" records, each ending in NUL
// and nothing at all when no file matches. It strips the prefix and returns the
// paths sorted and without duplicates; a record without the prefix is an error,
// never a path quietly left out.
func parseGrepFiles(out []byte, rev string) ([]string, error) {
	prefix := rev + ":"
	records := strings.Split(string(out), "\x00")
	if n := len(records); records[n-1] == "" {
		records = records[:n-1] // the NUL that ends the last record
	}
	paths := make([]string, 0, len(records))
	for i, record := range records {
		path, ok := strings.CutPrefix(record, prefix)
		if !ok {
			return nil, fmt.Errorf("parsing git grep -l -z record %d: does not begin with %q", i+1, prefix)
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}
