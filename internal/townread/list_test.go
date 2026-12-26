package townread

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestListNames(t *testing.T) {
	t.Parallel()
	want := []string{"gate-logs", "verdicts", "polecat-prompts"}
	if got := ListNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ListNames() = %v, want %v", got, want)
	}
}

func chtimes(t *testing.T, path string, tm time.Time) {
	t.Helper()
	if err := os.Chtimes(path, tm, tm); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func mkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestListEachFolderOrdered(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name string
		args []string
		rel  string
	}{
		{"gate-logs", []string{"gastown"}, ".runtime/gate-logs/gastown"},
		{"verdicts", []string{"gastown"}, ".runtime/landings/verdicts/gastown"},
		{"verdicts", []string{"gastown", "gt-abc"}, ".runtime/landings/verdicts/gastown/gt-abc"},
		{"polecat-prompts", nil, ".runtime/polecat-prompts"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(append([]string{tt.name}, tt.args...), " "), func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			dir := filepath.Join(town, filepath.FromSlash(tt.rel))
			for name, content := range map[string]string{"a.log": "SECRET-A", "b.log": "SECRET-B", "c.log": "SECRET-C"} {
				writeContent(t, filepath.Join(dir, name), content)
			}
			chtimes(t, filepath.Join(dir, "a.log"), t0)
			chtimes(t, filepath.Join(dir, "c.log"), t0)
			chtimes(t, filepath.Join(dir, "b.log"), t0.Add(time.Minute))
			var buf bytes.Buffer
			if err := List(&buf, town, tt.name, tt.args, 10, nil); err != nil {
				t.Fatalf("List error: %v", err)
			}
			tm := t0.Format(time.RFC3339)
			want := fmt.Sprintf("%s\t8\ta.log\n%s\t8\tc.log\n%s\t8\tb.log\n", tm, tm, t0.Add(time.Minute).Format(time.RFC3339))
			if got := buf.String(); got != want {
				t.Fatalf("List wrote %q, want %q", got, want)
			}
			if strings.Contains(buf.String(), "SECRET") {
				t.Fatalf("List leaked file contents: %q", buf.String())
			}
		})
	}
}

func TestListMarksDirAndSymlink(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := filepath.Join(town, ".runtime", "polecat-prompts")
	writeFile(t, filepath.Join(dir, "real"))
	mkdirAll(t, filepath.Join(dir, "sub"))
	symlinkAt(t, filepath.Join(dir, "link"), filepath.Join(dir, "real"))
	var buf bytes.Buffer
	if err := List(&buf, town, "polecat-prompts", nil, 10, nil); err != nil {
		t.Fatalf("List error: %v", err)
	}
	out := buf.String()
	if strings.Count(out, "\n") != 3 || !strings.Contains(out, "\treal\n") || !strings.Contains(out, "\tsub/\n") || !strings.Contains(out, "\tlink@\n") {
		t.Fatalf("List wrote %q, want real, sub/ and link@ entries", out)
	}
}

func TestListMatchesAndTails(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	dir := filepath.Join(town, ".runtime", "polecat-prompts")
	t0 := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for i, name := range []string{"a", "b", "c"} {
		path := filepath.Join(dir, name)
		writeContent(t, path, "xxxx")
		chtimes(t, path, t0.Add(time.Duration(i)*time.Minute))
	}
	lines := []string{
		fmt.Sprintf("%s\t4\ta", t0.Format(time.RFC3339)),
		fmt.Sprintf("%s\t4\tb", t0.Add(time.Minute).Format(time.RFC3339)),
		fmt.Sprintf("%s\t4\tc", t0.Add(2*time.Minute).Format(time.RFC3339)),
	}
	tests := []struct {
		label string
		tail  int
		match *regexp.Regexp
		want  []string
	}{
		{"match", 10, regexp.MustCompile(`\t[bc]$`), lines[1:]},
		{"tail", 2, nil, lines[1:]},
		{"match and tail", 1, regexp.MustCompile(`\tc$`), lines[2:]},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			if err := List(&buf, town, "polecat-prompts", nil, tt.tail, tt.match); err != nil {
				t.Fatalf("List error: %v", err)
			}
			want := strings.Join(tt.want, "\n") + "\n"
			if got := buf.String(); got != want {
				t.Fatalf("List wrote %q, want %q", got, want)
			}
		})
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

func TestListWriteError(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeFile(t, filepath.Join(town, ".runtime", "polecat-prompts", "a"))
	err := List(errWriter{}, town, "polecat-prompts", nil, 10, nil)
	if err == nil || !strings.Contains(err.Error(), "write refused") {
		t.Fatalf("List error = %v, want write refused", err)
	}
}

