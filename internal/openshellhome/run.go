package openshellhome

import (
	"errors"
	"fmt"
	"io"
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
	getenv  func(key string) string
	environ func() []string
	stderr  io.Writer
}

// Run execs the real openshell CLI on a writable mirror of $XDG_CONFIG_HOME/openshell,
// changing only the child's XDG_CONFIG_HOME. On failure it prints the error and returns 1.
func Run(args []string) int {
	return runner{
		exec:    syscall.Exec,
		prepare: prepareMirror,
		getenv:  os.Getenv,
		environ: os.Environ,
		stderr:  os.Stderr,
	}.run(args)
}

func (r runner) run(args []string) int {
	src := filepath.Join(r.getenv("XDG_CONFIG_HOME"), "openshell")
	if err := r.prepare(src, mirrorTree); err != nil {
		fmt.Fprintln(r.stderr, err)
		return 1
	}
	argv := append([]string{realCLI}, args...)
	err := r.exec(realCLI, argv, mirrorEnv(r.environ(), mirrorHome))
	if err == nil { // syscall.Exec returns only on failure
		err = errors.New("returned without replacing the process")
	}
	fmt.Fprintf(r.stderr, "openshellhome: exec %s: %v\n", realCLI, err)
	return 1
}

// prepareMirror creates the mirror home, which Prepare needs to exist, then the mirror under it.
func prepareMirror(src, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return fmt.Errorf("openshellhome: create %s: %w", filepath.Dir(dest), err)
	}
	return Prepare(src, dest)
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
