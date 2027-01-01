package townread

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
)

// listedCase is one listed name, its arguments and the path it resolves to.
type listedCase struct {
	name string
	args []string
	rel  string
}

func listedCases() []listedCase {
	return []listedCase{
		{"daemon-log", nil, "daemon/daemon.log"},
		{"daemon-log-rotated", []string{"2026-12-25"}, "daemon/daemon-2026-12-25.log.gz"},
		{"gate-log", []string{"gastown", "gt-abc"}, ".runtime/gate-logs/gastown/gt-abc.log"},
		{"verdict", []string{"gastown", "gt-abc", "0123abcd"}, ".runtime/landings/verdicts/gastown/gt-abc/0123abcd.json"},
		{"landings", []string{"gastown"}, ".runtime/landings/gastown.jsonl"},
		{"reviews", nil, ".runtime/landings/reviews.jsonl"},
		{"plugin-log", []string{"reaper"}, "daemon/plugin-runs/reaper.log"},
		{"gate-runs", nil, ".runtime/metrics/gate-runs.jsonl"},
		{"snapshots", nil, ".runtime/metrics/snapshots.jsonl"},
		{"resources", []string{"2026-12-26"}, ".runtime/metrics/resources/2026-12-26.jsonl"},
		{"routes", nil, ".beads/routes.jsonl"},
		{"respawn-counts", nil, ".runtime/bead-respawn-counts.json"},
		{"bird-report", []string{"dunlin"}, ".runtime/reports/dunlin/daily.html"},
		{"hm-eval", nil, ".runtime/hm-eval.jsonl"},
		{"attention-acks", nil, ".runtime/attention/acks-history.jsonl"},
		{"cloud-check-log", nil, ".runtime/cloud-check/last-run.log"},
	}
}

func TestNames(t *testing.T) {
	t.Parallel()
	var want []string
	for _, c := range listedCases() {
		want = append(want, c.name)
	}
	if got := Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

func TestPathListed(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	for _, tt := range listedCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			want := filepath.Join(town, filepath.FromSlash(tt.rel))
			writeFile(t, want)
			got, err := Path(town, tt.name, tt.args)
			if err != nil {
				t.Fatalf("Path(%q) error: %v", tt.name, err)
			}
			if got != want {
				t.Fatalf("Path(%q) = %q, want %q", tt.name, got, want)
			}
		})
	}
}

func TestPathRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		label   string
		name    string
		args    []string
		setup   func(t *testing.T, town string)
		wantErr string
	}{
		{"unknown name", "unknown", nil, nil, `unknown name "unknown"; known names: ` + strings.Join(Names(), ", ")},
		{"too few args", "gate-log", []string{"gastown"}, nil, "takes 2 args, got 1"},
		{"too many args", "daemon-log", []string{"extra"}, nil, "takes 0 args, got 1"},
		{"too many args attention-acks", "attention-acks", []string{"extra"}, nil, "takes 0 args, got 1"},
		{"empty arg", "gate-log", []string{"", "gt-abc"}, nil, "arg is empty"},
		{"leading dot", "gate-log", []string{".hidden", "gt-abc"}, nil, "starts with '.'"},
		{"slash in arg", "gate-log", []string{"ri/g", "gt-abc"}, nil, "byte outside A-Za-z0-9._-"},
		{"overlong arg", "landings", []string{strings.Repeat("a", 256)}, func(t *testing.T, town string) { writeFile(t, filepath.Join(town, ".runtime", "landings", "a.jsonl")) }, "file name too long"},
		{"final symlink", "daemon-log", nil, func(t *testing.T, town string) {
			target := filepath.Join(t.TempDir(), "elsewhere.log")
			writeFile(t, target)
			symlinkAt(t, filepath.Join(town, "daemon", "daemon.log"), target)
		}, "is a symlink"},
		{"symlinked directory", "landings", []string{"gastown"}, func(t *testing.T, town string) {
			real := t.TempDir()
			writeFile(t, filepath.Join(real, "gastown.jsonl"))
			symlinkAt(t, filepath.Join(town, ".runtime", "landings"), real)
		}, "is a symlinked directory"},
		{"directory target", "routes", nil, func(t *testing.T, town string) {
			if err := os.MkdirAll(filepath.Join(town, ".beads", "routes.jsonl"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "is not a regular file"},
		{"missing file", "daemon-log", nil, nil, "missing file"},
		{"missing rotated parent", "daemon-log-rotated", []string{"1"}, nil, "missing file"},
		{"non-directory parent", "daemon-log", nil, func(t *testing.T, town string) {
			writeFile(t, filepath.Join(town, "daemon"))
		}, "is not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, town)
			}
			got, err := Path(town, tt.name, tt.args)
			if got != "" {
				t.Fatalf("Path(%q) = %q, want empty path", tt.name, got)
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Path(%q) error = %v, want it to name %q", tt.name, err, tt.wantErr)
			}
		})
	}
}

