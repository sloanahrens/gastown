package gocacheprog

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

var (
	errOrphanList = errors.New("orphan listing test failure")
	errOrphanSize = errors.New("orphan size test failure")
)

// orphanStore builds a store under a temporary directory: files maps each path relative to it to a size.
func orphanStore(t *testing.T, files map[string]int64) string {
	t.Helper()
	dir := t.TempDir()
	for rel, size := range files {
		writeDiskFile(t, filepath.Join(dir, rel), make([]byte, size))
	}
	return dir
}

// faultyEntry is a directory entry whose Info reports err.
type faultyEntry struct {
	fs.DirEntry
	err error
}

func (e faultyEntry) Info() (fs.FileInfo, error) { return nil, e.err }

// orphanReadDir lists with os.ReadDir, except that listing listRel fails with errOrphanList and the
// entry at sizeRel reports sizeErr from Info. Both are relative to dir; "" names none.
func orphanReadDir(dir, listRel, sizeRel string, sizeErr error) func(string) ([]fs.DirEntry, error) {
	return func(path string) ([]fs.DirEntry, error) {
		if listRel != "" && path == filepath.Join(dir, listRel) {
			return nil, errOrphanList
		}
		entries, err := os.ReadDir(path)
		for i, e := range entries {
			if filepath.Join(path, e.Name()) == filepath.Join(dir, sizeRel) {
				entries[i] = faultyEntry{e, sizeErr}
			}
		}
		return entries, err
	}
}

func TestOrphanBodies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		files   map[string]int64
		idx     Index
		records []Record
		listRel string // a directory whose listing fails, relative to the store
		sizeRel string // a file whose size read fails, relative to the store
		sizeErr error
		want    []orphanBody
		wantErr error
	}{
		{name: "unnamed bodies are listed with their sizes, sorted by id", files: map[string]int64{"cc/cc-d": 5, "ab/abcd-d": 3}, want: []orphanBody{{"abcd", 3}, {"cc", 5}}},
		{name: "body named by an index entry is not listed", files: map[string]int64{"aa/aa-d": 3}, idx: Index{"a1": {OutputID: "aa", Size: 3}}},
		{name: "body named by a put record is not listed", files: map[string]int64{"bb/bb-d": 4}, records: []Record{{Op: opPut, ActionID: "b1", OutputID: "bb", Size: 4}}},
		{name: "index, temporary and leftover files are not listed", files: map[string]int64{"aa/aa-a": 9, "aa/aa-d.tmp.123": 9, "aa/aa-d.evicting": 9}},
		{name: "non-hex and empty ids are not listed", files: map[string]int64{"zz/zz-d": 9, "cc/-d": 9}},
		{name: "files outside two-character shards and directories are not listed", files: map[string]int64{"abc/abc-d": 9, "cc-d": 9, "index.jsonl": 9, "journal/0123.log": 9, "ff/ff-d/x": 9}},
		{name: "store listing fails", files: map[string]int64{"bb/bb-d": 1, "cc/cc-d": 2}, listRel: ".", wantErr: errOrphanList},
		{name: "shard listing fails", files: map[string]int64{"bb/bb-d": 1, "cc/cc-d": 2}, listRel: "cc", wantErr: errOrphanList},
		{name: "size error returns no list", files: map[string]int64{"bb/bb-d": 1, "cc/cc-d": 2}, sizeRel: "cc/cc-d", sizeErr: errOrphanSize, wantErr: errOrphanSize},
		{name: "vanished file is skipped", files: map[string]int64{"bb/bb-d": 1, "cc/cc-d": 2}, sizeRel: "cc/cc-d", sizeErr: fs.ErrNotExist, want: []orphanBody{{"bb", 1}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := orphanStore(t, c.files)
			got, err := orphanBodies(dir, c.idx, c.records, orphanReadDir(dir, c.listRel, c.sizeRel, c.sizeErr))
			if !errors.Is(err, c.wantErr) || !slices.Equal(got, c.want) {
				t.Errorf("orphanBodies = %v, %v; want %v, %v", got, err, c.want, c.wantErr)
			}
		})
	}
}
