package daemon

import (
	"errors"
	"fmt"
	"os"

	"github.com/steveyegge/gastown/internal/imagevalues"
	"github.com/steveyegge/gastown/internal/version"
)

// polecatImagePinSource names the pin check; polecatImagePinRef is the sandbox polecat image reference pinned to the pod's recorded digest.
const polecatImagePinSource, polecatImagePinRef = "polecat_image_pin", "gastown-polecat:dev"

// polecatImagePin reads path and pins polecatImagePinRef to the digest it holds.
func (d *Daemon) polecatImagePin(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the image pin file %s is missing", path)
	}
	if err != nil {
		return "", fmt.Errorf("the image pin file %s cannot be read: %w", path, err)
	}
	pinned, err := imagevalues.Pinned(string(data), polecatImagePinRef)
	if err != nil {
		return "", fmt.Errorf("the image pin file %s holds %q: %w", path, string(data), err)
	}
	return pinned, nil
}

// checkPolecatImagePin files one escalation when path cannot pin the polecat image.
func (d *Daemon) checkPolecatImagePin(path string) {
	if _, err := d.polecatImagePin(path); err != nil {
		d.escalate(polecatImagePinSource, fmt.Sprintf(
			"the daemon pod cannot name the polecat digest to run (running gt commit %s): %v; sandbox seats will be refused; roll the daemon (gt update)",
			version.BuildCommit(), err))
	}
}
