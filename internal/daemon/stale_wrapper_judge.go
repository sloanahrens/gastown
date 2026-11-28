package daemon

import (
	"fmt"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
)

// wrapperHistory is the part of the town's repository judgeWrapper asks:
// whether it holds the commit the Mac wrapper recorded (gt-aucsr4). *git.Git
// answers it; tests pass a fake. CommitsTouching answers the wrapper-source
// count (gt-mape5m).
type wrapperHistory interface {
	HasObject(sha string) (bool, error)
	CommitsTouching(base, head string, pathspecs ...string) (int, error)
}

// wrapperSourcePaths are the paths a wrapper build is made from.
var wrapperSourcePaths = []string{"cmd/gt-wrap", "internal/gtwrap", ":(exclude)*_test.go"}

// judgeWrapper turns the text a Mac wrapper recorded into the reading the
// stale-wrapper item is built from (gt-aucsr4). The revision is the text
// trimmed. Text with no commit id in it cannot be judged, so it is returned as
// a reading with no repository call, for the item to read as unrecorded or
// unstamped. A repository that does not hold the commit sets Missing. A
// HasObject error is returned, never read as current: a probe that could not
// run cannot clear the wrapper. A held revision's Behind is the wrapper-source
// commits on the daemon's build (own) that it lacks; an empty own or a count
// error is returned, never read as current (gt-q9vv4s).
func judgeWrapper(h wrapperHistory, own, text string) (attention.WrapperReading, error) {
	r := attention.WrapperReading{Revision: strings.TrimSpace(text)}
	if r.Revision == "" || !isWrapperCommitID(r.Revision) {
		return r, nil
	}
	held, err := h.HasObject(r.Revision)
	if err != nil {
		return r, err
	}
	if !held {
		r.Missing = true
		return r, nil
	}
	if own == "" {
		return r, fmt.Errorf("judging wrapper %s: no own build commit to count against", r.Revision)
	}
	n, err := h.CommitsTouching(r.Revision, own, wrapperSourcePaths...)
	if err != nil {
		return r, fmt.Errorf("counting wrapper-source commits from %s to %s: %w", r.Revision, own, err)
	}
	r.Behind = n
	return r, nil
}

// isWrapperCommitID reports whether s is 40 hexadecimal digits, the form a
// build stamps a wrapper's revision in.
func isWrapperCommitID(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
		default:
			return false
		}
	}
	return true
}
