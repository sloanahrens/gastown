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

// pinImage pins ref to the digest path records. An image imagevalues leaves
// unchanged without a recorded digest (another image, or one already a digest)
// is returned without reading path.
func (d *Daemon) pinImage(path, ref string) (string, error) {
	if pinned, err := imagevalues.Pinned("", ref); err == nil && pinned == ref {
		return ref, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the image pin file %s is missing", path)
	}
	if err != nil {
		return "", fmt.Errorf("the image pin file %s cannot be read: %w", path, err)
	}
	pinned, err := imagevalues.Pinned(string(data), ref)
	if err != nil {
		return "", fmt.Errorf("the image pin file %s holds %q: %w", path, string(data), err)
	}
	return pinned, nil
}

// polecatImagePin reads path and pins polecatImagePinRef to the digest it holds.
func (d *Daemon) polecatImagePin(path string) (string, error) {
	return d.pinImage(path, polecatImagePinRef)
}

// checkPolecatImagePin files one escalation when path cannot pin the polecat image.
func (d *Daemon) checkPolecatImagePin(path string) {
	if _, err := d.polecatImagePin(path); err != nil {
		d.escalate(polecatImagePinSource, fmt.Sprintf(
			"the daemon pod cannot name the polecat digest to run (running gt commit %s): %v; sandbox seats will be refused; roll the daemon (gt update)",
			version.BuildCommit(), err))
	}
}
