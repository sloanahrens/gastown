package sling

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/events"
)

// holdMidDispatch is the incident of gt-0k7kb: an automatic dispatcher read a
// bead, found it clean and started the sling, and a person wrote the hold in
// the seconds the sling spent spawning a polecat. The dispatch's guards had
// all run before that write and never read the human hold labels at all, so
// the hook write below overwrote that status and hooked work the town
// had reserved for a person.
//
// These tests drive Run itself, since the read has to sit at the claim — after
// the spawn, with nothing but the hook write left — and no earlier guard can
// stand in for it.
const (
	holdTestTownRoot  = "/town"
	holdTestBeadID    = "gt-hold"
	holdTestClonePath = "/town/gastown/polecats/onyx"
)

// holdTestRead is one read of the bead: what a success returns, or the error
// it fails with. A dispatch that changes its mind about a bead mid-flight is
// a sequence of these.
type holdTestRead struct {
	bead *Bead
	err  error
}

// fakeSlingDeps is the smallest Deps a dispatch that reaches the claim needs:
// every collaborator up to the hook write, plus no-ops for the steps after it
// so the tests that let a dispatch through can run to the end.
type fakeSlingDeps struct {
	reads     []holdTestRead // consumed in order; the last entry repeats
	agentDead bool           // what AgentDead answers, for the auto-force path
	deadAsked []string       // every assignee AgentDead was asked about, in order
	hooks     int
	hookAsgn  *string
	rollback  int
	started   int
	startErr  error    // what StartSession fails with, nil to start
	feed      []string // the event types LogFeed was given, each tagged "after-session" when the session had started
	noted     int      // dispatches filed back into the tick's duplicate pool

	// Span recording, in call order with the session start.
	order      []string
	spanStarts []string
	spanErr    error

	// Admission, for the blocked-work tests: the spawns a dispatch made, the
	// --ignore-blockers comments it wrote, and the two interleaved.
	spawns            int
	spawnOptions      []SpawnOptions // what each spawn was asked for
	overrides         []string       // "<actor> over <blocker>, <blocker>"
	overrideErr       error          // what writing the override comment fails with
	admissionSequence []string

	// The seat's worktree, for the hook-branch guard.
	branch    string // the branch WorktreeBranch reports
	branchErr error  // what WorktreeBranch fails with
	branchDir string // the worktree WorktreeBranch was asked about
}

func (f *fakeSlingDeps) deps() *Deps {
	info := func(string, string) (*Bead, error) {
		if len(f.reads) == 0 {
			return &Bead{Status: "open"}, nil
		}
		r := f.reads[0]
		if len(f.reads) > 1 {
			f.reads = f.reads[1:]
		}
		return r.bead, r.err
	}
	return &Deps{
		Out:            io.Discard,
		LockBead:       func(string, string) (func(), error) { return func() {}, nil },
		BeadInfoInTown: info,
		Actor:          func(Options) string { return "daemon/spec-dispatch" },
		Requester:      func() string { return "daemon/spec-dispatch" },
		SpawnPolecat: func(_ string, opts SpawnOptions) (*Spawn, error) {
			f.spawns++
			f.spawnOptions = append(f.spawnOptions, opts)
			f.admissionSequence = append(f.admissionSequence, "spawn")
			return &Spawn{RigName: "gastown", PolecatName: "onyx", ClonePath: holdTestClonePath}, nil
		},
		LockAssignee: func(string, string) (func(), error) { return func() {}, nil },
		WorktreeBranch: func(dir string) (string, error) {
			f.branchDir = dir
			return f.branch, f.branchErr
		},
		AgentDead: func(assignee string) bool {
			f.deadAsked = append(f.deadAsked, assignee)
			return f.agentDead
		},
		SurvivingWorkGuard: func(string, string, string) error { return nil },
		HookDir:            func(string, string, string) string { return "/town/hook" },
		Hook:               func(_, _, _, _ string, _ *FieldUpdates, a *string) error { f.hooks++; f.hookAsgn = a; return nil },
		RecordReassignment: func(string, string, string, string, string) {},
		ClearOrphanLabels:  func(string, string, string) {},
		NoteDispatched:     func(string, *Duplicate) { f.noted++ },
		LogFeed: func(typ, _ string, _ map[string]interface{}) error {
			tag := typ
			if f.started > 0 {
				tag += " after-session"
			}
			f.feed = append(f.feed, tag)
			return nil
		},
		StoreFields: func(string, string, FieldUpdates) error { return nil },
		RecordBlockerOverride: func(_, _, actor string, blockers []string) error {
			f.overrides = append(f.overrides, actor+" over "+strings.Join(blockers, ", "))
			f.admissionSequence = append(f.admissionSequence, "override")
			return f.overrideErr
		},
		StartSession: func(*Spawn) (string, error) {
			f.started++
			f.order = append(f.order, "session")
			return "%1", f.startErr
		},
		SpanStart: func(townRoot, bead, seat string) error {
			f.order = append(f.order, "span")
			f.spanStarts = append(f.spanStarts, townRoot+" "+bead+" "+seat)
			return f.spanErr
		},
		RollbackArtifacts: func(*Spawn, string, string, string) {
			f.rollback++
		},
		RestoreRawFields: func(string, string, string, *Bead) {},
		ReleaseSeat:      func(*Spawn) {},
	}
}

