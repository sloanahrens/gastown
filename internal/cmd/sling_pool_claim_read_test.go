package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// claimReadLedger publishes pid's claim through fsys and returns its path.
func claimReadLedger(t *testing.T, fsys *fakeSeatFS, pid int) (*poolSeatLedger, string) {
	t.Helper()
	l := &poolSeatLedger{townRoot: "/town", fs: fsys, pid: pid, now: func() time.Time { return poolTestNow }}
	claim, err := l.write(claimAgent, "gt-a")
	if err != nil {
		t.Fatalf("writing pid %d's claim: %v", pid, err)
	}
	return l, filepath.Join(poolSeatClaimDir("/town"), claim.ID+".json")
}

func TestPoolClaimReadErrorKeepsFile(t *testing.T) {
	t.Parallel()
	fsys := newFakeSeatFS()
	l, path := claimReadLedger(t, fsys, 4001)
	fsys.readFileErr = map[string]error{path: errSeatFSUnreadable}
	if _, err := l.read(); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("an unreadable claim fails the set, naming its path: got %v", err)
	}
	if ops := strings.Join(fsys.ops, "; "); strings.Contains(ops, "remove ") {
		t.Errorf("a read error removed a claim, which may be live: %s", ops)
	}
}

func TestPoolClaimReadVanishedFile(t *testing.T) {
	t.Parallel()
	fsys := newFakeSeatFS()
	l, gone := claimReadLedger(t, fsys, 4001)
	claimReadLedger(t, fsys, 4002)
	fsys.readFileErr = map[string]error{gone: &os.PathError{Op: "open", Path: gone, Err: fs.ErrNotExist}}
	claims, err := l.read()
	if err != nil || len(claims) != 1 || claims[0].PID != 4002 {
		t.Errorf("a claim released mid-read is skipped and the rest kept: got %+v, %v", claims, err)
	}
	if ops := strings.Join(fsys.ops, "; "); strings.Contains(ops, "remove ") {
		t.Errorf("a vanished claim has nothing to remove: %s", ops)
	}
}

func TestPoolClaimReadStillPrunesBadContent(t *testing.T) {
	t.Parallel()
	fsys := newFakeSeatFS()
	l, _ := claimReadLedger(t, fsys, 4001)
	fsys.files[filepath.Join(poolSeatClaimDir("/town"), "garbage.json")] = []byte("{not json")
	claims, err := l.read()
	if err != nil || len(claims) != 1 {
		t.Fatalf("the valid claim beside an unparseable file is returned: got %+v, %v", claims, err)
	}
	if ops := strings.Join(fsys.ops, "; "); !strings.Contains(ops, "remove garbage.json") {
		t.Errorf("an unparseable claim is removed by content: %s", ops)
	}
}