func TestPathRefusesEmptyTown(t *testing.T) {
	t.Parallel()
	got, err := Path("", "daemon-log", nil)
	if got != "" || err == nil || !strings.Contains(err.Error(), "empty town root") {
		t.Fatalf("Path(\"\") = %q, %v, want empty path and error naming empty town root", got, err)
	}
}

func TestPathRefusesFileTown(t *testing.T) {
	t.Parallel()
	town := filepath.Join(t.TempDir(), "town")
	writeFile(t, town)
	got, err := Path(town, "daemon-log", nil)
	if got != "" || err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Path(file town) = %q, %v, want empty path and error naming not a directory", got, err)
	}
}

func TestPathMissingRotatedNamesPresent(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeFile(t, filepath.Join(town, "daemon", "daemon-1.log.gz"))
	writeFile(t, filepath.Join(town, "daemon", "daemon-2.log.gz"))
	writeFile(t, filepath.Join(town, "daemon", "daemon-9.log"))
	writeFile(t, filepath.Join(town, "daemon", "dolt-9.log.gz"))
	_, err := Path(town, "daemon-log-rotated", []string{"3"})
	if err == nil || !strings.Contains(err.Error(), "daemon-1.log.gz") || !strings.Contains(err.Error(), "daemon-2.log.gz") {
		t.Fatalf("error = %v, want it to name each rotated log present", err)
	}
	for _, absent := range []string{"daemon-9.log", "dolt-9.log.gz"} {
		if strings.Contains(err.Error(), absent) {
			t.Fatalf("error = %v, want it not to name %s", err, absent)
		}
	}
}

func TestMissingRotatedUnreadableDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "daemon")
	writeFile(t, dir)
	path := filepath.Join(dir, "daemon-2026-12-26.log.gz")
	err := missingRotated(path, dir)
	var pe *os.PathError
	if err == nil || !strings.Contains(err.Error(), path) || !errors.As(err, &pe) {
		t.Fatalf("missingRotated() = %v, want it to name %s and wrap the listing error", err, path)
	}
}

func TestReadRotatedGzip(t *testing.T) {
	t.Parallel()
	const stamp = "2026-12-25"
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := io.WriteString(zw, "alpha 1\nbeta 2\nalpha 3\ngamma 4\nalpha 5\n"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	gz := buf.Bytes()
	tests := []struct {
		label   string
		content []byte
		match   *regexp.Regexp
		want    string
		wantErr error
	}{
		{"last matching lines", gz, regexp.MustCompile(`^alpha`), "alpha 3\nalpha 5\n", nil},
		{"non-gzip", []byte("plain text, not gzip\n"), nil, "", gzip.ErrHeader},
		{"truncated", gz[:len(gz)-9], nil, "", io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeContent(t, filepath.Join(town, "daemon", "daemon-"+stamp+".log.gz"), string(tt.content))
			var got bytes.Buffer
			err := Read(&got, town, "daemon-log-rotated", []string{stamp}, 2, tt.match)
			if (tt.wantErr == nil && err != nil) || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) {
				t.Fatalf("Read error = %v, want %v", err, tt.wantErr)
			}
			if got.String() != tt.want {
				t.Fatalf("Read wrote %q, want %q", got.String(), tt.want)
			}
		})
	}
}

