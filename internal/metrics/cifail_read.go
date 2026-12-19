package metrics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// CIFailures is one bead's rows in the gate-failure ledger: Lines counts every
// line for the bead, Unparsed those whose log did not parse, Tests the distinct
// package and test pairs and Packages the distinct packages of the parsed lines.
type CIFailures struct {
	Lines, Tests, Packages, Unparsed int
}

type ciFailureLine struct {
	Bead     string `json:"bead"`
	Package  string `json:"package"`
	Test     string `json:"test"`
	Unparsed bool   `json:"unparsed"`
}

// ReadCIFailures reads <town>/.runtime/ci-failures.jsonl through env.ReadFile
// and counts each bead's lines: a missing file is an empty map, a line that is
// not a JSON object or has no bead is skipped, and any other read error is
// returned with the file name.
func ReadCIFailures(env Env) (map[string]CIFailures, error) {
	path := filepath.Join(env.Town, ".runtime", "ci-failures.jsonl")
	data, err := env.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]CIFailures{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	type pair struct{ pkg, test string }
	type tally struct {
		CIFailures
		tests    map[pair]bool
		packages map[string]bool
	}
	beads := map[string]*tally{}
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var line ciFailureLine
		if err := json.Unmarshal(raw, &line); err != nil || line.Bead == "" {
			continue
		}
		t := beads[line.Bead]
		if t == nil {
			t = &tally{tests: map[pair]bool{}, packages: map[string]bool{}}
			beads[line.Bead] = t
		}
		t.Lines++
		if line.Unparsed {
			t.Unparsed++
			continue
		}
		t.tests[pair{line.Package, line.Test}] = true
		t.packages[line.Package] = true
	}
	out := make(map[string]CIFailures, len(beads))
	for bead, t := range beads {
		c := t.CIFailures
		c.Tests, c.Packages = len(t.tests), len(t.packages)
		out[bead] = c
	}
	return out, nil
}