func holdTestOptions() Options {
	return Options{
		BeadID:      holdTestBeadID,
		TownRoot:    holdTestTownRoot,
		Agent:       "deepseek-flash",
		HookRawBead: true,
		// The content-overlap check counts open work in the rig, which is
		// another dispatch's question; these tests are about the claim read.
		SkipDuplicateCheck: true,
	}
}

// TestRunRefusesAHoldWrittenMidDispatch is the regression test: the hold
// appears after the dispatch's first read of the bead — the read the guards
// above run on — and the dispatch must give the bead back rather than hook it.
func TestRunRefusesAHoldWrittenMidDispatch(t *testing.T) {
	t.Parallel()
	clean := &Bead{Status: "open"}
	held := &Bead{Status: "open", Labels: []string{"gt:task", "needs-human"}}
	f := &fakeSlingDeps{reads: []holdTestRead{{bead: clean}, {bead: held}}}

	result, err := Run(context.Background(), f.deps(), holdTestOptions())
	if err == nil {
		t.Fatalf("the dispatch took a bead held after it started (result %+v)", result)
	}
	if !strings.Contains(err.Error(), dispatch.SlingRefusalMarker) {
		t.Errorf("err = %v, want the refusal marker %q: an automatic dispatcher must read this as a deferral, not a failed dispatch",
			err, dispatch.SlingRefusalMarker)
	}
	if !strings.Contains(err.Error(), "needs-human") {
		t.Errorf("err = %v, want the hold's own marker named", err)
	}
	if f.hooks != 0 {
		t.Errorf("the bead was hooked %d time(s), want 0", f.hooks)
	}
	if f.started != 0 {
		t.Errorf("a session was started %d time(s), want 0", f.started)
	}
	if f.rollback != 1 {
		t.Errorf("rolled back %d spawned polecat(s), want 1: a refusal at the claim is past the spawn", f.rollback)
	}
}

// TestRunRefusesAHoldItCannotRead: the hold that lands mid-dispatch is
// exactly the one a lagging read can catch, so a re-read that fails is a
// deferral too. Unknown is not free — taking the bead blind is what the
// hold exists to prevent.
func TestRunRefusesAHoldItCannotRead(t *testing.T) {
	t.Parallel()
	f := &fakeSlingDeps{reads: []holdTestRead{
		{bead: &Bead{Status: "open"}},
		{err: errors.New("bd show: connection refused")},
	}}

	_, err := Run(context.Background(), f.deps(), holdTestOptions())
	if err == nil || !strings.Contains(err.Error(), dispatch.SlingRefusalMarker) {
		t.Fatalf("err = %v, want a refusal carrying %q", err, dispatch.SlingRefusalMarker)
	}
	if f.hooks != 0 {
		t.Errorf("the bead was hooked %d time(s), want 0", f.hooks)
	}
}

