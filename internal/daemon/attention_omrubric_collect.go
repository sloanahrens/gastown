package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/attention"
)

// collectOMRubric reads each landing rig's .om.json and returns the om-rubric items for it (gt-qhk1ri).
func (s *attentionSources) collectOMRubric(context.Context) ([]attention.Item, error) {
	if s.omConfig == nil {
		return nil, nil
	}
	reads := map[string]attention.OMRubricRead{}
	for _, rig := range s.landingRigs() {
		if raw, err := s.omConfig(rig); !errors.Is(err, fs.ErrNotExist) {
			reads[rig] = attention.OMRubricRead{Raw: raw, Err: err}
		}
	}
	return attention.OMRubricItems(reads), nil
}

// rigOMConfig reads a rig's main checkout .om.json; a missing checkout is a read failure, not a rig with no rubric (gt-qhk1ri).
func (d *Daemon) rigOMConfig(rig string) ([]byte, error) {
	if rig == "." || filepath.Base(rig) != rig || !filepath.IsLocal(rig) {
		return nil, errors.New("rig name is not one directory name")
	}
	checkout := filepath.Join(d.config.TownRoot, rig, "mayor", "rig")
	if _, err := os.Stat(checkout); errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("rig checkout is missing")
	}
	return os.ReadFile(filepath.Join(checkout, ".om.json"))
}
