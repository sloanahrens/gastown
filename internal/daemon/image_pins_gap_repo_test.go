package daemon

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestImagePinsGapRepo(t *testing.T) {
	t.Parallel()
	const wantErr = "rig gastown: its merge_queue.forgejo remote_url does not name an owner and repository"
	const head = `{"type":"rig","version":1,"name":"gastown","merge_queue":{"forgejo":{"remote_url":`
	for _, tc := range []struct{ name, body, owner, repo, notInErr string }{
		{"names owner and repository", head + `"https://forgejo.example/acme/gt.git"}}}`, "acme", "gt", ""},
		{"no forgejo block", `{"type":"rig","version":1,"name":"gastown"}`, "", "", ""},
		{"empty remote", head + `""}}}`, "", "", ""},
		{"remote names no repository", head + `"https://bot:hunter2@forgejo.example/"}}}`, "", "", "hunter2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			writeDaemonRigConfigFile(t, filepath.Join(townRoot, rebuildGTSourceRig), tc.body)
			d := &Daemon{config: &Config{TownRoot: townRoot}, logger: discardLogger}
			useGitfake(t, d)
			owner, repo, err := d.imagePinsGapRepo()
			if tc.owner != "" {
				if err != nil || owner != tc.owner || repo != tc.repo {
					t.Fatalf("imagePinsGapRepo() = %q/%q, %v; want %q/%q", owner, repo, err, tc.owner, tc.repo)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), wantErr) || owner != "" || repo != "" ||
				(tc.notInErr != "" && strings.Contains(err.Error(), tc.notInErr)) {
				t.Fatalf("imagePinsGapRepo() = %q/%q, %v; want no owner or repo and error %q without %q", owner, repo, err, wantErr, tc.notInErr)
			}
		})
	}
}
