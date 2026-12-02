package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	eventOldA = `{"id":"a","at":"2026-12-01T11:00:00Z","level":"info","key":"k","title":"old a","text":""}`
	eventNewA = `{"id":"a","at":"2026-12-01T11:30:00Z","level":"info","key":"k","title":"new a","text":""}`
	eventC    = `{"id":"c","at":"2026-12-01T11:20:00Z","level":"warn","key":"k","title":"c","text":""}`
	eventX    = `{"id":"x","at":"2026-12-01T11:00:00Z","level":"info","key":"k","title":"x","text":""}`
	eventY    = `{"id":"y","at":"2026-12-01T12:00:00Z","level":"info","key":"k","title":"y","text":""}`
)

// priorEventLines holds the old a and c lines, a blank line, a line that does
// not parse, a line with no id, and a null line. Only the first and third
// lines survive a fold.
const priorEventLines = eventOldA + "\n" +
	"not json\n" +
	"\n" +
	`{"at":"2026-12-01T11:10:00Z","level":"info","key":"k","title":"no id","text":""}` + "\n" +
	"null\n" +
	eventC + "\n"

func TestFoldEventLines(t *testing.T) {
	t.Parallel()
	at := func(hour, minute int) time.Time { return time.Date(2026, 12, 1, hour, minute, 0, 0, time.UTC) }
	cases := []struct {
		name    string
		data    string
		add     []Alert
		want    string
		wantErr bool
	}{
		{
			name: "new alerts are added oldest first",
			data: "",
			add: []Alert{
				{ID: "y", At: at(12, 0), Level: "info", Key: "k", Title: "y"},
				{ID: "x", At: at(11, 0), Level: "info", Key: "k", Title: "x"},
			},
			want: eventX + "\n" + eventY + "\n",
		},
		{
			name: "a repeated id keeps the added alert when it is newer",
			data: priorEventLines,
			add:  []Alert{{ID: "a", At: at(11, 30), Level: "info", Key: "k", Title: "new a"}},
			want: eventC + "\n" + eventNewA + "\n",
		},
		{
			name: "a repeated id keeps the line when the added alert is older",
			data: priorEventLines,
			add:  []Alert{{ID: "a", At: at(10, 0), Level: "info", Key: "k", Title: "stale a"}},
			want: eventOldA + "\n" + eventC + "\n",
		},
		{
			name: "lines that do not parse, have no id or are blank are dropped",
			data: priorEventLines,
			want: eventOldA + "\n" + eventC + "\n",
		},
		{
			name: "a kept line without a trailing newline gains one",
			data: `{"id":"a","at":"2026-12-01T11:00:00Z","title":"old a"}`,
			want: `{"id":"a","at":"2026-12-01T11:00:00Z","title":"old a"}` + "\n",
		},
		{
			name: "no data and no alerts give no data",
			data: "",
			want: "",
		},
		{
			name:    "an added alert with no id is refused",
			data:    priorEventLines,
			add:     []Alert{{At: at(12, 0), Title: "no id"}},
			wantErr: true,
		},
		{
			name:    "an added alert with a zero time is refused",
			data:    priorEventLines,
			add:     []Alert{{ID: "z", Title: "no time"}},
			wantErr: true,
		},
		{
			name:    "an added alert whose time cannot encode is refused",
			data:    priorEventLines,
			add:     []Alert{{ID: "z", At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := foldEventLines([]byte(tc.data), tc.add)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("foldEventLines: no error, want one; got %q", got)
				}
				if len(got) != 0 {
					t.Errorf("foldEventLines: returned data with an error: %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("foldEventLines: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("foldEventLines:\n got %q\nwant %q", got, tc.want)
			}
		})
	}

	t.Run("only the last 100 lines remain", func(t *testing.T) {
		t.Parallel()
		base := at(0, 0)
		var data strings.Builder
		for i := range 100 {
			fmt.Fprintf(&data, `{"id":"n%03d","at":"%s","title":"t"}`+"\n",
				i, base.Add(time.Duration(i)*time.Minute).Format(time.RFC3339))
		}
		newest := Alert{ID: "new", At: base.Add(200 * time.Minute), Title: "new"}
		got, err := foldEventLines([]byte(data.String()), []Alert{newest})
		if err != nil {
			t.Fatalf("foldEventLines: %v", err)
		}
		lines := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
		if len(lines) != 100 {
			t.Fatalf("foldEventLines kept %d lines, want 100", len(lines))
		}
		var first, last Alert
		if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
			t.Fatalf("first line does not parse: %v", err)
		}
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
			t.Fatalf("last line does not parse: %v", err)
		}
		if first.ID != "n001" {
			t.Errorf("first kept line is %s, want n001 (n000 is the oldest and drops)", first.ID)
		}
		if last.ID != "new" {
			t.Errorf("last kept line is %s, want new (the newest added alert)", last.ID)
		}
	})
}

