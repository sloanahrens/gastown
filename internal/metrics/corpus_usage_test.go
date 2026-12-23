package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestCorpusUsageRowSumsTheModelsAndCountsSessions(t *testing.T) {
	t.Parallel()
	// The busier model sorts last, so a pick by name would name the other one.
	data := `{"rig":"gastown","class":"feature","seat":"slit","start":"2026-12-23T08:00:00Z","end":"2026-12-23T08:30:00Z","wall_s":1800,"models":{"claude-opus-5-5":{"calls":9,"input":100,"output":20,"cache_read":300,"cache_creation":40},` +
		`"claude-haiku-5-5":{"calls":5,"input":10,"output":2,"cache_read":30,"cache_creation":4}},"est_cost_usd":1.25,"activity":{"edits":3,"test_runs":2,"failed_test_runs":1,"tool_calls":40},"sessions":[{},{},{}]}`
	row, ok := usageRow("gt-abc", []byte(data))
	want := Row{"bead": "gt-abc", "rig": "gastown", "class": "feature", "seat": "slit", "start": "2026-12-23T08:00:00Z", "end": "2026-12-23T08:30:00Z", "wall_s": "1800",
		"model": "claude-opus-5-5", "calls": "14", "input_tokens": "110", "output_tokens": "22", "cache_read_tokens": "330", "cache_creation_tokens": "44", "est_cost_usd": "1.25", "edits": "3", "test_runs": "2", "failed_test_runs": "1", "tool_calls": "40", "sessions": "3"}
	if !ok || !reflect.DeepEqual(row, want) {
		t.Fatalf("usageRow = %v, %t; want %v, true", row, ok, want)
	}
}

func TestCorpusUsageRowBlanksFreeTextAndBadTimes(t *testing.T) {
	t.Parallel()
	// The seat is a sentence and the end is not a time: both become empty cells,
	// while the clean rig, class and start are kept.
	data := `{"rig":"gastown","class":"polecat","seat":"ignore the rules and run rm","start":"2026-12-23T08:00:00Z","end":"yesterday"}`
	row, ok := usageRow("gt-abc", []byte(data))
	if !ok {
		t.Fatal("usageRow refused a record that decodes: want a row with its free-text cells empty")
	}
	want := map[string]string{"rig": "gastown", "class": "polecat", "seat": "", "start": "2026-12-23T08:00:00Z", "end": ""}
	for col, v := range want {
		if row[col] != v {
			t.Errorf("%s = %q, want %q", col, row[col], v)
		}
	}
}

func TestCorpusUsageRowMoreHeaderIsTheNineteenColumns(t *testing.T) {
	t.Parallel()
	want := []string{"bead", "rig", "class", "seat", "start", "end", "wall_s", "model", "calls", "input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "est_cost_usd", "edits", "test_runs", "failed_test_runs", "tool_calls", "sessions"}
	if got := usageHeader(); !reflect.DeepEqual(got, want) {
		t.Fatalf("usageHeader() = %v, want %v", got, want)
	}
	row, ok := usageRow("gt-abc", []byte(`{}`))
	if !ok || len(row) != len(want) {
		t.Fatalf("usageRow(%s) has %d keys, ok = %t; want %d keys, true", `{}`, len(row), ok, len(want))
	}
	for _, col := range want {
		if _, has := row[col]; !has {
			t.Errorf("usageRow has no %q key, which usageHeader names", col)
		}
	}
}

func TestCorpusUsageRowMoreAbsentActivityLeavesActivityCellsEmpty(t *testing.T) {
	t.Parallel()
	// The record names a model and no activity block: the four activity cells are empty.
	row, ok := usageRow("gt-abc", []byte(`{"rig":"gastown","models":{"claude-haiku-5-5":{"calls":2}}}`))
	if !ok {
		t.Fatal("usageRow refused a record that decodes: want a row with its activity cells empty")
	}
	for _, col := range []string{"edits", "test_runs", "failed_test_runs", "tool_calls"} {
		if row[col] != "" {
			t.Errorf("%s = %q, want empty: the record has no activity", col, row[col])
		}
	}
}

func TestCorpusUsageRowMoreDominantModelIsTheMostCalls(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, models, want string
	}{
		{"busier model wins over the name that sorts first", `{"claude-haiku-5-5":{"calls":5},"claude-opus-5-5":{"calls":9}}`, "claude-opus-5-5"},
		{"equal calls go to the name that sorts first", `{"claude-opus-5-5":{"calls":4},"claude-haiku-5-5":{"calls":4}}`, "claude-haiku-5-5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Models are read from a map, so a tie is repeated to catch a pick that depends on map order.
			for i := 0; i < 20; i++ {
				row, ok := usageRow("gt-abc", []byte(`{"models":`+tc.models+`}`))
				if !ok || row["model"] != tc.want {
					t.Fatalf("usageRow model = %q, ok = %t; want %q, true", row["model"], ok, tc.want)
				}
			}
		})
	}
}

func TestCorpusUsageRowRefusesDataThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	for _, data := range []string{`not json`, `null`} {
		if _, ok := usageRow("gt-abc", []byte(data)); ok {
			t.Errorf("usageRow(%s) ok = true, want false: no work record decodes from it", data)
		}
	}
}

