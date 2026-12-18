package deployerreissue

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// marker is in fetched bytes and in a fetcher's error; no error may hold it.
const marker = "s3cret-control-token"

const kubeconfigText = "apiVersion: v1 token=" + marker

func fetchKubeconfig(context.Context) ([]byte, error) { return []byte(kubeconfigText), nil }

// testDir is a fresh directory in 0700, owned by the running user.
func testDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func absent(name string) bool {
	_, err := os.Lstat(name)
	return errors.Is(err, fs.ErrNotExist)
}

// faultyFile writes through the real file and fails as its fields say.
type faultyFile struct {
	credFile
	writeErr, closeErr error
	short              bool
}

func (f faultyFile) Write(p []byte) (int, error) {
	switch {
	case f.writeErr != nil:
		return 0, f.writeErr
	case f.short:
		return f.credFile.Write(p[:len(p)-1])
	}
	return f.credFile.Write(p)
}

func (f faultyFile) Close() error {
	if err := f.credFile.Close(); err != nil {
		return err
	}
	return f.closeErr
}

func TestFetchWritesCredentialAt0600(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	bg, err := Fetch(t.Context(), fetchKubeconfig, dir)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if bg.Path() != filepath.Join(dir, breakGlassFileName) {
		t.Errorf("Path() = %s", bg.Path())
	}
	if info, err := os.Lstat(bg.Path()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("credential file Lstat %v (%v), want mode 0600", info, err)
	}
	if got, err := os.ReadFile(bg.Path()); err != nil || string(got) != kubeconfigText {
		t.Errorf("credential file holds %d bytes (%v), want the %d fetched", len(got), err, len(kubeconfigText))
	}
	if err := bg.Close(); err != nil || !absent(bg.Path()) {
		t.Errorf("Close = %v, file gone %v", err, absent(bg.Path()))
	}
}

func TestFetchRefusesExistingFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	path := filepath.Join(dir, breakGlassFileName)
	const old = "previous-credential " + marker
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Fetch(t.Context(), fetchKubeconfig, dir)
	if err == nil {
		t.Fatal("Fetch succeeded over an existing credential")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("Fetch error %q, want a refusal naming %s", err, path)
	}
	if strings.Contains(err.Error(), old) {
		t.Errorf("error %q holds the existing file's content", err)
	}
	if got, rerr := os.ReadFile(path); rerr != nil || string(got) != old {
		t.Errorf("existing file now holds %q (%v), want it untouched", got, rerr)
	}
}

func TestFetchFailingFetcherLeavesNoFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	reject := errors.New("control VM refused: " + marker)
	_, err := Fetch(t.Context(), func(context.Context) ([]byte, error) {
		return []byte(marker), reject
	}, dir)
	if err == nil {
		t.Fatal("Fetch succeeded, want the fixed fetch error")
	}
	if err.Error() != errFetchFailed.Error() || errors.Is(err, reject) {
		t.Errorf("Fetch error %q, want the fixed message %q without the cause", err, errFetchFailed)
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("error %q holds the marker", err)
	}
	if !absent(filepath.Join(dir, breakGlassFileName)) {
		t.Error("credential file left after a failed fetch")
	}
}

func TestFetchWriteFailureRemovesFile(t *testing.T) {
	t.Parallel()
	cause := errors.New("disk full: " + marker)
	cannotUnlink := errors.New("cannot unlink")
	cases := []struct {
		name      string
		fault     faultyFile
		cause     error
		removeErr error
		wantErr   error
		wantText  string
	}{
		{"write error", faultyFile{writeErr: cause}, cause, nil, errWriteFailed, ""},
		{"short write", faultyFile{short: true}, io.ErrShortWrite, nil, errWriteFailed, ""},
		{"close error", faultyFile{closeErr: cause}, cause, nil, errCloseFailed, ""},
		{"removal error joins", faultyFile{writeErr: cause}, cause, cannotUnlink, nil, "cannot unlink"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := testDir(t)
			base := osEnv()
			fe := base
			fe.create = func(root *os.Root, name string) (credFile, error) {
				f, err := base.create(root, name)
				if err != nil {
					return nil, err
				}
				ff := c.fault
				ff.credFile = f
				return ff, nil
			}
			if c.removeErr != nil {
				fe.remove = func(*os.Root, string) error { return c.removeErr }
			}
			_, err := fetchWith(t.Context(), fe, fetchKubeconfig, dir)
			if err == nil {
				t.Fatal("fetchWith succeeded, want a failure")
			}
			if c.wantErr != nil {
				if err.Error() != c.wantErr.Error() || errors.Is(err, c.cause) {
					t.Errorf("fetchWith error %q, want the fixed message %q without the cause", err, c.wantErr)
				}
			}
			if c.wantText != "" && !strings.Contains(err.Error(), c.wantText) {
				t.Errorf("fetchWith error %q, want it to carry %q", err, c.wantText)
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error %q holds the cause's marker", err)
			}
			if c.removeErr == nil && !absent(filepath.Join(dir, breakGlassFileName)) {
				t.Error("credential file left after the failed write")
			}
		})
	}
}

