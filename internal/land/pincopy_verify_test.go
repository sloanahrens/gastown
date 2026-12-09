package land

import (
	"errors"
	"strings"
	"testing"
)

// pinVerifyGitFake answers the three reads from memory; a ref it holds no bytes for is an error.
type pinVerifyGitFake struct {
	parents, changed    []string
	parentsErr, diffErr error
	files               map[string][]byte
}

func (f *pinVerifyGitFake) Parents(string) ([]string, error) { return f.parents, f.parentsErr }
func (f *pinVerifyGitFake) DiffNameOnly(string, string) ([]string, error) {
	return f.changed, f.diffErr
}
func (f *pinVerifyGitFake) ShowFileBytesAtRev(ref, path string) ([]byte, error) {
	if b, ok := f.files[ref]; ok {
		return b, nil
	}
	return nil, errors.New("fake holds no " + path + " at " + ref)
}

// pinVerifyValidFake is the pin commit VerifyPinCommit accepts: merged1's manifest with the digests swapped as pin1.
func pinVerifyValidFake() *pinVerifyGitFake {
	return &pinVerifyGitFake{
		parents: []string{"merged1"},
		changed: []string{ManifestPath},
		files:   map[string][]byte{"merged1": []byte(pinRewriteManifest), "pin1": []byte(pinRewriteWant)},
	}
}

func TestVerifyPinCommit(t *testing.T) {
	t.Parallel()
	const merged, head = "merged1", "pin1"
	edited := []byte(strings.Replace(pinRewriteWant, "top = 1", "top = 2", 1))
	noted := []byte(strings.Replace(pinRewriteWant, "[gt-apply]\n", "[gt-apply]\n# note\n", 1))
	tests := []struct {
		name    string
		mutate  func(*pinVerifyGitFake)
		wantErr string
	}{
		{name: "only the two digest lines set", mutate: func(*pinVerifyGitFake) {}},
		{name: "second parent", mutate: func(f *pinVerifyGitFake) { f.parents = []string{merged, "polecat"} }, wantErr: "parents"},
		{name: "different parent", mutate: func(f *pinVerifyGitFake) { f.parents = []string{"other"} }, wantErr: "parents"},
		{name: "extra changed path", mutate: func(f *pinVerifyGitFake) { f.changed = []string{ManifestPath, "internal/land/x.go"} }, wantErr: "changes"},
		{name: "missing changed path", mutate: func(f *pinVerifyGitFake) { f.changed = nil }, wantErr: "changes"},
		{name: "another line changed", mutate: func(f *pinVerifyGitFake) { f.files[head] = edited }, wantErr: "differs from"},
		{name: "a comment added", mutate: func(f *pinVerifyGitFake) { f.files[head] = noted }, wantErr: "differs from"},
		{name: "CRLF line endings", mutate: func(f *pinVerifyGitFake) { f.files[head] = []byte(strings.ReplaceAll(pinRewriteWant, "\n", "\r\n")) }, wantErr: "differs from"},
		{name: "digests unchanged", mutate: func(f *pinVerifyGitFake) { f.files[head] = []byte(pinRewriteManifest) }, wantErr: "differs from"},
		{name: "merged read fails", mutate: func(f *pinVerifyGitFake) { delete(f.files, merged) }, wantErr: "read " + ManifestPath + " at " + merged},
		{name: "pin read fails", mutate: func(f *pinVerifyGitFake) { delete(f.files, head) }, wantErr: "read " + ManifestPath + " at " + head},
		{name: "Parents fails", mutate: func(f *pinVerifyGitFake) { f.parentsErr = errors.New("rev-list failed") }, wantErr: "parents"},
		{name: "DiffNameOnly fails", mutate: func(f *pinVerifyGitFake) { f.diffErr = errors.New("diff failed") }, wantErr: "diff"},
		{name: "merged is not a pin file", mutate: func(f *pinVerifyGitFake) { f.files[merged] = []byte("key = 1\n"); f.files[head] = []byte("key = 1\n") }, wantErr: "no [gt-apply]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := pinVerifyValidFake()
			tc.mutate(f)
			err := VerifyPinCommit(f, merged, head, PinDigests{AMD64: pinARM64, ARM64: pinAMD64})
			if tc.wantErr == "" && err != nil {
				t.Fatalf("VerifyPinCommit error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("VerifyPinCommit error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}
