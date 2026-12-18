//go:build unix

package deployerreissue

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// marker is in fetched bytes and in a fetcher's error; no error may hold it.
const marker = "s3cret-control-token"

const kubeconfigText = "apiVersion: v1 token=" + marker

// old is the content of a file that must survive a refused fetch.
const old = "previous-credential " + marker

func fetchKubeconfig(context.Context) ([]byte, error) { return []byte(kubeconfigText), nil }

// testDir is a fresh directory in 0700, owned by the running user.
func testDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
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

func TestFetchRefusesExistingPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		link         bool
		targetExists bool
	}{
		{"existing file", false, false},
		{"symlink to an existing file", true, true},
		{"symlink to a missing file", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := testDir(t)
			path := filepath.Join(dir, breakGlassFileName)
			target := filepath.Join(dir, "target")
			switch {
			case !c.link:
				if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if c.targetExists {
					if err := os.WriteFile(target, []byte(old), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			fetch := func(context.Context) ([]byte, error) {
				t.Error("the fetcher ran over an existing path")
				return []byte(kubeconfigText), nil
			}
			_, err := Fetch(t.Context(), fetch, dir)
			if err == nil {
				t.Fatal("Fetch succeeded over an existing path")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("Fetch error %q, want a refusal naming %s", err, path)
			}
			if strings.Contains(err.Error(), old) || strings.Contains(err.Error(), marker) {
				t.Errorf("error %q holds the existing content", err)
			}
			switch {
			case !c.link:
				if got, rerr := os.ReadFile(path); rerr != nil || string(got) != old {
					t.Errorf("existing file now holds %q (%v), want it untouched", got, rerr)
				}
			case c.targetExists:
				if got, rerr := os.ReadFile(target); rerr != nil || string(got) != old {
					t.Errorf("symlink target now holds %q (%v), want it untouched", got, rerr)
				}
			default:
				if !absent(target) {
					t.Error("a missing symlink target was created through the link")
				}
			}
		})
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

func TestFetchEmptyCredentialLeavesNoFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	_, err := Fetch(t.Context(), func(context.Context) ([]byte, error) { return nil, nil }, dir)
	if !errors.Is(err, errEmptyCredential) {
		t.Errorf("Fetch of an empty credential = %v, want %q", err, errEmptyCredential)
	}
	if !absent(filepath.Join(dir, breakGlassFileName)) {
		t.Error("credential file left after an empty fetch")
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
		want    string
	}{
		{"matching owner and 0700 accepted", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.uid = os.Getuid()
			return testDir(t), fe
		}, false, ""},
		{"mode 0600 refused", func(t *testing.T) (string, fetchEnv) {
			dir := filepath.Join(t.TempDir(), "mode0600")
			if err := os.Mkdir(dir, 0o600); err != nil {
				t.Fatal(err)
			}
			return dir, osEnv()
		}, true, "not 0700"},
		{"different owner refused", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.owner = func(fs.FileInfo) (int, bool) { return os.Getuid() + 1, true }
			return testDir(t), fe
		}, true, "owned by uid"},
		{"unknown owner refused", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.owner = func(fs.FileInfo) (int, bool) { return -1, false }
			return testDir(t), fe
		}, true, "owned by uid"},
		{"directory swapped after the check refused", func(t *testing.T) (string, fetchEnv) {
			other := testDir(t)
			fe := osEnv()
			fe.openRoot = func(string) (*os.Root, error) { return os.OpenRoot(other) }
			return testDir(t), fe
		}, true, "changed"},
		{"directory stat failure refused", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.statDir = func(*os.File) (fs.FileInfo, error) { return nil, errors.New("stat unavailable") }
			return testDir(t), fe
		}, true, "reading the break-glass directory"},
		{"openRoot failure refused", func(t *testing.T) (string, fetchEnv) {
			fe := osEnv()
			fe.openRoot = func(string) (*os.Root, error) { return nil, errors.New("root unavailable") }
			return testDir(t), fe
		}, true, "root unavailable"},
		{"closed root refused", func(t *testing.T) (string, fetchEnv) {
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
		}, true, "reading the break-glass root"},
		{"missing refused", func(t *testing.T) (string, fetchEnv) {
			return filepath.Join(t.TempDir(), "absent"), osEnv()
		}, true, ""},
		{"not a directory refused", func(t *testing.T) (string, fetchEnv) {
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return file, osEnv()
		}, true, ""},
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
				if c.want != "" && !strings.Contains(err.Error(), c.want) {
					t.Errorf("fetchWith error %q, want it to carry %q", err, c.want)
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

func TestFetchRefusesSymlinkDirByOpen(t *testing.T) {
	t.Parallel()
	target := testDir(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, err := Fetch(t.Context(), fetchKubeconfig, link)
	if err == nil {
		t.Fatal("Fetch through a symlink succeeded, want the open's refusal")
	}
	var pe *fs.PathError
	if !errors.As(err, &pe) || pe.Op != "open" || pe.Path != link {
		t.Errorf("Fetch through a symlink = %v, want an open PathError naming %s", err, link)
	}
	if !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("Fetch through a symlink = %v, want ELOOP or ENOTDIR", err)
	}
	if !absent(filepath.Join(target, breakGlassFileName)) {
		t.Error("credential file created through the directory symlink")
	}
}

func TestFetchPanicRemovesFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	var got any
	func() {
		defer func() { got = recover() }()
		_, err := Fetch(t.Context(), func(context.Context) ([]byte, error) {
			panic("fetcher panic " + marker)
		}, dir)
		t.Errorf("Fetch returned %v, want a panic", err)
	}()
	err, ok := got.(error)
	if !ok || !errors.Is(err, errPanicked) {
		t.Fatalf("recovered a value that is not the fixed panic error %q", errPanicked)
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("panic error %q holds the marker", err)
	}
	if !absent(filepath.Join(dir, breakGlassFileName)) {
		t.Error("credential file left after a panic")
	}
}

func TestFetchPanicReportsFailedRemoval(t *testing.T) {
	t.Parallel()
	cannotUnlink := errors.New("cannot unlink")
	fe := osEnv()
	fe.remove = func(*os.Root, string) error { return cannotUnlink }
	var got any
	func() {
		defer func() { got = recover() }()
		_, _ = fetchWith(t.Context(), fe, func(context.Context) ([]byte, error) {
			panic("fetcher panic " + marker)
		}, testDir(t))
	}()
	err, ok := got.(error)
	if !ok || !errors.Is(err, errPanicked) || !errors.Is(err, cannotUnlink) {
		t.Fatalf("recovered a value that is not the fixed panic error carrying the removal error")
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("panic error %q holds the marker", err)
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

func TestCloseIgnoresMissingFile(t *testing.T) {
	t.Parallel()
	fe := osEnv()
	fe.remove = func(*os.Root, string) error { return fs.ErrNotExist }
	bg, err := fetchWith(t.Context(), fe, fetchKubeconfig, testDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := bg.Close(); err != nil {
		t.Errorf("Close of an already-gone file = %v, want nil", err)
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
