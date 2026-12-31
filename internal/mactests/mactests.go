// Package mactests reads the named list of tests the Mac test run (hq-9j7ds)
// runs. It parses the list only and runs nothing.
package mactests

import (
	"fmt"
	"sort"
	"strings"
)

// Entry is one named test; Held is the reason it is held, empty when it runs.
type Entry struct {
	Name string
	Held string
}

// Package is one package directory's entries.
type Package struct {
	Dir     string
	Entries []Entry
}

// Parse reads `run <dir> <Test>` and `held <dir> <Test> <reason>` lines,
// skipping blank and `#` lines, and returns entries grouped by package dir in
// sorted order, each package's entries sorted by test name.
func Parse(list string) ([]Package, error) {
	var pkgs []Package
	byDir := map[string]int{}
	seenAt := map[[2]string]int{}
	for n, raw := range strings.Split(list, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case f[0] != "run" && f[0] != "held":
			return nil, fmt.Errorf("line %d: unknown entry %q", n+1, line)
		case len(f) < 3 || (f[0] == "run" && len(f) != 3):
			return nil, fmt.Errorf("line %d: %s entry needs a package dir and a test name, and no more", n+1, f[0])
		case f[0] == "held" && len(f) == 3:
			return nil, fmt.Errorf("line %d: held entry has no reason", n+1)
		}
		key := [2]string{f[1], f[2]}
		if prev, ok := seenAt[key]; ok {
			return nil, fmt.Errorf("line %d: duplicate entry for %s %s, first on line %d", n+1, f[1], f[2], prev)
		}
		seenAt[key] = n + 1
		i, ok := byDir[f[1]]
		if !ok {
			i = len(pkgs)
			byDir[f[1]] = i
			pkgs = append(pkgs, Package{Dir: f[1]})
		}
		pkgs[i].Entries = append(pkgs[i].Entries, Entry{Name: f[2], Held: strings.Join(f[3:], " ")})
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Dir < pkgs[j].Dir })
	for i := range pkgs {
		sort.Slice(pkgs[i].Entries, func(a, b int) bool { return pkgs[i].Entries[a].Name < pkgs[i].Entries[b].Name })
	}
	return pkgs, nil
}
