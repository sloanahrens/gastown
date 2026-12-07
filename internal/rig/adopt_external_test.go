package rig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAdoptExternalProjectsTable: every form of external_projects goes from a
// tracked config.yaml, and every other line stays byte for byte.
func TestAdoptExternalProjectsTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in, want string }{
		{"block in the middle", "prefix: gt\n\nexternal_projects:\n  devops: ../devops\n  om: ../../../om\nissue-prefix: gt\n", "prefix: gt\n\nissue-prefix: gt\n"},
		{"block at the end", "prefix: gt\nexternal_projects:\n  devops: ../devops\n", "prefix: gt\n"},
		{"block at the end without a final newline", "prefix: gt\nexternal_projects:\n  devops: ../devops", "prefix: gt\n"},
		{"one-line flow form", "prefix: gt\nexternal_projects: {devops: ../devops}\nissue-prefix: gt\n", "prefix: gt\nissue-prefix: gt\n"},
		{"multi-line flow sequence, closing bracket at column zero", "prefix: gt\nexternal_projects: [\n  ../devops,\n  ../../../om\n]\nissue-prefix: gt\n", "prefix: gt\nissue-prefix: gt\n"},
		{"multi-line flow mapping", "prefix: gt\nexternal_projects: {\n  devops: ../devops,\n  om: ../../../om\n}\nissue-prefix: gt\n", "prefix: gt\nissue-prefix: gt\n"},
		{"indented block sequence", "prefix: gt\nexternal_projects:\n  - ../devops\n  - ../../../om\nissue-prefix: gt\n", "prefix: gt\nissue-prefix: gt\n"},
		{"column-zero block sequence", "prefix: gt\nexternal_projects:\n- ../devops\n- ../../../om\nissue-prefix: gt\n", "prefix: gt\nissue-prefix: gt\n"},
		{"quoted key", "prefix: gt\n\"external_projects\":\n  om: ../../../om\n", "prefix: gt\n"},
		{"comment and blank line inside the block stay", "external_projects:\n  devops: ../devops\n\n# kept\n  om: ../om\nprefix: gt\n", "\n# kept\nprefix: gt\n"},
		{"no key is unchanged", "prefix: gt\n\nissue-prefix: gt\n", "prefix: gt\n\nissue-prefix: gt\n"},
		{"nested key is unchanged", "sync:\n  external_projects:\n    om: ../om\n", "sync:\n  external_projects:\n    om: ../om\n"},
		{"commented-out key is unchanged", "prefix: gt\n# external_projects:\n#   devops: ../devops\n", "prefix: gt\n# external_projects:\n#   devops: ../devops\n"},
		{"CRLF line endings are kept", "prefix: gt\r\nexternal_projects:\r\n  om: ../../../om\r\nissue-prefix: gt\r\n", "prefix: gt\r\nissue-prefix: gt\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := adoptBeadsFile("config.yaml", []byte(tc.in))
			if err != nil || string(got) != tc.want {
				t.Errorf("adoptBeadsFile(config.yaml) = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// TestAdoptExternalProjectsRefuses drives adoptBeadsFile over sources that name
// the key but cannot be cleanly removed from: each is an error naming config.yaml.
func TestAdoptExternalProjectsRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in string }{
		{"unclosed flow", "prefix: gt\nexternal_projects: {devops: ../devops\n"},
		{"text after the first document", "external_projects: {devops: ../devops}\n---\nprefix: gt\n"},
		{"key on a one-line top-level flow", "{external_projects: {devops: ../devops}, prefix: gt}\n"},
		{"flow value that spans the next key", "{external_projects: [a,\n  b], prefix: gt}\n"},
		{"quoted continuation that does not parse", "{external_projects: [a,\n  \"b\"], prefix: gt}\n"},
		{"duplicate top-level key", "prefix: a\nprefix: b\nexternal_projects: [x]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := adoptBeadsFile("config.yaml", []byte(tc.in))
			if err == nil || !strings.Contains(err.Error(), "config.yaml") {
				t.Errorf("adoptBeadsFile(config.yaml) = %q, %v; want an error naming config.yaml", got, err)
			}
		})
	}
}

// TestAdoptTrackedBeadsDropsExternalProjects: the adopted config.yaml drops a
// project above the rig root; metadata.json is copied as the repo has it.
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
	gotMeta, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading adopted metadata.json: %v", err)
	}
	if string(gotMeta) != metadata {
		t.Errorf("adopted metadata.json = %q, want %q", gotMeta, metadata)
	}
}

// TestAdoptTrackedBeadsRefusesUncleanRemoval adopts a repo whose config.yaml
// names external_projects in an unclosed flow: the adopt fails and writes neither
// file.
func TestAdoptTrackedBeadsRefusesUncleanRemoval(t *testing.T) {
	t.Parallel()
	root, rigsConfig := setupTestTown(t)
	manager, f, _ := testManager(root, rigsConfig)
	url := remoteRepo(t, f, filepath.Join(t.TempDir(), "unclosed"), map[string]string{
		".beads/config.yaml":   "prefix: un\nexternal_projects: {devops: ../devops\n",
		".beads/metadata.json": "{\"database\":\"beads_un\"}\n",
	})
	bare := filepath.Join(t.TempDir(), ".repo.git")
	if err := manager.git.CloneBareWithBranch(url, bare, "main"); err != nil {
		t.Fatalf("CloneBareWithBranch(%s): %v", url, err)
	}
	dir := filepath.Join(t.TempDir(), "rig", ".beads")
	if _, err := adoptTrackedBeads(manager.openGitDir(bare, ""), "main", dir); err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("adoptTrackedBeads error = %v; want one naming config.yaml", err)
	}
	for _, name := range []string{"config.yaml", "metadata.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s written by a refused adopt: stat error %v", name, err)
		}
	}
}
