package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/taskfile"
)

// TestFileModeDeferredWritesTheOutboxResult: a file-mode DEFERRED exit writes
// the deferred result, makes no push, bead call or dolt submit, and returns nil.
func TestFileModeDeferredWritesTheOutboxResult(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	store := &noBeadStore{t: t}
	g := &fakeDoneSeatGit{}
	submits := 0
	var warn strings.Builder
	if err := runDoneFileModeOrPush(worktree, ExitDeferred, func() error { submits++; _, _ = store.Show(doneFileSeatBead); return nil }, g, passingBranchCheck, &warn, "", nil, time.Unix(1, 0), nil); err != nil || submits != 0 || store.calls != 0 || g.pushes != 0 {
		t.Fatalf("runDoneFileModeOrPush = (submits %d, bead calls %d, pushes %d, err %v); want the deferred exit handled with none", submits, store.calls, g.pushes, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, outbox.Dir, outbox.ResultFile))
	if err != nil {
		t.Fatalf("reading result.json: %v", err)
	}
	got, verr := outbox.Validate(raw, nil, doneFileSeatBead)
	if verr != nil {
		t.Fatalf("result.json does not validate: %v", verr)
	}
	if got.Status != outbox.StatusDeferred || got.Submission != nil || !strings.Contains(warn.String(), "deferred: the result is in the outbox") {
		t.Errorf("result = status %q, submission %+v, warnings = %q; want deferred, no submission and the deferred line", got.Status, got.Submission, warn.String())
	}
}

// TestFileModeDeferredWriteRefusalReturnsTheError: a refused outbox write returns its error and reaches no dolt submit.
func TestFileModeDeferredWriteRefusalReturnsTheError(t *testing.T) {
	t.Parallel()
	root, worktree := newDoneFileSeat(t, taskfile.ModeFiles)
	if err := os.MkdirAll(filepath.Join(root, outbox.Dir, "..", outboxLockFile), 0o755); err != nil {
		t.Fatal(err)
	}
	err := runDoneFileModeOrPush(worktree, ExitDeferred, func() error { return nil }, &fakeDoneSeatGit{}, passingBranchCheck, &strings.Builder{}, "", nil, time.Unix(1, 0), nil)
	if err == nil || !strings.Contains(err.Error(), "the outbox lock cannot be taken") {
		t.Fatalf("runDoneFileModeOrPush = %v, want the lock refusal", err)
	}
}
