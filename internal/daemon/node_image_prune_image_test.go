package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

// TestNodePruneImageIsThePolecatReference: the prune Job runs the Polecat reference.
func TestNodePruneImageIsThePolecatReference(t *testing.T) {
	t.Parallel()
	r := newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"})
	_, polecat := runningRefs()
	got, err := r.d.nodePruneImage()
	require.NoError(t, err)
	assert.Equal(t, polecat, got)
}

// TestNodePruneImageRefuses: no values file, an empty or a tag-only Polecat refuse.
// Only the missing file reaches nodePruneImage's ValidRef refusal: a file that loads
// has its polecat checked by imagevalues.Parse first, so the other rows are refused
// by the load and their errors say so.
func TestNodePruneImageRefuses(t *testing.T) {
	t.Parallel()
	daemon, _ := runningRefs()
	commit := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name, raw, wantErr string
	}{
		{
			name:    "no values file",
			wantErr: "no running polecat image: the values file is missing or its polecat is not a digest reference",
		},
		{
			name:    "empty polecat",
			raw:     "daemon: " + daemon + "\npolecat: \ncommit: " + commit + "\n",
			wantErr: "read the running images: imagevalues: the values file has no polecat line",
		},
		{
			name:    "tag-only polecat",
			raw:     "daemon: " + daemon + "\npolecat: registry.test:5000/town/gastown-polecat:latest\ncommit: " + commit + "\n",
			wantErr: "read the running images: imagevalues: the values file's polecat",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUpdateJobRig(t, &config.UpdateConfig{Enabled: true, Window: "03:00"})
			require.NoError(t, os.Remove(imagevalues.PathIn(filepath.Join(r.town, "gastown"))))
			if tc.raw != "" {
				require.NoError(t, os.WriteFile(imagevalues.PathIn(filepath.Join(r.town, "gastown")), []byte(tc.raw), 0o600))
			}
			got, err := r.d.nodePruneImage()
			require.ErrorContains(t, err, tc.wantErr)
			assert.Empty(t, got)
		})
	}
}
