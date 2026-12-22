//go:build unix

package peopleeater

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	keyTestPath   = "/etc/peopleeater/operator.key"
	keyTestUID    = 1000
	keyTestSecret = "operator-key-do-not-leak"
)

// keyTestInfo is the fs.FileInfo the fake open handle's Stat returns: its mode, and what Sys() returns.
type keyTestInfo struct {
	mode fs.FileMode
	sys  any
}

func (i keyTestInfo) Name() string       { return "operator.key" }
func (i keyTestInfo) Size() int64        { return 0 }
func (i keyTestInfo) Mode() fs.FileMode  { return i.mode }
func (i keyTestInfo) ModTime() time.Time { return time.Time{} }
func (i keyTestInfo) IsDir() bool        { return i.mode.IsDir() }
func (i keyTestInfo) Sys() any           { return i.sys }

// keyTestRegular is a file with mode, owned by uid, as a host stat reports it.
func keyTestRegular(mode fs.FileMode, uid uint32) keyTestInfo {
	return keyTestInfo{mode: mode, sys: &syscall.Stat_t{Uid: uid}}
}

// keyTestFile is the file the fake filesystem holds at keyTestPath: what Open returns, and what
// the open handle stats and reads. noHandle makes Open return a nil handle with no error.
type keyTestFile struct {
	info     fs.FileInfo
	openErr  error
	noHandle bool
	statErr  error
	data     []byte
	readErr  error
}

// keyTestHandle is the open file the fake Open returns.
type keyTestHandle struct {
	info    fs.FileInfo
	statErr error
	io.Reader
}

func (h keyTestHandle) Stat() (fs.FileInfo, error) { return h.info, h.statErr }
func (keyTestHandle) Close() error                 { return nil }

// keyTestReadErr is a reader whose every read fails.
type keyTestReadErr struct{ err error }

func (r keyTestReadErr) Read([]byte) (int, error) { return 0, r.err }

// keyFS is a KeyFS over the fake file, whose running user is keyTestUID.
func (f keyTestFile) keyFS() KeyFS {
	return KeyFS{
		Open: func(string) (KeyFile, error) {
			switch {
			case f.openErr != nil:
				return nil, f.openErr
			case f.noHandle:
				return nil, nil
			}
			var r io.Reader = bytes.NewReader(f.data)
			if f.readErr != nil {
				r = keyTestReadErr{f.readErr}
			}
			return keyTestHandle{info: f.info, statErr: f.statErr, Reader: r}, nil
		},
		Euid: func() int { return keyTestUID },
	}
}

type keyTestCase struct {
	name string
	file keyTestFile
}

// unsafeKeyTestCases is every file ReadOperatorKey must refuse. Each file holds the secret
// wherever it can, so an error that echoed its contents would show.
func unsafeKeyTestCases() []keyTestCase {
	secret := []byte(keyTestSecret + "\n")
	return []keyTestCase{
		{"a failed open", keyTestFile{openErr: errors.New("permission denied"), data: secret}},
		{"a symlink", keyTestFile{openErr: errOperatorKeySymlink, data: secret}},
		{"a nil file handle", keyTestFile{noHandle: true, data: secret}},
		{"a failed Stat", keyTestFile{info: keyTestRegular(0o600, keyTestUID), statErr: errors.New("i/o error"), data: secret}},
		{"Stat with no file info", keyTestFile{data: secret}},
		{"a directory", keyTestFile{info: keyTestRegular(fs.ModeDir|0o600, keyTestUID)}},
		{"mode 0640", keyTestFile{info: keyTestRegular(0o640, keyTestUID), data: secret}},
		{"mode 0400", keyTestFile{info: keyTestRegular(0o400, keyTestUID), data: secret}},
		{"mode 0600 with the setuid bit", keyTestFile{info: keyTestRegular(fs.ModeSetuid|0o600, keyTestUID), data: secret}},
		{"a file owned by another uid", keyTestFile{info: keyTestRegular(0o600, keyTestUID+1), data: secret}},
		{"Sys() of another type", keyTestFile{info: keyTestInfo{mode: 0o600, sys: "not a stat"}, data: secret}},
		{"a nil Sys()", keyTestFile{info: keyTestInfo{mode: 0o600}, data: secret}},
		{"a failed read", keyTestFile{info: keyTestRegular(0o600, keyTestUID), readErr: errors.New("i/o error"), data: secret}},
		{"a file over 512 bytes", keyTestFile{info: keyTestRegular(0o600, keyTestUID), data: []byte(keyTestSecret + strings.Repeat(" ", 512))}},
		{"an empty file", keyTestFile{info: keyTestRegular(0o600, keyTestUID)}},
		{"a file of only whitespace", keyTestFile{info: keyTestRegular(0o600, keyTestUID), data: []byte(" \t\r\n")}},
	}
}

func TestOperatorKeyReturnsTrimmedKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"a regular 0600 file owned by Euid returns its key", []byte(keyTestSecret), keyTestSecret},
		{"surrounding whitespace is trimmed", []byte(" \t" + keyTestSecret + "\r\n"), keyTestSecret},
		{"a key of exactly 512 bytes is accepted", []byte(strings.Repeat("x", 512)), strings.Repeat("x", 512)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := keyTestFile{info: keyTestRegular(0o600, keyTestUID), data: tc.data}
			got, err := f.keyFS().ReadOperatorKey(keyTestPath)
			if err != nil {
				t.Fatalf("ReadOperatorKey(%s): %v", keyTestPath, err)
			}
			if got != tc.want {
				t.Errorf("ReadOperatorKey(%s) = %q, want %q", keyTestPath, got, tc.want)
			}
		})
	}
}

func TestOperatorKeyRefusesUnsafeFile(t *testing.T) {
	t.Parallel()
	for _, tc := range unsafeKeyTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, err := tc.file.keyFS().ReadOperatorKey(keyTestPath)
			if err == nil {
				t.Fatalf("ReadOperatorKey(%s) returned a %d-byte key, want an error", keyTestPath, len(key))
			}
			if !strings.Contains(err.Error(), keyTestPath) {
				t.Errorf("ReadOperatorKey(%s) error %q does not name the path", keyTestPath, err)
			}
		})
	}
}

func TestOperatorKeyErrorNeverNamesKey(t *testing.T) {
	t.Parallel()
	for _, tc := range unsafeKeyTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.file.keyFS().ReadOperatorKey(keyTestPath)
			if err != nil && strings.Contains(err.Error(), keyTestSecret) {
				t.Errorf("ReadOperatorKey(%s) error carries the key", keyTestPath)
			}
		})
	}
}

// TestOperatorKeyOSKeyFSReadsRealFiles runs the production wiring on real files in a temp
// directory: a symlink must be refused, not followed to its 0600 target.
func TestOperatorKeyOSKeyFSReadsRealFiles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mode    fs.FileMode
		symlink bool
		missing bool
		wantErr bool
	}{
		{"a real 0600 file the process owns is read", 0o600, false, false, false},
		{"a real 0640 file is refused", 0o640, false, false, true},
		{"a symlink to a real 0600 file is refused", 0o600, true, false, true},
		{"a path that does not exist fails at the open", 0o600, false, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			target := filepath.Join(dir, "target.key")
			if err := os.WriteFile(target, []byte(keyTestSecret+"\n"), 0o600); err != nil {
				t.Fatalf("write %s: %v", target, err)
			}
			if err := os.Chmod(target, tc.mode); err != nil {
				t.Fatalf("chmod %s: %v", target, err)
			}
			path := target
			if tc.symlink {
				path = filepath.Join(dir, "link.key")
				if err := os.Symlink(target, path); err != nil {
					t.Fatalf("symlink %s: %v", path, err)
				}
			}
			if tc.missing {
				path = filepath.Join(dir, "absent.key")
			}
			got, err := OSKeyFS().ReadOperatorKey(path)
			if tc.missing && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("ReadOperatorKey(%s) error %v, want one wrapping fs.ErrNotExist", path, err)
			}
			switch {
			case tc.wantErr && err == nil:
				t.Fatalf("ReadOperatorKey(%s) returned a key, want an error", path)
			case tc.wantErr && !strings.Contains(err.Error(), path):
				t.Errorf("ReadOperatorKey(%s) error %q does not name the path", path, err)
			case !tc.wantErr && err != nil:
				t.Fatalf("ReadOperatorKey(%s): %v", path, err)
			case !tc.wantErr && got != keyTestSecret:
				t.Errorf("ReadOperatorKey(%s) = %q, want %q", path, got, keyTestSecret)
			}
		})
	}
}
