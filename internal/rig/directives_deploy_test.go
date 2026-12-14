package rig

import (
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

type directiveRepo struct {
	files map[string]string
	errs  map[string]error
	ref   string
}

func (d *directiveRepo) ShowFileAtRev(ref, path string) (string, error) {
	d.ref = ref
	if err := d.errs[path]; err != nil {
		return "", err
	}
	data, ok := d.files[path]
	if !ok {
		return "", git.ErrNotAtRef
	}
	return data, nil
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
