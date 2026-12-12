package daemon

import (
	"errors"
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
