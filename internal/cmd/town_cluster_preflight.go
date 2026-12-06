package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// renderedMountedSecrets returns the Secrets the rendered Deployments in dir mount,
// once each. It refuses a file it cannot read, and a directory with no Deployment.
func renderedMountedSecrets(dir string) ([]planMountedSecret, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read the rendered directory %s: %w", dir, err)
	}
	var bodies [][]byte
	deployments := 0
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("cannot read the rendered file %s: %w", path, err)
		}
		kind, err := planRenderedKind(raw)
		if err != nil {
			return nil, fmt.Errorf("the rendered file %s: %w", path, err)
		}
		if kind == "Deployment" {
			deployments++
		}
		bodies = append(bodies, raw)
	}
	if deployments == 0 {
		return nil, fmt.Errorf("the rendered directory %s holds no Deployment document, so no Secret it mounts can be checked", dir)
	}
	return planMountedSecrets(bodies)
}

// planRenderedKind is the kind of a file's one document, or "" when it is empty.
// A second document is refused: planMountedSecrets reads only the first.
func planRenderedKind(raw []byte) (string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc map[string]any
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot parse its document: %w", err)
	}
	var next any
	err = dec.Decode(&next)
	if err == nil {
		return "", errors.New("holds more than one document, and only the first would be checked")
	}
	if !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("cannot parse its second document: %w", err)
	}
	kind, _ := doc["kind"].(string)
	return kind, nil
}
