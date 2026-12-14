package imagectx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/daemonimage"
)

// TestStageBDStagesOnlyBD checks StageBD writes bd and bd.commit and nothing else.
func TestStageBDStagesOnlyBD(t *testing.T) {
	t.Parallel()
	w, out := newWorld(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "Dockerfile"), []byte("keep\n"), 0o644); err != nil {
		t.Fatalf("Dockerfile: %v", err)
	}
	got, err := StageBD(t.Context(), out, daemonimage.Pin{Name: "bd", URL: beadsURL, Commit: bdPin}, w.seams())
	if err != nil || got != bdPin {
		t.Fatalf("StageBD = %q, %v\n%s", got, err, w.dump())
	}
	for rel, want := range map[string]string{"bin/bd": "bin\n", "bd.commit": bdPin + "\n", "Dockerfile": "keep\n"} {
		if b, err := os.ReadFile(filepath.Join(out, rel)); err != nil || string(b) != want {
			t.Errorf("%s = %q (%v), want %q", rel, b, err, want)
		}
	}
	if len(w.goCalls) != 1 || !strings.Contains(w.goCalls[0], "./cmd/bd") || w.saw("ls-remote") || w.saw("archive") || w.saw(devopsURL) || w.saw(beadsPin) {
		t.Errorf("StageBD ran seed or gt work: go %v\n%s", w.goCalls, w.dump())
	}
}

// TestStageBDFailures drives the fetch, compile, bin and bd.commit failures.
func TestStageBDFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup   func(w *world)
		want    string
		onlyBin bool
	}{
		"fetch fails":                 {func(w *world) { w.failRun = []string{"fetch --depth 1 " + beadsURL + " " + bdPin} }, "bd", true},
		"compile fails":               {func(w *world) { w.failGo = []string{"./cmd/bd"} }, "bd", true},
		"bin cannot be made":          {func(w *world) { w.fileAt("bin") }, "cannot make the bin directory", false},
		"bd.commit cannot be written": {func(w *world) { w.makeDirAt("bd.commit") }, "cannot write bd.commit", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, out := newWorld(t), t.TempDir()
			w.out = out
			tc.setup(w)
			_, err := StageBD(t.Context(), out, daemonimage.Pin{Name: "bd", URL: beadsURL, Commit: bdPin}, w.seams())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("StageBD error = %v, want it to contain %q", err, tc.want)
			}
			if tc.onlyBin {
				if entries, err := os.ReadDir(out); err != nil || len(entries) != 1 || entries[0].Name() != "bin" {
					t.Errorf("StageBD out = %v (%v), want only bin", entries, err)
				}
			}
		})
	}
}

// TestStageBDRefusesBadInput checks bad inputs are refused with no command run.
func TestStageBDRefusesBadInput(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pin, commit, out, want string
		noSeams                bool
	}{
		"pin not named bd":          {"om", bdPin, "/x", `the bd pin is named "om"`, false},
		"short pin commit":          {"bd", "abc123", "/x", "not a full 40-character sha", false},
		"relative output directory": {"bd", bdPin, "rel/out", "is not absolute", false},
		"missing seam":              {"bd", bdPin, "/x", "seam", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			seams := w.seams()
			if tc.noSeams {
				seams = Seams{}
			}
			_, err := StageBD(t.Context(), tc.out, daemonimage.Pin{Name: tc.pin, URL: beadsURL, Commit: tc.commit}, seams)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(w.calls) != 0 || len(w.goCalls) != 0 {
				t.Fatalf("StageBD error = %v (want %q), calls = %v %v", err, tc.want, w.calls, w.goCalls)
			}
		})
	}
}
