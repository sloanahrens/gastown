package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// stageDeferredExitResult stages a file-mode seat whose outbox result.json holds
// raw, and returns the seat's worktree and the result.json path.
func stageDeferredExitResult(t *testing.T, raw []byte) (worktree, path string) {
	t.Helper()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	dir := filepath.Join(root, outbox.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, outbox.ResultFile)
	writeDoneSeatFile(t, path, string(raw))
	return worktree, path
}

// TestFileModeDeferredKeepsTheResult: a DEFERRED exit over a result.json holding
// ticked boxes and findings keeps both and sets only the status to deferred; it
// makes no push, no fetch and no bead call.
func TestFileModeDeferredKeepsTheResult(t *testing.T) {
	t.Parallel()
	findings := []string{doneFindingMarker + "\na defect"}
	earlier := outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Ticked: []int{0, 2}, Findings: findings})
	worktree, path := stageDeferredExitResult(t, earlier)
	store := &noBeadStore{t: t}
	g := &fakeDoneSeatGit{}
	submits := 0
	doltPush := func() error { submits++; _, _ = store.Show(doneFileSeatBead); return nil }
	if err := runDoneFileModeOrPush(worktree, ExitDeferred, doltPush, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0), nil); err != nil {
		t.Fatalf("runDoneFileModeOrPush = %v, want the deferred exit handled", err)
	}
	if submits != 0 || store.calls != 0 || g.pushes != 0 || g.fetches != 0 {
		t.Fatalf("dolt submits %d, bead calls %d, pushes %d, fetches %d; want none", submits, store.calls, g.pushes, g.fetches)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading result.json: %v", err)
	}
	got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
	if verr != nil {
		t.Fatalf("result.json does not validate: %v", verr)
	}
	want := outbox.Result{Status: outbox.StatusDeferred, Ticked: []int{0, 2}, Findings: findings}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result = %+v, want %+v: the boxes and findings kept, only the status changed", got, want)
	}
}

// TestFileModeDeferredRefusesASubmittedResult: a DEFERRED exit over a result.json
// that carries a submission returns the composer's refusal, leaves result.json
// byte for byte as it was, and runs no dolt path.
func TestFileModeDeferredRefusesASubmittedResult(t *testing.T) {
	t.Parallel()
	sub := &outbox.Submission{Branch: "polecat/furiosa/gt-seat2+abc", Head: strings.Repeat("ab", 20), Target: "main", SubmittedAt: time.Unix(1, 0).UTC()}
	earlier := outbox.Encode(doneFileSeatBead, outbox.Result{Status: outbox.StatusDone, Submission: sub})
	worktree, path := stageDeferredExitResult(t, earlier)
	store := &noBeadStore{t: t}
	g := &fakeDoneSeatGit{}
	submits := 0
	doltPush := func() error { submits++; _, _ = store.Show(doneFileSeatBead); return nil }
	err := runDoneFileModeOrPush(worktree, ExitDeferred, doltPush, g, passingBranchCheck, io.Discard, "", nil, time.Unix(1, 0), nil)
	if err == nil || !strings.Contains(err.Error(), "already submitted") {
		t.Fatalf("runDoneFileModeOrPush = %v, want the composer's refusal naming the submission", err)
	}
	if submits != 0 || store.calls != 0 || g.pushes != 0 || g.fetches != 0 {
		t.Fatalf("dolt submits %d, bead calls %d, pushes %d, fetches %d; want none", submits, store.calls, g.pushes, g.fetches)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(raw, earlier) {
		t.Fatalf("result.json = %q (read error %v), want it byte for byte as it was %q", raw, readErr, earlier)
	}
}
