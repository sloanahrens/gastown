package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	// reissueCADirMode lets gt-deployer traverse the directory that holds the CA.
	reissueCADirMode os.FileMode = 0o755
	// reissueCAFileMode lets gt-deployer read the CA: it is a certificate with no key.
	reissueCAFileMode os.FileMode = 0o644
)

// placeClusterCA writes ca to <parent>/<name>/ca.crt in a fresh directory and returns the file's path and a cleanup that removes both.
// Errors are fixed text around the OS error; none carries ca.
func placeClusterCA(open func(name string, flag int, perm os.FileMode) (*os.File, error), parent, name string, ca []byte) (path string, cleanup func(), err error) {
	dir := filepath.Join(parent, name)
	path = filepath.Join(dir, "ca.crt")
	if err := os.Mkdir(dir, reissueCADirMode); err != nil { //nolint:gosec // G301: gt-deployer must traverse the CA directory
		return "", nil, fmt.Errorf("make the CA directory: %w", err)
	}
	if err := os.Chmod(dir, reissueCADirMode); err != nil {
		_ = os.Remove(dir)
		return "", nil, fmt.Errorf("make the CA directory: %w", err)
	}
	cleanup = func() {
		_ = os.Remove(path)
		_ = os.Remove(dir)
	}
	f, err := open(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, reissueCAFileMode)
	if err != nil {
		// The file is not ours (open failed, or O_EXCL found one), so only the directory goes.
		_ = os.Remove(dir)
		return "", nil, fmt.Errorf("create the CA file: %w", err)
	}
	_, writeErr := f.Write(ca)
	chmodErr := f.Chmod(reissueCAFileMode)
	closeErr := f.Close()
	if err := errors.Join(writeErr, chmodErr, closeErr); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("write the CA file: %w", err)
	}
	return path, cleanup, nil
}