// TestRunTakesABeadRoutedByItsOwnSeat: needs-pro is the pro seat's selector,
// and a sling is already given its target, so the routing label is not a hold
// at the claim — refusing it there would break the pro seat's own dispatch.
func TestRunTakesABeadRoutedByItsOwnSeat(t *testing.T) {
	t.Parallel()
	open := &Bead{Status: "open", Labels: []string{"needs-pro"}}
	f := &fakeSlingDeps{reads: []holdTestRead{{bead: open}, {bead: open}}}

	result, err := Run(context.Background(), f.deps(), holdTestOptions())
	if err != nil {
		t.Fatalf("a needs-pro bead was refused at the claim: %v", err)
	}
	if f.hooks != 1 || result == nil || !result.Success {
		t.Fatalf("hooks = %d, result %+v, want the dispatch to take the bead", f.hooks, result)
	}
}

// TestRunNotesThePoolOnlyAfterTheSessionStarts is the gt-fvak3 regression: the
// note marks the bead hooked for the rest of the tick, so a dispatch that rolls
// its hook back must not leave the note behind. A session that fails to start
// unwinds the dispatch; the same dispatch with a started session is committed
// and notes the bead exactly once.
func TestRunNotesThePoolOnlyAfterTheSessionStarts(t *testing.T) {
	t.Parallel()
	t.Run("session fails", func(t *testing.T) {
		f := &fakeSlingDeps{startErr: errors.New("tmux: no server")}
		if _, err := Run(context.Background(), f.deps(), holdTestOptions()); err == nil {
			t.Fatal("a dispatch whose session failed to start must fail")
		}
		if f.hooks != 1 || f.rollback != 1 {
			t.Fatalf("hooks = %d, rollback = %d, want the hook written and then rolled back", f.hooks, f.rollback)
		}
		if f.noted != 0 {
			t.Errorf("the pool was noted %d time(s) for a rolled-back dispatch, want 0: the note would outlive the rollback", f.noted)
		}
	})
	t.Run("session starts", func(t *testing.T) {
		f := &fakeSlingDeps{}
		if _, err := Run(context.Background(), f.deps(), holdTestOptions()); err != nil {
			t.Fatalf("dispatch failed: %v", err)
		}
		if f.rollback != 0 {
			t.Fatalf("rollback = %d, want 0", f.rollback)
		}
		if f.noted != 1 {
			t.Errorf("the pool was noted %d time(s) for a committed dispatch, want 1", f.noted)
		}
	})
}

// TestRunForceTakesAHeldBead: the operator's own --force is the override the
// documented guards promise (docs/concepts/dispatch-holds.md), and this read
// answers to the same flag rather than inventing a second policy.
func TestRunForceTakesAHeldBead(t *testing.T) {
	t.Parallel()
	held := &Bead{Status: "open", Assignee: "town/crew/dunlin", Labels: []string{"needs-human"}}
	f := &fakeSlingDeps{reads: []holdTestRead{{bead: held}}}

	opts := holdTestOptions()
	opts.Force = true
	if _, err := Run(context.Background(), f.deps(), opts); err != nil {
		t.Fatalf("--force did not override the hold: %v", err)
	}
	if f.hooks != 1 {
		t.Errorf("hooks = %d, want the forced dispatch to take the bead", f.hooks)
	}
	if f.hookAsgn == nil || *f.hookAsgn != held.Assignee {
		t.Errorf("Hook expectAssignee = %v, want pointer to %q", f.hookAsgn, held.Assignee)
	}
}

