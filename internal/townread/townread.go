// Package townread resolves a name from a fixed list to one town log or
// record file under a town root, refusing every other path.
package townread

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// entry is one listed name: how many arguments it takes and the relative
// path under the town root, with one %s slot per argument.
type entry struct {
	name string
	args int
	path string
}

// entries is the whole list; Names returns the names in this order. Settings,
// env files, mayor/ and anything under .runtime/overseer stay off it. In
// particular mayor/daemon.json is left off on purpose because it can carry
// env values: do not add it later.
var entries = []entry{
	{"daemon-log", 0, "daemon/daemon.log"},
	{"gate-log", 2, ".runtime/gate-logs/%s/%s.log"},
	{"verdict", 3, ".runtime/landings/verdicts/%s/%s/%s.json"},
	{"landings", 1, ".runtime/landings/%s.jsonl"},
	{"reviews", 0, ".runtime/landings/reviews.jsonl"},
	{"plugin-log", 1, "daemon/plugin-runs/%s.log"},
	{"gate-runs", 0, ".runtime/metrics/gate-runs.jsonl"},
	{"snapshots", 0, ".runtime/metrics/snapshots.jsonl"},
	{"resources", 1, ".runtime/metrics/resources/%s.jsonl"},
	{"routes", 0, ".beads/routes.jsonl"},
}

// Names returns the listed names, in the order Path accepts them.
func Names() []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.name
	}
	return names
}

// Path returns the path under town of the file named by name and args.
// It refuses an unknown name, a wrong argument count, an argument that is
// empty, starts with a dot or holds a byte outside A-Za-z0-9._-; a symlink
// or symlinked directory below town; a target that is not a regular file;
// and a missing target.
func Path(town, name string, args []string) (string, error) {
	e := find(name)
	if e == nil {
		return "", fmt.Errorf("townread: unknown name %q; known names: %s", name, strings.Join(Names(), ", "))
	}
	if len(args) != e.args {
		return "", fmt.Errorf("townread: %s takes %d args, got %d", name, e.args, len(args))
	}
	for _, a := range args {
		if err := checkArg(a); err != nil {
			return "", fmt.Errorf("townread: %s: %w", name, err)
		}
	}
	if town == "" {
		return "", errors.New("townread: empty town root")
	}
	rel := e.path
	for _, a := range args {
		rel = strings.Replace(rel, "%s", a, 1)
	}
	if err := checkTarget(town, rel); err != nil {
		return "", fmt.Errorf("townread: %w", err)
	}
	return filepath.Join(town, filepath.FromSlash(rel)), nil
}

func find(name string) *entry {
	for i := range entries {
		if entries[i].name == name {
			return &entries[i]
		}
	}
	return nil
}

func checkArg(a string) error {
	if a == "" {
		return errors.New("arg is empty")
	}
	if a[0] == '.' {
		return fmt.Errorf("arg %q starts with '.'", a)
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		ok := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("arg %q has byte outside A-Za-z0-9._-", a)
		}
	}
	return nil
}

// checkTarget walks every component below town with Lstat, so a symlink at
// any level is refused rather than followed.
func checkTarget(town, rel string) error {
	parts := strings.Split(rel, "/")
	cur := town
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		last := i == len(parts)-1
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("missing file %s", cur)
			}
			return fmt.Errorf("stat %s: %w", cur, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			if last {
				return fmt.Errorf("%s is a symlink", cur)
			}
			return fmt.Errorf("%s is a symlinked directory", cur)
		}
		if last {
			if !fi.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", cur)
			}
		} else if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", cur)
		}
	}
	return nil
}
