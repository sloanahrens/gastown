package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const clusterPreflightDeployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: gt\n  namespace: gt-restore\nspec:\n  template:\n    spec:\n      volumes: [{name: a, secret: {secretName: gt-secret}}, {name: b, secret: {secretName: gt-tls}}]\n"
const clusterPreflightService = "apiVersion: v1\nkind: Service\nmetadata:\n  name: gt\n  namespace: gt-restore\n"

// clusterPreflightFiles writes the named files into a test directory and returns it.
func clusterPreflightFiles(files map[string]string) func(t *testing.T, dir string) string {
	return func(t *testing.T, dir string) string {
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatalf("writing the rendered file %s: %v", name, err)
			}
		}
		return dir
	}
}

// TestClusterPreflightRenderedMountedSecrets: a Deployment's two mounted Secrets
// come back in its namespace, and the Service beside it adds none.
func TestClusterPreflightRenderedMountedSecrets(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"deployment.yaml": clusterPreflightDeployment, "service.yaml": clusterPreflightService})(t, t.TempDir())
	got, err := renderedMountedSecrets(dir)
	if err != nil {
		t.Fatalf("renderedMountedSecrets = %v, want the two Secrets the Deployment mounts", err)
	}
	want := []planMountedSecret{{namespace: "gt-restore", name: "gt-secret"}, {namespace: "gt-restore", name: "gt-tls"}}
	if !slices.Equal(got, want) {
		t.Fatalf("renderedMountedSecrets = %v, want %v", got, want)
	}
}

// TestClusterPreflightRenderedMountedSecretsNone: a Deployment mounting no Secret
// returns an empty list and no error.
func TestClusterPreflightRenderedMountedSecretsNone(t *testing.T) {
	t.Parallel()
	dir := clusterPreflightFiles(map[string]string{"deployment.yaml": "kind: Deployment\nmetadata:\n  namespace: gt-restore\nspec:\n  template:\n    spec: {}\n"})(t, t.TempDir())
	if got, err := renderedMountedSecrets(dir); err != nil || len(got) != 0 {
		t.Fatalf("renderedMountedSecrets = %v, %v, want an empty list and no error", got, err)
	}
}

// TestClusterPreflightRenderedMountedSecretsRefuses: each directory, file or
// document that cannot be read, and a directory with no Deployment, is an error.
func TestClusterPreflightRenderedMountedSecretsRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, want string
		setup      func(t *testing.T, dir string) string
	}{
		{"an unreadable directory", "cannot read the rendered directory", func(t *testing.T, dir string) string { return filepath.Join(dir, "missing") }},
		{"an unreadable file", "cannot read the rendered file", func(t *testing.T, dir string) string {
			if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "deployment.yaml")); err != nil {
				t.Fatalf("linking the unreadable file: %v", err)
			}
			return dir
		}},
		{"an unparsable document", "cannot parse its document", clusterPreflightFiles(map[string]string{"deployment.yaml": "kind: [\n"})},
		{"a second document that does not parse", "cannot parse its second document", clusterPreflightFiles(map[string]string{"deployment.yaml": clusterPreflightDeployment + "---\nkind: [\n"})},
		{"two documents in one file", "holds more than one document", clusterPreflightFiles(map[string]string{"deployment.yaml": clusterPreflightDeployment + "---\n" + clusterPreflightService})},
		{"no Deployment", "holds no Deployment document", clusterPreflightFiles(map[string]string{"service.yaml": clusterPreflightService})},
		{"volumes that are not a list", "volumes is not a list", clusterPreflightFiles(map[string]string{"deployment.yaml": "kind: Deployment\nmetadata:\n  name: gt\nspec:\n  template:\n    spec:\n      volumes: unreadable\n"})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := tc.setup(t, t.TempDir())
			if _, err := renderedMountedSecrets(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("renderedMountedSecrets = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}
