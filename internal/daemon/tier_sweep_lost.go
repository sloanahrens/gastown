package daemon

import (
	"errors"
	"io/fs"
)

// tierSweepRunLost reports whether an earlier cycle's sweep run left no result:
// the run was adopted, and the read after its Job ended found no result file.
// A cycle records such a run as lost instead of a RED result (gt-g2e172).
func tierSweepRunLost(adopted bool, readErr error) bool {
	return adopted && errors.Is(readErr, fs.ErrNotExist)
}
