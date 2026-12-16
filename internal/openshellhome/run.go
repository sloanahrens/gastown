package openshellhome

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	mirrorHome = "/tmp/gt-openshell-home"
	mirrorTree = mirrorHome + "/openshell"
	realCLI    = "/usr/local/libexec/openshell"
)

// runner holds the seams Run uses, so tests drive each branch without exec-ing.
type runner struct {
	exec    func(argv0 string, argv, envv []string) error
	prepare func(src, dest string) error
	stat    func(name string) (fs.FileInfo, error)
	getenv  func(key string) string
	environ func() []string
	stderr  io.Writer
}

// Run execs the real openshell CLI on a writable mirror of $XDG_CONFIG_HOME/openshell,
// changing only the child's XDG_CONFIG_HOME. With no config folder, or when the mirror
// cannot be prepared, it execs the CLI with the environment unchanged. On failure it returns 1.
func Run(args []string) int {
	return runner{
		exec:    syscall.Exec,
		prepare: func(src, dest string) error { return prepareMirror(mirrorHome, os.Getuid(), src, dest) },
		stat:    os.Stat,
		getenv:  os.Getenv,
		environ: os.Environ,
		stderr:  os.Stderr,
	}.run(args)
}

func (r runner) run(args []string) int {
	env := r.environ()
	if r.useMirror() {
		env = mirrorEnv(env, mirrorHome)
	}
	argv := append([]string{realCLI}, args...)
	err := r.exec(realCLI, argv, env)
	if err == nil { // syscall.Exec returns only on failure
		err = errors.New("returned without replacing the process")
	}
	fmt.Fprintf(r.stderr, "openshellhome: exec %s: %v\n", realCLI, err)
	return 1
}

// useMirror prepares the mirror and reports whether the child should run on it. An empty
// XDG_CONFIG_HOME or a missing folder passes through silently; a failed Prepare prints one line.
func (r runner) useMirror() bool {
	xdg := r.getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		return false
	}
	src := filepath.Join(xdg, "openshell")
	if _, err := r.stat(src); errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err := r.prepare(src, mirrorTree); err != nil {
		fmt.Fprintf(r.stderr, "%v; running %s with the unchanged environment\n", err, realCLI)
		return false
	}
	return true
}

// prepareMirror checks the mirror home, which Prepare needs to exist, then makes the mirror under it.
func prepareMirror(home string, uid int, src, dest string) error {
	if err := checkHome(home, uid); err != nil {
		return err
	}
	return Prepare(src, dest)
}

// checkHome makes home with mode 0700, or accepts an existing one only when it is a
// directory, not a link, owned by uid with no group or other bits. home sits at a fixed
// path under world-writable /tmp, so another user may have made it first.
func checkHome(home string, uid int) error {
	err := os.Mkdir(home, 0700)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("openshellhome: create %s: %w", home, err)
	}
	info, err := os.Lstat(home)
	if err != nil || !trustedHome(info, uid) {
		return errors.Join(err, fmt.Errorf("openshellhome: refuse mirror home %s: want a directory, not a link, owned by uid %d with no group or other bits", home, uid))
	}
	return nil
}

// trustedHome reports whether info, from Lstat, is a directory owned by uid with no group or other bits.
func trustedHome(info fs.FileInfo, uid int) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm()&0077 == 0 && st.Uid == uint32(uid)
}

// mirrorEnv returns env with XDG_CONFIG_HOME set to home; every other entry is kept.
func mirrorEnv(env []string, home string) []string {
	var out []string
	for _, kv := range env {
		if !strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			out = append(out, kv)
		}
	}
	return append(out, "XDG_CONFIG_HOME="+home)
}
