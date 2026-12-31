package mactests

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
)

// ExecRunner runs one process in dir with env (nil inherits the caller's environment) and returns its stdout.
func ExecRunner(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	return cmd.Output()
}

var versionCommitRE = regexp.MustCompile(`(?m)^gt version \S+ \([^:)]*: (?:[^@)\s]*@)?([0-9a-fA-F]{4,64})\)$`)

// VersionCommit returns the commit printed by `gt version`, or an error when the output names none.
func VersionCommit(out string) (string, error) {
	m := versionCommitRE.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("gt version output has no commit")
	}
	return m[1], nil
}

// validCommit reports whether commit is a 4 to 64 character hex sha, the form Checkout accepts.
func validCommit(commit string) bool {
	return len(commit) >= 4 && len(commit) <= 64 && strings.Trim(commit, "0123456789abcdefABCDEF") == ""
}

// Main runs gt-mac-tests and returns its exit status: 0 when every listed test passed or the commit was already recorded, 2 for a usage error, 1 otherwise.
func Main(ctx context.Context, args []string, stderr io.Writer, run EnvRunner) int {
	fs := flag.NewFlagSet("gt-mac-tests", flag.ContinueOnError)
	fs.SetOutput(stderr)
	gt, sha, repo := fs.String("gt", "", "gt binary whose version names the commit"), fs.String("sha", "", "commit sha for a run by hand"), fs.String("repo", "", "repository URL")
	dir, list, goBin := fs.String("dir", "", "work directory"), fs.String("list", "", "test list file"), fs.String("go", "", "go binary path")
	if fs.Parse(args) != nil || fs.NArg() != 0 || (*gt == "") == (*sha == "") || *repo == "" || *dir == "" || *goBin == "" || (*sha != "" && !validCommit(*sha)) {
		fmt.Fprintln(stderr, "usage: gt-mac-tests --gt <path> | --sha <sha> --repo <url> --dir <dir> [--list <file>] --go <path>")
		return 2
	}
	commit := *sha
	if *gt != "" {
		out, err := run(ctx, "", nil, *gt, "version")
		if err == nil {
			commit, err = VersionCommit(string(out))
		}
		if err != nil {
			fmt.Fprintf(stderr, "gt-mac-tests: %v\n", err)
			return 1
		}
	}
	if ok, err := Run(ctx, commit, *repo, *dir, *list, *goBin, run); err != nil || !ok {
		if err != nil {
			fmt.Fprintf(stderr, "gt-mac-tests: %v\n", err)
		}
		return 1
	}
	return 0
}
