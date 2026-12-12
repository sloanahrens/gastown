package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/constants"
)

// collectOMRubric reads each landing rig's repo .om.json and returns the om-rubric items for it (gt-qhk1ri).
func (s *attentionSources) collectOMRubric(context.Context) ([]attention.Item, error) {
	if s.omConfig == nil {
		return nil, nil
	}
	reads := map[string]attention.OMRubricRead{}
	for _, rig := range s.landingRigs() {
		raw, err := s.omConfig(rig)
		if raw == nil && err == nil {
			continue
		}
		reads[rig] = attention.OMRubricRead{Raw: raw, Err: err}
	}
	return attention.OMRubricItems(reads), nil
}

// readRigOMConfig reads a rig's .om.json at origin/main from its bare repository, answering nil bytes and a nil error when the tree has none (gt-qhk1ri). It never reads the local main: a fetch moves only refs/remotes/origin/main, so a bare repo's refs/heads/main stays at its clone-time commit (gt-r5rrhp).
func readRigOMConfig(townRoot, rig string, git func(args ...string) (string, error)) ([]byte, error) {
	if rig == "" || rig == "." || rig == ".." || strings.ContainsAny(rig, `/\`) {
		return nil, fmt.Errorf("rig name %q is not a plain name; its bare repository cannot be located", rig)
	}
	bare := constants.RigBareRepoPath(filepath.Join(townRoot, rig))
	listed, err := git("--git-dir="+bare, "ls-tree", "--name-only", "origin/main", "--", ".om.json")
	if err != nil {
		return nil, err
	}
	if listed == "" {
		return nil, nil
	}
	raw, err := git("--git-dir="+bare, "show", "origin/main:.om.json")
	if err != nil {
		return nil, err
	}
	return []byte(raw), nil
}
