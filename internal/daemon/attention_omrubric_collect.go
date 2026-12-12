package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/steveyegge/gastown/internal/attention"
)

// collectOMRubric raises om's item per landing rig whose repo .om.json rubric omits a default or cannot be read; a missing file and a nil read raise nothing (gt-qhk1ri).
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

// rigOMConfig is the production read: a rig's main checkout .om.json.
func (d *Daemon) rigOMConfig(rig string) ([]byte, error) {
	return os.ReadFile(filepath.Join(d.config.TownRoot, rig, "mayor", "rig", ".om.json"))
}
