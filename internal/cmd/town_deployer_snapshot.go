package cmd

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

// deployerSnapshotFiles returns the deployer's plan inputs from the town at
// townRoot, keyed by their path relative to it, and writes nothing: the
// recorded render flags with dir and out emptied, the image values and the
// secrets manifest byte for byte, and settings/daemon.env rebuilt sorted from
// containerEnv. It refuses, returning no files, on a missing or unmounted
// record, an unreadable input, a secret-named key, or a newline value.
func deployerSnapshotFiles(townRoot string, containerEnv func(string) (map[string]string, error)) (map[string][]byte, error) {
	gastownDir := filepath.Join(townRoot, "gastown")
	recordPath := renderFlagsPathIn(townRoot)
	flags, ok, err := loadRenderFlags(recordPath)
	if err != nil {
		return nil, fmt.Errorf("gt town deployer snapshot: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("gt town deployer snapshot: no render has recorded its flags at %s", recordPath)
	}
	if !flags.mountedSecretsGiven {
		return nil, fmt.Errorf("gt town deployer snapshot: the recorded flags %s were given without --mounted-secrets, so the render would probe a config directory the deployer cannot read", recordPath)
	}
	rec := flags.record()
	rec.Dir, rec.Out = "", ""
	// The record holds only strings, bools, ints and a string slice, so it encodes.
	record, _ := json.MarshalIndent(rec, "", "  ")
	// Each key is the relative form of the path the town reads: the path
	// function's answer with the root emptied, and the same filepath.Join for
	// the secrets manifest.
	files := map[string][]byte{renderFlagsPathIn(""): record}
	for _, in := range []struct{ rel, path string }{
		{imagevalues.PathIn("gastown"), imagevalues.PathIn(gastownDir)},
		{filepath.Join("gastown", secretsManifestRelPath), filepath.Join(gastownDir, secretsManifestRelPath)},
	} {
		data, err := os.ReadFile(in.path)
		if err != nil {
			return nil, fmt.Errorf("gt town deployer snapshot: read %s: %w", in.path, err)
		}
		files[in.rel] = data
	}
	envPath := config.DaemonEnvPath(townRoot)
	env, err := containerEnv(townRoot)
	if err != nil {
		return nil, fmt.Errorf("gt town deployer snapshot: read the daemon environment %s: %w", envPath, err)
	}
	var daemonEnv []byte
	for _, name := range slices.Sorted(maps.Keys(env)) {
		value := env[name]
		if config.SecretNamePattern.MatchString(name) {
			return nil, fmt.Errorf("gt town deployer snapshot: the daemon environment %s key %q is secret-named", envPath, name)
		}
		if strings.Contains(value, "\n") {
			return nil, fmt.Errorf("gt town deployer snapshot: the daemon environment %s key %q holds a newline", envPath, name)
		}
		daemonEnv = append(append(append(append(daemonEnv, name...), '='), value...), '\n')
	}
	files[config.DaemonEnvPath("")] = daemonEnv
	return files, nil
}
