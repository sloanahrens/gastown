package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err)
	}
}

func lockPaths(repo string) []string {
	g := filepath.Join(repo, ".git")
	return []string{
		filepath.Join(g, "HEAD.lock"), filepath.Join(g, "config.lock"),
		filepath.Join(g, "refs", "heads", "main.lock"),
		filepath.Join(g, "refs", "remotes", "origin", "main.lock"),
	}
}

func plantLock(t *testing.T, path string, age time.Duration) {
	must(t, os.MkdirAll(filepath.Dir(path), 0755))
	must(t, os.WriteFile(path, []byte("lock\n"), 0644))
	if age > 0 {
		when := time.Now().Add(-age)
		must(t, os.Chtimes(path, when, when))
	}
}

func TestJSONLBackupClearsAbandonedGitLocks(t *testing.T) {
	t.Parallel()

	t.Run("clears old locks and keeps a fresh one", func(t *testing.T) {
		t.Parallel()
		d, _ := partialExportDaemon(t, &partialExportFaults{})
		repo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo
		paths := lockPaths(repo)
		fresh := filepath.Join(repo, ".git", "refs", "heads", "feature.lock")
		plantLock(t, fresh, 0)
		for _, p := range paths {
			plantLock(t, p, 2*gitIndexLockGracePeriod)
		}
		var buf strings.Builder
		d.logger = log.New(&buf, "", 0)
		d.syncJsonlGitBackup()
		for _, p := range paths {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("old lock %s present: %v", p, err)
			}
			if !strings.Contains(buf.String(), "cleared stale "+p) {
				t.Errorf("log missing cleared %s: %q", p, buf.String())
			}
		}
		if _, err := os.Lstat(fresh); err != nil {
			t.Errorf("fresh lock %s removed: %v", fresh, err)
		}
	})
	t.Run("logs an unremovable lock and clears the rest", func(t *testing.T) {
		t.Parallel()
		d, _ := partialExportDaemon(t, &partialExportFaults{})
		repo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo
		paths := lockPaths(repo)
		head := paths[0]
		must(t, os.MkdirAll(filepath.Join(head, "keep"), 0755))
		must(t, os.Chtimes(head, time.Now().Add(-2*gitIndexLockGracePeriod), time.Now().Add(-2*gitIndexLockGracePeriod)))
		for _, p := range paths[1:] {
			plantLock(t, p, 2*gitIndexLockGracePeriod)
		}
		var buf strings.Builder
		d.logger = log.New(&buf, "", 0)
		d.syncJsonlGitBackup()
		if _, err := os.Lstat(head); err != nil {
			t.Errorf("unremovable HEAD.lock gone: %v", err)
		}
		if !strings.Contains(buf.String(), "could not remove "+head) {
			t.Errorf("log missing failed remove %s: %q", head, buf.String())
		}
		for _, p := range paths[1:] {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("old lock %s present: %v", p, err)
			}
		}
		if got := backupSubjects(t, d, repo); len(got) < 2 {
			t.Errorf("subjects = %q; want a new commit", got)
		}
	})
	t.Run("leaves locks under a .dolt path element", func(t *testing.T) {
		t.Parallel()
		d, _ := partialExportDaemon(t, &partialExportFaults{})
		repo := d.patrolConfig.Patrols.JsonlGitBackup.GitRepo
		doltRepo := filepath.Join(filepath.Dir(repo), ".dolt", "repo")
		d.patrolConfig.Patrols.JsonlGitBackup.GitRepo = doltRepo
		head := lockPaths(doltRepo)[0]
		plantLock(t, head, 2*gitIndexLockGracePeriod)
		var buf strings.Builder
		d.logger = log.New(&buf, "", 0)
		d.syncJsonlGitBackup()
		if _, err := os.Lstat(head); err != nil {
			t.Errorf("lock under .dolt gone: %v", err)
		}
		if !strings.Contains(buf.String(), ".dolt directory") {
			t.Errorf("log missing .dolt refusal: %q", buf.String())
		}
	})
}