// TestRunRefusesABeadDeferredMidDispatch: the status is half of the hold a
// person writes (deferred, plus the label), and a status alone lands in the
// same window. The claim read runs the same deferred test the guard at the
// start ran, so the half that arrived with no label is caught too.
func TestRunRefusesABeadDeferredMidDispatch(t *testing.T) {
	t.Parallel()
	f := &fakeSlingDeps{reads: []holdTestRead{
		{bead: &Bead{Status: "open"}},
		{bead: &Bead{Status: "deferred"}},
	}}

	_, err := Run(context.Background(), f.deps(), holdTestOptions())
	if err == nil || !strings.Contains(err.Error(), dispatch.SlingRefusalMarker) {
		t.Fatalf("err = %v, want a refusal carrying %q", err, dispatch.SlingRefusalMarker)
	}
	if !strings.Contains(err.Error(), "deferred") {
		t.Errorf("err = %v, want the hold named", err)
	}
	if f.hooks != 0 {
		t.Errorf("the bead was hooked %d time(s), want 0", f.hooks)
	}
}

// TestRunAutoForceStillTakesAHookedBead: the dead-agent auto-force re-slings a
// bead whose holder died, and the bead's status is still hooked when the claim
// is reached. Reading the status there would refuse every recovery the
// auto-force exists for, so the claim read leaves it to the guards at the
// start.
func TestRunAutoForceStillTakesAHookedBead(t *testing.T) {
	t.Parallel()
	dead := &Bead{Status: "hooked", Assignee: "gastown/polecats/ghost"}
	f := &fakeSlingDeps{reads: []holdTestRead{{bead: dead}, {bead: dead}}}
	f.agentDead = true

	result, err := Run(context.Background(), f.deps(), holdTestOptions())
	if err != nil {
		t.Fatalf("a bead whose dead holder was auto-forced was refused: %v", err)
	}
	if f.hooks != 1 || result == nil || !result.Success {
		t.Fatalf("hooks = %d, result %+v, want the recovering dispatch to take the bead", f.hooks, result)
	}
}