func TestReadTail(t *testing.T) {
	t.Parallel()
	const body = "alpha 1\nbeta 2\nalpha 3\ngamma 4\nalpha 5\n"
	tests := []struct {
		label string
		tail  int
		match *regexp.Regexp
		want  string
	}{
		{"last lines with nil match", 2, nil, "gamma 4\nalpha 5\n"},
		{"last matching lines in file order", 2, regexp.MustCompile(`^alpha`), "alpha 3\nalpha 5\n"},
		{"fewer matches than tail", 5, regexp.MustCompile(`^beta`), "beta 2\n"},
		{"fewer lines than tail", 50, nil, body},
		{"no match writes nothing", 3, regexp.MustCompile(`^delta`), ""},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			writeContent(t, filepath.Join(town, "daemon", "daemon.log"), body)
			var got bytes.Buffer
			if err := Read(&got, town, "daemon-log", nil, tt.tail, tt.match); err != nil {
				t.Fatalf("Read error: %v", err)
			}
			if got.String() != tt.want {
				t.Fatalf("Read wrote %q, want %q", got.String(), tt.want)
			}
		})
	}
}

func TestReadRespawnCounts(t *testing.T) {
	t.Parallel()
	const counts = `{"beads":{"gt-b":{"bead_id":"gt-b","count":2,"last_respawn":"2026-12-01T03:04:05+02:00","since":"2026-12-01T00:00:00Z"},"gt-a":{"bead_id":"gt-a","count":1,"last_respawn":"2026-12-01T01:02:03Z"}},"last_updated":"2026-12-01T05:00:00Z"}`
	tests := []struct {
		label, content, want, errIn string
		symlink                     bool
		tail                        int
		match                       *regexp.Regexp
	}{
		{"sorted id, count, UTC last respawn, no other field", counts, "gt-a 1 2026-12-01T01:02:03Z\ngt-b 2 2026-12-01T01:04:05Z\n", "", false, 10, nil},
		{"tail on rendered lines", counts, "gt-b 2 2026-12-01T01:04:05Z\n", "", false, 1, nil},
		{"match on rendered lines", counts, "gt-b 2 2026-12-01T01:04:05Z\n", "", false, 10, regexp.MustCompile(`^gt-b `)},
		{"empty beads writes nothing", `{"beads":{}}`, "", "", false, 10, nil},
		{"bad tail", counts, "", "outside 1-5000", false, 0, nil},
		{"json does not decode", `{"beads":`, "", "decode", false, 10, nil},
		{"null entry", `{"beads":{"gt-a":null}}`, "", "null", false, 10, nil},
		{"missing file", "", "", "missing file", false, 10, nil},
		{"symlinked file", counts, "", "is a symlink", true, 10, nil},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			path := filepath.Join(town, ".runtime", "bead-respawn-counts.json")
			if tt.symlink {
				target := filepath.Join(t.TempDir(), "elsewhere.json")
				writeContent(t, target, tt.content)
				symlinkAt(t, path, target)
			} else if tt.content != "" {
				writeContent(t, path, tt.content)
			}
			var got bytes.Buffer
			err := Read(&got, town, "respawn-counts", nil, tt.tail, tt.match)
			bad := err != nil && (tt.errIn == "" || !strings.Contains(err.Error(), tt.errIn) || (tt.errIn != "outside 1-5000" && tt.errIn != "missing file" && !strings.Contains(err.Error(), path)))
			if bad || err == nil && tt.errIn != "" {
				t.Fatalf("Read error = %v, want %q naming the file %s", err, tt.errIn, path)
			}
			if got.String() != tt.want {
				t.Fatalf("Read wrote %q, want %q", got.String(), tt.want)
			}
		})
	}
}

func TestWriteRespawnCountsErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	if err := writeRespawnCounts(io.Discard, filepath.Join(t.TempDir(), "missing.json"), 10, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("writeRespawnCounts(missing) = %v, want os.ErrNotExist", err)
	}
	town := t.TempDir()
	writeContent(t, filepath.Join(town, ".runtime", "bead-respawn-counts.json"), `{"beads":{"gt-a":{"count":1,"last_respawn":"2026-12-01T01:02:03Z"}}}`)
	if err := Read(failWriter{boom}, town, "respawn-counts", nil, 10, nil); !errors.Is(err, boom) {
		t.Fatalf("Read write error = %v, want boom", err)
	}
}

