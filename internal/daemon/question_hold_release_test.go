package daemon

import (
	"errors"
	"io"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/constants"
)

// listReader answers List from canned issues or an error and records its asks.
type listReader struct {
	workBeadReader
	issues []*beads.Issue
	err    error
	asked  []beads.ListOptions
}

func (r *listReader) List(opts beads.ListOptions) ([]*beads.Issue, error) {
	r.asked = append(r.asked, opts)
	return r.issues, r.err
}

// openWorkBeads is asked once per rig, in rig order, so reader i answers rig i.
func TestQuestionHeldBeadsListsEveryRigThatCanBeRead(t *testing.T) {
	t.Parallel()
	readers := []*listReader{
		{issues: []*beads.Issue{{ID: "alpha-1"}}},
		{err: errors.New("bd: connection refused")},
		{issues: []*beads.Issue{{ID: "gamma-1"}}},
	}
	var logBuf strings.Builder
	var opened int
	d := &Daemon{
		config: &Config{TownRoot: t.TempDir()},
		logger: log.New(&logBuf, "", 0),
		openWorkBeads: func([]string, time.Duration) workBeadReader {
			opened++
			return readers[opened-1]
		},
	}
	d.knownRigsCache, d.knownRigsCacheValid = []string{"alpha", "beta", "gamma"}, true

	got := d.questionHeldBeads()

	if want := []string{"alpha-1", "gamma-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("questionHeldBeads() = %v, want %v", got, want)
	}
	wantOpts := beads.ListOptions{Label: constants.LabelQuestionHeld, Status: "open"}
	for i, r := range readers {
		if len(r.asked) != 1 || !reflect.DeepEqual(r.asked[0], wantOpts) {
			t.Errorf("rig %d asked %+v, want one List with %+v", i, r.asked, wantOpts)
		}
	}
	if !strings.Contains(logBuf.String(), "skipping rig beta") {
		t.Errorf("log does not name the failed rig beta: %q", logBuf.String())
	}
}

// questionHoldDaemon is a Daemon with one known rig, alpha, whose readers the
// test hands out in order: the open-question read first, then one per rig.
func questionHoldDaemon(t *testing.T, logOut io.Writer, rs ...*listReader) *Daemon {
	t.Helper()
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(logOut, "", 0)}
	d.knownRigsCache, d.knownRigsCacheValid = []string{"alpha"}, true
	i := 0
	d.openWorkBeads = func([]string, time.Duration) workBeadReader {
		if i >= len(rs) {
			t.Fatalf("the daemon opened more than %d readers", len(rs))
		}
		i++
		return rs[i-1]
	}
	return d
}

func TestQuestionHoldsToReleaseNamesABeadNoOpenQuestionLists(t *testing.T) {
	t.Parallel()
	questions := &listReader{issues: []*beads.Issue{{
		ID:          "hq-q1",
		Description: "## Question\nq\n## Held work\n- gt-a\n",
	}}}
	labeled := &listReader{issues: []*beads.Issue{{ID: "gt-a"}, {ID: "gt-b"}}}
	d := questionHoldDaemon(t, io.Discard, questions, labeled)

	got := d.questionHoldsToRelease()

	if want := []string{"gt-b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("questionHoldsToRelease() = %v, want %v", got, want)
	}
}

func TestQuestionHoldsToReleaseNamesNothingWhenTheQuestionsCannotBeRead(t *testing.T) {
	t.Parallel()
	questions := &listReader{err: errors.New("bd: connection refused")}
	rig := &listReader{}
	var logBuf strings.Builder
	d := questionHoldDaemon(t, &logBuf, questions, rig)

	got := d.questionHoldsToRelease()

	if got != nil {
		t.Errorf("questionHoldsToRelease() = %v, want nil", got)
	}
	if len(rig.asked) != 0 {
		t.Errorf("a rig was read after the question read failed: asked %+v", rig.asked)
	}
	if !strings.Contains(logBuf.String(), "releasing nothing") {
		t.Errorf("log does not name the failed question read: %q", logBuf.String())
	}
}

func TestReleaseQuestionHoldsKeepsGoingPastARemovalThatFails(t *testing.T) {
	t.Parallel()
	questions := &listReader{}
	labeled := &listReader{issues: []*beads.Issue{{ID: "gt-1"}, {ID: "gt-2"}, {ID: "gt-3"}}}
	var logBuf strings.Builder
	d := questionHoldDaemon(t, &logBuf, questions, labeled)
	var released []string
	d.releaseQuestionHold = func(id string) error {
		if id == "gt-2" {
			return errors.New("bd: connection refused")
		}
		released = append(released, id)
		return nil
	}

	d.releaseQuestionHolds()

	if want := []string{"gt-1", "gt-3"}; !reflect.DeepEqual(released, want) {
		t.Errorf("released = %v, want %v: a failed removal must not stop the rest", released, want)
	}
	if !strings.Contains(logBuf.String(), "gt-2") {
		t.Errorf("log does not name the bead whose removal failed, gt-2: %q", logBuf.String())
	}
	if want := "question_hold_release: released 2: gt-1, gt-3"; !strings.Contains(logBuf.String(), want) {
		t.Errorf("log does not hold the released line %q: %q", want, logBuf.String())
	}
}

func TestReleaseQuestionHoldsLogsNothingWhenNothingIsReleased(t *testing.T) {
	t.Parallel()
	questions := &listReader{}
	labeled := &listReader{}
	var logBuf strings.Builder
	d := questionHoldDaemon(t, &logBuf, questions, labeled)
	called := false
	d.releaseQuestionHold = func(id string) error {
		called = true
		return nil
	}

	d.releaseQuestionHolds()

	if called {
		t.Errorf("a removal was attempted with no labeled bead to release")
	}
	if logBuf.String() != "" {
		t.Errorf("log is not empty when nothing was released: %q", logBuf.String())
	}
}