// TestRunRefusesABeadSomeoneHolds is gt-e6sx6g and gt-ecoe7i: a bead with a
// crew assignee, held before the dispatch read it or while it spawned a seat,
// is refused in every status, including on a resume; a dead polecat's open or
// hooked bead and a forced sling still hook.
func TestRunRefusesABeadSomeoneHolds(t *testing.T) {
	t.Parallel()
	const crew = "town/crew/dunlin"
	tests := []struct {
		name                    string
		reads                   []holdTestRead
		resume                  string
		dead, force             bool
		refusedBy               string
		spawns, rollback, hooks int
	}{
		{
			name:      "crew assignee at the start",
			reads:     []holdTestRead{{bead: &Bead{Status: "open", Assignee: crew}}},
			refusedBy: crew,
		},
		{
			name:      "crew assignee at the start in hooked",
			reads:     []holdTestRead{{bead: &Bead{Status: "hooked", Assignee: crew}}},
			refusedBy: crew,
		},
		{
			name:      "crew assignee at the start in hooked on a resume",
			reads:     []holdTestRead{{bead: &Bead{Status: "hooked", Assignee: crew}}},
			resume:    "polecat/onyx/gt-other+abc",
			refusedBy: crew,
		},
		{
			name:      "crew assignee at the start in in_progress",
			reads:     []holdTestRead{{bead: &Bead{Status: "in_progress", Assignee: crew}}},
			refusedBy: crew,
		},
		{
			name:      "crew assignee at the start in in_progress on a resume",
			reads:     []holdTestRead{{bead: &Bead{Status: "in_progress", Assignee: crew}}},
			resume:    "polecat/onyx/gt-other+abc",
			refusedBy: crew,
		},
		{
			name:      "crew assignee lands at the claim",
			reads:     []holdTestRead{{bead: &Bead{Status: "open"}}, {bead: &Bead{Status: "open", Assignee: crew}}},
			refusedBy: crew,
			spawns:    1, rollback: 1,
		},
		{
			name:      "crew claim in progress lands at the claim",
			reads:     []holdTestRead{{bead: &Bead{Status: "open"}}, {bead: &Bead{Status: "in_progress", Assignee: crew}}},
			refusedBy: crew,
			spawns:    1, rollback: 1,
		},
		{
			name:      "crew claim in progress lands at the claim on a resume",
			reads:     []holdTestRead{{bead: &Bead{Status: "open"}}, {bead: &Bead{Status: "in_progress", Assignee: crew}}},
			resume:    "polecat/onyx/gt-other+abc",
			refusedBy: crew,
			spawns:    1, rollback: 1,
		},
		{
			name:   "dead polecat assignee still hooks",
			reads:  []holdTestRead{{bead: &Bead{Status: "open", Assignee: "gastown/polecats/ghost"}}},
			dead:   true,
			spawns: 1, hooks: 1,
		},
		{
			name:   "forced sling over a crew assignee still hooks",
			reads:  []holdTestRead{{bead: &Bead{Status: "open", Assignee: crew}}},
			force:  true,
			spawns: 1, hooks: 1,
		},
		{
			name:   "forced sling over an in-progress crew claim still hooks",
			reads:  []holdTestRead{{bead: &Bead{Status: "open"}}, {bead: &Bead{Status: "in_progress", Assignee: crew}}},
			force:  true,
			spawns: 1, hooks: 1,
		},
		{
			name:   "forced sling over a hooked crew claim still hooks",
			reads:  []holdTestRead{{bead: &Bead{Status: "hooked", Assignee: crew}}},
			force:  true,
			spawns: 1, hooks: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeSlingDeps{reads: tt.reads, agentDead: tt.dead}
			opts := holdTestOptions()
			opts.Force = tt.force
			opts.ResumeBranch = tt.resume
			result, err := Run(context.Background(), f.deps(), opts)
			if tt.refusedBy == "" {
				if err != nil {
					t.Fatalf("dispatch failed: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), dispatch.SlingRefusalMarker) || !strings.Contains(err.Error(), tt.refusedBy) {
				t.Fatalf("result %+v, err = %v, want a refusal carrying %q naming %q", result, err, dispatch.SlingRefusalMarker, tt.refusedBy)
			}
			if f.spawns != tt.spawns || f.rollback != tt.rollback || f.hooks != tt.hooks {
				t.Errorf("spawns/rollbacks/hooks = %d/%d/%d, want %d/%d/%d",
					f.spawns, f.rollback, f.hooks, tt.spawns, tt.rollback, tt.hooks)
			}
			for _, id := range f.deadAsked {
				if !strings.Contains(id, "/polecats/") {
					t.Errorf("AgentDead asked about %q, want only polecat assignees", id)
				}
			}
			if tt.refusedBy == crew && len(f.deadAsked) != 0 {
				t.Errorf("AgentDead asked about %v, want the crew holder never asked", f.deadAsked)
			}
		})
	}
}

// TestRunLogsTheSlingEventOnlyOnceTheSessionRuns is gt-i6recg's case: the overrun
// guard dates a bead's run from its earliest sling event, so a sling that failed
// to start its session must leave none, and a sling that started one writes it
// after the session is up.
func TestRunLogsTheSlingEventOnlyOnceTheSessionRuns(t *testing.T) {
	t.Parallel()
	t.Run("a session that fails to start leaves no sling event", func(t *testing.T) {
		t.Parallel()
		f := &fakeSlingDeps{startErr: errors.New("preparing openshell session: docker image inspect: exit status 1")}
		if _, err := Run(context.Background(), f.deps(), holdTestOptions()); err == nil {
			t.Fatal("the dispatch succeeded although its session failed to start")
		}
		if f.rollback != 1 {
			t.Errorf("rolled back %d time(s), want 1", f.rollback)
		}
		for _, ev := range f.feed {
			if strings.HasPrefix(ev, events.TypeSling) {
				t.Errorf("a %q event was logged for a sling whose session never ran: %v", events.TypeSling, f.feed)
			}
		}
	})
	t.Run("a session that starts is followed by the sling event", func(t *testing.T) {
		t.Parallel()
		f := &fakeSlingDeps{}
		if _, err := Run(context.Background(), f.deps(), holdTestOptions()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if want := []string{events.TypeSling + " after-session"}; !slices.Equal(f.feed, want) {
			t.Errorf("feed = %q, want %q", f.feed, want)
		}
	})
}