func TestFetchCreateErrorIsReturned(t *testing.T) {
	t.Parallel()
	denied := errors.New("permission denied")
	fe := osEnv()
	fe.create = func(*os.Root, string) (credFile, error) { return nil, denied }
	if _, err := fetchWith(t.Context(), fe, fetchKubeconfig, testDir(t)); !errors.Is(err, denied) {
		t.Errorf("fetchWith error %v, want the create error", err)
	}
}

func TestFetchDirectoryCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		setup   func(t *testing.T) (dir string, fe fetchEnv)
		wantErr bool
	}{
		{"matching owner and 0700 accepted", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.uid = os.Getuid()
			return testDir(t), fe
		}, false},
		{"mode 0755 refused", func(t *testing.T) (string, fetchEnv) {
			dir := testDir(t)
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			return dir, osEnv()
		}, true},
		{"different owner refused", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.uid = os.Getuid() + 1
			return testDir(t), fe
		}, true},
		{"symlink refused", func(t *testing.T) (string, fetchEnv) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(testDir(t), link); err != nil {
				t.Fatal(err)
			}
			return link, osEnv()
		}, true},
		{"unreadable root refused", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.openRoot = func(dir string) (*os.Root, error) {
				root, err := os.OpenRoot(dir)
				if err != nil {
					return nil, err
				}
				if cerr := root.Close(); cerr != nil {
					return nil, cerr
				}
				return root, nil
			}
			return testDir(t), fe
		}, true},
		{"missing refused", func(t *testing.T) (string, fetchEnv) {
			return filepath.Join(t.TempDir(), "absent"), osEnv()
		}, true},
		{"not a directory refused", func(t *testing.T) (string, fetchEnv) {
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, nil, 0o700); err != nil {
				t.Fatal(err)
			}
			return file, osEnv()
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, fe := c.setup(t)
			bg, err := fetchWith(t.Context(), fe, fetchKubeconfig, dir)
			if c.wantErr {
				if err == nil {
					t.Fatalf("fetchWith into a %s succeeded, want refusal", c.name)
				}
				if _, serr := os.Lstat(filepath.Join(dir, breakGlassFileName)); serr == nil {
					t.Error("credential file created in a refused directory")
				}
				return
			}
			if err != nil {
				t.Fatalf("fetchWith: %v", err)
			}
			if err := bg.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if !absent(bg.Path()) {
				t.Error("Close left the credential file")
			}
		})
	}
}

func TestFetchPanicRemovesFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Fetch did not panic")
			}
		}()
		_, err := Fetch(t.Context(), func(context.Context) ([]byte, error) {
			panic("fetcher panic")
		}, dir)
		t.Errorf("Fetch returned %v, want a panic", err)
	}()
	if !absent(filepath.Join(dir, breakGlassFileName)) {
		t.Error("credential file left after a panic")
	}
}

func TestCloseRemovesFileTwice(t *testing.T) {
	t.Parallel()
	cannotUnlink := errors.New("cannot unlink")
	fe := osEnv()
	fe.remove = func(*os.Root, string) error { return cannotUnlink }
	bg, err := fetchWith(t.Context(), fe, fetchKubeconfig, testDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := bg.Close(); !errors.Is(err, cannotUnlink) {
		t.Fatalf("Close with a failing removal: %v, want the removal error", err)
	}
	bg.remove = func(root *os.Root, name string) error { return root.Remove(name) }
	if err := bg.Close(); err != nil {
		t.Fatalf("Close retried: %v", err)
	}
	if !absent(bg.Path()) {
		t.Error("Close left the credential file")
	}
	if err := bg.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestErrorsNeverHoldTheCredential(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	path := filepath.Join(dir, breakGlassFileName)
	if err := os.WriteFile(path, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	_, refused := Fetch(t.Context(), fetchKubeconfig, dir)
	rejected := func(context.Context) ([]byte, error) {
		return []byte(marker), errors.New("vm rejected: " + marker)
	}
	_, failed := Fetch(t.Context(), rejected, testDir(t))
	for _, err := range []error{refused, failed} {
		if err == nil {
			t.Fatal("want an error")
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("error %q holds the marker", err)
		}
	}
}
