package townstate

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSpillFile is a real file whose write, seek or close can fail.
type fakeSpillFile struct {
	*os.File
	writeErr, seekErr, closeErr error
}

func (f *fakeSpillFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}
func (f *fakeSpillFile) Seek(off int64, whence int) (int64, error) {
	if f.seekErr != nil {
		return 0, f.seekErr
	}
	return f.File.Seek(off, whence)
}
func (f *fakeSpillFile) Close() error {
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

// spillOps returns ops whose createTemp makes a file in dir or fails with createErr.
func spillOps(createErr, writeErr, seekErr, closeErr error) townOps {
	return opsWith(func(o *townOps) {
		o.createTemp = func(dir string) (spillFile, error) {
			if createErr != nil {
				return nil, createErr
			}
			f, err := os.CreateTemp(dir, "spill-*")
			if err != nil {
				return nil, err
			}
			return &fakeSpillFile{File: f, writeErr: writeErr, seekErr: seekErr, closeErr: closeErr}, nil
		}
	})
}

// mutableSource reads the current bytes of data on every read.
type mutableSource struct {
	data *[]byte
	off  int
}

func (m *mutableSource) Read(p []byte) (int, error) {
	if m.off >= len(*m.data) {
		return 0, io.EOF
	}
	n := copy(p, (*m.data)[m.off:])
	m.off += n
	return n, nil
}

// TestSpillJSONL: body holds the filtered lines and size their length, unchanged
// by a later line appended, source shortened or line replaced by a token line.
func TestSpillJSONL(t *testing.T) {
	t.Parallel()
	good := `{"pad":"` + strings.Repeat("a", 21) + `"}` + "\n"
	bad := `{"k":"` + flaggedToken + `"}` + "\n"
	data := []byte(good + bad + good)
	want := good + `{"backup_omitted_line":2,"rules":"value:shape"}` + "\n" + good
	s, err := spillOps(nil, nil, nil, nil).spillJSONL(t.TempDir(), &mutableSource{data: &data}, 64, nil)
	if err != nil {
		t.Fatalf("spillJSONL: %v", err)
	}
	got, err := io.ReadAll(s.body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	if string(got) != want || s.size != int64(len(want)) || s.left != 1 || s.total != 3 || len(s.rules) != 1 || s.rules[0] != "value:shape" {
		t.Errorf("spill = %q, %d, %d, %d, %v; want %q, %d, 1, 3, [value:shape]", got, s.size, s.left, s.total, s.rules, want, len(want))
	}
	if n := copy(data, bad); n != len(bad) || len(bad) != len(good) {
		t.Fatalf("token line length %d, replaced line %d", len(bad), len(good))
	}
	data = data[:len(good)]
	data = append(data, []byte(`{"k":"z"}`+"\n")...)
	if _, err := s.body.(io.Seeker).Seek(0, io.SeekStart); err != nil {
		t.Fatalf("seeking body: %v", err)
	}
	again, err := io.ReadAll(s.body)
	if err != nil || string(again) != want || s.size != int64(len(want)) {
		t.Errorf("after changing the source: %q, size %d, error %v; want %q, %d", again, s.size, err, want, len(want))
	}
	if err := s.cleanup(); err != nil {
		t.Errorf("cleanup: %v", err)
	}
}

// TestSpillJSONLErrors: a failed create, read, write or seek returns its error
// and leaves the directory empty.
func TestSpillJSONLErrors(t *testing.T) {
	t.Parallel()
	clean := `{"k":"a"}` + "\n"
	errCreate, errRead := errors.New("create failed"), errors.New("read failed")
	errWrite, errSeek := errors.New("write failed"), errors.New("seek failed")
	cases := []struct {
		name                string
		create, write, seek error
		want                error
		src                 io.Reader
	}{
		{"create fails", errCreate, nil, nil, errCreate, strings.NewReader(clean)},
		{"read fails", nil, nil, nil, errRead, jsonlErrReader{errRead}},
		{"write fails", nil, errWrite, nil, errWrite, strings.NewReader(clean)},
		{"seek fails", nil, nil, errSeek, errSeek, strings.NewReader(clean)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if _, err := spillOps(c.create, c.write, c.seek, nil).spillJSONL(dir, c.src, 64, nil); !errors.Is(err, c.want) {
				t.Errorf("spillJSONL error = %v, want %v", err, c.want)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("directory entries = %v, error %v; want empty", entries, err)
			}
		})
	}
}

// TestSpillJSONLFile: the default seam creates the file inside dir with mode
// 0600, cleanup leaves dir empty, and an empty dir is refused before createTemp.
func TestSpillJSONLFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := (townOps{}).spillJSONL(dir, strings.NewReader(`{"k":"a"}`+"\n"), 64, nil)
	if err != nil {
		t.Fatalf("spillJSONL: %v", err)
	}
	f, ok := s.body.(*os.File)
	if !ok || filepath.Dir(f.Name()) != dir {
		t.Fatalf("body = %T, want a file in %q", s.body, dir)
	}
	if info, err := os.Stat(f.Name()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, error %v; want mode 0600", info, err)
	}
	if err := s.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("after cleanup entries = %v, error %v; want empty", entries, err)
	}
	ops := opsWith(func(o *townOps) {
		o.createTemp = func(string) (spillFile, error) {
			t.Error("createTemp was called for an empty dir")
			return nil, errors.New("must not be called")
		}
	})
	if _, err := ops.spillJSONL("", strings.NewReader(""), 64, nil); err == nil || !strings.Contains(err.Error(), "dir") {
		t.Errorf("empty dir error = %v, want an error naming the dir", err)
	}
}

// TestSpillJSONLCleanup: cleanup returns a close error, a remove error, or both.
func TestSpillJSONLCleanup(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                string
		closeErr, removeErr error
	}{
		{"close fails", errors.New("close failed"), nil},
		{"remove fails", nil, errors.New("remove failed")},
		{"both fail", errors.New("close failed"), errors.New("remove failed")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ops := spillOps(nil, nil, nil, c.closeErr)
			if c.removeErr != nil {
				ops.remove = func(string) error { return c.removeErr }
			}
			s, err := ops.spillJSONL(t.TempDir(), strings.NewReader(`{"k":"a"}`+"\n"), 64, nil)
			if err != nil {
				t.Fatalf("spillJSONL: %v", err)
			}
			err = s.cleanup()
			if c.closeErr != nil && !errors.Is(err, c.closeErr) {
				t.Errorf("cleanup = %v, want %v", err, c.closeErr)
			}
			if c.removeErr != nil && !errors.Is(err, c.removeErr) {
				t.Errorf("cleanup = %v, want %v", err, c.removeErr)
			}
		})
	}
}
