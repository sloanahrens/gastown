package presubmit

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const redBaseStableUID = 1187

var errRedBaseStable = errors.New("refused")
var redBaseStableParent = filepath.Join("/fake-root", "gt-redbase-"+strconv.Itoa(redBaseStableUID))

// redBaseStableFake is the RedBaseStableFS every test here uses: it records each call and the make mode, and returns the canned result (gt-nh8o4f).
type redBaseStableFake struct {
	info                          RedBaseStableInfo
	lstatErr, removeErr, mkdirErr error
	missing                       bool // Lstat says the parent is absent until a make creates it
	log                           []string
	mode                          os.FileMode
}

func (f *redBaseStableFake) Lstat(path string) (RedBaseStableInfo, error) {
	f.log = append(f.log, "Lstat "+path)
	if f.missing {
		return RedBaseStableInfo{}, os.ErrNotExist
	}
	return f.info, f.lstatErr
}
func (f *redBaseStableFake) RemoveAll(path string) error {
	f.log = append(f.log, "RemoveAll "+path)
	return f.removeErr
}
func (f *redBaseStableFake) MkdirAll(path string, mode os.FileMode) error {
	f.log = append(f.log, "MkdirAll "+path)
	f.mode = mode
	f.missing = false
	return f.mkdirErr
}

func redBaseStableBase() string          { return filepath.Join(redBaseStableParent, "base") }
func redBaseStableOK() RedBaseStableInfo { return RedBaseStableInfo{Dir: true, Uid: redBaseStableUID} }

func redBaseStableRun(f *redBaseStableFake) error {
	_, err := RedBaseStableDir("/fake-root", redBaseStableUID, f)("", "")
	return err
}
func redBaseStableFails(t *testing.T, f *redBaseStableFake, want error, path string) {
	t.Helper()
	err := redBaseStableRun(f)
	if !errors.Is(err, want) || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want it to wrap %v and name %q", err, want, path)
	}
}
func redBaseStableRefuses(t *testing.T, info RedBaseStableInfo, want string) {
	t.Helper()
	f := &redBaseStableFake{info: info}
	err := redBaseStableRun(f)
	if err == nil || !strings.Contains(err.Error(), redBaseStableParent) || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want a refusal naming %q and saying %q", err, redBaseStableParent, want)
	}
	if len(f.log) != 1 || f.log[0] != "Lstat "+redBaseStableParent {
		t.Errorf("calls = %v, want only Lstat %s", f.log, redBaseStableParent)
	}
}

func TestRedBaseStableDirReusesPath(t *testing.T) {
	f := &redBaseStableFake{info: redBaseStableOK(), missing: true}
	mkdirTemp := RedBaseStableDir("/fake-root", redBaseStableUID, f)
	first, err := mkdirTemp("", "redbase-*")
	second, err2 := mkdirTemp("/other", "ignored-*")
	if err != nil || err2 != nil {
		t.Fatalf("calls = (%v, %v), want no error", err, err2)
	}
	if first != redBaseStableBase() || second != redBaseStableBase() {
		t.Errorf("paths = %q, %q, want %q on both calls", first, second, redBaseStableBase())
	}
	if f.mode != 0o700 {
		t.Errorf("make mode = %o, want 0700", f.mode)
	}
}
func TestRedBaseStableDirChecksCreatedParent(t *testing.T) {
	f := &redBaseStableFake{info: RedBaseStableInfo{Symlink: true, Uid: redBaseStableUID}, missing: true}
	err := redBaseStableRun(f)
	if err == nil || !strings.Contains(err.Error(), redBaseStableParent) || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("err = %v, want a refusal naming %q as a symlink after the make", err, redBaseStableParent)
	}
	if last := f.log[len(f.log)-1]; last != "Lstat "+redBaseStableParent {
		t.Errorf("calls = %v, want the created parent inspected again last", f.log)
	}
}
func TestRedBaseStableDirRecheckError(t *testing.T) {
	f := &redBaseStableFake{lstatErr: errRedBaseStable, missing: true}
	if err := redBaseStableRun(f); !errors.Is(err, errRedBaseStable) {
		t.Fatalf("err = %v, want %v", err, errRedBaseStable)
	}
}
func TestRedBaseStableDirClearsLeftover(t *testing.T) {
	f := &redBaseStableFake{info: redBaseStableOK()}
	if err := redBaseStableRun(f); err != nil {
		t.Fatalf("call: %v", err)
	}
	base := redBaseStableBase()
	removed, made := slices.Index(f.log, "RemoveAll "+base), slices.Index(f.log, "MkdirAll "+base)
	if removed < 0 || made < 0 || removed > made {
		t.Errorf("calls = %v, want RemoveAll %s before MkdirAll %s", f.log, base, base)
	}
}
func TestRedBaseStableDirSecondCallClearsFirst(t *testing.T) {
	f := &redBaseStableFake{info: redBaseStableOK()}
	mkdirTemp := RedBaseStableDir("/fake-root", redBaseStableUID, f)
	for i := 0; i < 2; i++ {
		if _, err := mkdirTemp("", ""); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if got := slices.Count(f.log, "RemoveAll "+redBaseStableBase()); got != 2 {
		t.Errorf("RemoveAll ran %d times over two calls, want 2", got)
	}
}

func TestRedBaseStableDirRefusesSymlink(t *testing.T) {
	redBaseStableRefuses(t, RedBaseStableInfo{Symlink: true, Uid: redBaseStableUID}, "is a symlink")
}
func TestRedBaseStableDirRefusesForeignOwner(t *testing.T) {
	redBaseStableRefuses(t, RedBaseStableInfo{Dir: true, Uid: redBaseStableUID + 1}, "owned by uid")
}
func TestRedBaseStableDirRefusesNonDirectory(t *testing.T) {
	redBaseStableRefuses(t, RedBaseStableInfo{Uid: redBaseStableUID}, "not a directory")
}
func TestRedBaseStableDirRemoveError(t *testing.T) {
	redBaseStableFails(t, &redBaseStableFake{info: redBaseStableOK(), removeErr: errRedBaseStable}, errRedBaseStable, redBaseStableBase())
}
func TestRedBaseStableDirMkdirError(t *testing.T) {
	redBaseStableFails(t, &redBaseStableFake{info: redBaseStableOK(), mkdirErr: errRedBaseStable}, errRedBaseStable, redBaseStableBase())
}
func TestRedBaseStableDirLstatError(t *testing.T) {
	redBaseStableFails(t, &redBaseStableFake{info: redBaseStableOK(), lstatErr: errRedBaseStable}, errRedBaseStable, redBaseStableParent)
}
