package presubmit

import "strings"

// redBaseTestTimeout bounds the test binary of one base run, so a new test that hangs on the base commit fails the run in two minutes instead of go test's default ten (gt-8clymx). The recorded redbase walls of the last 12 landings were 31 to 73 seconds with the build included, and 608 seconds for the one hang, so no clean run reaches it.
const redBaseTestTimeout = "120s"

// RedBaseGoArgs returns the go test arguments that run the named tests in the package directory dir (gt-ujs5bz). The -run expression is the anchored alternation of the names, so it matches those tests and no others, and the package argument is "./" followed by dir, or "." for the root directory. The -timeout bounds the test binary (redBaseTestTimeout), so a hang ends in go test's timed-out panic. No names gives nil, since there is nothing to run.
func RedBaseGoArgs(dir string, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	pkg := "./" + dir
	if dir == "." {
		pkg = "."
	}
	return []string{"test", "-json", "-run", "^(" + strings.Join(names, "|") + ")$", "-count=1", "-timeout", redBaseTestTimeout, pkg}
}
