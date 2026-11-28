package daemon

import (
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// wrapperHistoryFake answers HasObject with held or err, and CommitsTouching
// with behind or countErr, recording the range and pathspecs it was asked.
type wrapperHistoryFake struct {
	held       bool
	err        error
	behind     int
	countErr   error
	calls      int
	countCalls int
	base, head string
	pathspecs  []string
}

func (f *wrapperHistoryFake) HasObject(string) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	return f.held, nil
}

func (f *wrapperHistoryFake) CommitsTouching(base, head string, pathspecs ...string) (int, error) {
	f.countCalls++
	f.base, f.head, f.pathspecs = base, head, pathspecs
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.behind, nil
}

func TestStaleWrapperJudge(t *testing.T) {
	t.Parallel()
	const held = "0123456789abcdef0123456789abcdef01234567"
	const missing = "fedcba9876543210fedcba9876543210fedcba98"
	tests := []struct {
		name  string
		text  string
		held  bool
		err   error
		want  attention.WrapperReading
		calls int
	}{
		{"empty text is unrecorded and asks nothing", "", false, nil, attention.WrapperReading{}, 0},
		{"text with no commit id is unstamped and asks nothing", "not-a-sha\n", false, nil, attention.WrapperReading{Revision: "not-a-sha"}, 0},
		{"a commit the repository lacks is missing", "  " + missing + "\n", false, nil, attention.WrapperReading{Revision: missing, Missing: true}, 1},
		{"a commit the repository holds is current", held + "\n", true, nil, attention.WrapperReading{Revision: held}, 1},
		{"a repository error is returned, never read as current", held, false, errors.New("git cat-file: transient failure"), attention.WrapperReading{Revision: held}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &wrapperHistoryFake{held: tt.held, err: tt.err}
			got, err := judgeWrapper(h, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", tt.text)
			if !errors.Is(err, tt.err) {
				t.Fatalf("judgeWrapper error = %v, want %v", err, tt.err)
			}
			if got != tt.want {
				t.Errorf("judgeWrapper reading = %+v, want %+v", got, tt.want)
			}
			if h.calls != tt.calls {
				t.Errorf("HasObject calls = %d, want %d", h.calls, tt.calls)
			}
		})
	}
}

// TestStaleWrapperJudgeBehind pins the wrapper-source count, the range and
// pathspecs it is asked with, and the refusal of a missing commit, an empty
// build commit and a count error (gt-q9vv4s).
func TestStaleWrapperJudgeBehind(t *testing.T) {
	t.Parallel()
	const rev = "0123456789abcdef0123456789abcdef01234567"
	const own = "fedcba9876543210fedcba9876543210fedcba98"
	wantPaths := []string{"cmd/gt-wrap", "internal/gtwrap", ":(exclude)*_test.go"}
	countErr := errors.New("rev-list failed")
	tests := []struct {
		name     string
		held     bool
		own      string
		behind   int
		countErr error
		wantErr  bool
		want     attention.WrapperReading
		calls    int
	}{
		{"behind", true, own, 3, nil, false, attention.WrapperReading{Revision: rev, Behind: 3}, 1},
		{"current", true, own, 0, nil, false, attention.WrapperReading{Revision: rev}, 1},
		{"missing is not counted", false, own, 0, nil, false, attention.WrapperReading{Revision: rev, Missing: true}, 0},
		{"empty own is refused", true, "", 0, nil, true, attention.WrapperReading{Revision: rev}, 0},
		{"count error is returned", true, own, 0, countErr, true, attention.WrapperReading{Revision: rev}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &wrapperHistoryFake{held: tt.held, behind: tt.behind, countErr: tt.countErr}
			got, err := judgeWrapper(h, tt.own, rev)
			if (err != nil) != tt.wantErr || (tt.countErr != nil && !errors.Is(err, tt.countErr)) {
				t.Fatalf("judgeWrapper error = %v, want an error: %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("reading = %+v, want %+v", got, tt.want)
			}
			if h.countCalls != tt.calls {
				t.Fatalf("CommitsTouching calls = %d, want %d", h.countCalls, tt.calls)
			}
			if tt.calls > 0 && (h.base != rev || h.head != tt.own || !slices.Equal(h.pathspecs, wantPaths)) {
				t.Errorf("CommitsTouching asked %s..%s %v, want %s..%s %v", h.base, h.head, h.pathspecs, rev, tt.own, wantPaths)
			}
		})
	}
}