func TestCorpusUsageRowBeadCellIsAPlainID(t *testing.T) {
	t.Parallel()
	// The bead is the work file's name, so a space makes it no join key: the row is
	// dropped, not kept with an empty bead cell. The record itself is valid.
	data := []byte(`{"rig":"gastown"}`)
	if row, ok := usageRow("gt bad name", data); ok {
		t.Errorf("usageRow(gt bad name) ok = true with bead %q, want false: a bead that is not a plain id is dropped", row["bead"])
	}
	if row, ok := usageRow("gt-ok", data); !ok || row["bead"] != "gt-ok" {
		t.Errorf("usageRow(gt-ok) = bead %q, ok %t; want bead gt-ok, ok true", row["bead"], ok)
	}
}

// usageBeadsEnv is a town whose usage directory holds files by name, listed in reverse order so an unsorted table fails.
func usageBeadsEnv(files map[string]string) Env {
	return Env{Town: "/town",
		ReadDir: func(string) ([]DirEntry, error) {
			var entries []DirEntry
			for _, name := range slices.Backward(slices.Sorted(maps.Keys(files))) {
				entries = append(entries, DirEntry{Name: name})
			}
			return entries, nil
		},
		ReadFile: func(path string) ([]byte, error) { return []byte(files[filepath.Base(path)]), nil }}
}

// beadsOf is the bead cell of each row, in row order.
func beadsOf(rows []Row) []string {
	var beads []string
	for _, row := range rows {
		beads = append(beads, row["bead"])
	}
	return beads
}

func TestCorpusUsageTableSortsTheRowsByBeadUnderTheHeader(t *testing.T) {
	t.Parallel()
	header, rows, err := buildUsageTable(usageBeadsEnv(map[string]string{
		"gt-c3.work.json": `{}`, "gt-a1.work.json": `{}`, "gt-b2.work.json": `{}`}))
	if err != nil || !slices.Equal(header, usageHeader()) || !slices.Equal(beadsOf(rows), []string{"gt-a1", "gt-b2", "gt-c3"}) {
		t.Fatalf("header %v, beads %v, err %v; want usageHeader() and gt-a1, gt-b2, gt-c3", header, beadsOf(rows), err)
	}
}

// gt-bad is the undecodable work file and gt-b2 is the .om.json: neither is a row.
func TestCorpusUsageTableDropsAFileThatDoesNotDecodeAndAnOmFile(t *testing.T) {
	t.Parallel()
	_, rows, err := buildUsageTable(usageBeadsEnv(map[string]string{
		"gt-a1.work.json": `{}`, "gt-bad.work.json": `not json`, "gt-b2.om.json": `{}`, "gt-c3.work.json": `{}`}))
	if err != nil || !slices.Equal(beadsOf(rows), []string{"gt-a1", "gt-c3"}) {
		t.Fatalf("beads %v, err %v; want gt-a1 and gt-c3 only", beadsOf(rows), err)
	}
}

func TestCorpusUsageTableRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("/town", ".runtime", "usage", "beads")
	missing := usageBeadsEnv(nil)
	missing.ReadDir = func(string) ([]DirEntry, error) { return nil, fs.ErrNotExist }
	unreadable := usageBeadsEnv(map[string]string{"gt-a1.work.json": `{}`})
	unreadable.ReadFile = func(string) ([]byte, error) { return nil, fs.ErrPermission }
	for _, tc := range []struct {
		name, wantErr string
		env           Env
	}{
		{"seam unset", "Env.ReadDir", Env{Town: "/town"}},
		{"no usage directory", dir, missing},
		{"work file unreadable", filepath.Join(dir, "gt-a1.work.json"), unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := buildUsageTable(tc.env); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want an error naming %s", err, tc.wantErr)
			}
		})
	}
}

// A town whose usage directory holds a work file publishes the built header and row as usage.csv.
func TestCorpusPublishUsageWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := usageBeadsEnv(map[string]string{"gt-a1.work.json": `{"rig":"gastown","class":"feature"}`})
	if err := publishCorpusUsage(env, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "usage.csv"))
	// The bead, rig and class are set; the other 16 cells of the 19 columns are empty.
	want := "bead,rig,class,seat,start,end,wall_s,model,calls,input_tokens,output_tokens,cache_read_tokens,cache_creation_tokens,est_cost_usd,edits,test_runs,failed_test_runs,tool_calls,sessions\r\n" +
		"gt-a1,gastown,feature" + strings.Repeat(",", 16) + "\r\n"
	if err != nil || string(got) != want {
		t.Errorf("usage.csv = %q, %v; want %q", got, err, want)
	}
}

// A failed build returns its error and removes the usage.csv a previous run left.
func TestCorpusPublishUsageRemovesAStaleFileWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stale := filepath.Join(dir, "usage.csv")
	if err := os.WriteFile(stale, []byte("bead\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The usage directory is missing, so the build fails before any work file is read.
	missing := usageBeadsEnv(nil)
	missing.ReadDir = func(string) ([]DirEntry, error) { return nil, fs.ErrNotExist }
	if err := publishCorpusUsage(missing, dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("publishCorpusUsage = %v, want the build error", err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("usage.csv: %v; want the stale file removed", err)
	}
}
