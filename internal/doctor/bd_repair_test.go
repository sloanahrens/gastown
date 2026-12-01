package doctor

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// repairCall is one bd repair verb a fixer asked for.
type repairCall struct {
	dir  string
	verb string
	id   string
}

// fakeRepairer records the bd repair verbs doctor fixers call
// (CheckContext.openRepair).
type fakeRepairer struct {
	mu    sync.Mutex
	calls []repairCall
	fail  map[string]error
}

type fakeRepairTarget struct {
	f   *fakeRepairer
	dir string
}

func (f *fakeRepairer) open(dir string) bdRepairer {
	return fakeRepairTarget{f: f, dir: filepath.Clean(dir)}
}

func (t fakeRepairTarget) record(verb, id string) error {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.calls = append(t.f.calls, repairCall{dir: t.dir, verb: verb, id: id})
	return t.f.fail[id]
}

func (t fakeRepairTarget) DemoteToWisp(id string) error     { return t.record("demote", id) }
func (t fakeRepairTarget) ReopenUnassigned(id string) error { return t.record("reopen", id) }
func (t fakeRepairTarget) Update(id string, opts beads.UpdateOptions) error {
	return t.record("update:"+strings.Join(opts.AddLabels, ","), id)
}

func (f *fakeRepairer) sorted() []repairCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]repairCall(nil), f.calls...)
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// TestNullAssigneeFixReopensThroughBd (gt-fcxe9.12): the repair is one bd
// update per affected id, in that id's database, and no SQL write.
func TestNullAssigneeFixReopensThroughBd(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	bd := newFakeBD()
	rep := &fakeRepairer{}
	ctx := bd.ctx(town)
	ctx.openRepair = rep.open

	c := NewNullAssigneeCheck()
	c.affected = []nullAssigneeRow{{ID: "gt-a", RigDB: "gastown"}, {ID: "hq-b", RigDB: "hq"}}
	if err := c.Fix(ctx); err != nil {
		t.Fatalf("Fix: %v", err)
	}
	want := []repairCall{
		{dir: filepath.Join(town, "gastown"), verb: "reopen", id: "gt-a"},
		{dir: filepath.Join(town, "hq"), verb: "reopen", id: "hq-b"},
	}
	if got := rep.sorted(); !reflect.DeepEqual(got, want) {
		t.Errorf("repairs = %+v, want %+v", got, want)
	}
	for dir, db := range bd.dbs {
		if stmts := db.SQLStatements(); len(stmts) != 0 {
			t.Errorf("Fix ran SQL in %s: %q", dir, stmts)
		}
	}
}

// TestNullAssigneeFixReportsEachFailure: a refused update is named in the
// error, and the other ids are still repaired.
func TestNullAssigneeFixReportsEachFailure(t *testing.T) {
	t.Parallel()
	bd := newFakeBD()
	rep := &fakeRepairer{fail: map[string]error{"gt-a": errors.New("refused")}}
	ctx := bd.ctx(t.TempDir())
	ctx.openRepair = rep.open

	c := NewNullAssigneeCheck()
	c.affected = []nullAssigneeRow{{ID: "gt-a", RigDB: "gastown"}, {ID: "gt-b", RigDB: "gastown"}}
	err := c.Fix(ctx)
	if err == nil || !strings.Contains(err.Error(), "gt-a") {
		t.Fatalf("Fix error = %v, want one naming gt-a", err)
	}
	if n := len(rep.sorted()); n != 2 {
		t.Errorf("Fix attempted %d repairs, want 2", n)
	}
}

// TestMisclassifiedWispFixDemotesThroughBd (gt-fcxe9.12): moving a row from
// issues to wisps is bd's DemoteToWisp (bd update --ephemeral), which carries
// labels, comments, events and dependencies; doctor issues no SQL.
func TestMisclassifiedWispFixDemotesThroughBd(t *testing.T) {
	t.Parallel()
	bd := newFakeBD()
	rep := &fakeRepairer{}
	ctx := bd.ctx(t.TempDir())
	ctx.openRepair = rep.open
	rigDir := t.TempDir()

	c := NewCheckMisclassifiedWisps()
	c.misclassified = []misclassifiedWisp{
		{rigName: "gt", workDir: rigDir, id: "gt-wisp-a"},
		{rigName: "gt", workDir: rigDir, id: "gt-wisp-b"},
	}
	if err := c.Fix(ctx); err != nil {
		t.Fatalf("Fix: %v", err)
	}
	want := []repairCall{
		{dir: filepath.Clean(rigDir), verb: "demote", id: "gt-wisp-a"},
		{dir: filepath.Clean(rigDir), verb: "demote", id: "gt-wisp-b"},
	}
	if got := rep.sorted(); !reflect.DeepEqual(got, want) {
		t.Errorf("repairs = %+v, want %+v", got, want)
	}
	for dir, db := range bd.dbs {
		if stmts := db.SQLStatements(); len(stmts) != 0 {
			t.Errorf("Fix ran SQL in %s: %q", dir, stmts)
		}
	}
}

// TestNullAssigneeFixSkipsABeadClaimedSinceRun: bd's write-time guard
// refusing (the bead was claimed after Run found it) is not a failure; the
// bead no longer needs the repair.
func TestNullAssigneeFixSkipsABeadClaimedSinceRun(t *testing.T) {
	t.Parallel()
	bd := newFakeBD()
	rep := &fakeRepairer{fail: map[string]error{"gt-a": fmt.Errorf("bd update: %w", beads.ErrGuardNotHeld)}}
	ctx := bd.ctx(t.TempDir())
	ctx.openRepair = rep.open

	c := NewNullAssigneeCheck()
	c.affected = []nullAssigneeRow{{ID: "gt-a", RigDB: "gastown"}}
	if err := c.Fix(ctx); err != nil {
		t.Errorf("Fix = %v, want nil for a bead whose guard no longer held", err)
	}
}
