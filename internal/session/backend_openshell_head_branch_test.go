package session

import (
	"context"
	"strings"
	"testing"
)

// TestOpenShellPrepareRefusesHead is gt-i6watn's case: a sling that read a
// detached seat's worktree passed "HEAD" as the branch, and the push would
// have pushed the rig's bare repo's own HEAD, the default branch. Prepare
// refuses before any push, openshell call or record.
func TestOpenShellPrepareRefusesHead(t *testing.T) {
	t.Parallel()
	town, work := openshellTown(t)
	fake := openshellPrepareFake(nil)
	b, pushes := openshellTestBackend(town, openshellTestProfile, fake)

	spec := openshellSpawn(town, work)
	spec.Branch = "HEAD"

	_, err := b.Prepare(context.Background(), spec)
	if err == nil {
		t.Fatal("Prepare = nil error, want a refusal of a branch named HEAD")
	}
	if !strings.Contains(err.Error(), openshellTestSession) {
		t.Errorf("error %q does not name the sandbox %s", err, openshellTestSession)
	}
	if !strings.Contains(err.Error(), "on no branch") {
		t.Errorf("error %q does not say the worktree is on no branch", err)
	}
	if got := len(*pushes); got != 0 {
		t.Errorf("%d push(es) ran, want none", got)
	}
	if got := len(fake.Calls()); got != 0 {
		t.Errorf("%d openshell call(s) ran, want none", got)
	}
	if rec, ok, err := ReadSandboxRecord(town, openshellTestSession); err != nil || ok {
		t.Errorf("ReadSandboxRecord = %+v, %v, %v; want no record written", rec, ok, err)
	}
}
