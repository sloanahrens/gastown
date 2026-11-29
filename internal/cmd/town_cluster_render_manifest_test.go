package cmd

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	daemonfiles "github.com/steveyegge/gastown/deploy/daemon"
	k8sdaemon "github.com/steveyegge/gastown/deploy/k8s/daemon"
	"github.com/steveyegge/gastown/internal/manifestdata"
)

// errClusterRenderManifestIO is a manifest read that fails for a reason other
// than the file being absent.
var errClusterRenderManifestIO = errors.New("input/output error")

// clusterRenderManifestValues returns the values clusterRenderValues builds for f
// in town, reading the manifest through d.
func clusterRenderManifestValues(d clusterRenderDeps, f clusterRenderFlags, town string) (k8sdaemon.Values, error) {
	v, _, _, err := clusterRenderValues(d, f, func() (string, error) { return town, nil })
	return v, err
}

func TestClusterRenderManifestFallback(t *testing.T) {
	t.Parallel()

	t.Run("a missing manifest renders the embedded one", func(t *testing.T) {
		t.Parallel()
		f := clusterRenderFixture(t)
		if err := os.Remove(filepath.Join(f.dir, secretsManifestRelPath)); err != nil {
			t.Fatalf("removing the secrets manifest: %v", err)
		}
		town := clusterRenderTestTown(t)
		d := clusterRenderDepsAt(t, town, io.Discard)
		// The render command is the caller that asks for the fallback.
		d.embeddedSecretsManifestOnMissing = true
		got, err := clusterRenderManifestValues(d, f, town)
		if err != nil {
			t.Fatalf("clusterRenderValues with no manifest under --dir: %v", err)
		}
		embedded, err := manifestdata.ParseSecretsManifest(daemonfiles.SecretsManifest)
		if err != nil {
			t.Fatalf("parsing the embedded manifest: %v", err)
		}
		if !reflect.DeepEqual(got.Secrets, embedded.Files) {
			t.Fatalf("secrets with no manifest under --dir = %+v, want the embedded manifest's %+v", got.Secrets, embedded.Files)
		}
		writeClusterRenderManifest(t, f.dir, string(daemonfiles.SecretsManifest))
		want, err := clusterRenderManifestValues(d, f, town)
		if err != nil {
			t.Fatalf("clusterRenderValues with the embedded manifest under --dir: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("values with no manifest under --dir = %+v, want the values a --dir holding the file builds %+v", got, want)
		}
	})

	t.Run("a manifest under --dir renders its own content", func(t *testing.T) {
		t.Parallel()
		f := clusterRenderFixture(t)
		town := clusterRenderTestTown(t)
		d := clusterRenderDepsAt(t, town, io.Discard)
		d.embeddedSecretsManifestOnMissing = true
		got, err := clusterRenderManifestValues(d, f, town)
		if err != nil {
			t.Fatalf("clusterRenderValues with the manifest under --dir: %v", err)
		}
		fixture, err := manifestdata.ParseSecretsManifest([]byte(clusterRenderSecretsManifest))
		if err != nil {
			t.Fatalf("parsing the fixture manifest: %v", err)
		}
		if !reflect.DeepEqual(got.Secrets, fixture.Files) {
			t.Fatalf("secrets with the manifest under --dir = %+v, want the file's %+v", got.Secrets, fixture.Files)
		}
	})

	// A roll or a drift compare reads the same values with deps that do not set
	// the fallback, so an absent manifest refuses there as it always has.
	t.Run("a caller without the embedded fallback refuses a missing manifest", func(t *testing.T) {
		t.Parallel()
		f := clusterRenderFixture(t)
		if err := os.Remove(filepath.Join(f.dir, secretsManifestRelPath)); err != nil {
			t.Fatalf("removing the secrets manifest: %v", err)
		}
		town := clusterRenderTestTown(t)
		got, err := clusterRenderManifestValues(clusterRenderDepsAt(t, town, io.Discard), f, town)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("clusterRenderValues without the fallback = %+v, %v; want it to refuse a missing manifest with %v", got, err, fs.ErrNotExist)
		}
		if !strings.Contains(err.Error(), "reading the secrets manifest") {
			t.Fatalf("refusal = %q, want today's message naming the manifest read", err)
		}
	})

	// A manifest that exists but cannot be read is a refusal, never the embedded
	// copy: only fs.ErrNotExist falls back.
	refusals := []struct {
		name    string
		prepare func(t *testing.T, manifest string)
		read    func(path string) ([]byte, error)
		wantErr error
	}{
		{
			name: "a manifest path that is a directory refuses",
			prepare: func(t *testing.T, manifest string) {
				t.Helper()
				if err := os.Remove(manifest); err != nil {
					t.Fatalf("removing the secrets manifest: %v", err)
				}
				if err := os.Mkdir(manifest, 0o755); err != nil {
					t.Fatalf("making a directory at the manifest path: %v", err)
				}
			},
			wantErr: syscall.EISDIR,
		},
		{
			name:    "a permission error refuses",
			read:    func(string) ([]byte, error) { return nil, fs.ErrPermission },
			wantErr: fs.ErrPermission,
		},
		{
			name:    "an input/output error refuses",
			read:    func(string) ([]byte, error) { return nil, errClusterRenderManifestIO },
			wantErr: errClusterRenderManifestIO,
		},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := clusterRenderFixture(t)
			if tt.prepare != nil {
				tt.prepare(t, filepath.Join(f.dir, secretsManifestRelPath))
			}
			town := clusterRenderTestTown(t)
			d := clusterRenderDepsAt(t, town, io.Discard)
			d.embeddedSecretsManifestOnMissing = true
			if tt.read != nil {
				d.readFile = tt.read
			}
			got, err := clusterRenderManifestValues(d, f, town)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("clusterRenderValues = %+v, %v; want it to refuse with %v", got, err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), "reading the secrets manifest") {
				t.Fatalf("refusal = %q, want today's message naming the manifest read", err)
			}
		})
	}
}
