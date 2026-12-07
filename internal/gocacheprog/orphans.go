package gocacheprog

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
)

// orphanBody is a body on disk that no index entry or put record names, with its size.
type orphanBody struct {
	ID   string
	Size int64
}

// orphanBodies lists the bodies in dir's two-character shard directories that no entry of idx
// and no put record in records names as its output, sorted by id. A body is a regular file
// <id>-d with a hex id; every other file and directory is ignored. A file gone before its size
// is read is skipped; any other listing or size error is returned with no list. It deletes
// nothing.
func orphanBodies(dir string, idx Index, records []Record, readDir func(string) ([]fs.DirEntry, error)) ([]orphanBody, error) {
	named := make(map[string]bool, len(idx))
	for _, e := range idx {
		named[e.OutputID] = true
	}
	for _, r := range records {
		if r.Op == opPut {
			named[r.OutputID] = true
		}
	}
	shards, err := readDir(dir)
	if err != nil {
		return nil, fmt.Errorf("gocacheprog: orphans: list %s: %w", dir, err)
	}
	var out []orphanBody
	for _, shard := range shards {
		if !shard.IsDir() || len(shard.Name()) != 2 {
			continue
		}
		shardDir := filepath.Join(dir, shard.Name())
		files, err := readDir(shardDir)
		if err != nil {
			return nil, fmt.Errorf("gocacheprog: orphans: list %s: %w", shardDir, err)
		}
		for _, f := range files {
			id, ok := strings.CutSuffix(f.Name(), "-d")
			if !f.Type().IsRegular() || !ok || !validID([]byte(id)) || named[id] {
				continue
			}
			fi, err := f.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("gocacheprog: orphans: size of %s: %w", filepath.Join(shardDir, f.Name()), err)
			}
			out = append(out, orphanBody{ID: id, Size: fi.Size()})
		}
	}
	slices.SortFunc(out, func(a, b orphanBody) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
