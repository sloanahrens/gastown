package imagelog

import (
	"errors"
	"slices"
	"testing"

	"github.com/steveyegge/gastown/internal/forgejo"
)

// imagesRun is a run of the images workflow with the given ID and status.
func imagesRun(id int64, status string) forgejo.ActionRun {
	return forgejo.ActionRun{ID: id, Status: status, WorkflowID: ".forgejo/workflows/images.yml"}
}

// recordedSet returns a seen function that reports the runs in recorded as recorded.
func recordedSet(recorded ...int64) func(int64) (bool, int, error) {
	return func(runID int64) (bool, int, error) {
		return slices.Contains(recorded, runID), 0, nil
	}
}

func pickedIDs(runs []forgejo.ActionRun) []int64 {
	ids := make([]int64, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}

// TestPickRunsLeavesOut: a seen run, a run still waiting or running, and a run of
// another workflow are not picked, and the rest come back newest first.
func TestPickRunsLeavesOut(t *testing.T) {
	t.Parallel()
	t.Run("seen, unfinished and non-images runs are left out", func(t *testing.T) {
		t.Parallel()
		runs := []forgejo.ActionRun{
			imagesRun(1, "success"),
			imagesRun(2, "failure"), // seen: recorded already
			imagesRun(3, "running"), // still running
			imagesRun(4, "waiting"), // still waiting
			imagesRun(5, "blocked"), // not finished
			{ID: 6, Status: "success", WorkflowID: ".forgejo/workflows/post-land.yml"},
			imagesRun(7, "cancelled"),
		}
		got, err := PickRuns(runs, recordedSet(2))
		if err != nil {
			t.Fatalf("PickRuns: %v", err)
		}
		if want := []int64{7, 1}; !slices.Equal(pickedIDs(got), want) {
			t.Errorf("picked runs %v, want %v", pickedIDs(got), want)
		}
	})
	t.Run("at most five remain, newest first", func(t *testing.T) {
		t.Parallel()
		var runs []forgejo.ActionRun
		for _, id := range []int64{3, 9, 1, 7, 5, 11, 2, 8, 4, 10, 6} {
			runs = append(runs, imagesRun(id, "success"))
		}
		got, err := PickRuns(runs, recordedSet())
		if err != nil {
			t.Fatalf("PickRuns: %v", err)
		}
		if want := []int64{11, 10, 9, 8, 7}; !slices.Equal(pickedIDs(got), want) {
			t.Errorf("picked runs %v, want %v", pickedIDs(got), want)
		}
	})
}

// TestPickRunsSeenError: a failed Seen read is returned and picks nothing, even
// for a run that would have been picked before it.
func TestPickRunsSeenError(t *testing.T) {
	t.Parallel()
	t.Run("a Seen error is returned with no run picked", func(t *testing.T) {
		t.Parallel()
		runs := []forgejo.ActionRun{imagesRun(5, "success"), imagesRun(4, "success")}
		seen := func(runID int64) (bool, int, error) {
			if runID == 4 {
				return false, 0, errors.New("ledger unreadable")
			}
			return false, 0, nil
		}
		got, err := PickRuns(runs, seen)
		if err == nil {
			t.Fatal("PickRuns returned no error after a Seen error; want an error")
		}
		if got != nil {
			t.Errorf("picked runs %v after a Seen error, want none", pickedIDs(got))
		}
	})
}