func TestReadHMEval(t *testing.T) {
	t.Parallel()
	const r1 = `{"date":"2026-12-24","cases":1,"k":1,"mean_recall":0.1,"seconds":0.1,"rerank_primary":0,"rerank_fallback":0}`
	const r2 = `{"date":"2026-12-25","cases":20,"k":5,"mean_recall":0.8,"seconds":1.5,"rerank_primary":9,"rerank_fallback":2,"query":"secret"}`
	const r3 = `{"date":"2026-12-26","cases":20,"set":"qs-7","k":5,"mean_recall":0.8,"seconds":1.5,"rerank_primary":9,"rerank_fallback":2,"query":"secret"}`
	tests := []struct {
		label, content, want, errIn, match string
		tail                               int // -1: no file written
	}{
		{"newest run, listed fields only", r1 + "\n" + r2 + "\n\n", `{"date":"2026-12-25","cases":20,"k":5,"mean_recall":0.8,"seconds":1.5,"rerank_primary":9,"rerank_fallback":2,"dropped":false}` + "\n", "", "2026-12-25", 1},
		{"newest run keeps its set id, drops unlisted fields", r2 + "\n" + r3 + "\n", `{"date":"2026-12-26","cases":20,"set":"qs-7","k":5,"mean_recall":0.8,"seconds":1.5,"rerank_primary":9,"rerank_fallback":2,"dropped":false}` + "\n", "", "", 1},
		{"match not matching the printed line writes nothing", r2, "", "", "secret", 10},
		{"empty file", "", "", "no run is recorded", "", 10},
		{"last line not JSON after a good line", r1 + "\n{", "", "decode", "", 10},
		{"last line without date", `{"cases":1}`, "", "date", "", 10},
		{"missing file", "", "", "missing file", "", -1},
		{"tail out of range", r1, "", "outside 1-5000", "", 0},
	}
	for _, tt := range tests {
		town := t.TempDir()
		if tt.tail >= 0 {
			writeContent(t, filepath.Join(town, ".runtime", "hm-eval.jsonl"), tt.content)
		}
		var got bytes.Buffer
		err := Read(&got, town, "hm-eval", nil, tt.tail, regexp.MustCompile(tt.match))
		bad := tt.errIn == "" && (err != nil || got.String() != tt.want) || tt.errIn != "" && (err == nil || !strings.Contains(err.Error(), tt.errIn) || got.Len() != 0)
		if bad {
			t.Fatalf("%s: Read() = %q, %v; want %q, error %q", tt.label, got.String(), err, tt.want, tt.errIn)
		}
	}
	town := t.TempDir()
	writeContent(t, filepath.Join(town, ".runtime", "hm-eval.jsonl"), r1)
	if err := Read(failWriter{errors.New("boom")}, town, "hm-eval", nil, 10, nil); err == nil || !strings.Contains(err.Error(), "write: boom") {
		t.Fatalf("Read into failing writer = %v, want a write error", err)
	}
	if err := writeHMEval(io.Discard, filepath.Join(t.TempDir(), "missing"), 10, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("writeHMEval(missing) = %v, want os.ErrNotExist", err)
	}
}

// TestReadBirdReport: bird-report reads the published daily.html lines, and each refusal writes nothing.
func TestReadBirdReport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		label, bird, want, wantErr string
		setup                      func(t *testing.T, town string)
	}{
		{"published page prints its lines", "dunlin", "<h1>day</h1>\n<p>ok</p>\n", "", func(t *testing.T, town string) {
			writeContent(t, filepath.Join(town, ".runtime", "reports", "dunlin", "daily.html"), "<h1>day</h1>\n<p>ok</p>\n")
		}},
		{"slash in bird", "du/nlin", "", "byte outside A-Za-z0-9._-", nil},
		{"bird starts with dot", ".dunlin", "", "starts with '.'", nil},
		{"missing page", "dunlin", "", "missing file", nil},
		{"symlinked page", "dunlin", "", "is a symlink", func(t *testing.T, town string) {
			target := filepath.Join(t.TempDir(), "daily.html")
			writeContent(t, target, "<p>elsewhere</p>\n")
			symlinkAt(t, filepath.Join(town, ".runtime", "reports", "dunlin", "daily.html"), target)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, town)
			}
			var got bytes.Buffer
			err := Read(&got, town, "bird-report", []string{tt.bird}, 200, nil)
			if tt.wantErr == "" && (err != nil || got.String() != tt.want) {
				t.Fatalf("Read() = %q, %v; want %q, nil", got.String(), err, tt.want)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr) || got.Len() != 0) {
				t.Fatalf("Read() = %q, %v; want error naming %q and no output", got.String(), err, tt.wantErr)
			}
		})
	}
}

