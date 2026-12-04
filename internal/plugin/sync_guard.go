package plugin

import (
	"bufio"
	"bytes"
	"crypto/sha1" //nolint:gosec // G505: git object ids are SHA-1; used for identity, not security
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// blobHistory maps a repo-relative path to every git blob id that path has
// held in any commit. A nil blobHistory means the source has no readable
// history, and the guard fails closed.
type blobHistory map[string]map[string]bool

// sourceHistory reads the blob history of sourceDir's files from the git
// repository containing it. It returns nil history (not an error) when the
// source is not in a git repository or git is unavailable.
func sourceHistory(sourceDir string) (hist blobHistory, prefix string) {
	top, err := exec.Command("git", "-C", sourceDir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil, ""
	}
	root := strings.TrimSpace(string(top))
	// Resolve symlinks on both sides (macOS /var -> /private/var) so the
	// prefix is computed between comparable paths.
	realRoot, err1 := filepath.EvalSymlinks(root)
	realSrc, err2 := filepath.EvalSymlinks(sourceDir)
	if err1 != nil || err2 != nil {
		return nil, ""
	}
	rel, err := filepath.Rel(realRoot, realSrc)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, ""
	}
	prefix = filepath.ToSlash(rel)
	if prefix == "." {
		prefix = ""
	}

	args := []string{"-C", root, "log", "--all", "--format=", "--raw", "--no-abbrev", "--no-renames", "--"}
	if prefix != "" {
		args = append(args, prefix)
	}
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil, ""
	}
	return parseRawLog(out), prefix
}

// parseRawLog reads the blob history out of `git log --raw --no-abbrev`
// output.
func parseRawLog(out []byte) blobHistory {
	hist := blobHistory{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		// :100644 100755 <old> <new> M\t<path>
		line := sc.Text()
		tab := strings.IndexByte(line, '\t')
		if !strings.HasPrefix(line, ":") || tab < 0 {
			continue
		}
		fields := strings.Fields(line[:tab])
		if len(fields) < 4 {
			continue
		}
		p := line[tab+1:]
		for _, id := range fields[2:4] {
			if strings.Trim(id, "0") == "" {
				continue // all-zero id: the path did not exist on that side
			}
			if hist[p] == nil {
				hist[p] = map[string]bool{}
			}
			hist[p][id] = true
		}
	}
	return hist
}

// gitBlobID returns the git object id git would assign to data as a blob.
func gitBlobID(data []byte) string {
	h := sha1.New() //nolint:gosec // G401: see import
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// osArchDir matches a per-OS build directory name: letters and digits joined
// by one dash, such as linux-arm64.
var osArchDir = regexp.MustCompile(`^[A-Za-z0-9]+-[A-Za-z0-9]+$`)

// isBuildOutputOf reports whether rel, a file in a plugin's runtime copy, is a
// build output of the declared binary: the binary itself, or the same file
// under the per-OS directory the runner prefers,
// <dir of binary>/<os>-<arch>/<base of binary>. Both paths must be clean and
// stay inside the plugin directory; a path that climbs with .. is never a
// build output.
func isBuildOutputOf(binary, rel string) bool {
	if !insidePluginDir(binary) || !insidePluginDir(rel) {
		return false
	}
	if rel == binary {
		return true
	}
	dir := path.Dir(rel)
	return path.Base(rel) == path.Base(binary) &&
		path.Dir(dir) == path.Dir(binary) &&
		osArchDir.MatchString(path.Base(dir))
}

// insidePluginDir reports whether p is a clean relative path that does not
// leave the directory it is relative to.
func insidePluginDir(p string) bool {
	return p != "" && !path.IsAbs(p) && path.Clean(p) == p &&
		p != ".." && !strings.HasPrefix(p, "../")
}

// runtimeEdits lists the files in the runtime copy dstPluginDir that a sync
// would destroy: content the source repo never held at that path (a hand
// edit, or a file that exists only in the runtime copy). A file identical to
// the current source, or to any version the repo held, is an older copy and
// safe to replace. The plugin's declared binary and its per-OS build are build
// outputs, not edits, whether or not the source has them: a rebuilt copy
// differs by its build stamp rather than by an operator's hand, and plugin.md
// names exactly the path the runner execs (gt-tpg0p.3). A source without that
// binary keeps the runtime one: the copy carries the bin/ files the source
// lacks, so the plugin keeps its entry point. With nil history every other
// differing file counts (fail closed).
func runtimeEdits(name, srcPluginDir, dstPluginDir string, hist blobHistory, prefix string) ([]string, error) {
	binary := declaredBinaryOf(srcPluginDir)
	var edits []string
	err := filepath.WalkDir(dstPluginDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dstPluginDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		data, err := os.ReadFile(p) //nolint:gosec // G304: walking the town's plugin directory
		if err != nil {
			return err
		}
		if src, err := os.ReadFile(filepath.Join(srcPluginDir, rel)); err == nil && bytes.Equal(src, data) { //nolint:gosec // G304: trusted source tree
			return nil
		}
		if isBuildOutputOf(binary, relSlash) {
			return nil
		}
		repoPath := path.Join(prefix, name, relSlash)
		if hist != nil && hist[repoPath][gitBlobID(data)] {
			return nil
		}
		edits = append(edits, relSlash)
		return nil
	})
	sort.Strings(edits)
	return edits, err
}
