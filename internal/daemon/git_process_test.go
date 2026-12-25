package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fakeProc describes one entry under a fake process table. Empty comm and cwd
// leave that file or link absent; commIsDir and cwdIsFile make those entries
// unreadable without relying on file permissions.
type fakeProc struct {
	name      string
	comm      string
	commIsDir bool
	cwd       string // key into the test's directories, "" for absent cwd
	cwdIsFile bool
}

func writeFakeProcess(t *testing.T, procDir string, p fakeProc, dirs map[string]string) {
	t.Helper()
	dir := filepath.Join(procDir, p.name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating process entry %s: %v", p.name, err)
	}
	switch {
	case p.commIsDir:
		if err := os.Mkdir(filepath.Join(dir, "comm"), 0o755); err != nil {
			t.Fatalf("creating comm directory for %s: %v", p.name, err)
		}
	case p.comm != "":
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(p.comm), 0o644); err != nil {
			t.Fatalf("writing comm for %s: %v", p.name, err)
		}
	}
	switch {
	case p.cwdIsFile:
		if err := os.WriteFile(filepath.Join(dir, "cwd"), []byte("not a link"), 0o644); err != nil {
			t.Fatalf("writing cwd file for %s: %v", p.name, err)
		}
	case p.cwd != "":
		if err := os.Symlink(dirs[p.cwd], filepath.Join(dir, "cwd")); err != nil {
			t.Fatalf("linking cwd for %s: %v", p.name, err)
		}
	}
}

// TestNoGitRunningIn covers Pass, Fail and Unknown for noGitRunningIn.
func TestNoGitRunningIn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		procs []fakeProc
		want  string
	}{
		{"git in repository", []fakeProc{{name: "101", comm: "git\n", cwd: "repo"}}, "fail"},
		{"git in subdirectory", []fakeProc{{name: "102", comm: "git\n", cwd: "sub"}}, "fail"},
		{"git-remote-https in subdirectory", []fakeProc{{name: "103", comm: "git-remote-https\n", cwd: "sub"}}, "fail"},
		{"git in another directory", []fakeProc{{name: "104", comm: "git\n", cwd: "elsewhere"}}, "pass"},
		{"non-git process in repository", []fakeProc{{name: "105", comm: "bash\n", cwd: "repo"}}, "pass"},
		{"git in sibling sharing name prefix", []fakeProc{{name: "106", comm: "git\n", cwd: "sibling"}}, "pass"},
		{"git with cwd as a regular file", []fakeProc{{name: "107", comm: "git\n", cwdIsFile: true}}, "unknown"},
		{"git with no cwd link", []fakeProc{{name: "108", comm: "git\n"}}, "unknown"},
		{"comm is a directory", []fakeProc{{name: "109", commIsDir: true, cwd: "repo"}}, "unknown"},
		{"entry with no comm is skipped", []fakeProc{{name: "110", cwd: "repo"}}, "pass"},
		{"non-pid entry is skipped", []fakeProc{{name: "self", comm: "git\n", cwd: "repo"}}, "pass"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dirs := map[string]string{
				"repo":      filepath.Join(root, "repo"),
				"sub":       filepath.Join(root, "repo", "sub"),
				"elsewhere": filepath.Join(root, "elsewhere"),
				"sibling":   filepath.Join(root, "repo-sibling"),
			}
			for _, dir := range dirs {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatalf("creating %s: %v", dir, err)
				}
			}
			procDir := filepath.Join(root, "proc")
			if err := os.MkdirAll(procDir, 0o755); err != nil {
				t.Fatalf("creating procDir: %v", err)
			}
			for _, p := range tt.procs {
				writeFakeProcess(t, procDir, p, dirs)
			}
			got := noGitRunningIn(procDir, dirs["repo"])
			if got.IsPass() != (tt.want == "pass") || got.IsFail() != (tt.want == "fail") || got.IsUnknown() != (tt.want == "unknown") {
				t.Errorf("noGitRunningIn(procDir, %q) = %s, want %s", dirs["repo"], got, tt.want)
			}
		})
	}
	t.Run("missing procDir is Unknown", func(t *testing.T) {
		t.Parallel()
		got := noGitRunningIn(filepath.Join(t.TempDir(), "absent"), t.TempDir())
		if !got.IsUnknown() {
			t.Fatalf("noGitRunningIn on a missing procDir = %s, want unknown", got)
		}
		if !errors.Is(got.Err(), os.ErrNotExist) {
			t.Fatalf("noGitRunningIn on a missing procDir error = %v, want os.ErrNotExist", got.Err())
		}
	})
}