func TestReadRefusesBadTail(t *testing.T) {
	t.Parallel()
	for _, tail := range []int{-1, 0, 5001} {
		town := t.TempDir()
		// The file exists, so only the tail check can refuse the call.
		writeContent(t, filepath.Join(town, "daemon", "daemon.log"), "one\n")
		var got bytes.Buffer
		err := Read(&got, town, "daemon-log", nil, tail, nil)
		if err == nil || !strings.Contains(err.Error(), "outside 1-5000") {
			t.Fatalf("Read(tail %d) error = %v, want it to name the tail range", tail, err)
		}
		if got.Len() != 0 {
			t.Fatalf("Read(tail %d) wrote %q, want nothing", tail, got.String())
		}
	}
}

func TestReadPathRefusal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		label string
		name  string
		args  []string
	}{
		{"unknown name", "unknown", nil},
		{"missing file", "daemon-log", nil},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			town := t.TempDir()
			_, wantErr := Path(town, tt.name, tt.args)
			if wantErr == nil {
				t.Fatalf("Path(%q) accepted; the row must be a refusal", tt.name)
			}
			var got bytes.Buffer
			err := Read(&got, town, tt.name, tt.args, 1, nil)
			if err == nil || err.Error() != wantErr.Error() {
				t.Fatalf("Read(%q) error = %v, want Path's error %v", tt.name, err, wantErr)
			}
			if got.Len() != 0 {
				t.Fatalf("Read(%q) wrote %q, want nothing", tt.name, got.String())
			}
		})
	}
}

func TestLastLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		label string
		input string
		tail  int
		match *regexp.Regexp
		want  []string
	}{
		{"last line without newline", "a\nb", 5, nil, []string{"a", "b"}},
		{"empty lines are lines", "a\n\nb\n", 5, nil, []string{"a", "", "b"}},
		{"ring keeps the last tail", "1\n2\n3\n4\n", 2, nil, []string{"3", "4"}},
		{"no match gives no lines", "a\n", 2, regexp.MustCompile(`z`), []string{}},
		{"empty input", "", 3, nil, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			t.Parallel()
			got, err := lastLines(strings.NewReader(tt.input), tt.tail, tt.match)
			if err != nil {
				t.Fatalf("lastLines error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("lastLines = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLastLinesCutsLongLine(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("a", maxLine)
	over := strings.Repeat("b", maxLine+1)
	input := exact + "\n" + over + "\nafter\n"
	got, err := lastLines(strings.NewReader(input), 3, nil)
	if err != nil {
		t.Fatalf("lastLines error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("lastLines returned %d lines, want 3", len(got))
	}
	if got[0] != exact {
		t.Fatalf("exact %d-byte line: got %d bytes, want it kept whole", maxLine, len(got[0]))
	}
	if want := strings.Repeat("b", maxLine); got[1] != want {
		t.Fatalf("long line: got %d bytes, want it cut to %d", len(got[1]), maxLine)
	}
	if got[2] != "after" {
		t.Fatalf("line after the long one = %q, want %q", got[2], "after")
	}
}

func TestLastLinesReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	r := io.MultiReader(strings.NewReader("a\nb\n"), iotest.ErrReader(boom))
	got, err := lastLines(r, 5, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("lastLines error = %v, want boom", err)
	}
	if got != nil {
		t.Fatalf("lastLines returned %q with a read error, want no lines", got)
	}
}

// failWriter fails every write with err.
type failWriter struct{ err error }

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

func TestWriteTailOpenError(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "daemon", "daemon.log")
	var got bytes.Buffer
	err := writeTail(&got, missing, 1, nil)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("writeTail(missing) error = %v, want os.ErrNotExist", err)
	}
	if got.Len() != 0 {
		t.Fatalf("writeTail(missing) wrote %q, want nothing", got.String())
	}
}

func TestReadWriteError(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	writeContent(t, filepath.Join(town, "daemon", "daemon.log"), "one\n")
	boom := errors.New("boom")
	err := Read(failWriter{boom}, town, "daemon-log", nil, 1, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("Read into a failing writer error = %v, want the writer's error", err)
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	writeContent(t, path, "x\n")
}

func writeContent(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func symlinkAt(t *testing.T, link, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(link), err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}
