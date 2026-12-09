package land

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pinGitFake records each call as a string and answers it with a fixed error.
type pinGitFake struct {
	calls            []string
	add, commit, rev error
	sha              string
}

func (f *pinGitFake) Add(paths ...string) error {
	f.calls = append(f.calls, "Add "+strings.Join(paths, " "))
	return f.add
}

func (f *pinGitFake) CommitPaths(message string, paths ...string) error {
	f.calls = append(f.calls, "CommitPaths "+message+" "+strings.Join(paths, " "))
	return f.commit
}

func (f *pinGitFake) Rev(ref string) (string, error) {
	f.calls = append(f.calls, "Rev "+ref)
	return f.sha, f.rev
}

// pinManifestFile writes body at dir's ManifestPath with mode and returns the path.
func pinManifestFile(t *testing.T, dir, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, ManifestPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("making the manifest directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("writing the manifest: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("setting the manifest mode: %v", err)
	}
	return path
}

func TestWritePinCommit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := pinManifestFile(t, dir, pinRewriteManifest, 0o640)
	g := &pinGitFake{sha: "0123456789abcdef0123456789abcdef01234567"}
	sha, err := WritePinCommit(dir, g, PinDigests{AMD64: pinARM64, ARM64: pinAMD64}, "pin the digests")
	if err != nil || sha != g.sha {
		t.Fatalf("WritePinCommit = %q, %v; want %q, nil", sha, err, g.sha)
	}
	if got, rerr := os.ReadFile(path); rerr != nil || string(got) != pinRewriteWant {
		t.Errorf("manifest = %q, %v; want %q", got, rerr, pinRewriteWant)
	}
	if info, serr := os.Stat(path); serr != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v; want 0640", info, serr)
	}
	if got, want := strings.Join(g.calls, "\n"), "Add "+ManifestPath+"\nCommitPaths pin the digests "+ManifestPath+"\nRev HEAD"; got != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// TestWritePinCommitFailure drives every refusal and failing git step: each
// returns an error, leaves the manifest as it was, and calls no step after it.
func TestWritePinCommitFailure(t *testing.T) {
	t.Parallel()
	newD := PinDigests{AMD64: pinARM64, ARM64: pinAMD64}
	cases := []struct {
		name      string
		body      string
		asDir     bool
		readOnly  bool
		d         PinDigests
		fake      *pinGitFake
		wantErr   string
		wantCalls int
	}{
		{"digests already the pin", pinRewriteManifest, false, false, PinDigests{AMD64: pinAMD64, ARM64: pinARM64}, &pinGitFake{}, "already holds", 0},
		{"unparsable manifest", "key = 1\n", false, false, newD, &pinGitFake{}, "no [gt-apply]", 0},
		{"unreadable manifest", "", true, false, newD, &pinGitFake{}, "read " + ManifestPath, 0},
		{"missing manifest", "", false, false, newD, &pinGitFake{}, "stat " + ManifestPath, 0},
		{"write refused", pinRewriteManifest, false, true, newD, &pinGitFake{}, "write " + ManifestPath, 0},
		{"add fails", pinRewriteManifest, false, false, newD, &pinGitFake{add: errors.New("add refused")}, "add " + ManifestPath, 1},
		{"commit fails", pinRewriteManifest, false, false, newD, &pinGitFake{commit: errors.New("commit refused")}, "commit " + ManifestPath, 2},
		{"rev fails", pinRewriteManifest, false, false, newD, &pinGitFake{rev: errors.New("rev refused")}, "rev HEAD", 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, ManifestPath)
			if tc.asDir {
				if err := os.MkdirAll(path, 0o755); err != nil {
					t.Fatalf("making the pin path a directory: %v", err)
				}
			} else if tc.body != "" {
				pinManifestFile(t, dir, tc.body, 0o640)
			}
			if tc.readOnly {
				host := filepath.Dir(path)
				//testpolicy:allow no-exec-files — the target is the fixture directory: a read-only dir needs its search bit
				if err := os.Chmod(host, 0o555); err != nil {
					t.Fatalf("making the pin directory read-only: %v", err)
				}
				//testpolicy:allow no-exec-files — cleanup needs the fixture directory's search bit back
				t.Cleanup(func() { _ = os.Chmod(host, 0o755) })
			}
			sha, err := WritePinCommit(dir, tc.fake, tc.d, "pin the digests")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("WritePinCommit = %q, %v; want an error containing %q", sha, err, tc.wantErr)
			}
			if len(tc.fake.calls) != tc.wantCalls {
				t.Errorf("calls = %v, want %d", tc.fake.calls, tc.wantCalls)
			}
			if got, rerr := os.ReadFile(path); tc.body != "" && (rerr != nil || string(got) != tc.body) {
				t.Errorf("manifest = %q, %v; want the original back", got, rerr)
			} else if tc.body == "" && !tc.asDir && rerr == nil {
				t.Errorf("the missing manifest was created")
			}
		})
	}
}
