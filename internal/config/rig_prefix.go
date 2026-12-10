package config

import (
	"path/filepath"
	"strings"
)

// ConfiguredRigPrefix returns the beads prefix configured for rigName in
// rigs.json, and whether one was configured. It is the lookup for callers that
// cannot accept a guess: GetRigPrefix answers "gt" when the registry is
// missing, the rig is absent or it has no prefix. GetRigPrefix is unchanged and
// keeps that fallback for the callers that build ids and paths. The prefix
// returned has one trailing "-" stripped; ok is false on a load error of any
// kind, an absent rig, no beads config or an empty prefix.
func ConfiguredRigPrefix(townRoot, rigName string) (prefix string, ok bool) {
	rigsConfig, err := LoadRigsConfig(filepath.Join(townRoot, "mayor", "rigs.json"))
	if err != nil {
		return "", false
	}
	entry, found := rigsConfig.Rigs[rigName]
	if !found || entry.BeadsConfig == nil {
		return "", false
	}
	prefix = strings.TrimSuffix(entry.BeadsConfig.Prefix, "-")
	if prefix == "" {
		return "", false
	}
	return prefix, true
}
