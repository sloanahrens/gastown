package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/polecat/imagectx"
)

// The input files a run reads before it builds anything: each is valid except
// the one a case breaks, so the case proves that one file's failure is refused
// with its name in the message.
const (
	validImagePins = `bd http://fx.invalid/beads.git 0000000000000000000000000000000000000010
om http://fx.invalid/om.git 0000000000000000000000000000000000000011
hm http://fx.invalid/hm.git 0000000000000000000000000000000000000012
devops http://fx.invalid/devops.git 0000000000000000000000000000000000000020
`
	validSeedPins = "devops 0000000000000000000000000000000000000020\nbeads 0000000000000000000000000000000000000030\n"
	validSeedURLs = "devops http://fx.invalid/devops.git\nbeads http://fx.invalid/beads.git\n"
	bdCommit      = "0000000000000000000000000000000000000010" // the bd pin of validImagePins
)

// TestRunRefusesAnUnreadableInput checks each input file a run reads before it
// builds: a file that is missing or does not parse is refused with the file named,
// and exits 1 with nothing built.
func TestRunRefusesAnUnreadableInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(dir string) (pins, seedPins, seedURLs string)
		want  string
	}{
		{"an image-pins file that is missing", func(dir string) (string, string, string) {
			return filepath.Join(dir, "missing"), write(t, dir, "seed-pins", validSeedPins), write(t, dir, "seed-urls", validSeedURLs)
		}, "cannot read"},
		{"an image-pins file that does not parse", func(dir string) (string, string, string) {
			return write(t, dir, "pins", "bd\n"), write(t, dir, "seed-pins", validSeedPins), write(t, dir, "seed-urls", validSeedURLs)
		}, "line 1"},
		{"a seed-pins file that is missing", func(dir string) (string, string, string) {
			return write(t, dir, "pins", validImagePins), filepath.Join(dir, "missing"), write(t, dir, "seed-urls", validSeedURLs)
		}, "cannot read"},
		{"a seed-urls file that does not parse", func(dir string) (string, string, string) {
			return write(t, dir, "pins", validImagePins), write(t, dir, "seed-pins", validSeedPins), write(t, dir, "seed-urls", "devops\n")
		}, "line 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pins, seedPins, seedURLs := tc.setup(dir)
			var stdout, stderr bytes.Buffer
			args := []string{
				"-pins", pins, "-seed-pins", seedPins, "-seed-urls", seedURLs,
				"-rev", "0000000000000000000000000000000000000001", "-out", filepath.Join(dir, "out"),
			}
			if code := run(args, &stdout, &stderr); code != 1 {
				t.Fatalf("run exit = %d, want 1\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("a refused run printed to stdout: %q", stdout.String())
			}
		})
	}
}

// bdSeams is a seam set whose git calls all print the bd pin, so the bd build
// runs to its commit without a real checkout or compiler.
func bdSeams() imagectx.Seams {
	return imagectx.Seams{Run: func(context.Context, string, []string, []string) error { return nil },
		Git: func(string, ...string) ([]byte, error) { return []byte(bdCommit + "\n"), nil }, GitEnv: func(string, []string, ...string) ([]byte, error) { return []byte(bdCommit + "\n"), nil },
		Go: func(string, []string, ...string) ([]byte, error) { return nil, nil }, Environ: []string{}}
}

// TestRunBDOnlyPrintsTheBDCommit checks -bd-only with the seed paths absent exits
// 0 and prints exactly the bd commit line on stdout, with nothing on stderr.
func TestRunBDOnlyPrintsTheBDCommit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	args := []string{"-bd-only", "-pins", write(t, dir, "pins", validImagePins), "-out", dir,
		"-seed-pins", filepath.Join(dir, "absent-seed-pins"), "-seed-urls", filepath.Join(dir, "absent-seed-urls")}
	var stdout, stderr bytes.Buffer
	if code := execute(args, &stdout, &stderr, "", bdSeams()); code != 0 {
		t.Fatalf("execute exit = %d, want 0\n%s", code, stderr.String())
	}
	if stdout.String() != bdCommit+"\n" || stderr.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q, want exactly %q and nothing on stderr", stdout.String(), stderr.String(), bdCommit+"\n")
	}
}

// TestRunBDOnly checks -bd-only refuses a bad pins file or no -out before it
// stages anything.
func TestRunBDOnly(t *testing.T) {
	t.Parallel()
	seams := bdSeams()
	cases := []struct {
		name, want string
		args       func(dir string) []string
		code       int
	}{
		{"a missing image-pins file", "absent-pins", func(dir string) []string {
			return []string{"-bd-only", "-pins", filepath.Join(dir, "absent-pins"), "-out", dir}
		}, 1},
		{"an image-pins file with no bd line", "missing pin for bd", func(dir string) []string {
			return []string{"-bd-only", "-pins", write(t, dir, "pins", "om http://fx.invalid/om.git 0000000000000000000000000000000000000011\n"), "-out", dir}
		}, 1},
		{"no -out", "-out is required with -bd-only", func(dir string) []string { return []string{"-bd-only", "-pins", write(t, dir, "pins", validImagePins)} }, 2},
		{"a relative -out", "is not absolute", func(dir string) []string {
			return []string{"-bd-only", "-pins", write(t, dir, "pins", validImagePins), "-out", "rel/out"}
		}, 1},
	}
	for _, tc := range cases {
		var stdout, stderr bytes.Buffer
		code := execute(tc.args(t.TempDir()), &stdout, &stderr, "", seams)
		if out := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d with %q, want exit %d with output containing %q", tc.name, code, out, tc.code, tc.want)
		}
	}
}

// write writes content to a file named name in dir and returns its path.
func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}
