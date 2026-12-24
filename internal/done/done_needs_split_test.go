package done

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/steveyegge/gastown/internal/outbox"
)

// TestNeedsSplitResult: the written result is deferred, holds the refusal, branch
// and sha in needs_split, and has no submission or escalation; a refused input
// or write is an error that writes nothing.
func TestNeedsSplitResult(t *testing.T) {
	t.Parallel()
	bead, refusal, branch, sha := "gt-kxwe5s", "the branch changes three packages", "polecat/morsov/gt-kxwe5s", "0123abc"
	earlier := outbox.Encode(bead, outbox.Result{Status: outbox.StatusDeferred, Escalation: &outbox.Escalation{Text: "HELP: stale"}})
	absent := resultFileIO{err: fs.ErrNotExist}
	writeErr := errors.New("no space left on device")
	for name, tc := range map[string]struct {
		file    resultFileIO
		bead    string
		branch  string
		wantMsg string
		wantErr error
	}{
		"an absent result is a needs-split result": {file: absent, bead: bead, branch: branch},
		"an earlier escalation is cleared":         {file: resultFileIO{raw: earlier}, bead: bead, branch: branch},
		"a branch of spaces is refused":            {file: absent, bead: bead, branch: " ", wantMsg: "names no branch or sha"},
		"a branch too long for the cap is refused": {file: absent, bead: bead, branch: strings.Repeat("b", needsSplitCap), wantMsg: "a needs-split reason holds"},
		"an unreadable result is refused":          {file: resultFileIO{err: errors.New("input/output error")}, bead: bead, branch: branch, wantMsg: "cannot be read"},
		"an invalid result is refused":             {file: resultFileIO{raw: []byte("{")}, bead: bead, branch: branch, wantMsg: "does not validate"},
		"an empty bead id is not written":          {file: absent, bead: "", branch: branch, wantMsg: "does not validate"},
		"an unwritable result returns its error":   {file: resultFileIO{err: fs.ErrNotExist, writeErr: writeErr}, bead: bead, branch: branch, wantErr: writeErr},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := WriteNeedsSplitResult(tc.file.read, tc.file.write, tc.bead, refusal, tc.branch, sha)
			if tc.wantMsg != "" || tc.wantErr != nil {
				if err == nil || !strings.Contains(err.Error(), tc.wantMsg) || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || tc.file.written != nil {
					t.Fatalf("WriteNeedsSplitResult = %v, want an error naming %q and nothing written (wrote %q)", err, tc.wantMsg, tc.file.written)
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteNeedsSplitResult = %v, want nil", err)
			}
			got, err := outbox.Validate(tc.file.written, nil, tc.bead)
			if err != nil || got.Status != outbox.StatusDeferred || got.Submission != nil || got.Escalation != nil {
				t.Fatalf("the written result = %+v, %v; want a valid deferred result with no submission or escalation", got, err)
			}
			for _, want := range []string{refusal, tc.branch, sha} {
				if !strings.Contains(got.NeedsSplit, want) {
					t.Errorf("needs_split = %q, want it to hold %q", got.NeedsSplit, want)
				}
			}
		})
	}
}

// TestNeedsSplitBranch: the branch comes back from the tail needsSplitReason
// builds; a reason without that tail, or naming an invalid ref, gives nothing.
func TestNeedsSplitBranch(t *testing.T) {
	t.Parallel()
	const branch, sha = "polecat/morsov/gt-kxwe5s", "0123abc"
	built := func(refusal string) string {
		reason, err := needsSplitReason(refusal, branch, sha)
		if err != nil {
			t.Fatalf("needsSplitReason = %v, want nil", err)
		}
		return reason
	}
	for name, tc := range map[string]struct{ reason, want string }{
		"a refusal then the tail":                {built("the branch changes three packages"), branch},
		"a blank refusal":                        {built(" "), branch},
		"an over-cap refusal":                    {built(strings.Repeat("é", needsSplitCap)), branch},
		"a refusal with no tail":                 {"two packages", ""},
		"a tail with no sha":                     {"two packages\n\nbranch " + branch + " at ", ""},
		"a tail with no branch":                  {"two packages\n\nbranch  at " + sha, ""},
		"a branch with a space":                  {"two packages\n\nbranch polecat/a b at " + sha, ""},
		"a branch with '..'":                     {"two packages\n\nbranch polecat/morsov/gt-kxwe5s+.. at " + sha, ""},
		"a branch with a ref character":          {"two packages\n\nbranch polecat/morsov/gt-kxwe5s+x~1 at " + sha, ""},
		"a branch part ending in .lock":          {"two packages\n\nbranch polecat/morsov/gt-kxwe5s.lock at " + sha, ""},
		"a sha with a space":                     {"two packages\n\nbranch " + branch + " at 0123 abc", ""},
		"a branch line above the last paragraph": {"branch " + branch + " at " + sha + "\n\nthe refusal ends here", ""},
	} {
		if got := NeedsSplitBranch(tc.reason); got != tc.want {
			t.Errorf("%s: NeedsSplitBranch(%q) = %q, want %q", name, tc.reason, got, tc.want)
		}
	}
}

// TestNeedsSplitResultFitsTheCap: a refusal over the cap is cut from its end on a
// rune boundary; the result still decodes and keeps the branch and sha whole.
func TestNeedsSplitResultFitsTheCap(t *testing.T) {
	t.Parallel()
	bead, branch, sha := "gt-kxwe5s", "polecat/morsov/gt-kxwe5s", "0123abc"
	file := resultFileIO{err: fs.ErrNotExist}
	refusal := strings.Repeat("é", needsSplitCap) // two bytes a rune, so a cut can land mid-rune
	if err := WriteNeedsSplitResult(file.read, file.write, bead, refusal, branch, sha); err != nil {
		t.Fatalf("WriteNeedsSplitResult = %v, want nil", err)
	}
	got, err := outbox.Validate(file.written, nil, bead)
	if err != nil {
		t.Fatalf("the cut result does not validate: %v", err)
	}
	if !strings.HasSuffix(got.NeedsSplit, "branch "+branch+" at "+sha) {
		t.Errorf("needs_split = %q, want the branch and sha kept whole at its end", got.NeedsSplit)
	}
	if strings.ContainsRune(got.NeedsSplit, utf8.RuneError) {
		t.Errorf("needs_split was cut inside a rune")
	}
}
