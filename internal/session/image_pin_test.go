package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testPolecatDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	pinWayOut         = "roll the daemon (gt update), which writes the pod's polecat image annotation"
)

func TestImagePin(t *testing.T) {
	t.Parallel()
	const dev = "host:5001/gastown-polecat:dev"
	const pinned = "host:5001/gastown-polecat@" + testPolecatDigest
	rows := []struct {
		name, content string
		present, dir  bool
		pull          bool
		ref, wantRef  string
		wantErr       []string
	}{
		{"recorded digest pins the dev tag", "ci.example:5000/gastown-polecat@" + testPolecatDigest, true, false, true, dev, pinned, nil},
		{"missing file refuses", "", false, false, true, dev, "", []string{pinWayOut}},
		{"directory as the pin file refuses", "", false, true, true, dev, "", []string{pinWayOut}},
		{"file holding a tag refuses", dev, true, false, true, dev, "", []string{pinWayOut, "not a digest reference"}},
		{"digest ref needs no file", "", false, false, true, pinned, pinned, nil},
		{"another image needs no file", "", false, false, true, "host:5001/gastown-daemon:dev", "host:5001/gastown-daemon:dev", nil},
		{"pull false passes unchanged", "", false, false, false, dev, dev, nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "polecat-image")
			if row.present {
				if err := os.WriteFile(path, []byte(row.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.dir {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			calls, gotRef, gotPull := 0, "", false
			got, err := pinImageRef(path, func(_ context.Context, image string, pull bool) (resolvedImage, error) {
				calls, gotRef, gotPull = calls+1, image, pull
				return resolvedImage{Create: "next"}, nil
			})(context.Background(), row.ref, row.pull)
			if row.wantErr != nil {
				if err == nil || calls != 0 {
					t.Fatalf("resolver = (%+v, %v), calls %d; want a refusal with next not called", got, err, calls)
				}
				for _, want := range append(row.wantErr, path) {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("refusal %q does not name %q", err, want)
					}
				}
				return
			}
			if err != nil || calls != 1 || gotRef != row.wantRef || gotPull != row.pull || got.Create != "next" {
				t.Fatalf("resolver = (%+v, %v), calls %d, ref %q, pull %v; want ref %q, pull %v", got, err, calls, gotRef, gotPull, row.wantRef, row.pull)
			}
		})
	}
}

func TestImagePinWiredIntoTheBackend(t *testing.T) {
	t.Parallel()
	const dev = "gastown-polecat:dev"
	rows := []struct {
		name string
		dir  bool
	}{
		{"a temp pin file holding a tag refuses", false},
		{"a directory as the pin file refuses", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pinFile := filepath.Join(t.TempDir(), "polecat-image")
			if row.dir {
				if err := os.Mkdir(pinFile, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(pinFile, []byte("host:5001/"+dev), 0o600); err != nil {
				t.Fatal(err)
			}
			b, err := newOpenShellBackendAt(t.TempDir(), Profile{Name: "polecat-default", Image: dev, Driver: DriverKubernetes}, pinFile)
			if err != nil {
				t.Fatalf("newOpenShellBackendAt: %v", err)
			}
			got, err := b.(*openshellBackend).imageRef(context.Background(), dev, true)
			if err == nil {
				t.Fatalf("imageRef = %+v, want a refusal", got)
			}
			for _, want := range []string{pinFile, pinWayOut} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}
