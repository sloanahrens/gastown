package daemon

import (
	"errors"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// wrapperHistoryFake counts the repository questions judgeWrapper asks and
// answers held, or err when it is set.
type wrapperHistoryFake struct {
	held  bool
	err   error
	calls int
}

func (f *wrapperHistoryFake) HasObject(string) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	return f.held, nil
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
			got, err := judgeWrapper(h, tt.text)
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
