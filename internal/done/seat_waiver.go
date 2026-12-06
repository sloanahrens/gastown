package done

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/taskfile"
)

// readSeatWaiver reads a file-mode seat's deletes-by-spec claim from its task
// directory: a present file is the claim with its text, a missing one claims
// nothing, and any other read error refuses rather than reading as no waiver
// (gt-btubsc, gt-dc8qe3).
func readSeatWaiver(taskDir string) (revertWaiver, error) {
	path := filepath.Join(taskDir, taskfile.WaiverFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return revertWaiver{}, nil
	}
	if err != nil {
		return revertWaiver{}, fmt.Errorf("reading the seat waiver %s: %w", path, err)
	}
	return revertWaiver{claimed: true, description: string(data)}, nil
}