func TestAppendEvents(t *testing.T) {
	t.Parallel()
	alert := func(id string, hour int) Alert {
		return Alert{ID: id, At: time.Date(2026, 12, 1, hour, 0, 0, 0, time.UTC), Level: "info", Key: "k", Title: id}
	}
	line := func(tb testing.TB, id string, hour int) string {
		tb.Helper()
		b, err := json.Marshal(alert(id, hour))
		if err != nil {
			tb.Fatalf("marshal alert %s: %v", id, err)
		}
		return string(b) + "\n"
	}
	priorFile := func(tb testing.TB, path, content string) {
		tb.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			tb.Fatalf("write %s: %v", path, err)
		}
	}
	wantFile := func(tb testing.TB, path, want string) {
		tb.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			tb.Fatalf("read %s: %v", path, err)
		}
		if string(got) != want {
			tb.Errorf("%s:\n got %q\nwant %q", path, got, want)
		}
	}
	refused := func(tb testing.TB, path, prior string, alerts []Alert) {
		tb.Helper()
		priorFile(tb, path, prior)
		if err := AppendEvents(path, alerts); err == nil {
			tb.Fatalf("AppendEvents(%s): no error", path)
		}
		wantFile(tb, path, prior)
	}

	t.Run("a first append creates the file and a second keeps the first lines", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		if err := AppendEvents(path, []Alert{alert("a", 11)}); err != nil {
			t.Fatalf("first AppendEvents: %v", err)
		}
		wantFile(t, path, line(t, "a", 11))
		if err := AppendEvents(path, []Alert{alert("b", 12)}); err != nil {
			t.Fatalf("second AppendEvents: %v", err)
		}
		wantFile(t, path, line(t, "a", 11)+line(t, "b", 12))
	})

	t.Run("no alerts writes nothing", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "sub", "events.jsonl")
		if err := AppendEvents(path, nil); err != nil {
			t.Fatalf("AppendEvents: %v", err)
		}
		if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("AppendEvents made %s with no alerts to write: %v", filepath.Dir(path), err)
		}
	})

	t.Run("a directory that cannot be made is refused", func(t *testing.T) {
		t.Parallel()
		blocker := filepath.Join(t.TempDir(), "blocker")
		priorFile(t, blocker, "keep")
		if err := AppendEvents(filepath.Join(blocker, "sub", "events.jsonl"), []Alert{alert("a", 11)}); err == nil {
			t.Fatal("AppendEvents: no error when the directory cannot be made")
		}
		wantFile(t, blocker, "keep")
	})

	t.Run("a file that cannot be read is refused", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatalf("make a directory at the path: %v", err)
		}
		if err := AppendEvents(path, []Alert{alert("a", 11)}); err == nil {
			t.Fatal("AppendEvents: no error when the path is a directory")
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			t.Errorf("AppendEvents changed the directory at the path: %v", err)
		}
	})

	t.Run("a fold error leaves the file unchanged", func(t *testing.T) {
		t.Parallel()
		refused(t, filepath.Join(t.TempDir(), "events.jsonl"), line(t, "a", 11), []Alert{{Title: "no id"}})
	})

	t.Run("a failed write leaves the file unchanged", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), strings.Repeat("n", 250))
		refused(t, path, line(t, "a", 11), []Alert{alert("b", 12)})
	})
}

func TestReadEvents(t *testing.T) {
	t.Parallel()

	t.Run("good lines come back in file order and bad lines are skipped", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		noID := `{"at":"2026-12-01T11:10:00Z","title":"no id"}`
		data := eventY + "\nnot json\n\n" + noID + "\nnull\n" + eventX + "\n"
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		got, err := ReadEvents(path)
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if len(got) != 2 || got[0].ID != "y" || got[1].ID != "x" {
			t.Errorf("ReadEvents returned %d alerts, want y then x", len(got))
		}
	})

	t.Run("only the last 100 alerts are returned", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		var data strings.Builder
		for i := range 105 {
			fmt.Fprintf(&data, `{"id":"n%03d","title":"t"}`+"\n", i)
		}
		if err := os.WriteFile(path, []byte(data.String()), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		got, err := ReadEvents(path)
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if len(got) != 100 || got[0].ID != "n005" || got[99].ID != "n104" {
			t.Errorf("ReadEvents returned %d alerts, want the 100 from n005 to n104", len(got))
		}
	})

	t.Run("a missing file has no alerts and no error", func(t *testing.T) {
		t.Parallel()
		got, err := ReadEvents(filepath.Join(t.TempDir(), "absent.jsonl"))
		if err != nil || len(got) != 0 {
			t.Errorf("ReadEvents on a missing file: %d alerts, error %v; want none and no error", len(got), err)
		}
	})

	t.Run("a path that cannot be read is an error", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "events.jsonl")
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatalf("make a directory at the path: %v", err)
		}
		if _, err := ReadEvents(path); err == nil {
			t.Error("ReadEvents on a directory: no error")
		}
	})
}
