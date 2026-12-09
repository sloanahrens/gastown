package git

import (
	"fmt"
	"slices"
	"strings"
)

// GrepFilesAtRev lists the tracked files in rev's tree that hold any of needles
// as a fixed string, sorted and without duplicates, with one `git grep -l -z -F`
// and each needle the argument of its own -e. It refuses before running git on
// an empty rev, no needle, an empty needle, and a needle holding a newline or
// NUL. Exit status 1 is git grep's "no match" and yields an empty list; any
// other failure is an error naming the command and wrapping the cause.
//
// --end-of-options keeps a rev beginning with "-" from reading as an option, as
// -e does for a needle, and -z keeps a path with a space, quote or newline one
// record.
func (g *Git) GrepFilesAtRev(rev string, needles ...string) ([]string, error) {
	if rev == "" {
		return nil, fmt.Errorf("git grep: no revision given")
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
	out, err := g.runOutput(append(args, "--end-of-options", rev)...)
	if err != nil {
		if exitCode(err) == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("git grep -l -z -F %s: %w", rev, err)
	}
	return parseGrepFiles([]byte(out), rev)
}

// parseGrepFiles reads the -z listing GrepFilesAtRev runs: one "<rev>:<path>"
// record per matching file, each ending in NUL, and nothing when none matches.
// It strips the "<rev>:" prefix and returns the paths sorted and without
// duplicates. A record that does not begin with the prefix is an error, never a
// path quietly left out: the caller reads the list as every file holding its
// needle.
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
