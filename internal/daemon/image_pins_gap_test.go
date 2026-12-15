package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const imagesGapHead = "pin-drift guard: rig devops pin 666666666666: devops input list lacks directories the build imports"

// TestImagesBuildGapDirs: the worked example gives both directories in the note's
// order; a clean log or no run is nil and no error; every unread read is an error.
func TestImagesBuildGapDirs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		log   string
		apply func(*fakePairAPI)
		want  []string
		err   string
	}{
		{name: "the worked example", log: inputGapNoteLog, want: []string{"internal/newthing", "pkg/other"}},
		{name: "a clean log", log: "pin-drift guard: rig devops pin 123456789abc is 3 commits behind main, within the bounds\n"},
		{name: "a rig with no run", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.runs = nil }},
		{name: "a listing that cannot be read", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.runErr = errors.New("boom") }, err: "listing"},
		{name: "a listing with no answer", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.nilList = true }, err: "listing"},
		{name: "a listing whose newest run did not succeed", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.runs[0].Status = deployRunFailed }, err: "successful images build"},
		{name: "a listing whose only run is another workflow's", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.runs[0].WorkflowID, api.ignoreFilter = "other.yml", true }, err: "successful images build"},
		{name: "a job list that cannot be read", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.jobsErr = errors.New("boom") }, err: "jobs"},
		{name: "a run with no jobs", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.jobs[1] = nil }, err: "jobs"},
		{name: "a log that cannot be read", log: inputGapNoteLog, apply: func(api *fakePairAPI) { api.logErr = errors.New("boom") }, err: "log"},
		{name: "an empty log", log: " \n", err: "empty"},
		{name: "a marker with an empty list", log: imagesGapHead + ": ; counted", err: "does not read back"},
		{name: "a marker with no ; after the list", log: imagesGapHead + ": internal/newthing (imported by cmd/reporter)", err: "does not read back"},
		{name: "a directory outside the note's set", log: imagesGapHead + ": internal/new$thing (imported by cmd/reporter); counted", err: "does not read back"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r, api := inputGapRig(t, tt.log)
			if tt.apply != nil {
				tt.apply(api)
			}

			dirs, err := imagesBuildGapDirs(context.Background(), r.API, r.Owner, r.Repo)

			if (err == nil) != (tt.err == "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
				t.Fatalf("err = %v, want an error naming %q (none when empty)", err, tt.err)
			}
			if !slices.Equal(dirs, tt.want) || (dirs == nil) != (tt.want == nil) {
				t.Errorf("dirs = %v, want %v", dirs, tt.want)
			}
			q := api.runsQueries[len(api.runsQueries)-1]
			if q.WorkflowID != pairReadyImagesWorkflow || !slices.Equal(q.Status, []string{deployRunSucceeded}) || q.Limit != 1 {
				t.Errorf("the listing asked for %+v, want the newest successful images build", q)
			}
		})
	}
}
