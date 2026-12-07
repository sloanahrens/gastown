package cmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"

	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/imagevalues"
)

// clusterRollPolecatImageSeams is a roll's render over a town whose recorded
// flags name polecat, with the values file the fixture writes.
func clusterRollPolecatImageSeams(t *testing.T, polecat string) (clusterRenderDeps, clusterRenderFlags) {
	t.Helper()
	town := clusterRenderTestTown(t)
	flags := clusterRenderFixture(t)
	flags.polecatImage = polecat
	if err := saveRenderFlags(renderFlagsPathIn(town), flags); err != nil {
		t.Fatalf("recording the render flags: %v", err)
	}
	return clusterRenderDepsAt(t, town, io.Discard), flags
}

// TestClusterRollPolecatImage: a flag naming an older image renders the image
// values' reference and notes both; a flag naming none renders no annotation.
func TestClusterRollPolecatImage(t *testing.T) {
	t.Parallel()
	older := "registry.example.test/gastown/polecat@sha256:" + strings.Repeat("9", 64)
	for name, tc := range map[string]struct{ flag, want string }{
		"a stale flag": {older, clusterRenderDaemonDigest},
		"no flag":      {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			render, _ := clusterRollPolecatImageSeams(t, tc.flag)
			notes := &bytes.Buffer{}
			m, err := clusterRollApplier{render: render, notes: notes}.manifests()
			if err != nil {
				t.Fatalf("manifests: %v", err)
			}
			got := m.Deployment.Spec.Template.Metadata.Annotations[k8sdaemon.PolecatImageAnnotation]
			if got != tc.want {
				t.Errorf("daemon annotation = %q, want %q", got, tc.want)
			}
			if tc.flag != "" && (strings.Count(notes.String(), tc.flag) != 1 || strings.Count(notes.String(), tc.want) != 1) {
				t.Errorf("notes = %q, want one line naming both references", notes.String())
			}
		})
	}
}

// TestClusterRollPolecatImageRefusals: image values that cannot be read or name
// no polecat image refuse the roll before the hold.
func TestClusterRollPolecatImageRefusals(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(string) error{
		"the image values cannot be read": func(path string) error { return os.Remove(path) },
		"the image values name no polecat image": func(path string) error {
			return os.WriteFile(path, []byte("daemon: "+clusterRenderDaemonDigest+"\ncommit: "+strings.Repeat("a", 40)+"\n"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			render, flags := clusterRollPolecatImageSeams(t, clusterRenderDaemonDigest)
			if err := damage(imagevalues.PathIn(flags.dir)); err != nil {
				t.Fatalf("damaging the image values: %v", err)
			}
			f := newClusterRollFixture(t, render, func(context.Context, string, []string, string, ...string) (string, int, error) {
				t.Fatal("the roll read the cluster before refusing")
				return "", 0, nil
			})
			err := runTownClusterRoll(f.deps)
			if err == nil || !strings.Contains(err.Error(), clusterRenderDaemonDigest) {
				t.Fatalf("roll err = %v with %s, want a refusal naming the recorded polecat image", err, name)
			}
			if len(f.events.calls) != 0 {
				t.Errorf("calls = %v, want no hold taken", f.events.calls)
			}
		})
	}
}
