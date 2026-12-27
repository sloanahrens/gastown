package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/steveyegge/gastown/deploy/k8s"
	forgejorunner "github.com/steveyegge/gastown/deploy/k8s/forgejo-runner"
	forgejoserver "github.com/steveyegge/gastown/deploy/k8s/forgejo-server"
	"github.com/steveyegge/gastown/internal/k8spolicy"
)

// planRunnerAndForgejoFiles returns the runner files in apply order, then the
// Forgejo server's Deployment as 99-forgejo.yaml, its host read from k8s.ControlHostsYAML
// the way forgejoObjectsFrom reads it; an error from either source or a repeated name fails.
func planRunnerAndForgejoFiles() ([]planRunnerFile, error) {
	return planRunnerAndForgejoFilesFrom(
		func() ([]planRunnerFile, error) { return planRunnerFiles(forgejorunner.Build, forgejorunner.YAML) },
		func() (planRunnerFile, error) { return planForgejoFileFromHosts(k8s.ControlHostsYAML) },
	)
}

// planForgejoFileFromHosts reads the control plane host from a hosts file as forgejoObjectsFrom does and returns the Forgejo server's file.
func planForgejoFileFromHosts(hostsYAML []byte) (planRunnerFile, error) {
	host, err := k8spolicy.ControlPlaneHost(hostsYAML)
	if err != nil {
		return planRunnerFile{}, fmt.Errorf("reading the control plane host for the Forgejo server: %w", err)
	}
	return planForgejoServerFile(forgejoserver.Objects, host, forgejorunner.YAML)
}

// planRunnerAndForgejoFilesFrom is planRunnerAndForgejoFiles with its two sources
// given, so a failure of either can be driven from a test. An error returns no
// files.
func planRunnerAndForgejoFilesFrom(runners func() ([]planRunnerFile, error), forgejo func() (planRunnerFile, error)) ([]planRunnerFile, error) {
	files, err := runners()
	if err != nil {
		return nil, fmt.Errorf("planning the runner files: %w", err)
	}
	server, err := forgejo()
	if err != nil {
		return nil, fmt.Errorf("planning the Forgejo server's file: %w", err)
	}
	files = append(files, server)
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		if seen[file.Name] {
			return nil, fmt.Errorf("the plan holds two files named %s", file.Name)
		}
		seen[file.Name] = true
	}
	return files, nil
}

// planForgejoServerFile returns the Forgejo server's Deployment forgejo, read from
// objects(host), as the plan file 99-forgejo.yaml. Only that object is encoded: the
// Service, claim and Namespace are not in the plan. An error returns no file.
func planForgejoServerFile(objects func(string) ([]map[string]any, error), host string, encode func(io.Writer, any) error) (planRunnerFile, error) {
	objs, err := objects(host)
	if err != nil {
		return planRunnerFile{}, fmt.Errorf("reading the Forgejo server's objects: %w", err)
	}
	for _, obj := range objs {
		meta, _ := obj["metadata"].(map[string]any)
		if obj["kind"] != "Deployment" || meta["name"] != "forgejo" {
			continue
		}
		var body bytes.Buffer
		if err := encode(&body, obj); err != nil {
			return planRunnerFile{}, fmt.Errorf("encoding the Forgejo server's Deployment forgejo: %w", err)
		}
		return planRunnerFile{Name: "99-forgejo.yaml", Body: body.Bytes()}, nil
	}
	return planRunnerFile{}, errors.New("the Forgejo server has no Deployment named forgejo")
}
