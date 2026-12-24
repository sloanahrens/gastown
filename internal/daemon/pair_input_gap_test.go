package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/attention"
)

// inputGapNoteLog is the note gt-zj1yw9 pins, character for character.
const inputGapNoteLog = "pin-drift guard: rig devops pin 666666666666: devops input list lacks directories the build imports: internal/newthing (imported by cmd/reporter), pkg/other (imported by cmd/cloudcheck); counted with the static list; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"

// inputGapRig is the go list fake's one successful images build, with the given
// log; api is the same fake, for a test to fail one read.
func inputGapRig(t *testing.T, log string) (pairReadyRig, *fakePairAPI) {
	t.Helper()
	r, api := goListRig(t, false)
	api.logs[10] = log
	return r, api
}

// TestPairInputGapItemNamesEachDirectory: the worked example's log line gives one
// item naming both directories and the file to update, keyed by the rig and at
// the run's commit, and the listing asks for the newest successful images build.
func TestPairInputGapItemNamesEachDirectory(t *testing.T) {
	t.Parallel()
	r, api := inputGapRig(t, inputGapNoteLog)

	items := inputGapItems(context.Background(), r, nil)

	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	it := items[0]
	if it.Key != "deploy-pair-input-list-gap:gastown" || it.Kind != attention.KindDeployPairInputListGap ||
		it.Severity != attention.SeverityLow || it.Rig != "gastown" || it.SHA != api.runs[0].CommitSHA {
		t.Errorf("item = %+v, want the rig's gap item at the run's commit", it)
	}
	if want := "the devops input list lacks directories the build imports: internal/newthing, pkg/other; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go"; it.Summary != want {
		t.Errorf("summary = %q, want %q", it.Summary, want)
	}
	q := api.runsQueries[len(api.runsQueries)-1]
	if q.WorkflowID != pairReadyImagesWorkflow || !slices.Equal(q.Status, []string{deployRunSucceeded}) || q.Limit != 1 {
		t.Errorf("the listing asked for %+v, want the newest successful images build", q)
	}
}

// TestPairInputGapItemClearsWhenTheBuildIsClean: a newest build whose log was
// read and lacks the note gives no item and drops the held one.
func TestPairInputGapItemClearsWhenTheBuildIsClean(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	r, _ := inputGapRig(t, "pin-drift guard: rig devops pin 123456789abc is 3 commits behind main, within the bounds\n")
	if got := inputGapItems(context.Background(), r, []attention.Item{held}); len(got) != 0 {
		t.Errorf("a log without the note: items = %+v, want none", got)
	}
}

