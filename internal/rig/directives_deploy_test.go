package rig

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/git/gitfake"
)

type directiveRepo struct {
	files map[string]string
	errs  map[string]error
	ref   string
}

func (d *directiveRepo) ShowFileBytesAtRev(ref, path string) ([]byte, error) {
	d.ref = ref
	if err := d.errs[path]; err != nil {
		return nil, err
	}
	data, ok := d.files[path]
	if !ok {
		return nil, git.ErrNotAtRef
	}
	return []byte(data), nil
}
func (d *directiveRepo) open(string) RepoFileReader { return d }
func TestReadRigDirectivesReadsTheRepoMain(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigRepoDir(t, townRoot, "mango")
	repo := &directiveRepo{files: map[string]string{".gastown/directives/polecat.md": "cloud rules\n", ".gastown/directives/_common.md": "shared rules\n"}}
	got, err := ReadRigDirectives(repo.open, townRoot, "mango")
	if err != nil || len(got) != 2 || string(got["polecat.md"]) != "cloud rules\n" || string(got["_common.md"]) != "shared rules\n" {
		t.Fatalf("ReadRigDirectives = %q, %v; want polecat.md and _common.md with their bytes", got, err)
	}
	if repo.ref != "refs/remotes/origin/main" {
		t.Errorf("read at %q, want refs/remotes/origin/main", repo.ref)
	}
}
func TestReadRigDirectivesWithNothingThere(t *testing.T) {
	t.Parallel()
	for _, withRepo := range []bool{false, true} {
		townRoot := t.TempDir()
		if withRepo {
			rigRepoDir(t, townRoot, "mango")
		}
		repo := &directiveRepo{}
		got, err := ReadRigDirectives(repo.open, townRoot, "mango")
		if err != nil || len(got) != 0 {
			t.Fatalf("withRepo=%v: ReadRigDirectives = %q, %v; want empty map and no error", withRepo, got, err)
		}
		if !withRepo && repo.ref != "" {
			t.Errorf("read at %q with no .repo.git, want no read", repo.ref)
		}
	}
}
func TestReadRigDirectivesRefusesAnUnreadableRepo(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigRepoDir(t, townRoot, "mango")
	readErr := errors.New("fatal: bad object refs/remotes/origin/main")
	repo := &directiveRepo{files: map[string]string{".gastown/directives/_common.md": "shared rules\n"}, errs: map[string]error{".gastown/directives/polecat.md": readErr}}
	got, err := ReadRigDirectives(repo.open, townRoot, "mango")
	if err == nil || got != nil || !strings.Contains(err.Error(), "mango") || !errors.Is(err, readErr) {
		t.Fatalf("ReadRigDirectives = %q, %v; want nil map and error naming mango carrying readErr", got, err)
	}
}

// seedRigLayer writes files into mango's town directive layer before a deploy.
func seedRigLayer(t *testing.T, townRoot string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(townRoot, "mango", ".gastown", "directives")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
func TestDeployRigDirectivesWritesTheRepoMainFiles(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigRepoDir(t, townRoot, "mango")
	dir := seedRigLayer(t, townRoot, map[string]string{"_common.md": "old\n"})
	repo := &directiveRepo{files: map[string]string{".gastown/directives/polecat.md": "cloud rules\n", ".gastown/directives/_common.md": "shared rules\n"}}
	got, err := DeployRigDirectives(repo.open, townRoot, "mango")
	if want := []string{filepath.Join(dir, "_common.md"), filepath.Join(dir, "polecat.md")}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("DeployRigDirectives = %q, %v; want %q", got, err, want)
	}
	for name, data := range map[string]string{"_common.md": "shared rules\n", "polecat.md": "cloud rules\n"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != data {
			t.Errorf("%s = %q, %v; want the repo's bytes %q", name, b, err, data)
		}
	}
}

