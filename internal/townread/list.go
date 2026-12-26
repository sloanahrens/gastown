package townread

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type listEntry struct {
	name     string
	min, max int
	path     string
}

// listEntries is the whole folder list; ListNames returns the names in this order.
var listEntries = []listEntry{
	{"gate-logs", 1, 1, ".runtime/gate-logs/%s"},
	{"verdicts", 1, 2, ".runtime/landings/verdicts/%s"},
	{"polecat-prompts", 0, 0, ".runtime/polecat-prompts"},
}

// ListNames returns the names List accepts, in order.
func ListNames() []string {
	names := make([]string, len(listEntries))
	for i, e := range listEntries {
		names[i] = e.name
	}
	return names
}

// List writes the last tail lines matching match, one per entry of the folder
// name and args select, ordered by mtime then name; each line is
// "<mtime RFC3339 UTC>\t<size>\t<name>", with "/" after a directory name and
// "@" after a symlink name, and a refusal writes nothing.
func List(w io.Writer, town, name string, args []string, tail int, match *regexp.Regexp) error {
	return list(w, town, name, args, tail, match, os.ReadDir)
}

// list is List with the directory read injected so a test can fail it.
func list(w io.Writer, town, name string, args []string, tail int, match *regexp.Regexp, readDir func(string) ([]fs.DirEntry, error)) error {
	e := findList(name)
	if e == nil {
		return fmt.Errorf("townread: unknown name %q; known names: %s", name, strings.Join(ListNames(), ", "))
	}
	if len(args) < e.min || len(args) > e.max {
		return fmt.Errorf("townread: %s takes %s, got %d", name, argSpec(e.min, e.max), len(args))
	}
	for _, a := range args {
		if err := checkArg(a); err != nil {
			return fmt.Errorf("townread: %s: %w", name, err)
		}
	}
	if town == "" {
		return errors.New("townread: empty town root")
	}
	if tail < 1 || tail > maxTail {
		return fmt.Errorf("townread: tail %d outside 1-%d", tail, maxTail)
	}
	rel := e.path
	if len(args) > 0 {
		rel = strings.Replace(rel, "%s", args[0], 1)
	}
	if len(args) > 1 {
		rel += "/" + args[1]
	}
	dir, err := checkListDir(town, rel)
	if err != nil {
		return err
	}
	ents, err := readDir(dir)
	if err != nil {
		return fmt.Errorf("townread: read dir %s: %w", dir, err)
	}
	type item struct {
		mod  time.Time
		name string
		line string
	}
	items := make([]item, 0, len(ents))
	for _, de := range ents {
		fi, err := de.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("townread: stat %s: %w", filepath.Join(dir, de.Name()), err)
		}
		n := de.Name()
		disp := n
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			disp += "@"
		case fi.IsDir():
			disp += "/"
		}
		line := fmt.Sprintf("%s\t%d\t%s", fi.ModTime().UTC().Format(time.RFC3339), fi.Size(), disp)
		if match == nil || match.MatchString(line) {
			items = append(items, item{fi.ModTime(), n, line})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].mod.Equal(items[j].mod) {
			return items[i].mod.Before(items[j].mod)
		}
		return items[i].name < items[j].name
	})
	if len(items) > tail {
		items = items[len(items)-tail:]
	}
	for _, it := range items {
		if _, err := io.WriteString(w, it.line+"\n"); err != nil {
			return fmt.Errorf("townread: write: %w", err)
		}
	}
	return nil
}

func findList(name string) *listEntry {
	for i := range listEntries {
		if listEntries[i].name == name {
			return &listEntries[i]
		}
	}
	return nil
}

func argSpec(min, max int) string {
	if min != max {
		return fmt.Sprintf("%d or %d args", min, max)
	}
	if min == 1 {
		return "1 arg"
	}
	return fmt.Sprintf("%d args", min)
}

// checkListDir walks every component below town with Lstat, refusing a symlink
// at any level, and returns the full directory path.
func checkListDir(town, rel string) (string, error) {
	cur := town
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("townread: missing folder %s", cur)
			}
			return "", fmt.Errorf("townread: stat %s: %w", cur, err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("townread: %s is a symlink", cur)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("townread: %s is not a directory", cur)
		}
	}
	return cur, nil
}
