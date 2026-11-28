package done

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestNoBeadAccessNoCodeRows: on the no-commits path, beside the unticked
// refusal, the seat check lets through a seat whose every box is ticked and the
// open source bead is closed, refuses an unreadable seat marker and leaves the
// bead not closed, and does not judge an already closed source, so its unticked
// box does not refuse and the run completes.
func TestNoBeadAccessNoCodeRows(t *testing.T) {
	t.Parallel()
	const mode, task, result = ".gt/task/" + taskfile.ModeFile, ".gt/task/TASK.md", outbox.Dir + "/" + outbox.ResultFile
	boxes := []taskfile.Box{{Text: "one"}, {Text: "two"}}
	// A marker of "/" puts a directory at the MODE path, which the seat cannot read.
	seat := func(marker string, ticked ...int) map[string]string {
		files := map[string]string{task: seatTaskText(boxes...), result: string(outbox.Encode(seatBeadID, outbox.Result{Ticked: ticked}))}
		if marker == "/" {
			files[mode+"/"] = ""
		} else {
			files[mode] = marker
		}
		return files
	}
	for name, tc := range map[string]struct {
		files      map[string]string
		closedBead bool
		want       string
		wantClosed bool
	}{
		"every box ticked closes an open source":                  {files: seat(taskfile.ModeFiles, 0, 1), wantClosed: true},
		"an unreadable marker refuses and leaves it not closed":   {files: seat("/", 0, 1), want: "cannot be read"},
		"an already closed source with an unticked box completes": {files: seat(taskfile.ModeFiles, 0), closedBead: true, wantClosed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Dir(filepath.Dir(seatDir(t, tc.files)))
			h := newSubmitHarness(t)
			// No commits ahead, but the branch is pushed: these rows turn on the seat
			// check, never on the zero-commit guard.
			h.repo.ahead = 0
			h.repo.origin[doneTestBranch] = "feature1"
			h.repo.reachable["main"] = map[string]bool{"feature1": true}
			if tc.closedBead {
				h.bd.Seed(beads.Issue{ID: "bd-source", Title: "the work", Type: "task", Status: string(beads.StatusClosed), CloseReason: "no-changes: nothing to do"})
			}
			h.r.cwd = filepath.Join(root, taskfile.SeatTownDir, "work")
			err := h.submit()
			if (err != nil) != (tc.want != "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("submit = %v, want %q", err, tc.want)
			}
			if got := h.source(t).Status == string(beads.StatusClosed); got != tc.wantClosed {
				t.Errorf("bead closed = %v, want %v (status %s)", got, tc.wantClosed, h.source(t).Status)
			}
		})
	}
}

// TestNoBeadAccessNoCodeUnticked: the no-commits path of a file-mode seat
// refuses an unticked acceptance box by the seat's own files, naming it, and
// leaves the source bead open rather than closing it with the box unticked.
func TestNoBeadAccessNoCodeUnticked(t *testing.T) {
	t.Parallel()
	const mode, task, result = ".gt/task/" + taskfile.ModeFile, ".gt/task/TASK.md", outbox.Dir + "/" + outbox.ResultFile
	root := filepath.Dir(filepath.Dir(seatDir(t, map[string]string{
		mode:   taskfile.ModeFiles,
		task:   seatTaskText(taskfile.Box{Text: "one"}, taskfile.Box{Text: "two"}),
		result: string(outbox.Encode(seatBeadID, outbox.Result{Ticked: []int{0}})),
	})))
	h := newSubmitHarness(t)
	h.repo.ahead = 0
	h.repo.origin[doneTestBranch] = "feature1"
	h.repo.reachable["main"] = map[string]bool{"feature1": true}
	h.r.cwd = filepath.Join(root, taskfile.SeatTownDir, "work")
	err := h.submit()
	if err == nil || !strings.Contains(err.Error(), "- [ ] two") {
		t.Fatalf("submit = %v, want a refusal naming the unticked box", err)
	}
	if got := h.source(t).Status; got == string(beads.StatusClosed) {
		t.Errorf("bead status = %s, want it left open", got)
	}
}
