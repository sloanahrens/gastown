package land

import (
	"errors"
	"fmt"
	"strings"
)

// PinDiffer is the one read PinInputsUntouched makes.
type PinDiffer interface {
	DiffNameOnly(base, head string) ([]string, error)
}

// PinInputsUntouched refuses a landing that changes one of trustPaths, the pin
// program and its build inputs, since the gate trusts the digests a candidate's
// pin check prints only when they are untouched (gt-ol09pa, dv-2t4cs).
func PinInputsUntouched(g PinDiffer, base, merged string, trustPaths []string) error {
	if len(trustPaths) == 0 {
		return errors.New("no trust paths given")
	}
	changed, err := g.DiffNameOnly(base, merged)
	if err != nil {
		return fmt.Errorf("diff %s...%s: %w", base, merged, err)
	}
	for _, path := range changed {
		for _, trust := range trustPaths {
			// A trust path ending in "/" names a directory; otherwise the
			// element boundary is added, so "dir" never matches "dirx/file".
			if path == trust || strings.HasPrefix(path, strings.TrimSuffix(trust, "/")+"/") {
				return fmt.Errorf("landing changes trusted pin input %s", path)
			}
		}
	}
	return nil
}
