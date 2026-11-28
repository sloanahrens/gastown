package done

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/git"
)

var elfBytes = []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}

type binaryStub struct {
	files   []git.AddedFile
	blobs   map[string][]byte
	readErr error
}

func (s binaryStub) AddedFiles(string, string) ([]git.AddedFile, error) { return s.files, nil }
func (s binaryStub) BlobBytes(blob string) ([]byte, error)              { return s.blobs[blob], s.readErr }

// TestBuiltBinaryRefusal: an added executable is refused naming it and how to
// take it off history, without naming the override flag; text passes; a failed
// blob read refuses.
func TestBuiltBinaryRefusal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		stub binaryStub
		want []string
	}{
		{"added executable", binaryStub{files: []git.AddedFile{{Path: "bin/my tool", Blob: "b1"}}, blobs: map[string][]byte{"b1": elfBytes}},
			[]string{"bin/my tool", "'bin/my tool'", "Rebuild the branch from origin/main"}},
		{"text only", binaryStub{files: []git.AddedFile{{Path: "main.go", Blob: "b1"}}}, nil},
		{"blob read fails", binaryStub{files: []git.AddedFile{{Path: "bin/tool", Blob: "b1"}}, readErr: errors.New("read failed")},
			[]string{"cannot check branch for built binaries", "read failed"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := reportBuiltBinaries(tc.stub, "origin/main")
			if (err == nil) != (len(tc.want) == 0) {
				t.Fatalf("reportBuiltBinaries() = %v, want refusal=%v", err, len(tc.want) > 0)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not contain %q", err, want)
				}
			}
			if err != nil && strings.Contains(err.Error(), "allow-throwaway-paths") {
				t.Errorf("refusal names the override flag; agents self-bypass: %s", err)
			}
		})
	}
}

// TestBuiltBinaryWiring: checkBranchForSubmit runs the binary check, and
// --allow-throwaway-paths skips it (gt-a2g6rq).
func TestBuiltBinaryWiring(t *testing.T) {
	t.Parallel()
	newRun := func(t *testing.T, allow bool) *doneRun {
		t.Helper()
		g := git.NewGitWithExec(t.TempDir(), func(c git.ExecCall) (string, string, error) {
			if c.Args()[0] == "cat-file" {
				return string(elfBytes), "", nil
			}
			return ":000000 100644 0000000000000000000000000000000000000000 1111111111111111111111111111111111111111 A\x00bin/tool\x00", "", nil
		})
		return &doneRun{g: g, out: new(bytes.Buffer), checkThrowaway: func(*git.Git, string) error { return nil },
			opts: doneOptions{allowReverts: true, allowThrowawayPaths: allow}}
	}
	t.Run("refuses an added executable", func(t *testing.T) {
		t.Parallel()
		err := checkBranchForSubmit(newRun(t, false), doneSubmission{}, "origin/main")
		if err == nil || !strings.Contains(err.Error(), "bin/tool") {
			t.Fatalf("checkBranchForSubmit() = %v, want the built-binary refusal naming bin/tool", err)
		}
	})
	t.Run("allow-throwaway-paths skips it", func(t *testing.T) {
		t.Parallel()
		if err := checkBranchForSubmit(newRun(t, true), doneSubmission{}, "origin/main"); err != nil {
			t.Fatalf("checkBranchForSubmit() = %v, want no refusal with --allow-throwaway-paths", err)
		}
	})
}
