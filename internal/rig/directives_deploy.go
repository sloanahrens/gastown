package rig

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/config"
)

// ReadRigDirectives reads SharedDirectiveName and AllRoles() directives (name to bytes)
// from the rig repo main at .gastown/directives/<name>.md via ReadRepoFile; absent names
// are left out, and a failed read returns its error and a nil map.
func ReadRigDirectives(open RepoFileOpener, townRoot, rigName string) (map[string][]byte, error) {
	return readRigDirectives(func(relPath string) (RepoFile, error) {
		return ReadRepoFile(open, townRoot, rigName, relPath)
	})
}

// readRigDirectives reads every directive through read; a failed read returns
// its error and a nil map.
func readRigDirectives(read func(relPath string) (RepoFile, error)) (map[string][]byte, error) {
	names := append([]string{config.SharedDirectiveName}, config.AllRoles()...)
	directives := make(map[string][]byte, len(names))
	for _, name := range names {
		file, err := read(".gastown/directives/" + name + ".md")
		if err != nil {
			return nil, err
		}
		if file.Found {
			directives[name+".md"] = file.Data
		}
	}
	return directives, nil
}

// DeployRigDirectives writes <town>/<rig>/.gastown/directives from the files
// ReadRigDirectives reads off the rig repo's main, and returns the paths it wrote.
// A town copy that already holds the bytes is not rewritten; a town file the repo
// does not carry is left alone.
func DeployRigDirectives(open RepoFileOpener, townRoot, rigName string) ([]string, error) {
	want, err := ReadRigDirectives(open, townRoot, rigName)
	return writeRigDirectives(want, err, townRoot, rigName)
}

// DeployRigDirectivesAt writes the rig's directive layer from rev, which the
// repo must hold; a failed read leaves the town copy unchanged.
func DeployRigDirectivesAt(open RepoFileOpener, townRoot, rigName, rev string) ([]string, error) {
	want, err := readRigDirectives(func(relPath string) (RepoFile, error) {
		return ReadRepoFileAt(open, townRoot, rigName, rev, relPath)
	})
	return writeRigDirectives(want, err, townRoot, rigName)
}

// writeRigDirectives writes want into the rig's town layer; an error or an
// empty set writes nothing.
func writeRigDirectives(want map[string][]byte, err error, townRoot, rigName string) ([]string, error) {
	if err != nil || len(want) == 0 {
		return nil, err
	}
	dir := config.RigDirectiveDir(townRoot, rigName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("rig %s: creating directive layer %s: %w", rigName, dir, err)
	}
	var written []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		path := filepath.Join(dir, name)
		if cur, err := os.ReadFile(path); err == nil && slices.Equal(cur, want[name]) {
			continue
		}
		if err := atomicfile.WriteFile(path, want[name], 0o644); err != nil {
			return written, fmt.Errorf("rig %s: writing %s: %w", rigName, path, err)
		}
		written = append(written, path)
	}
	return written, nil
}
