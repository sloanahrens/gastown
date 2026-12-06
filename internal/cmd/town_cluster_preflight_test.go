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

// TestClusterPreflightRenderedMountedSecretsNames: a .yml Deployment is read like a
// .yaml one; a subdirectory, or a file with another extension, is refused by name.
func TestClusterPreflightRenderedMountedSecretsNames(t *testing.T) {
	t.Parallel()
	mounted := []planMountedSecret{{namespace: "gt-restore", name: "gt-secret"}, {namespace: "gt-restore", name: "gt-tls"}}
	cases := []struct {
		name   string
		files  map[string]string
		dirs   []string
		want   []planMountedSecret
		refuse string
	}{
		{"a .yml Deployment", map[string]string{"deployment.yml": clusterPreflightDeployment}, nil, mounted, ""},
		{"a subdirectory", map[string]string{"deployment.yaml": clusterPreflightDeployment}, []string{"nested"}, nil, "nested"},
		{"a file with another extension", map[string]string{"deployment.yaml": clusterPreflightDeployment, "deployment.json": clusterPreflightDeployment}, nil, nil, "deployment.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := clusterPreflightFiles(tc.files)(t, t.TempDir())
			for _, sub := range tc.dirs {
				if err := os.Mkdir(filepath.Join(dir, sub), 0o755); err != nil {
					t.Fatalf("making the subdirectory %s: %v", sub, err)
				}
			}
			got, err := renderedMountedSecrets(dir)
			if tc.refuse != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refuse) {
					t.Fatalf("renderedMountedSecrets = %v, want a refusal naming %q", err, tc.refuse)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("renderedMountedSecrets = %v, %v, want %v and no error", got, err, tc.want)
			}
		})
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
