package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat/cachevol"
)

const sandboxImagePinTestImage = "gastown-polecat:dev"

// appliedJobImages returns each applied Job's container images by Job name.
func appliedJobImages(t *testing.T, f *cacheTrimFixture) map[string][]string {
	t.Helper()
	jobs := map[string][]string{}
	for _, call := range f.applyCalls() {
		var job cachevol.SeedJob
		if err := json.Unmarshal([]byte(call.stdin), &job); err != nil || job.Kind != "Job" {
			continue
		}
		for _, c := range job.Spec.Template.Spec.Containers {
			jobs[job.Metadata.Name] = append(jobs[job.Metadata.Name], c.Image)
		}
	}
	return jobs
}

// wantJobImages fails t unless the trim and library Jobs f applied each run want.
func wantJobImages(t *testing.T, f *cacheTrimFixture, want string) {
	t.Helper()
	jobs := appliedJobImages(t, f)
	for _, name := range []string{cacheTrimJob, cachevol.DefaultLibraryJobName} {
		images := jobs[name]
		if len(images) == 0 {
			t.Fatalf("no applied Job %s; applied %v; log %q", name, jobs, f.log.String())
		}
		for _, image := range images {
			if image != want {
				t.Errorf("Job %s container runs %q, want %q", name, image, want)
			}
		}
	}
}

// newSandboxImagePinFixture is the trim fixture in apply mode with one profile
// that mounts the claim and seeds its libraries.
func newSandboxImagePinFixture(t *testing.T) *cacheTrimFixture {
	t.Helper()
	f := newCacheTrimFixture(t, agentconfig.DiskMaintenanceModeApply, map[string]cliReply{
		librarySeedStateVerb: {stderr: librarySeedAbsent, code: 1},
	})
	f.setProfiles(map[string]agentconfig.SandboxProfile{
		"polecat-default": {
			Driver:               agentconfig.SandboxDriverKubernetes,
			Image:                sandboxImagePinTestImage,
			KubernetesCacheClaim: cacheTrimClaimName,
			CacheLibraries:       &agentconfig.SandboxCacheLibraries{Proxy: "http://forgejo:3000/go", Modules: []string{"gt.local/devops"}},
		},
	})
	librarySeedListing(f)
	return f
}

// TestSandboxImagePin: a pass whose pin rewrites the claim image builds its
// trim and library Jobs with the pinned reference; a pin that refuses drops
// the claim, applies no Job and logs the error.
func TestSandboxImagePin(t *testing.T) {
	t.Parallel()
	const pinned = "gastown-polecat@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		f := newSandboxImagePinFixture(t)
		f.d.sandboxImagePin = func(ref string) (string, error) {
			if ref != sandboxImagePinTestImage {
				return "", errors.New("unexpected image " + ref)
			}
			return pinned, nil
		}
		f.d.runDiskMaintenance()
		wantJobImages(t, f, pinned)
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f := newSandboxImagePinFixture(t)
		const pinErr = "the image pin file is missing"
		f.d.sandboxImagePin = func(string) (string, error) { return "", errors.New(pinErr) }
		f.d.runDiskMaintenance()
		if n := len(f.applyCalls()); n != 0 {
			t.Errorf("the pass applied %d Job(s), want none for a refused image", n)
		}
		if got := f.verbs(); len(got) != 0 {
			t.Errorf("the pass ran %v, want no cluster call for a dropped claim", got)
		}
		log := f.log.String()
		for _, want := range []string{pinErr, "not applied", cacheTrimClaimName} {
			if !strings.Contains(log, want) {
				t.Errorf("the pass log %q does not report %q", log, want)
			}
		}
	})
	t.Run("values file keeps the claim and runs the values image", func(t *testing.T) {
		t.Parallel()
		f := newSandboxImagePinFixture(t)
		f.setImageRegistry(cacheTrimMirror)
		f.writeValuesFile(t, cacheTrimValues())
		f.d.wireSandboxImagePin(filepath.Join(t.TempDir(), "polecat-image"))
		f.d.runDiskMaintenance()
		wantJobImages(t, f, cacheTrimMirrorPolecat)
	})
	t.Run("no values file and no pod file drops the claim", func(t *testing.T) {
		t.Parallel()
		f := newSandboxImagePinFixture(t)
		f.d.wireSandboxImagePin(filepath.Join(t.TempDir(), "polecat-image"))
		f.d.runDiskMaintenance()
		if n := len(f.applyCalls()); n != 0 {
			t.Errorf("the pass applied %d Job(s), want none for a claim the missing pod file refuses", n)
		}
		if got := f.verbs(); len(got) != 0 {
			t.Errorf("the pass ran %v, want no cluster call for a dropped claim", got)
		}
		log := f.log.String()
		for _, want := range []string{"could not be pinned", "is missing", "not applied", cacheTrimClaimName} {
			if !strings.Contains(log, want) {
				t.Errorf("the pass log %q does not report %q", log, want)
			}
		}
	})
}

