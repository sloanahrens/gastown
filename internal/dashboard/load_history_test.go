package dashboard

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// priorLoadHistory has a line one second older than the window, a line exactly
// on the window's edge, a line that does not parse, a blank line, a line whose
// load is not a number and two recent lines.
const priorLoadHistory = `{"at":"2026-11-30T11:59:59Z","load":0.2}
{"at":"2026-11-30T12:00:00Z","load":0.4}
not json

{"at":"2026-12-01T11:00:00Z","load":"high"}
{"at":"2026-12-01T11:30:00Z","load":0.7}
`

func TestFoldLoadHistory(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const sample = `{"at":"2026-12-01T12:00:00Z","load":1.5}` + "\n"
	cases := []struct {
		name    string
		data    string
		at      time.Time
		load    float64
		want    string
		wantErr bool
	}{
		{
			name: "lines older than 24 hours and lines that do not parse are dropped, and the sample is last",
			data: priorLoadHistory,
			at:   at,
			load: 1.5,
			want: `{"at":"2026-11-30T12:00:00Z","load":0.4}
{"at":"2026-12-01T11:30:00Z","load":0.7}
` + sample,
		},
		{
			name: "a line exactly 24 hours old is kept",
			data: `{"at":"2026-11-30T12:00:00Z","load":0.4}` + "\n",
			at:   at,
			load: 1.5,
			want: `{"at":"2026-11-30T12:00:00Z","load":0.4}` + "\n" + sample,
		},
		{
			name: "a line kept without a trailing newline gains one",
			data: `{"at":"2026-12-01T11:30:00Z","load":0.7}`,
			at:   at,
			load: 1.5,
			want: `{"at":"2026-12-01T11:30:00Z","load":0.7}` + "\n" + sample,
		},
		{
			name: "a history of only old lines keeps the sample alone",
			data: `{"at":"2026-11-29T00:00:00Z","load":0.1}` + "\n",
			at:   at,
			load: 1.5,
			want: sample,
		},
		{
			name: "empty data gives the new line alone",
			data: "",
			at:   at,
			load: 1.5,
			want: sample,
		},
		{
			name:    "zero instant is refused",
			data:    priorLoadHistory,
			at:      time.Time{},
			load:    1.5,
			wantErr: true,
		},
		{
			name:    "NaN load is refused, since it does not encode",
			data:    priorLoadHistory,
			at:      at,
			load:    math.NaN(),
			wantErr: true,
		},
		{
			name:    "instant outside years 0 to 9999 is refused, since it does not encode",
			data:    priorLoadHistory,
			at:      time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
			load:    1.5,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := foldLoadHistory([]byte(tc.data), tc.at, tc.load)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("foldLoadHistory returned %q and no error; want a refusal", got)
				}
				if got != nil {
					t.Fatalf("foldLoadHistory returned %q with its error; want no data", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("foldLoadHistory: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("foldLoadHistory =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestAppendLoadSample writes through a real directory: a first append makes the
// directory and the file, and a second keeps the first line. Each refusal leaves
// the tree it was given exactly as it was.
func TestAppendLoadSample(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const first = `{"at":"2026-12-01T12:00:00Z","load":1.5}` + "\n"
	const second = `{"at":"2026-12-01T12:05:00Z","load":0.9}` + "\n"

	t.Run("first append creates the directory and file, a second keeps the first line", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "nested", "load", "history.jsonl")
		if err := AppendLoadSample(path, at, 1.5); err != nil {
			t.Fatalf("first AppendLoadSample: %v", err)
		}
		if got := readHistoryFile(t, path); got != first {
			t.Fatalf("after the first append the file holds\n%s\nwant\n%s", got, first)
		}
		if err := AppendLoadSample(path, at.Add(5*time.Minute), 0.9); err != nil {
			t.Fatalf("second AppendLoadSample: %v", err)
		}
		if got := readHistoryFile(t, path); got != first+second {
			t.Fatalf("after the second append the file holds\n%s\nwant\n%s", got, first+second)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0644 {
			t.Fatalf("history file mode = %v; want 0644", mode)
		}
	})

	refusals := []struct {
		name  string
		setup func(t *testing.T, dir string) string
		at    time.Time
	}{
		{
			name: "a file where the directory should be is refused and nothing is written",
			setup: func(t *testing.T, dir string) string {
				blocker := filepath.Join(dir, "blocker")
				writeHistoryFile(t, blocker, "keep")
				return filepath.Join(blocker, "history.jsonl")
			},
			at: at,
		},
		{
			name: "a directory where the history file should be is refused and not overwritten",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "history.jsonl")
				if err := os.Mkdir(path, 0755); err != nil {
					t.Fatal(err)
				}
				return path
			},
			at: at,
		},
		{
			name: "a sample with no time is refused and the history keeps its lines",
			setup: func(t *testing.T, dir string) string {
				path := filepath.Join(dir, "history.jsonl")
				writeHistoryFile(t, path, priorLoadHistory)
				return path
			},
			at: time.Time{},
		},
		{
			name: "a history name with no room for a temporary name beside it is refused",
			setup: func(t *testing.T, dir string) string {
				return filepath.Join(dir, strings.Repeat("h", 250))
			},
			at: at,
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := tc.setup(t, dir)
			before := historyTree(t, dir)
			if err := AppendLoadSample(path, tc.at, 1.5); err == nil {
				t.Fatal("AppendLoadSample returned nil; want a refusal")
			}
			if after := historyTree(t, dir); !reflect.DeepEqual(after, before) {
				t.Fatalf("the tree changed on refusal:\n%v\nwant\n%v", after, before)
			}
		})
	}
}

// readHistoryFile returns the content of the history file at path.
func readHistoryFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return string(data)
}

// writeHistoryFile writes content to path, a file the test sets up.
func writeHistoryFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// historyTree maps each path under root, relative to it, to its content, with
// "dir" for a directory, so a test can compare the whole tree before and after.
func historyTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			tree[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		tree[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
