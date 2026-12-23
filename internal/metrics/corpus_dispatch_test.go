package metrics

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// overrunGuardEnv is an Env whose overrun-guard directory holds files by name,
// listed in name order so a table that does not sort is seen to be wrong.
func overrunGuardEnv(files map[string]string) Env {
	return Env{
		Town: "/town",
		ReadDir: func(string) ([]DirEntry, error) {
			var entries []DirEntry
			for _, name := range slices.Sorted(maps.Keys(files)) {
				entries = append(entries, DirEntry{Name: name})
			}
			return entries, nil
		},
		ReadFile: func(path string) ([]byte, error) { return []byte(files[filepath.Base(path)]), nil },
	}
}

func TestCorpusDispatchRowZeroStopIsEmptyAndElapsedIsSeconds(t *testing.T) {
	t.Parallel()
	data := []byte(`{"rig":"gastown","polecat":"nux","nudged_at":"2026-12-23T10:00:00Z","gate_sling_at":"2026-12-23T09:50:00Z","stop_began_at":"2026-12-23T10:12:00Z","stopped_at":"0001-01-01T00:00:00Z","elapsed":90000000000,"checkpointed_at":"2026-12-23T10:13:00Z","pushed_at":"2026-12-23T10:14:00Z"}`)
	row, ok := dispatchRow("gt-x", data)
	want := Row{"bead": "gt-x", "rig": "gastown", "polecat": "nux", "nudged_at": "2026-12-23T10:00:00Z", "gate_sling_at": "2026-12-23T09:50:00Z", "stop_began_at": "2026-12-23T10:12:00Z", "stopped_at": "", "elapsed_s": "90", "checkpointed_at": "2026-12-23T10:13:00Z", "pushed_at": "2026-12-23T10:14:00Z"}
	if !ok || !maps.Equal(row, want) {
		t.Errorf("dispatchRow = %v, %v; want %v, true", row, ok, want)
	}
	for _, col := range dispatchHeader() {
		if _, has := row[col]; !has {
			t.Errorf("row lacks the %s column", col)
		}
	}
}

func TestCorpusDispatchRowCellsEmptyANonIdPolecatAndNonTimePushedAt(t *testing.T) {
	t.Parallel()
	data := []byte(`{"rig":"gastown","polecat":"nux is a sentence","nudged_at":"2026-12-23T10:00:00Z","pushed_at":"not a time"}`)
	row, ok := dispatchRow("gt-x", data)
	want := Row{"bead": "gt-x", "rig": "gastown", "polecat": "", "nudged_at": "2026-12-23T10:00:00Z", "gate_sling_at": "", "stop_began_at": "", "stopped_at": "", "elapsed_s": "", "checkpointed_at": "", "pushed_at": ""}
	if !ok || !maps.Equal(row, want) {
		t.Errorf("dispatchRow = %v, %v; want %v, true: polecat with spaces and pushed_at that is not a time are empty", row, ok, want)
	}
}

func TestCorpusDispatchRowNeverCarriesTheBranch(t *testing.T) {
	t.Parallel()
	const branch = "polecat/nux/gt-branch-marker"
	row, ok := dispatchRow("gt-x", []byte(`{"rig":"gastown","polecat":"nux","branch":"`+branch+`","stopped_at":"2026-12-23T10:14:00Z"}`))
	if !ok {
		t.Fatalf("dispatchRow refused a state file with a branch; want a row")
	}
	if _, has := row["branch"]; has {
		t.Errorf("row has a branch key: %v", row)
	}
	for name, cell := range row {
		if strings.Contains(cell, branch) {
			t.Errorf("cell %s = %q holds the branch %q", name, cell, branch)
		}
	}
}

func TestCorpusDispatchRowRefusesDataThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, data string }{
		{"not json", "not json"},
		{"null", "null"},
		{"elapsed as a string", `{"elapsed":"90s"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if row, ok := dispatchRow("gt-x", []byte(tc.data)); ok {
				t.Errorf("dispatchRow(%q) = %v, true; want false", tc.data, row)
			}
		})
	}
}

func TestCorpusDispatchRowBeadCellIsAPlainIdOrTheRowIsDropped(t *testing.T) {
	t.Parallel()
	data := []byte(`{"rig":"gastown"}`)
	if row, ok := dispatchRow("gt bad name", data); ok {
		t.Errorf("dispatchRow(\"gt bad name\") = %v, true; want false: a bead that is not a plain id cannot be joined", row)
	}
	if row, ok := dispatchRow("gt-ok", data); !ok || row["bead"] != "gt-ok" {
		t.Errorf("dispatchRow(\"gt-ok\") = %v, %v; want a row whose bead cell is gt-ok", row, ok)
	}
}

func TestCorpusDispatchTableSortsDecodableJSONRowsByBeadWithTheHeader(t *testing.T) {
	t.Parallel()
	state := `{"rig":"gastown"}`
	// gt-a-b.json sorts before gt-a.json by file name; the table sorts by bead.
	header, rows, err := buildDispatchTable(overrunGuardEnv(map[string]string{
		"gt-c.json": state, "gt-a.json": state, "gt-a-b.json": state,
		"gt-bad.json": "not json", "gt-note.txt": state,
	}))
	if err != nil {
		t.Fatalf("buildDispatchTable: %v", err)
	}
	var beads []string
	for _, row := range rows {
		beads = append(beads, row["bead"])
	}
	if want := []string{"gt-a", "gt-a-b", "gt-c"}; !slices.Equal(header, dispatchHeader()) || !slices.Equal(beads, want) {
		t.Errorf("header, beads = %v, %v; want the dispatch header and beads %v: gt-bad.json does not decode, gt-note.txt does not end .json", header, beads, want)
	}
}

func TestCorpusDispatchTableRefusesAnUnreadableDirectoryOrFile(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("/town", ".runtime", "overrun-guard")
	refuse := func(string) ([]byte, error) { return nil, fs.ErrPermission }
	tests := []struct {
		name string
		env  Env
		want string
	}{
		{"missing directory", Env{Town: "/town", ReadDir: func(string) ([]DirEntry, error) { return nil, fs.ErrNotExist }, ReadFile: refuse}, dir},
		{"file refused", Env{Town: "/town", ReadDir: func(string) ([]DirEntry, error) { return []DirEntry{{Name: "gt-x.json"}}, nil }, ReadFile: refuse}, filepath.Join(dir, "gt-x.json")},
		{"seam unset", Env{Town: "/town"}, "Env.ReadDir"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := buildDispatchTable(tc.env); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("buildDispatchTable error = %v; want one naming %q", err, tc.want)
			}
		})
	}
}

// A town that holds the guard state publishes its header and row as dispatch.csv.
func TestCorpusPublishDispatchWritesTheBuiltTable(t *testing.T) {
	t.Parallel()
	env := overrunGuardEnv(map[string]string{
		"gt-a.json": `{"rig":"gastown","polecat":"nux","nudged_at":"2026-12-23T10:00:00Z","elapsed":90000000000}`,
	})
	dir := t.TempDir()
	if err := publishCorpusDispatch(env, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "dispatch.csv"))
	if want := "bead,rig,polecat,nudged_at,gate_sling_at,stop_began_at,stopped_at,elapsed_s,checkpointed_at,pushed_at\r\ngt-a,gastown,nux,2026-12-23T10:00:00Z,,,,90,,\r\n"; err != nil || string(got) != want {
		t.Errorf("dispatch.csv = %q, %v; want %q", got, err, want)
	}
}

// A failed build returns its error and removes the dispatch.csv a previous run left.
func TestCorpusPublishDispatchRemovesAStaleFileWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	refuse := func(string) ([]byte, error) { return nil, fs.ErrPermission }
	env := Env{Town: "/town", ReadDir: func(string) ([]DirEntry, error) { return nil, fs.ErrPermission }, ReadFile: refuse}
	dir := t.TempDir()
	stale := filepath.Join(dir, "dispatch.csv")
	if err := os.WriteFile(stale, []byte("bead\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishCorpusDispatch(env, dir); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("publishCorpusDispatch = %v, want the build's list error", err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("dispatch.csv: %v; want the stale file removed", err)
	}
}
