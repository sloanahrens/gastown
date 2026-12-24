package polecatimage

import (
	"path/filepath"
	"testing"
)

// TestOwnLockRejectsALockAnotherRunTook is the takeover window: a run that took
// the lock and then found another run's pid in it may not trim.
func TestOwnLockRejectsALockAnotherRunTook(t *testing.T) {
	t.Parallel()
	tr := newTestRun(t)
	makeLock(t, tr.Cfg.LockDir, "9999", testNow)
	tr.HaveLock = true
	why, err := tr.OwnLock()
	if err != nil {
		t.Fatalf("OwnLock() failed: %v", err)
	}
	if why != "the lock is another run's now" {
		t.Errorf("OwnLock() = %q, want the lock another run took", why)
	}
}

// TestOwnLockReportsALockItCannotTake is the other refusal: a lock path that
// cannot be made an answer, not a panic or a silent trim.
func TestOwnLockReportsALockItCannotTake(t *testing.T) {
	t.Parallel()
	tr := newTestRun(t)
	tr.Cfg.LockDir = blockedLockDir(t, tr)
	if _, err := tr.OwnLock(); err == nil {
		t.Fatal("OwnLock() = nil, want the lock it could not make")
	}
	if exists(filepath.Join(tr.Cfg.LockDir)) {
		t.Error("the run left a lock behind after failing to take it")
	}
}
