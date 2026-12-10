package land

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// PinDiffer is the one read PinInputsUntouched makes.
type PinDiffer interface {
	DiffNameOnly(base, head string) ([]string, error)
}

// PinInputsUntouched refuses a landing that changes one of trustPaths, the pin
// program and its build inputs, since the gate trusts the digests a candidate's
// pin check prints only when they are untouched (gt-ol09pa, dv-2t4cs). A changed
// Go test file is skipped: neither `go run ./cmd/gt-host pin` nor the gt-apply
// build compiles it, so it cannot change the digests, and refusing it forced a
// hand re-pin for a test-only change (gt-htq1se).
func PinInputsUntouched(g PinDiffer, base, merged string, trustPaths []string) error {
	if len(trustPaths) == 0 {
		return errors.New("no trust paths given")
	}
	changed, err := g.DiffNameOnly(base, merged)
	if err != nil {
		return fmt.Errorf("diff %s...%s: %w", base, merged, err)
	}
	for _, changedPath := range changed {
		// Skip before matching trust paths: a trust path that names a test
		// file exactly is skipped too, and the suffix test is case-sensitive
		// like Go's own _test.go rule.
		if strings.HasSuffix(path.Base(changedPath), "_test.go") {
			continue
		}
		for _, trust := range trustPaths {
			// A trust path ending in "/" names a directory; otherwise the
			// element boundary is added, so "dir" never matches "dirx/file".
			if changedPath == trust || strings.HasPrefix(changedPath, strings.TrimSuffix(trust, "/")+"/") {
				return fmt.Errorf("landing changes trusted pin input %s", changedPath)
			}
		}
	}
	return nil
}
