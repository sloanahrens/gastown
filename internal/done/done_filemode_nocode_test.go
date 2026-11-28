package done

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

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
