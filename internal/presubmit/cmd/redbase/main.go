// Command redbase runs the red-on-base check of the landing gate. The gate runs it in
// the checkout of the branch being landed: it judges the tests the branch adds or changes against
// the merge base, and exits with the code presubmit.RedBaseExit returns. All decisions live in
// internal/presubmit; this file only wires the real operations into it.
package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/steveyegge/gastown/internal/presubmit"
)

func main() {
	read := func(dir, path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
	}
	check := func(base, dir string, out io.Writer) (bool, error) {
		return redBaseCheck(base, dir, out, gitIn, read, presubmit.RedBaseRunCheck, func(dir string) error { return os.MkdirAll(dir, 0o750) })
	}
	os.Exit(presubmit.RedBaseExit(os.Args[1:], os.Stdout, os.Stderr, presubmit.RedBaseStableDir(os.TempDir(), os.Getuid(), redBaseStableFS{lstat: os.Lstat}), os.RemoveAll, check))
}

// redBaseCheck runs the red-on-base check over the candidate checkout: fewer than two landing merges take the whole-range check in the working directory, and two or more add a detached worktree per member under dir and check each against its first parent with git and reads bound to it and its red-base tree in a sibling directory outside it.
func redBaseCheck(base, dir string, out io.Writer, git func(string, []string) ([]byte, error), read func(string, string) ([]byte, error), runCheck func(presubmit.RedBaseAdapters, string, string, io.Writer) (bool, error), mkdir presubmit.RedBaseMkdir) (bool, error) {
	adapt := func(d string) presubmit.RedBaseAdapters {
		return presubmit.RedBaseAdapters{
			Git:    func(args []string) ([]byte, error) { return git(d, args) },
			Read:   func(path string) ([]byte, error) { return read(d, path) },
			Mkdir:  mkdir,
			Write:  func(path string, data []byte) error { return os.WriteFile(path, data, 0o600) },
			GoTest: goOutput,
		}
	}
	members, err := presubmit.RedBaseMembers(adapt("").Git, base)
	if err != nil {
		return false, err
	}
	if len(members) < 2 {
		return runCheck(adapt(""), base, dir, out)
	}
	at := func(commit string) (string, func() error, error) {
		tree := filepath.Join(dir, "landing-"+commit)
		if _, err := git("", []string{"worktree", "add", "--detach", "--end-of-options", tree, commit}); err != nil {
			return "", nil, err
		}
		return tree, func() error {
			_, err := git("", []string{"worktree", "remove", "--force", "--end-of-options", tree})
			return err
		}, nil
	}
	check := func(worktree, memberBase string) (bool, error) {
		baseDir := filepath.Join(filepath.Dir(worktree), "base-"+filepath.Base(worktree))
		if err := mkdir(baseDir); err != nil {
			return false, err
		}
		return runCheck(adapt(worktree), memberBase, baseDir, out)
	}
	return presubmit.RedBaseEachMember(members, at, check, out)
}

// redBaseStableFS is the real filesystem RedBaseStableDir uses.
type redBaseStableFS struct {
	lstat func(string) (os.FileInfo, error) // os.Lstat in production; a test injects a fake
}

func (redBaseStableFS) RemoveAll(path string) error { return os.RemoveAll(path) }

func (redBaseStableFS) MkdirAll(path string, mode os.FileMode) error {
	return os.MkdirAll(path, mode)
}

func (fs redBaseStableFS) Lstat(path string) (out presubmit.RedBaseStableInfo, err error) {
	info, err := fs.lstat(path)
	if err != nil {
		return
	}
	uid := -1 // a file whose owner the platform does not report matches no caller
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		uid = int(st.Uid) //nolint:gosec // G115: uid_t is 32-bit, and on a 32-bit target this conversion wraps exactly as os.Getuid does, so the two ids still compare equal
	}
	out = presubmit.RedBaseStableInfo{Dir: info.IsDir(), Symlink: info.Mode()&os.ModeSymlink != 0, Uid: uid, Perm: info.Mode().Perm()}
	return
}

// gitIn runs git in dir, or in the working directory when dir is empty. Standard error reaches the terminal; only standard output is returned, never echoed into an error, since captured output can hold a secret.
func gitIn(dir string, args []string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	return cmd.Output()
}

// goOutput runs the go command in dir. Standard error reaches the terminal, and its output and error
// go through presubmit.RedBaseGoResult, which tells a run that failed its tests from one that did
// not run.
func goOutput(dir string, args []string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return presubmit.RedBaseGoResult(out, err)
}
