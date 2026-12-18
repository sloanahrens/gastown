package deployerreissue

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// credText is the admin kubeconfig every row fetches. No error may hold it.
const credText = "apiVersion: v1 token=s3cret-control-token"

func fetchCred(context.Context) ([]byte, error) { return []byte(credText), nil }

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
	bg, err := Fetch(t.Context(), fetchCred, dir)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if bg.Path() != filepath.Join(dir, credentialName) {
		t.Errorf("Path() = %s", bg.Path())
	}
	if info, err := os.Lstat(bg.Path()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("credential file Lstat %v (%v), want mode 0600", info, err)
	}
	if got, err := os.ReadFile(bg.Path()); err != nil || string(got) != credText {
		t.Errorf("credential file holds %d bytes (%v), want the %d fetched", len(got), err, len(credText))
	}
}

func TestFetchRefusesExistingFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	path := filepath.Join(dir, credentialName)
	const old = "previous-credential"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(t.Context(), fetchCred, dir); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Fetch error %v, want a refusal naming %s", err, path)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != old {
		t.Errorf("existing file now holds %q (%v), want it untouched", got, err)
	}
}

func TestFetchFailingFetcherLeavesNoFile(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	reject := errors.New("control VM refused the read")
	_, err := Fetch(t.Context(), func(context.Context) ([]byte, error) { return nil, reject }, dir)
	if !errors.Is(err, reject) {
		t.Errorf("Fetch error %v, want the fetcher's", err)
	}
	if !absent(filepath.Join(dir, credentialName)) {
		t.Error("credential file left after a failed fetch")
	}
}

func TestFetchWriteFailureRemovesFile(t *testing.T) {
	t.Parallel()
	boom := errors.New("disk full")
	cannotUnlink := errors.New("cannot unlink")
	cases := []struct {
		name      string
		fault     faultyFile
		removeErr error
		want      string
	}{
		{"write error", faultyFile{writeErr: boom}, nil, "disk full"},
		{"short write", faultyFile{short: true}, nil, "short write"},
		{"close error", faultyFile{closeErr: boom}, nil, "disk full"},
		{"removal error joins", faultyFile{writeErr: boom}, cannotUnlink, "cannot unlink"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := testDir(t)
			env, create := osEnv(), osEnv().create
			env.create = func(name string) (credFile, error) {
				f, err := create(name)
				if err != nil {
					return nil, err
				}
				ff := c.fault
				ff.credFile = f
				return ff, nil
			}
			if c.removeErr != nil {
				env.remove = func(string) error { return c.removeErr }
			}
			if _, err := fetchWith(t.Context(), env, fetchCred, dir); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Fetch error %v, want one carrying %q", err, c.want)
			}
			if c.removeErr == nil && !absent(filepath.Join(dir, credentialName)) {
				t.Error("credential file left after the failed write")
			}
		})
	}
}

func TestFetchCreateErrorIsReturned(t *testing.T) {
	t.Parallel()
	denied := errors.New("permission denied")
	env := osEnv()
	env.create = func(string) (credFile, error) { return nil, denied }
	if _, err := fetchWith(t.Context(), env, fetchCred, testDir(t)); !errors.Is(err, denied) {
		t.Errorf("Fetch error %v, want the create error", err)
	}
}

func TestFetchRefusesUnsafeDirectory(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T) (dir string, uid int){
		"mode 0755": func(t *testing.T) (string, int) {
			dir := testDir(t)
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			return dir, os.Getuid()
		},
		"symlink": func(t *testing.T) (string, int) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(testDir(t), link); err != nil {
				t.Fatal(err)
			}
			return link, os.Getuid()
		},
		"not owned by the user": func(t *testing.T) (string, int) { return testDir(t), os.Getuid() + 1 },
		"missing": func(t *testing.T) (string, int) {
			return filepath.Join(t.TempDir(), "absent"), os.Getuid()
		},
		"not a directory": func(t *testing.T) (string, int) {
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, nil, 0o700); err != nil {
				t.Fatal(err)
			}
			return file, os.Getuid()
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, uid := setup(t)
			env := osEnv()
			env.uid = uid
			if _, err := fetchWith(t.Context(), env, fetchCred, dir); err == nil {
				t.Fatalf("Fetch into a %s succeeded, want refusal", name)
			}
			if _, err := os.Lstat(filepath.Join(dir, credentialName)); err == nil {
				t.Error("credential file created in a refused directory")
			}
		})
	}
}

func TestCloseRemovesFileAndIsIdempotent(t *testing.T) {
	t.Parallel()
	cannotUnlink := errors.New("cannot unlink")
	env := osEnv()
	env.remove = func(string) error { return cannotUnlink }
	bg, err := fetchWith(t.Context(), env, fetchCred, testDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := bg.Close(); !errors.Is(err, cannotUnlink) {
		t.Fatalf("Close with a failing removal: %v, want the removal error", err)
	}
	bg.remove = os.Remove
	if err := bg.Close(); err != nil || !absent(bg.Path()) {
		t.Fatalf("Close retried: %v, file gone %v", err, absent(bg.Path()))
	}
	if err := bg.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestErrorsNeverHoldTheCredential(t *testing.T) {
	t.Parallel()
	dir := testDir(t)
	if _, err := Fetch(t.Context(), fetchCred, dir); err != nil {
		t.Fatal(err)
	}
	_, refused := Fetch(t.Context(), fetchCred, dir)
	rejected := func(context.Context) ([]byte, error) {
		return []byte(credText), errors.New("vm rejected the read")
	}
	_, failed := Fetch(t.Context(), rejected, testDir(t))
	for _, err := range []error{refused, failed} {
		if err == nil || strings.Contains(err.Error(), credText) {
			t.Errorf("error %v, want a refusal that does not hold the credential", err)
		}
	}
}
