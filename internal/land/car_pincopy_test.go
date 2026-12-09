package land

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// pinCopyGitFake accepts every read; pinCopyFake supplies the rest of the seam.
type pinCopyGitFake struct {
	*pinCopyFake
	sha               string
	mergedPin, pinPin []byte
	addErr            error
}

func (f *pinCopyGitFake) Rev(string) (string, error)       { return f.sha, nil }
func (f *pinCopyGitFake) Parents(string) ([]string, error) { return []string{"merged"}, nil }
func (f *pinCopyGitFake) DiffNameOnly(string, string) ([]string, error) {
	return []string{ManifestPath}, nil
}
func (f *pinCopyGitFake) ShowFileBytesAtRev(r, _ string) ([]byte, error) {
	if r == f.sha {
		return f.pinPin, nil
	}
	return f.mergedPin, nil
}
func (f *pinCopyGitFake) Add(...string) error { return f.addErr }

func newPinCopyFake() *pinCopyGitFake {
	return &pinCopyGitFake{pinCopyFake: &pinCopyFake{grep: []string{ManifestPath}}, sha: "new-sha", mergedPin: []byte(pinRewriteManifest), pinPin: []byte(pinRewriteWant)}
}

// TestTryPinCopyPass: a red candidate with the digests in its tail, the switch
// on, and a git accepting every read gives a pin commit and no refusal.
func TestTryPinCopyPass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pinManifestFile(t, dir, pinRewriteManifest, 0o640)
	f := newPinCopyFake()
	var out bytes.Buffer
	l := &Lander{Out: &out, PinCopy: &PinCopySettings{TrustPaths: []string{"tools/pin"}}, pinGit: func(string) PinCopyGit { return f }}
	c := &car{w: Work{BeadID: "gt-x"}, dir: dir, base: "base", merged: "merged"}
	commit, refusal := l.tryPinCopy(c, CandidateResult{State: CandidateFailed, Tail: pinOther})
	if commit != f.sha || refusal != "" || out.Len() != 0 {
		t.Fatalf("tryPinCopy = %q, %q, log %q; want %q and no refusal", commit, refusal, out.String(), f.sha)
	}
}

// TestTryPinCopyRefusals drives every branch that makes no pin commit: the two
// silent rows keep the plain rejection, and each other names its cause once in
// the log and the refusal (dv-2t4cs).
func TestTryPinCopyRefusals(t *testing.T) {
	t.Parallel()
	on := &PinCopySettings{TrustPaths: []string{"tools/pin"}}
	tests := []struct {
		name     string
		settings *PinCopySettings
		stored   bool
		state    CandidateState
		tail     string
		make     bool
		silent   bool
		wantLog  string
		calls    int
	}{
		{"switch off", nil, false, CandidateFailed, pinOther, false, true, "", 0},
		{"stored gated-ahead run", on, true, CandidateFailed, pinOther, false, true, "pin copy skipped: gated-ahead run, no job log to read", 0},
		{"candidate not red", on, false, CandidatePassed, pinOther, false, false, "pin copy not applied: ", 0},
		{"empty tail", on, false, CandidateFailed, "", false, false, "pin copy not applied: ", 0},
		{"check refuses", on, false, CandidateFailed, "no digests here", false, false, "pin copy not applied: ", 0},
		{"make fails", on, false, CandidateFailed, pinOther, true, false, "pin copy not applied: ", 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, f := t.TempDir(), newPinCopyFake()
			if tc.make {
				pinManifestFile(t, dir, pinRewriteManifest, 0o640)
				f.addErr = errors.New("add refused")
			}
			var out bytes.Buffer
			l := &Lander{Out: &out, PinCopy: tc.settings, pinGit: func(string) PinCopyGit { return f }}
			c := &car{w: Work{BeadID: "gt-x"}, dir: dir, base: "base", merged: "merged"}
			if tc.stored {
				c.stored = &CandidateResult{}
			}
			commit, refusal := l.tryPinCopy(c, CandidateResult{State: tc.state, Tail: tc.tail})
			if commit != "" || tc.silent != (refusal == "") || (!tc.silent && !strings.HasPrefix(refusal, tc.wantLog)) {
				t.Fatalf("tryPinCopy = %q, %q; silent %v", commit, refusal, tc.silent)
			}
			got := out.String()
			if (tc.wantLog == "") != (got == "") || (tc.wantLog != "" && strings.Count(got, tc.wantLog) != 1) {
				t.Errorf("log = %q, want %q once or none", got, tc.wantLog)
			}
			if len(f.calls) != tc.calls || (tc.make && f.calls[len(f.calls)-1] != "ResetHard") {
				t.Errorf("calls = %v, want %d ending in the failed make's reset", f.calls, tc.calls)
			}
		})
	}
}