// TestPairInputGapItemEmptyListingKeepsTheHeldItem: a listing that answers no run
// at all is indistinguishable from a failed read, an ignored filter or a
// swallowed server error, so it never clears: with a held item it keeps it and
// adds the check's unreadable item, and a rig that has never built holds nothing
// to raise.
func TestPairInputGapItemEmptyListingKeepsTheHeldItem(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	unreadable := pairReadyUnreadableItem("gastown", errors.New("x")).Key
	tests := []struct {
		name string
		prev []attention.Item
		want []string
	}{
		{name: "a held item is kept and the unreadable item added", prev: []attention.Item{held}, want: []string{held.Key, unreadable}},
		{name: "a rig that never built has nothing to raise", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, api := inputGapRig(t, inputGapNoteLog)
			api.runs = nil

			items := inputGapItems(context.Background(), r, tt.prev)

			var got []string
			for _, it := range items {
				got = append(got, it.Key)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("item keys = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestNewestImagesBuildLog: the one reader answers a good log's run and log, and
// an empty listing with the empty flag and an error.
func TestNewestImagesBuildLog(t *testing.T) {
	t.Parallel()
	t.Run("a good log answers the run and log", func(t *testing.T) {
		t.Parallel()
		r, api := inputGapRig(t, inputGapNoteLog)

		run, log, empty, err := newestImagesBuildLog(context.Background(), r, "for the test")

		if err != nil || empty || run == nil || run.ID != api.runs[0].ID || log != inputGapNoteLog {
			t.Errorf("newestImagesBuildLog = run %+v, log %q, empty %v, err %v; want run %d and the log", run, log, empty, err, api.runs[0].ID)
		}
	})
	t.Run("an empty listing sets the flag and an error", func(t *testing.T) {
		t.Parallel()
		r, api := inputGapRig(t, inputGapNoteLog)
		api.runs = nil

		run, log, empty, err := newestImagesBuildLog(context.Background(), r, "for the test")

		if run != nil || log != "" || !empty || err == nil {
			t.Errorf("newestImagesBuildLog = run %+v, log %q, empty %v, err %v; want none, empty true and an error", run, log, empty, err)
		}
	})
}

// TestPairInputGapItemUnreadableKeepsTheHeldItem: every read that fails, an empty
// log, a listing that holds runs but none of them the newest successful images
// build (a failed run, another workflow's run), and a note whose list is empty,
// does not split, or names anything outside the guard's allowed set, keep the
// held item and add the check's unreadable item, so an unread rig never looks
// clean.
func TestPairInputGapItemUnreadableKeepsTheHeldItem(t *testing.T) {
	t.Parallel()
	held := attention.Item{Key: "deploy-pair-input-list-gap:gastown", Kind: attention.KindDeployPairInputListGap, Rig: "gastown"}
	unreadable := pairReadyUnreadableItem("gastown", errors.New("x")).Key
	const marker = "pin-drift guard: rig devops pin 666666666666: devops input list lacks directories the build imports"
	tests := []struct {
		name          string
		log           string
		runErr        error
		nilList       bool
		noJobs        bool
		jobsErr       error
		logErr        error
		runStatus     string
		otherWorkflow bool
	}{
		{name: "a listing that cannot be read", runErr: errors.New("boom")},
		{name: "a listing with no answer", nilList: true},
		{name: "a listing whose newest run did not succeed", runStatus: deployRunFailed},
		{name: "a listing whose only run is another workflow's", otherWorkflow: true},
		{name: "a job list that cannot be read", jobsErr: errors.New("boom")},
		{name: "a run with no jobs", noJobs: true},
		{name: "a log that cannot be read", logErr: errors.New("boom")},
		{name: "an empty log", log: " \n"},
		{name: "a marker with an empty list", log: marker + ": ; counted with the static list"},
		{name: "a list whose piece does not split", log: marker + ": internal/newthing; counted"},
		{name: "a marker with no list at all", log: marker + "; counted"},
		{name: "a list with no ; after it", log: marker + ": internal/newthing (imported by cmd/reporter)"},
		{name: "an empty directory", log: marker + ":  (imported by cmd/reporter); counted"},
		{name: "a directory outside the note's set", log: marker + ": internal/new$thing (imported by cmd/reporter); counted"},
		{name: "an importer outside the note's set", log: marker + ": internal/newthing (imported by cmd/re porter); counted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, api := inputGapRig(t, tt.log)
			api.runErr, api.nilList, api.jobsErr, api.logErr = tt.runErr, tt.nilList, tt.jobsErr, tt.logErr
			if tt.noJobs {
				api.jobs[1] = nil
			}
			if tt.runStatus != "" {
				api.runs[0].Status = tt.runStatus
			}
			if tt.otherWorkflow {
				api.runs[0].WorkflowID = "other.yml"
				api.ignoreFilter = true
			}

			items := inputGapItems(context.Background(), r, []attention.Item{held})

			var got []string
			for _, it := range items {
				got = append(got, it.Key)
			}
			if want := []string{held.Key, unreadable}; !slices.Equal(got, want) {
				t.Errorf("item keys = %v, want %v", got, want)
			}
		})
	}
}
