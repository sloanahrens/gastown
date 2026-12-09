package land

import (
	"errors"
	"strings"
	"testing"
)

// makePinFake embeds pinGitFake for the write calls and answers the proof's
// reads from the pin fixture; diffErr and resetErr make those steps fail.
type makePinFake struct {
	*pinGitFake
	diffErr, resetErr error
}

func (f *makePinFake) record(call string)                                 { f.calls = append(f.calls, call) }
func (f *makePinFake) GrepFilesAtRev(string, ...string) ([]string, error) { return nil, nil }
func (f *makePinFake) Parents(commit string) ([]string, error) {
	f.record("Parents " + commit)
	return []string{"merged"}, nil
}
func (f *makePinFake) DiffNameOnly(base, head string) ([]string, error) {
	f.record("Diff " + base + " " + head)
	return []string{ManifestPath}, f.diffErr
}
func (f *makePinFake) ResetHard(ref string) error { f.record("ResetHard " + ref); return f.resetErr }
func (f *makePinFake) ShowFileBytesAtRev(ref, path string) ([]byte, error) {
	f.record("Show " + ref + " " + path)
	if ref == "merged" {
		return []byte(pinRewriteManifest), nil
	}
	return []byte(pinRewriteWant), nil
}

// TestMakePinCommit drives the write, the proof and the reset: the pass row
// checks the sha and the write-then-proof order with no reset; each failure row
// names its step and resets once on p.Merged, the last joining both causes.
func TestMakePinCommit(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const msg = "land gt-bead: copy the gt-apply build digests into the pin"
	newD := PinDigests{AMD64: pinARM64, ARM64: pinAMD64}
	writeErr, diffErr, resetErr := errors.New("add refused"), errors.New("diff refused"), errors.New("reset refused")
	writeCalls := []string{"Add " + ManifestPath, "CommitPaths " + msg + " " + ManifestPath, "Rev HEAD"}
	tests := []struct {
		name      string
		fake      *makePinFake
		wantErr   []string
		wantCalls []string
	}{
		{"accepts the write and the proof", &makePinFake{pinGitFake: &pinGitFake{sha: sha}}, nil, append(writeCalls, "Parents "+sha, "Diff merged "+sha, "Show merged "+ManifestPath, "Show "+sha+" "+ManifestPath)},
		{"write step fails", &makePinFake{pinGitFake: &pinGitFake{add: writeErr}}, []string{"make the pin commit", "add refused"}, []string{"Add " + ManifestPath, "ResetHard merged"}},
		{"proof fails", &makePinFake{pinGitFake: &pinGitFake{sha: sha}, diffErr: diffErr}, []string{"prove the pin commit", "diff refused"}, append(writeCalls, "Parents "+sha, "Diff merged "+sha, "ResetHard merged")},
		{"reset fails too", &makePinFake{pinGitFake: &pinGitFake{add: writeErr}, resetErr: resetErr}, []string{"make the pin commit", "add refused", "reset the worktree", "reset refused"}, []string{"Add " + ManifestPath, "ResetHard merged"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pinManifestFile(t, dir, pinRewriteManifest, 0o640)
			got, err := MakePinCommit(PinCopy{Dir: dir, Merged: "merged", Bead: "gt-bead", Git: tc.fake}, PinCopyPlan{New: newD})
			if tc.wantErr == nil {
				if err != nil || got != sha {
					t.Fatalf("MakePinCommit = %q, %v; want %q, nil", got, err, sha)
				}
			} else if err == nil {
				t.Fatalf("MakePinCommit error = nil, want one naming %q", tc.wantErr)
			} else {
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %v, want it to name %q", err, want)
					}
				}
			}
			if gotCalls, want := strings.Join(tc.fake.calls, "\n"), strings.Join(tc.wantCalls, "\n"); gotCalls != want {
				t.Errorf("calls = %q, want %q", gotCalls, want)
			}
		})
	}
}