type fakeDirEntry struct {
	name string
	err  error
}

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return false }
func (e fakeDirEntry) Type() os.FileMode          { return 0 }
func (e fakeDirEntry) Info() (os.FileInfo, error) { return nil, e.err }

func TestListRefusals(t *testing.T) {
	t.Parallel()
	setupPrompts := func(t *testing.T, town string) {
		mkdirAll(t, filepath.Join(town, ".runtime", "polecat-prompts"))
	}
	tests := []struct {
		label, name string
		args        []string
		tail        int
		emptyTown   bool
		setup       func(t *testing.T, town string)
		readDir     func(string) ([]os.DirEntry, error)
		wantErr     string
	}{
		{"unknown name", "unknown", nil, 10, false, nil, nil, `unknown name "unknown"; known names: gate-logs, verdicts, polecat-prompts`},
		{"too few args", "gate-logs", nil, 10, false, nil, nil, "takes 1 arg, got 0"},
		{"too many args", "verdicts", []string{"gastown", "gt-a", "x"}, 10, false, nil, nil, "takes 1 or 2 args, got 3"},
		{"bad argument", "gate-logs", []string{"bad/arg"}, 10, false, nil, nil, "byte outside A-Za-z0-9._-"},
		{"overlong arg", "gate-logs", []string{strings.Repeat("a", 256)}, 10, false, func(t *testing.T, town string) {
			mkdirAll(t, filepath.Join(town, ".runtime", "gate-logs"))
		}, nil, "file name too long"},
		{"empty town", "polecat-prompts", nil, 10, true, nil, nil, "empty town root"},
		{"tail low", "polecat-prompts", nil, 0, false, nil, nil, "tail 0 outside 1-5000"},
		{"tail high", "polecat-prompts", nil, 5001, false, nil, nil, "tail 5001 outside 1-5000"},
		{"missing folder", "gate-logs", []string{"gastown"}, 10, false, nil, nil, "missing folder"},
		{"symlinked component", "gate-logs", []string{"gastown"}, 10, false, func(t *testing.T, town string) {
			symlinkAt(t, filepath.Join(town, ".runtime", "gate-logs"), t.TempDir())
		}, nil, "is a symlink"},
		{"target not a directory", "gate-logs", []string{"gastown"}, 10, false, func(t *testing.T, town string) {
			writeFile(t, filepath.Join(town, ".runtime", "gate-logs", "gastown"))
		}, nil, "is not a directory"},
		{"failed directory read", "polecat-prompts", nil, 10, false, setupPrompts, func(string) ([]os.DirEntry, error) {
			return nil, errors.New("read refused")
		}, "read refused"},
		{"failed entry stat", "polecat-prompts", nil, 10, false, setupPrompts, func(string) ([]os.DirEntry, error) {
			return []os.DirEntry{fakeDirEntry{name: "bad", err: errors.New("stat refused")}}, nil
		}, "stat refused"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			var town string
			if !tt.emptyTown {
				town = t.TempDir()
				if tt.setup != nil {
					tt.setup(t, town)
				}
			}
			var buf bytes.Buffer
			var err error
			if tt.readDir != nil {
				err = list(&buf, town, tt.name, tt.args, tt.tail, nil, tt.readDir)
			} else {
				err = List(&buf, town, tt.name, tt.args, tt.tail, nil)
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if buf.Len() != 0 {
				t.Fatalf("wrote %q, want no output", buf.String())
			}
		})
	}
}

func TestListEmptyFolder(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	mkdirAll(t, filepath.Join(town, ".runtime", "polecat-prompts"))
	var buf bytes.Buffer
	if err := List(&buf, town, "polecat-prompts", nil, 10, nil); err != nil {
		t.Fatalf("List error: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("List wrote %q, want nothing", buf.String())
	}
}

func TestListSkipsVanishedEntry(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	path := filepath.Join(town, ".runtime", "polecat-prompts", "real")
	writeContent(t, path, "abcd")
	t0 := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	chtimes(t, path, t0)
	read := func(dir string) ([]os.DirEntry, error) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		return append(ents, fakeDirEntry{name: "gone", err: fmt.Errorf("stat gone: %w", os.ErrNotExist)}), nil
	}
	var buf bytes.Buffer
	if err := list(&buf, town, "polecat-prompts", nil, 10, nil, read); err != nil {
		t.Fatalf("List error: %v", err)
	}
	want := fmt.Sprintf("%s\t4\treal\n", t0.Format(time.RFC3339))
	if got := buf.String(); got != want {
		t.Fatalf("List wrote %q, want %q", got, want)
	}
}
