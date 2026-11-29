// Command town-metrics is the plugin's entry point, built into the program
// plugin.md's [execution] block names; plugin.md beside it is the schedule and
// the contract. The hour has one implementation, `gt metrics run`, so this
// program hands its process to that command rather than carrying a second copy
// of the work (gt-hg64t).
//
// The runner starts a plugin's binary in the plugin's own directory inside the
// town with GT_TOWN_ROOT set (gt-tpg0p.1). The hour's record lands in the town
// that directory resolves to, so this program names that town before the
// handoff and refuses a run where the two disagree.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/workspace"
)

func main() {
	os.Exit(runner{
		lookPath: exec.LookPath,
		exec:     syscall.Exec,
		townRoot: func() (string, error) {
			return resolveTown(workspace.FindFromCwdOrError, os.Getenv, filepath.Abs)
		},
	}.run(os.Environ(), os.Stderr))
}

// runner carries the seams a unit test replaces: lookPath answers without a
// PATH, exec records the call instead of ending the test process, and townRoot
// names the town the hour writes to.
type runner struct {
	lookPath func(string) (string, error)
	exec     func(path string, argv, env []string) error
	townRoot func() (string, error)
}

// run replaces this process with `gt metrics run`, passing the census path the
// child writes its bd calls to, and returns the process status only when the
// exec could not start. The child counts its bd calls in its own process, so
// only the path handed over here makes them reach the daemon's census; without
// it the hour's calls are counted and written nowhere (gt-mwnz2a). A gt that is
// not on PATH fails the hour rather than skipping it, because a skipped run
// reads as a clean hour that appended nothing, and an hour placed in no town is
// the same silent record.
func (r runner) run(env []string, stderr io.Writer) int {
	town, err := r.townRoot()
	if err != nil {
		fmt.Fprintf(stderr, "town-metrics: cannot name the town: %v\n", err)
		return 1
	}
	path, err := r.lookPath("gt")
	if err != nil {
		fmt.Fprintf(stderr, "town-metrics: cannot find gt: %v\n", err)
		return 1
	}
	argv := []string{"gt", "metrics", "run", "--census-path", dispatch.PluginCensusPath(town, "town-metrics")}
	// A real exec returns only when it failed.
	if err := r.exec(path, argv, env); err != nil {
		fmt.Fprintf(stderr, "town-metrics: cannot exec %s: %v\n", path, err)
		return 1
	}
	return 0
}

// resolveTown names the town the hour writes to: the one this process resolves,
// which is the one `gt metrics run` resolves from the same directory and
// environment. The runner's contract names that town twice, as the plugin's
// directory and as GT_TOWN_ROOT, so a pair that disagrees fails here rather
// than let the record land in a town the runner never promised. abs makes a
// hand run's relative GT_TOWN_ROOT absolute, since a cwd that cannot be read
// leaves the two paths no way to be compared.
func resolveTown(resolve func() (string, error), getenv func(string) string, abs func(string) (string, error)) (string, error) {
	town, err := resolve()
	if err != nil {
		return "", err
	}
	fromEnv := getenv("GT_TOWN_ROOT")
	if fromEnv == "" {
		return town, nil
	}
	envTown, err := abs(fromEnv)
	if err != nil {
		return "", fmt.Errorf("resolving GT_TOWN_ROOT %q: %w", fromEnv, err)
	}
	if !sameTown(envTown, town) {
		return "", fmt.Errorf("the plugin directory is in town %q but GT_TOWN_ROOT names %q", town, fromEnv)
	}
	return town, nil
}

// sameTown reports whether two absolute paths name one directory with symlinks
// followed, since the daemon and a hand run reach the same town by different
// routes whenever either route is a link. A path that cannot be resolved names
// no town, so the pair is refused rather than passed as placed.
func sameTown(a, b string) bool {
	resolvedA, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	resolvedB, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return resolvedA == resolvedB
}