// TestSandboxImagePinWiredByNew: the wiring step New runs sets a pin that reads
// the pod file on every call and pins the reference each claim names. Another
// image and a digest reference pass unchanged with no pod file; the polecat tag
// is refused without one. The unit tier drives the step New runs because New
// starts tmux and writes the process environment.
func TestSandboxImagePinWiredByNew(t *testing.T) {
	t.Parallel()
	const digest = "1111111111111111111111111111111111111111111111111111111111111111"
	wire := func(t *testing.T) (*Daemon, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "polecat-image")
		d := &Daemon{}
		d.wireSandboxImagePin(path)
		if d.sandboxImagePin == nil {
			t.Fatal("Daemon.sandboxImagePin = nil after New's wiring step")
		}
		return d, path
	}
	t.Run("no pod file refuses the polecat tag", func(t *testing.T) {
		t.Parallel()
		d, _ := wire(t)
		if got, err := d.sandboxImagePin(polecatImagePinRef); err == nil || got != "" {
			t.Fatalf("sandboxImagePin(%q) with no pod file = (%q, %v), want a refusal", polecatImagePinRef, got, err)
		}
	})
	t.Run("no pod file leaves another image unchanged", func(t *testing.T) {
		t.Parallel()
		d, _ := wire(t)
		const other = "registry.test:5001/gt/forgejo:1.0"
		if got, err := d.sandboxImagePin(other); err != nil || got != other {
			t.Fatalf("sandboxImagePin(%q) with no pod file = (%q, %v), want it unchanged", other, got, err)
		}
	})
	t.Run("no pod file leaves a digest reference unchanged", func(t *testing.T) {
		t.Parallel()
		d, _ := wire(t)
		const digestRef = "registry.test:5001/gt/gastown-polecat@sha256:" + digest
		if got, err := d.sandboxImagePin(digestRef); err != nil || got != digestRef {
			t.Fatalf("sandboxImagePin(%q) with no pod file = (%q, %v), want it unchanged", digestRef, got, err)
		}
	})
	t.Run("a pod file that cannot be read refuses", func(t *testing.T) {
		t.Parallel()
		d, path := wire(t)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := d.sandboxImagePin(polecatImagePinRef); err == nil || got != "" || !strings.Contains(err.Error(), "cannot be read") {
			t.Fatalf("sandboxImagePin with a directory as the pod file = (%q, %v), want a cannot-be-read refusal", got, err)
		}
	})
	t.Run("a pod file that records no digest refuses", func(t *testing.T) {
		t.Parallel()
		d, path := wire(t)
		if err := os.WriteFile(path, []byte(polecatImagePinRef), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := d.sandboxImagePin(polecatImagePinRef); err == nil || got != "" || !strings.Contains(err.Error(), "holds") {
			t.Fatalf("sandboxImagePin with pod file %q = (%q, %v), want a holds refusal", polecatImagePinRef, got, err)
		}
	})
	t.Run("a recorded digest pins the polecat reference and keeps its host", func(t *testing.T) {
		t.Parallel()
		d, path := wire(t)
		const ref = "registry.test:5001/gt/gastown-polecat:dev"
		const want = "registry.test:5001/gt/gastown-polecat@sha256:" + digest
		if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := d.sandboxImagePin(ref); err != nil || got != want {
			t.Fatalf("sandboxImagePin(%q) with pod file %q = (%q, %v), want %q", ref, want, got, err, want)
		}
	})
	t.Run("each call reads the pod file again", func(t *testing.T) {
		t.Parallel()
		d, path := wire(t)
		for _, sum := range []string{strings.Repeat("1", 64), strings.Repeat("2", 64)} {
			recorded := "registry.test:5001/gt/gastown-polecat@sha256:" + sum
			if err := os.WriteFile(path, []byte(recorded), 0o600); err != nil {
				t.Fatal(err)
			}
			want := "gastown-polecat@sha256:" + sum
			if got, err := d.sandboxImagePin(polecatImagePinRef); err != nil || got != want {
				t.Fatalf("sandboxImagePin with pod file %q = (%q, %v), want %q", recorded, got, err, want)
			}
		}
	})
}