// TestDeployRigDirectivesKeepsBytes: the town copy is the repo file's exact bytes,
// final newline included, so a checksum of the two holds.
func TestDeployRigDirectivesKeepsBytes(t *testing.T) {
	t.Parallel()
	const repoBytes = "shared rules\n"
	for _, tc := range []struct {
		name      string
		town      map[string]string
		wantWrite bool
	}{
		{name: "no town copy gets the repo's final newline", wantWrite: true},
		{name: "a town copy missing the final newline is rewritten", town: map[string]string{"_common.md": "shared rules"}, wantWrite: true},
		{name: "a town copy already equal is not rewritten", town: map[string]string{"_common.md": repoBytes}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			rigRepoDir(t, townRoot, "mango")
			dir := seedRigLayer(t, townRoot, tc.town)
			repo := &directiveRepo{files: map[string]string{".gastown/directives/_common.md": repoBytes}}
			got, err := DeployRigDirectives(repo.open, townRoot, "mango")
			if err != nil {
				t.Fatalf("DeployRigDirectives: %v", err)
			}
			var want []string
			if tc.wantWrite {
				want = []string{filepath.Join(dir, "_common.md")}
			}
			if !slices.Equal(got, want) {
				t.Errorf("DeployRigDirectives wrote %q; want %q", got, want)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "_common.md")); err != nil || string(b) != repoBytes {
				t.Errorf("_common.md = %q, %v; want the repo's exact bytes %q", b, err, repoBytes)
			}
		})
	}
}
func TestDeployRigDirectivesKeepsWhatTheRepoDoesNotHold(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigRepoDir(t, townRoot, "mango")
	dir := seedRigLayer(t, townRoot, map[string]string{"hand.md": "hand placed\n"})
	repo := &directiveRepo{files: map[string]string{".gastown/directives/polecat.md": "cloud rules\n"}}
	if _, err := DeployRigDirectives(repo.open, townRoot, "mango"); err != nil {
		t.Fatal(err)
	}
	if got, err := DeployRigDirectives(repo.open, townRoot, "mango"); err != nil || len(got) != 0 {
		t.Errorf("second run = %q, %v; want no paths", got, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "hand.md")); err != nil || string(b) != "hand placed\n" {
		t.Errorf("hand.md = %q, %v; want it left with its bytes", b, err)
	}
}
func TestDeployRigDirectivesRefusals(t *testing.T) {
	t.Parallel()
	files := map[string]string{".gastown/directives/polecat.md": "cloud rules\n", ".gastown/directives/_common.md": "shared rules\n"}
	readErr := errors.New("fatal: bad object refs/remotes/origin/main")
	for _, tc := range []struct {
		name, want string
		repo       *directiveRepo
		block      func(dir string) error
	}{
		{"read fails", "mango", &directiveRepo{files: files, errs: map[string]error{".gastown/directives/polecat.md": readErr}}, nil},
		{"layer is a file", "mango/.gastown/directives", &directiveRepo{files: files}, func(dir string) error {
			return errors.Join(os.MkdirAll(filepath.Dir(dir), 0o755), os.WriteFile(dir, nil, 0o644))
		}},
		{"file is a directory", "directives/polecat.md", &directiveRepo{files: files}, func(dir string) error { return os.MkdirAll(filepath.Join(dir, "polecat.md", "inside"), 0o755) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			rigRepoDir(t, townRoot, "mango")
			dir := filepath.Join(townRoot, "mango", ".gastown", "directives")
			if tc.block != nil && tc.block(dir) != nil {
				t.Fatal("could not set up the blocked layer")
			}
			got, err := DeployRigDirectives(tc.repo.open, townRoot, "mango")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("DeployRigDirectives = %q, %v; want an error naming %s", got, err, tc.want)
			}
			if _, serr := os.Stat(dir); tc.block == nil && !os.IsNotExist(serr) {
				t.Errorf("a failed read left %s behind", dir)
			}
		})
	}
}

// TestDeployRigDirectivesAtWritesTheNamedCommit: origin/main holds other bytes
// than the named commit, and the town gets the named commit's bytes.
func TestDeployRigDirectivesAtWritesTheNamedCommit(t *testing.T) {
	t.Parallel()
	f := gitfake.New()
	townRoot := t.TempDir()
	repoDir := rigRepoDir(t, townRoot, "mango")
	f.InitBare(t, repoDir)
	const relPath = ".gastown/directives/_common.md"
	built := f.Commit(t, repoDir, "main", "built", map[string]string{relPath: "built\n"})
	ahead := f.Commit(t, repoDir, "main", "ahead", map[string]string{relPath: "main ahead\n"})
	f.SetRef(t, repoDir, "refs/remotes/origin/main", ahead)
	dir := seedRigLayer(t, townRoot, map[string]string{"_common.md": "old\n"})
	file := filepath.Join(dir, "_common.md")
	got, err := DeployRigDirectivesAt(fakeRepoOpener(f), townRoot, "mango", built)
	if err != nil || !slices.Equal(got, []string{file}) {
		t.Fatalf("DeployRigDirectivesAt = %q, %v; want %q", got, err, file)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "built\n" {
		t.Errorf("_common.md = %q, %v; want the named commit's bytes", b, err)
	}
}

// TestDeployRigDirectivesAtRefusals: a revision the repo does not hold is an
// error and the town copy unchanged; an absent file, no .repo.git and an empty
// revision are refused or not found as they are under main.
func TestDeployRigDirectivesAtRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, rev, wantErr string
		wantIs             error
		files              map[string]string // nil: no .repo.git
	}{
		{name: "missing revision is an error, never not found", rev: "0123456789012345678901234567890123456789", wantErr: git.ErrRefNotFound.Error(), wantIs: git.ErrRefNotFound, files: map[string]string{".gastown/directives/_common.md": "main ahead\n"}},
		{name: "file absent at the revision", rev: "main", files: map[string]string{"README.md": "no directives\n"}},
		{name: "no .repo.git", rev: "main"},
		{name: "empty revision", rev: "", wantErr: "no revision", files: map[string]string{".gastown/directives/_common.md": "main ahead\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := gitfake.New()
			townRoot := t.TempDir()
			if tc.files != nil {
				repoDir := filepath.Join(townRoot, "mango", ".repo.git")
				f.InitBare(t, repoDir)
				ahead := f.Commit(t, repoDir, "main", "ahead", tc.files)
				f.SetRef(t, repoDir, "refs/remotes/origin/main", ahead)
			}
			dir := seedRigLayer(t, townRoot, map[string]string{"_common.md": "old\n"})
			got, err := DeployRigDirectivesAt(fakeRepoOpener(f), townRoot, "mango", tc.rev)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(got) != 0 || (tc.wantIs != nil && !errors.Is(err, tc.wantIs)) {
					t.Fatalf("DeployRigDirectivesAt = %q, %v; want an error naming %q", got, err, tc.wantErr)
				}
				if b, rerr := os.ReadFile(filepath.Join(dir, "_common.md")); rerr != nil || string(b) != "old\n" {
					t.Errorf("_common.md = %q, %v; want the town copy unchanged", b, rerr)
				}
				return
			}
			if err != nil || len(got) != 0 {
				t.Fatalf("DeployRigDirectivesAt = %q, %v; want no paths and no error", got, err)
			}
		})
	}
}
