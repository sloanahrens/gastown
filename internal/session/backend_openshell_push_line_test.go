package session

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type pushCause struct{ text string }

func (e pushCause) Error() string { return e.text }

// TestOpenShellPreparePushErrorOneLine is gt-143mfn's case: the dispatcher kept
// only the first line of a failed push, losing git's reason over the next
// lines. Prepare's error is one line holding all of it, begins with the branch,
// and errors.Is and errors.As reach the cause.
func TestOpenShellPreparePushErrorOneLine(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	b, _ := openshellTestBackend(town, openshellTestProfile, openshellPrepareFake(nil))
	cause := pushCause{"To http://forgejo:3000/sloan/gastown.git\n ! [rejected]        b -> b (non-fast-forward)\nerror: failed to push some refs"}
	b.push = func(string, string, string) error { return cause }

	_, err := b.Prepare(context.Background(), openshellSpawn(town, work))
	if err == nil {
		t.Fatal("Prepare = nil error, want the refused push reported")
	}
	msg := err.Error()
	if strings.Contains(msg, "\n") {
		t.Errorf("error %q holds a newline; the dispatcher keeps only the first line", msg)
	}
	if want := "pushing " + openshellTestBranch + " to forgejo: "; !strings.HasPrefix(msg, want) {
		t.Errorf("error %q does not begin with %q", msg, want)
	}
	for _, line := range strings.Split(cause.text, "\n") {
		if !strings.Contains(msg, line) {
			t.Errorf("error %q does not hold git's line %q", msg, line)
		}
	}
	var got pushCause
	is, as := errors.Is(err, cause), errors.As(err, &got)
	if !is || !as || got != cause {
		t.Errorf("errors.Is = %v, errors.As = %v (%v); want the cause reachable", is, as, got)
	}
}
