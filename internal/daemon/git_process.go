package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/guard"
)

// noGitRunningIn returns Pass when the process table under procDir holds no git
// process working in repo or below it, Fail when one does, and Unknown when
// the table or a relevant entry cannot be read.
func noGitRunningIn(procDir, repo string) guard.Result {
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return guard.Unknown(fmt.Errorf("listing process table %s: %w", procDir, err))
	}
	base := resolvePath(repo)
	for _, entry := range entries {
		pid := entry.Name()
		if !allDigits(pid) {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procDir, pid, "comm"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return guard.Unknown(fmt.Errorf("reading comm for pid %s: %w", pid, err))
		}
		name := strings.TrimSpace(string(comm))
		if name != "git" && !strings.HasPrefix(name, "git-") {
			continue
		}
		target, err := os.Readlink(filepath.Join(procDir, pid, "cwd"))
		if err != nil {
			return guard.Unknown(fmt.Errorf("reading cwd for git pid %s: %w", pid, err))
		}
		rel, err := filepath.Rel(base, resolvePath(target))
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return guard.Fail(fmt.Sprintf("git process %s is working in %s", pid, repo))
		}
	}
	return guard.Pass()
}

// resolvePath resolves symlinks in p, returning p unchanged when it cannot be
// resolved.
func resolvePath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}
