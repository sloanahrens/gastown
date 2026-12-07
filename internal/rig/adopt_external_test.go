package rig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAdoptExternalProjectsTable drives adoptBeadsFile over a tracked
// config.yaml: the external_projects block goes, every other line stays byte
// for byte.
func TestAdoptExternalProjectsTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in, want string }{
		{"block in the middle", "prefix: gt\n\nexternal_projects:\n  devops: ../devops\n  om: ../../../om\nissue-prefix: gt\n", "prefix: gt\n\nissue-prefix: gt\n"},
		{"block at the end", "prefix: gt\nexternal_projects:\n  devops: ../devops\n", "prefix: gt\n"},
		{"block at the end without a final newline", "prefix: gt\nexternal_projects:\n  devops: ../devops", "prefix: gt\n"},
		{"one-line flow form", "prefix: gt\nexternal_projects: {devops: ../devops}\nissue-prefix: gt\n", "prefix: gt\nissue-prefix: gt\n"},
		{"quoted key", "prefix: gt\n\"external_projects\":\n  om: ../../../om\n", "prefix: gt\n"},
		{"comment and blank line inside the block stay", "external_projects:\n  devops: ../devops\n\n# kept\n  om: ../om\nprefix: gt\n", "\n# kept\nprefix: gt\n"},
		{"no key is unchanged", "prefix: gt\n\nissue-prefix: gt\n", "prefix: gt\n\nissue-prefix: gt\n"},
		{"nested key is unchanged", "sync:\n  external_projects:\n    om: ../om\n", "sync:\n  external_projects:\n    om: ../om\n"},
		{"commented-out key is unchanged", "prefix: gt\n# external_projects:\n#   devops: ../devops\n", "prefix: gt\n# external_projects:\n#   devops: ../devops\n"},
		{"CRLF line endings are kept", "prefix: gt\r\nexternal_projects:\r\n  om: ../../../om\r\nissue-prefix: gt\r\n", "prefix: gt\r\nissue-prefix: gt\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := string(adoptBeadsFile("config.yaml", []byte(tc.in))); got != tc.want {
				t.Errorf("adoptBeadsFile(config.yaml) = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAdoptTrackedBeadsDropsExternalProjects adopts a repo whose config.yaml
// names a project above the rig root: the adopted copy has no external_projects,
// and metadata.json is written as the repo has it.
func TestAdoptTrackedBeadsDropsExternalProjects(t *testing.T) {
	t.Parallel()
	root, rigsConfig := setupTestTown(t)
	manager, f, _ := testManager(root, rigsConfig)
	const metadata = "{\"database\":\"beads_cl\"}\n"
	url := remoteRepo(t, f, filepath.Join(t.TempDir(), "climbs"), map[string]string{
		".beads/config.yaml":   "prefix: cl\nexternal_projects:\n  devops: ../../../devops\n\n",
		".beads/metadata.json": metadata,
	})
	bare := filepath.Join(t.TempDir(), ".repo.git")
	if err := manager.git.CloneBareWithBranch(url, bare, "main"); err != nil {
		t.Fatalf("CloneBareWithBranch(%s): %v", url, err)
	}
	dir := filepath.Join(t.TempDir(), "rig", ".beads")
	if tracked, err := adoptTrackedBeads(manager.openGitDir(bare, ""), "main", dir); err != nil || !tracked {
		t.Fatalf("adoptTrackedBeads = %v, %v; want the repo's beads files", tracked, err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("reading adopted config.yaml: %v", err)
	}
	if want := "prefix: cl\n\n"; string(got) != want {
		t.Errorf("adopted config.yaml = %q, want %q", got, want)
	}
	if strings.Contains(string(got), "external_projects") {
		t.Errorf("adopted config.yaml still names external_projects: %q", got)
	}
	gotMeta, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading adopted metadata.json: %v", err)
	}
	if string(gotMeta) != metadata {
		t.Errorf("adopted metadata.json = %q, want %q", gotMeta, metadata)
	}
}
