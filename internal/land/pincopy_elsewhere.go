package land

import (
	"encoding/hex"
	"errors"
	"fmt"
)

// PinGrepper is the one read DigestsOnlyInPin makes, as *git.Git provides it (gt-uc1aan).
type PinGrepper interface {
	GrepFilesAtRev(rev string, needles ...string) ([]string, error)
}

// DigestsOnlyInPin refuses a pin copy when a gt-apply digest appears in a tracked file of rev other than the pin file (dv-2t4cs A2).
func DigestsOnlyInPin(g PinGrepper, rev string, digests ...string) error {
	if len(digests) == 0 {
		return errors.New("pin copy: no digest given")
	}
	for _, d := range digests {
		b, err := hex.DecodeString(d)
		if err != nil || len(b) != 32 || hex.EncodeToString(b) != d {
			return fmt.Errorf("pin copy: digest %q is not 64 lowercase hex characters", d)
		}
	}
	files, err := g.GrepFilesAtRev(rev, digests...)
	if err != nil {
		return fmt.Errorf("grep pin digests at %s: %w", rev, err)
	}
	var elsewhere []string
	for _, f := range files {
		if f != ManifestPath && len(elsewhere) < 5 {
			elsewhere = append(elsewhere, f)
		}
	}
	if len(elsewhere) != 0 {
		return fmt.Errorf("pin copy: gt-apply digest also held by %v (only %s may hold it)", elsewhere, ManifestPath)
	}
	return nil
}
