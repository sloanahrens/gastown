package daemon

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/git/gitfake"
)

type buildFreeNoDiffer struct{}

func (buildFreeNoDiffer) HasObject(string) (bool, error)          { return true, nil }
func (buildFreeNoDiffer) IsAncestor(string, string) (bool, error) { return true, nil }

// buildFreeHistory is a gitfake clone holding a running commit and the green
// commit that writes files over it.
func buildFreeHistory(t *testing.T, files map[string]string) (pairReadyGit, string, string) {
	t.Helper()
	world := gitfake.New()
	bare := t.TempDir()
	world.InitBare(t, bare)
	running := world.Commit(t, bare, "main", "running", map[string]string{"keep.go": "package keep"})
	sha := world.Commit(t, bare, "main", "green", files)
	return world.Open(bare).(pairReadyGit), running, sha
}

func TestPairReadyBuildFreeVerdict(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"only docs and a test source", map[string]string{"docs/x.md": "d", "internal/daemon/x_test.go": "package daemon"}, true},
		{"a Go source outside tests", map[string]string{"docs/x.md": "d", "internal/daemon/x_test.go": "package daemon", "internal/cmd/x.go": "package cmd"}, false},
		{"a file under internal/templates", map[string]string{"internal/templates/roles/x.toml": "x"}, false},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			clone, running, sha := buildFreeHistory(t, c.files)
			free, err := pairReadyBuildFree(pairReadyRig{Git: clone}, running, sha)
			require.NoError(t, err)
			assert.Equal(t, c.want, free, "pairReadyBuildFree judged %s wrongly", c.name)
		})
	}
}

func TestPairReadyBuildFreeNilGit(t *testing.T) {
	t.Parallel()
	free, err := pairReadyBuildFree(pairReadyRig{}, "aaaa", "bbbb")
	require.NoError(t, err)
	assert.False(t, free, "a rig with no clone claimed its range is build-free")
}

func TestPairReadyBuildFreeNoDiffer(t *testing.T) {
	t.Parallel()
	free, err := pairReadyBuildFree(pairReadyRig{Git: buildFreeNoDiffer{}}, "aaaa", "bbbb")
	require.NoError(t, err)
	assert.False(t, free, "a clone with no DiffNameOnly claimed its range is build-free")
}

func TestPairReadyBuildFreeEmptyRange(t *testing.T) {
	t.Parallel()
	clone, running, _ := buildFreeHistory(t, map[string]string{"docs/x.md": "d"})
	free, err := pairReadyBuildFree(pairReadyRig{Git: clone}, running, running)
	require.NoError(t, err)
	assert.False(t, free, "an empty range claimed the commit changes nothing the build reads")
}

func TestPairReadyBuildFreeDiffError(t *testing.T) {
	t.Parallel()
	clone, running, _ := buildFreeHistory(t, map[string]string{"docs/x.md": "d"})
	sha := "0123456789abcdef0123456789abcdef01234567"
	free, err := pairReadyBuildFree(pairReadyRig{Git: clone}, running, sha)
	require.Error(t, err, "an unreadable diff was not reported")
	assert.False(t, free, "an unreadable diff claimed the range is build-free")
	assert.Contains(t, err.Error(), "diff "+shortSHA(running)+".."+shortSHA(sha), "the diff error does not name both short shas")
}
