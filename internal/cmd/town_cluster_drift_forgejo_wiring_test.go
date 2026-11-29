package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/deploy/k8s"
	"github.com/steveyegge/gastown/internal/k8spolicy"
)

// driftForgejoSeams is the control compare over a cluster in step, except that
// kubectl answers the Forgejo Deployment with live and exit, and the Forgejo seam
// holds the server's Deployment at forgejo:14.
func driftForgejoSeams(t *testing.T, live map[string]any, exit int) (clusterDriftDeps, *bytes.Buffer) {
	t.Helper()
	d, out, town := driftTestSeams(t, nil)
	m := driftTestRendered(t, d, driftTestFlags(t, town))
	inStep := driftAnswering(t, m, nil)
	raw, err := json.Marshal(live)
	if err != nil {
		t.Fatalf("encoding the live Forgejo Deployment: %v", err)
	}
	d.forgejo = func() ([]map[string]any, error) {
		return []map[string]any{forgejoDriftDeployment("forgejo:14")}, nil
	}
	d.kubectl = func(ctx context.Context, dir string, env []string, name string, args ...string) (string, int, error) {
		if len(args) > 1 && args[1] == "deployment/forgejo" {
			return string(raw), exit, nil
		}
		return inStep(ctx, dir, env, name, args...)
	}
	return d, out
}

// TestTownClusterDriftForgejo runs the control compare through the Forgejo seam:
// a changed image prints one line and exits 1, and a failing read or an unwired
// seam ends the run as unreadable, each with its own error (gt-soum17).
func TestTownClusterDriftForgejo(t *testing.T) {
	t.Parallel()
	t.Run("a changed Forgejo image prints one line and exits 1", func(t *testing.T) {
		d, out := driftForgejoSeams(t, forgejoDriftDeployment("forgejo:15"), 0)
		err := runClusterDrift(context.Background(), d)
		if got := driftExit(err); got != 1 {
			t.Fatalf("exit = %d, want 1 (err: %v); printed:\n%s", got, err, out.String())
		}
		var lines []string
		for _, line := range driftLines(out) {
			if strings.HasPrefix(line, "deployment/forgejo: ") {
				lines = append(lines, line)
			}
		}
		want := "deployment/forgejo: spec.template.spec.containers[0].image: rendered sha256:"
		if len(lines) != 1 || !strings.HasPrefix(lines[0], want) {
			t.Errorf("Forgejo lines = %q, want one starting %q", lines, want)
		}
	})
	t.Run("a failing read ends the run as unreadable", func(t *testing.T) {
		d, _ := driftForgejoSeams(t, nil, 1)
		err := runClusterDrift(context.Background(), d)
		if got := driftExit(err); got != driftExitUnreadable {
			t.Fatalf("exit = %d, want %d (err: %v)", got, driftExitUnreadable, err)
		}
		for _, want := range []string{"Deployment/forgejo", "could not be read"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v does not name %q", err, want)
			}
		}
	})
	t.Run("an unwired Forgejo seam ends the run as unreadable", func(t *testing.T) {
		d, _ := driftForgejoSeams(t, forgejoDriftDeployment("forgejo:14"), 0)
		d.forgejo = nil
		err := runClusterDrift(context.Background(), d)
		if got := driftExit(err); got != driftExitUnreadable {
			t.Fatalf("exit = %d, want %d (err: %v)", got, driftExitUnreadable, err)
		}
		if want := "no render of the Forgejo server's manifest objects is wired"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not name %q", err, want)
		}
	})
}

// TestForgejoDriftDeps holds the real deps to the server's four documents with
// the embedded hosts file's host filled into the database value.
func TestForgejoDriftDeps(t *testing.T) {
	t.Parallel()
	objects, err := realClusterDriftDeps(io.Discard).forgejoManifestObjects()
	if err != nil {
		t.Fatalf("the real deps refused the Forgejo objects: %v", err)
	}
	if len(objects) != 4 {
		t.Fatalf("objects = %d, want the server's four manifest objects", len(objects))
	}
	host, err := k8spolicy.ControlPlaneHost(k8s.ControlHostsYAML)
	if err != nil {
		t.Fatalf("reading the embedded hosts file: %v", err)
	}
	raw, err := json.Marshal(objects)
	if err != nil {
		t.Fatalf("encoding the objects: %v", err)
	}
	if want := `"name":"FORGEJO__database__HOST","value":"` + host + `:5442"`; !strings.Contains(string(raw), want) {
		t.Errorf("the objects do not hold %s", want)
	}
}

// TestForgejoDriftDepsUnwired: a deps value without the seam is an error naming it, never a panic.
func TestForgejoDriftDepsUnwired(t *testing.T) {
	t.Parallel()
	if objects, err := (clusterDriftDeps{}).forgejoManifestObjects(); err == nil {
		t.Fatalf("objects = %d with no error, want the unwired refusal", len(objects))
	} else if want := "no render of the Forgejo server's manifest objects is wired"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not hold %q", err, want)
	}
}

// TestForgejoDriftDepsRefusesAHostsFileItCannotUse: a hosts file naming no host is refused.
func TestForgejoDriftDepsRefusesAHostsFileItCannotUse(t *testing.T) {
	t.Parallel()
	if objects, err := forgejoObjectsFrom([]byte("registry_host: localhost:5001\n")); err == nil {
		t.Fatalf("objects = %d with no error, want the refusal", len(objects))
	}
}
