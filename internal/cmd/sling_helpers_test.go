package cmd

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/testutil/gosrc"
	"github.com/steveyegge/gastown/internal/testutil/modroot"
)

func TestIsDeferredBead(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		info *beadInfo
		want bool
	}{
		{"open bead is not deferred", &beadInfo{Status: "open", Description: "some task"}, false},
		{"in_progress bead is not deferred", &beadInfo{Status: "in_progress", Description: "working on it"}, false},
		{"deferred status", &beadInfo{Status: "deferred", Description: "some task"}, true},
		{"deferred keyword not in deferral phrase", &beadInfo{Status: "open", Description: "the user deferred this action"}, false},
		{"description has the status-colon-deferred line", &beadInfo{Status: "open", Description: "Status: deferred"}, false},
		{"description has the post-launch deferral phrase", &beadInfo{Status: "open", Description: "this work is deferred to post-launch"}, false},
		{"empty description", &beadInfo{Status: "open", Description: ""}, false},
		{"hooked bead not deferred", &beadInfo{Status: "hooked", Description: "some work"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isDeferredBead(tt.info); got != tt.want {
				t.Errorf("isDeferredBead(%+v) = %v, want %v", tt.info, got, tt.want)
			}
		})
	}
}

func TestCollectExistingMoleculesFiltersClosedMolecules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		info *beadInfo
		want []string
	}{
		{
			name: "open molecule is collected",
			info: &beadInfo{
				Dependencies: []beads.IssueDep{
					{ID: "bd-wisp-abc", Status: "open"},
				},
			},
			want: []string{"bd-wisp-abc"},
		},
		{
			name: "closed molecule is skipped",
			info: &beadInfo{
				Dependencies: []beads.IssueDep{
					{ID: "bd-wisp-abc", Status: "closed"},
				},
			},
			want: nil,
		},
		{
			name: "tombstone molecule is skipped",
			info: &beadInfo{
				Dependencies: []beads.IssueDep{
					{ID: "bd-wisp-abc", Status: "tombstone"},
				},
			},
			want: nil,
		},
		{
			name: "mixed: open kept, closed skipped",
			info: &beadInfo{
				Dependencies: []beads.IssueDep{
					{ID: "bd-wisp-dead", Status: "closed"},
					{ID: "bd-wisp-live", Status: "in_progress"},
				},
			},
			want: []string{"bd-wisp-live"},
		},
		{
			name: "non-wisp dependency ignored regardless of status",
			info: &beadInfo{
				Dependencies: []beads.IssueDep{
					{ID: "bd-regular-dep", Status: "open"},
				},
			},
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := collectExistingMolecules(tt.info)
			if len(got) != len(tt.want) {
				t.Fatalf("collectExistingMolecules() = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("collectExistingMolecules()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// moleculeBond is a dependent of gt-work: id depends on gt-work with relation.
type moleculeBond struct {
	id, relation string
}

// TestMoleculeDepsKeepsOpenMoleculesBondedToTheBead: the molecules bonded to
// a bead are the open molecules that block it, conditionally block it, or
// are parented under it, in creation order. Closed molecules, other wisps and
// other relations are left out.
func TestMoleculeDepsKeepsOpenMoleculesBondedToTheBead(t *testing.T) {
	t.Parallel()
	open := func(id, issueType string) beads.Issue {
		return beads.Issue{ID: id, Title: id, Status: "open", Type: issueType, Ephemeral: true}
	}
	tests := []struct {
		name     string
		issues   []beads.Issue
		bonds    []moleculeBond
		external []string
		want     []string
	}{
		{name: "no molecule"},
		{
			name:     "one open molecule bonded through an external target",
			issues:   []beads.Issue{open("gt-wisp-ext", "molecule")},
			external: []string{"gt-wisp-ext"},
			want:     []string{"gt-wisp-ext"},
		},
		{
			name:     "molecule bonded locally and externally is listed once",
			issues:   []beads.Issue{open("gt-wisp-live", "molecule")},
			bonds:    []moleculeBond{{"gt-wisp-live", "blocks"}},
			external: []string{"gt-wisp-live"},
			want:     []string{"gt-wisp-live"},
		},
		{
			name:   "one open molecule via blocks",
			issues: []beads.Issue{open("gt-wisp-live", "molecule")},
			bonds:  []moleculeBond{{"gt-wisp-live", "blocks"}},
			want:   []string{"gt-wisp-live"},
		},
		{
			name:   "one open molecule via parent-child",
			issues: []beads.Issue{open("gt-wisp-live", "molecule")},
			bonds:  []moleculeBond{{"gt-wisp-live", "parent-child"}},
			want:   []string{"gt-wisp-live"},
		},
		{
			name:   "one open molecule via conditional-blocks",
			issues: []beads.Issue{open("gt-wisp-live", "molecule")},
			bonds:  []moleculeBond{{"gt-wisp-live", "conditional-blocks"}},
			want:   []string{"gt-wisp-live"},
		},
		{
			name:   "closed molecule is excluded",
			issues: []beads.Issue{{ID: "gt-wisp-dead", Title: "dead", Status: "closed", Type: "molecule", Ephemeral: true}},
			bonds:  []moleculeBond{{"gt-wisp-dead", "blocks"}},
		},
		{
			name:   "non-molecule wisp is excluded",
			issues: []beads.Issue{{ID: "gt-wisp-patrol", Title: "patrol", Status: "open", Type: "task", Ephemeral: true}},
			bonds:  []moleculeBond{{"gt-wisp-patrol", "blocks"}},
		},
		{
			name:   "other relation is excluded",
			issues: []beads.Issue{open("gt-wisp-live", "molecule")},
			bonds:  []moleculeBond{{"gt-wisp-live", "tracks"}},
		},
		{
			name:   "unbonded open molecule is excluded",
			issues: []beads.Issue{open("gt-wisp-loose", "molecule")},
		},
		{
			name:   "a persistent molecule-typed issue under a blocking bond is not attached (the old statement joined wisps)",
			issues: []beads.Issue{{ID: "gt-mol-template", Title: "template", Status: "open", Type: "molecule"}},
			bonds:  []moleculeBond{{"gt-mol-template", "blocks"}},
		},
		{
			name:   "tombstoned molecule is excluded",
			issues: []beads.Issue{{ID: "gt-wisp-gone", Title: "gone", Status: "tombstone", Type: "molecule", Ephemeral: true}},
			bonds:  []moleculeBond{{"gt-wisp-gone", "blocks"}},
		},
		{
			name:   "molecule bonded twice is listed once",
			issues: []beads.Issue{open("gt-wisp-live", "molecule")},
			bonds:  []moleculeBond{{"gt-wisp-live", "blocks"}, {"gt-wisp-live", "parent-child"}},
			want:   []string{"gt-wisp-live"},
		},
		{
			name:   "creation order, not id order",
			issues: []beads.Issue{open("gt-wisp-z", "molecule"), open("gt-wisp-a", "molecule")},
			bonds:  []moleculeBond{{"gt-wisp-a", "blocks"}, {"gt-wisp-z", "blocks"}},
			want:   []string{"gt-wisp-z", "gt-wisp-a"},
		},
		{
			name: "mixed: open kept in creation order, closed and non-molecule skipped",
			issues: []beads.Issue{
				open("gt-wisp-a", "molecule"),
				{ID: "gt-wisp-b", Title: "b", Status: "closed", Type: "molecule", Ephemeral: true},
				open("gt-wisp-c", "molecule"),
				open("gt-wisp-d", "task"),
			},
			bonds: []moleculeBond{
				{"gt-wisp-a", "blocks"},
				{"gt-wisp-b", "blocks"},
				{"gt-wisp-c", "parent-child"},
				{"gt-wisp-d", "blocks"},
			},
			want: []string{"gt-wisp-a", "gt-wisp-c"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"})
			db.Seed(tt.issues...)
			for _, bond := range tt.bonds {
				if err := db.AddTypedDependency(bond.id, "gt-work", bond.relation); err != nil {
					t.Fatalf("AddTypedDependency(%s): %v", bond.id, err)
				}
			}
			externalBondRows(db, tt.external...)

			got, err := fakeSlingStores(db).moleculeDeps("gt-work", t.TempDir())
			if err != nil {
				t.Fatalf("moleculeDeps: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("moleculeDeps() = %v, want %v", got, tt.want)
			}
		})
	}
}

// externalBondRows scripts db's SQL so the external-target statement answers
// the given molecule ids under the issue_id header bd prints.
func externalBondRows(db *beadsfake.Fake, ids ...string) {
	rows := [][]string{{"issue_id"}}
	for _, id := range ids {
		rows = append(rows, []string{id})
	}
	db.OnSQL(func(string) ([][]string, error) { return rows, nil })
}

// TestMoleculeDepsReadsLocalBondsThroughTheSeamAndExternalByOneStatement: the
// local-target bonds come from the dependents read, and the only SQL sling
// runs is the external-target statement, nothing else.
func TestMoleculeDepsReadsLocalBondsThroughTheSeamAndExternalByOneStatement(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"},
		beads.Issue{ID: "gt-wisp-live", Title: "live", Status: "open", Type: "molecule", Ephemeral: true})
	if err := db.AddTypedDependency("gt-wisp-live", "gt-work", "blocks"); err != nil {
		t.Fatalf("AddTypedDependency: %v", err)
	}
	externalBondRows(db)

	got, err := fakeSlingStores(db).moleculeDeps("gt-work", t.TempDir())
	if err != nil {
		t.Fatalf("moleculeDeps: %v", err)
	}
	if want := []string{"gt-wisp-live"}; !slices.Equal(got, want) {
		t.Errorf("moleculeDeps() = %v, want %v", got, want)
	}
	want := []string{beadsql.ExternalMoleculesAttachedTo("gt-work").String()}
	if stmts := db.SQLStatements(); !slices.Equal(stmts, want) {
		t.Errorf("moleculeDeps ran SQL %q, want only the external-target statement %q", stmts, want)
	}
}

// TestMoleculeDepsRefusesAFailedExternalRead: the external-target statement
// failing is an error to the caller, never an empty set that lets sling skip
// a bond it could not read.
func TestMoleculeDepsRefusesAFailedExternalRead(t *testing.T) {
	t.Parallel()
	errRead := errors.New("bd sql: connection refused")
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"})
	db.OnSQL(func(string) ([][]string, error) { return nil, errRead })

	got, err := fakeSlingStores(db).moleculeDeps("gt-work", t.TempDir())
	if !errors.Is(err, errRead) {
		t.Fatalf("moleculeDeps() = %v, %v; want the external read error", got, err)
	}
}

// TestMoleculeDepsRefusesAnExternalReadWithoutIssueID: a statement answer whose
// header has no issue_id column cannot be read as molecule ids, so moleculeDeps
// refuses rather than reading the bond set as empty.
func TestMoleculeDepsRefusesAnExternalReadWithoutIssueID(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"})
	db.OnSQL(func(string) ([][]string, error) {
		return [][]string{{"id"}, {"gt-wisp-ext"}}, nil
	})

	got, err := fakeSlingStores(db).moleculeDeps("gt-work", t.TempDir())
	if err == nil {
		t.Fatalf("moleculeDeps() = %v, nil; want a refusal for a result without issue_id", got)
	}
}

// TestMoleculeDepsExternalBondsFollowTheLocalOnes: a molecule bonded both ways
// is listed once, in its local position; an external-only molecule trails.
func TestMoleculeDepsExternalBondsFollowTheLocalOnes(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"},
		beads.Issue{ID: "gt-wisp-a", Title: "a", Status: "open", Type: "molecule", Ephemeral: true},
		beads.Issue{ID: "gt-wisp-b", Title: "b", Status: "open", Type: "molecule", Ephemeral: true})
	if err := db.AddTypedDependency("gt-wisp-a", "gt-work", "blocks"); err != nil {
		t.Fatalf("AddTypedDependency: %v", err)
	}
	externalBondRows(db, "gt-wisp-b", "gt-wisp-a")

	got, err := fakeSlingStores(db).moleculeDeps("gt-work", t.TempDir())
	if err != nil {
		t.Fatalf("moleculeDeps: %v", err)
	}
	if want := []string{"gt-wisp-a", "gt-wisp-b"}; !slices.Equal(got, want) {
		t.Errorf("moleculeDeps() = %v, want %v", got, want)
	}
}

// dependentsFailStore is a sling store whose dependents read fails with err.
type dependentsFailStore struct {
	slingFake
	err error
}

func (s dependentsFailStore) DepListUp(string, string) ([]beads.IssueDep, error) {
	return nil, s.err
}

// showMultipleFailStore is a sling store whose ShowMultiple fails with err.
type showMultipleFailStore struct {
	slingFake
	err error
}

func (s showMultipleFailStore) ShowMultiple([]string) (map[string]*beads.Issue, error) {
	return nil, s.err
}

// TestMoleculeDepsRefusesAFailedRead: a failed dependents read or a failed
// status read is an error to the caller, never an empty molecule set that
// would let sling skip the burn.
func TestMoleculeDepsRefusesAFailedRead(t *testing.T) {
	t.Parallel()
	errRead := errors.New("bd dep list: connection refused")
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"},
		beads.Issue{ID: "gt-wisp-live", Title: "live", Status: "open", Type: "molecule", Ephemeral: true})
	if err := db.AddTypedDependency("gt-wisp-live", "gt-work", "blocks"); err != nil {
		t.Fatalf("AddTypedDependency: %v", err)
	}
	tests := []struct {
		name   string
		pinned func(string) slingStore
	}{
		{"dependents read fails", func(string) slingStore {
			return dependentsFailStore{slingFake{db}, errRead}
		}},
		{"status read fails", func(string) slingStore {
			return showMultipleFailStore{slingFake{db}, errRead}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stores := slingStores{pinned: tt.pinned}
			got, err := stores.moleculeDeps("gt-work", t.TempDir())
			if !errors.Is(err, errRead) {
				t.Fatalf("moleculeDeps() = %v, %v; want the read error", got, err)
			}
		})
	}
}

// omittingStore is a sling store whose ShowMultiple leaves out omit from every
// batch; its single Show is show.
type omittingStore struct {
	slingFake
	omit string
	show func(id string) (*beads.Issue, error)
}

func (s omittingStore) ShowMultiple(ids []string) (map[string]*beads.Issue, error) {
	out, err := s.Fake.ShowMultiple(ids)
	delete(out, s.omit)
	return out, err
}

func (s omittingStore) Show(id string) (*beads.Issue, error) { return s.show(id) }

// TestMoleculeDepsReadsAnOmittedCandidateAlone: a bond candidate the batch
// status read leaves out is an unanswered read, not a non-molecule. It is
// read alone; if that read is unanswered too, moleculeDeps refuses.
func TestMoleculeDepsReadsAnOmittedCandidateAlone(t *testing.T) {
	t.Parallel()
	errRead := errors.New("bd show: connection refused")
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "work", Status: "open", Type: "task"},
		beads.Issue{ID: "gt-wisp-live", Title: "live", Status: "open", Type: "molecule", Ephemeral: true})
	if err := db.AddTypedDependency("gt-wisp-live", "gt-work", "blocks"); err != nil {
		t.Fatalf("AddTypedDependency: %v", err)
	}
	externalBondRows(db)

	t.Run("single read answers", func(t *testing.T) {
		t.Parallel()
		reads := 0
		stores := slingStores{pinned: func(string) slingStore {
			return omittingStore{slingFake{db}, "gt-wisp-live", func(id string) (*beads.Issue, error) {
				reads++
				return db.Show(id)
			}}
		}}
		got, err := stores.moleculeDeps("gt-work", t.TempDir())
		if err != nil {
			t.Fatalf("moleculeDeps: %v", err)
		}
		if want := []string{"gt-wisp-live"}; !slices.Equal(got, want) {
			t.Errorf("moleculeDeps() = %v, want %v", got, want)
		}
		if reads != 1 {
			t.Errorf("single Show reads = %d, want 1", reads)
		}
	})

	t.Run("single read fails", func(t *testing.T) {
		t.Parallel()
		stores := slingStores{pinned: func(string) slingStore {
			return omittingStore{slingFake{db}, "gt-wisp-live", func(string) (*beads.Issue, error) {
				return nil, errRead
			}}
		}}
		got, err := stores.moleculeDeps("gt-work", t.TempDir())
		if !errors.Is(err, errRead) {
			t.Fatalf("moleculeDeps() = %v, %v; want the read error", got, err)
		}
	})

	t.Run("single read gives no answer", func(t *testing.T) {
		t.Parallel()
		stores := slingStores{pinned: func(string) slingStore {
			return omittingStore{slingFake{db}, "gt-wisp-live", func(string) (*beads.Issue, error) {
				return nil, nil
			}}
		}}
		if got, err := stores.moleculeDeps("gt-work", t.TempDir()); err == nil {
			t.Fatalf("moleculeDeps() = %v, nil; want a refusal for the unanswered candidate", got)
		}
	})
}

// updateFailsStore is a sling store whose every Update fails with err.
type updateFailsStore struct {
	slingFake
	err   error
	calls *int
}

func (s updateFailsStore) Update(string, beads.UpdateOptions) error {
	*s.calls++
	return s.err
}

// TestHookBeadWithRetryFailsFastOnBdStderr: a Dolt/beads configuration
// failure bd reports on stderr is not retried, and the error carries bd's
// words plus the reconciliation guidance (gt-2ra).
func TestHookBeadWithRetryFailsFastOnBdStderr(t *testing.T) {
	t.Parallel()
	calls := 0
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "t", Status: "open"})
	store := updateFailsStore{slingFake{db}, fmt.Errorf("bd update gt-work: Dolt circuit breaker is open: server appears down"), &calls}
	stores := slingStores{pinned: func(string) slingStore { return store }}

	err := stores.hookWithRetry(nil, "gt-work", "gastown/polecats/rust", t.TempDir(), nil)
	if err == nil {
		t.Fatal("hookBeadWithRetry error = nil, want fail-fast error")
	}
	if !strings.Contains(err.Error(), "Dolt circuit breaker is open") {
		t.Fatalf("error missing bd stderr: %v", err)
	}
	if !strings.Contains(err.Error(), "Safe next action") {
		t.Fatalf("error missing reconciliation guidance: %v", err)
	}
	if calls != 1 {
		t.Fatalf("bd update invoked %d times, want 1", calls)
	}
	if hookWriteLanded(err) {
		t.Fatal("a hook whose every write failed must not report a landed write")
	}
}

// hookThenFailStore lands the first update, then fails every later one with
// err: bd accepts the hook write and the connection dies before the read-back
// retry can confirm it.
type hookThenFailStore struct {
	slingFake
	err   error
	calls int
}

func (s *hookThenFailStore) Update(id string, opts beads.UpdateOptions) error {
	s.calls++
	if s.calls == 1 {
		return s.slingFake.Update(id, opts)
	}
	return s.err
}

// TestHookWithRetryReportsAWriteThatLanded: when bd accepted the hook write
// but the step still failed, the error says so, because a rollback must treat
// the bead as the target's and hand it back only guarded (gt-moxlb).
func TestHookWithRetryReportsAWriteThatLanded(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-work", Title: "t", Status: "open"})
	store := &hookThenFailStore{
		slingFake: slingFake{db},
		err:       fmt.Errorf("bd update gt-work: Dolt circuit breaker is open: server appears down"),
	}
	stores := slingStores{pinned: func(string) slingStore { return store }}
	verify := func(string) (*beadInfo, error) { return nil, fmt.Errorf("read back failed") }

	err := stores.hookWithRetry(verify, "gt-work", "gastown/polecats/rust", t.TempDir(), nil)
	if err == nil {
		t.Fatal("hookWithRetry succeeded, want the read-back failure")
	}
	if !hookWriteLanded(err) {
		t.Fatalf("error %q does not report the landed write", err)
	}
}

// commitThenFailOnceStore commits its first update and returns err once, as
// when bd applied the write and the reply was lost.
type commitThenFailOnceStore struct {
	slingFake
	err   error
	calls int
}

func (s *commitThenFailOnceStore) Update(id string, opts beads.UpdateOptions) error {
	if err := s.slingFake.Update(id, opts); err != nil {
		return err
	}
	s.calls++
	if s.calls == 1 {
		return s.err
	}
	return nil
}

// TestHookWithRetryAfterALandedWriteGuardsOnTheHookedAssignee: a retry that
// reads the bead its own earlier write hooked to this seat guards on that
// assignee, so it is not refused by the claim-time guard; another holder is
// still refused (gt-u4u9ql).
func TestHookWithRetryAfterALandedWriteGuardsOnTheHookedAssignee(t *testing.T) {
	t.Parallel()
	const beadID, target, holder = "gt-u4u9ql", "gastown/polecats/rust", "town/crew/dunlin"

	t.Run("failed verify read then a good one", func(t *testing.T) {
		t.Parallel()
		db := beadsfake.New()
		db.Seed(beads.Issue{ID: beadID, Title: "t", Status: "open"})
		stores := slingStores{pinned: func(string) slingStore { return slingFake{db} }}
		sleeps, verifies := 0, 0
		verify := func(string) (*beadInfo, error) {
			verifies++
			if verifies == 1 {
				return nil, fmt.Errorf("read back failed")
			}
			return &beadInfo{Status: "hooked", Assignee: target}, nil
		}
		err := stores.hookWithRetryExpectingOn(func(time.Duration) { sleeps++ }, verify, beadID, target, t.TempDir(), nil, ptr(""))
		if err != nil || sleeps != 1 || verifies != 2 {
			t.Fatalf("error %v after %d backoffs and %d verifies, want nil after 1 and 2", err, sleeps, verifies)
		}
	})

	t.Run("write commits and returns an error", func(t *testing.T) {
		t.Parallel()
		db := beadsfake.New()
		db.Seed(beads.Issue{ID: beadID, Title: "t", Status: "open"})
		store := &commitThenFailOnceStore{slingFake: slingFake{db}, err: fmt.Errorf("bd update %s: connection reset", beadID)}
		stores := slingStores{pinned: func(string) slingStore { return store }}
		sleeps := 0
		err := stores.hookWithRetryExpectingOn(func(time.Duration) { sleeps++ }, nil, beadID, target, t.TempDir(), nil, ptr(""))
		if err != nil || store.calls != 2 || sleeps != 1 {
			t.Fatalf("error %v after %d commits and %d backoffs, want nil after 2 and 1", err, store.calls, sleeps)
		}
	})

	t.Run("another holder between attempts is refused", func(t *testing.T) {
		t.Parallel()
		db := beadsfake.New()
		db.Seed(beads.Issue{ID: beadID, Title: "t", Status: "open"})
		stores := slingStores{pinned: func(string) slingStore { return slingFake{db} }}
		sleeps, verifies := 0, 0
		verify := func(id string) (*beadInfo, error) {
			verifies++
			if verifies == 1 {
				if err := db.Update(id, beads.UpdateOptions{Assignee: ptr(holder), IfAssignee: ptr(target)}); err != nil {
					return nil, err
				}
			}
			return nil, fmt.Errorf("read back failed")
		}
		err := stores.hookWithRetryExpectingOn(func(time.Duration) { sleeps++ }, verify, beadID, target, t.TempDir(), nil, ptr(""))
		if !errors.Is(err, errSlingBeadMoved) || sleeps != 1 {
			t.Fatalf("error %v after %d backoffs, want errSlingBeadMoved after 1", err, sleeps)
		}
		got, showErr := db.Show(beadID)
		if showErr != nil {
			t.Fatalf("Show: %v", showErr)
		}
		if got.Assignee != holder {
			t.Fatalf("bead assignee = %q, want the other holder %q left in place", got.Assignee, holder)
		}
	})
}

// heldByOverseer is bd's refusal to reassign a bead another actor holds.
var heldByOverseer = fmt.Errorf(`cannot reassign gt-x: held by "town/crew/overseer" (in_progress); coordinate with the holder`)

// TestHookWithRetryHeldRefusalMakesOneCallWithNoBackoff: a held refusal cannot
// change while its holder keeps the bead, so the hook step makes one write, no
// backoff, and reports ErrBeadHeld with bd's words (gt-hdgr3q).
func TestHookWithRetryHeldRefusalMakesOneCallWithNoBackoff(t *testing.T) {
	t.Parallel()
	calls, sleeps := 0, 0
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
	store := updateFailsStore{slingFake{db}, heldByOverseer, &calls}
	stores := slingStores{pinned: func(string) slingStore { return store }}
	err := stores.hookWithRetryOn(func(time.Duration) { sleeps++ }, nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
	if !errors.Is(err, ErrBeadHeld) || !strings.Contains(err.Error(), "coordinate with the holder") || calls != 1 || sleeps != 0 {
		t.Fatalf("error %v after %d calls and %d backoffs, want ErrBeadHeld with bd's text after one call and no backoff", err, calls, sleeps)
	}
}

// TestHookWithRetryConfigErrorMakesOneCallWithNoBackoff: a config error that
// polecat spawn also refuses to retry is one write with no backoff, so the sling
// hook write shares polecat.IsDoltConfigError (gt-345x1f).
func TestHookWithRetryConfigErrorMakesOneCallWithNoBackoff(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{"configure custom types in /path: exit 1", "identity mismatch: local project_id != database project_id", "Unknown database 'gastown'"} {
		calls, sleeps := 0, 0
		db := beadsfake.New()
		db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
		store := updateFailsStore{slingFake{db}, errors.New(msg), &calls}
		stores := slingStores{pinned: func(string) slingStore { return store }}
		err := stores.hookWithRetryOn(func(time.Duration) { sleeps++ }, nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
		if err == nil || calls != 1 || sleeps != 0 {
			t.Errorf("%q: error %v after %d calls and %d backoffs, want a refusal after one call and no backoff", msg, err, calls, sleeps)
		}
	}
}

// readFailsStore is a sling store whose every read fails and counts reads and writes.
type readFailsStore struct {
	slingFake
	err            error
	shows, updates *int
}

func (s readFailsStore) Show(string) (*beads.Issue, error)        { *s.shows++; return nil, s.err }
func (s readFailsStore) Update(string, beads.UpdateOptions) error { *s.updates++; return nil }

// TestHookWithRetryReadFailureWithNoFields: a failed read with no fields asked
// is retried every attempt, writes nothing, and names the read before the hook write (gt-4ssplj).
func TestHookWithRetryReadFailureWithNoFields(t *testing.T) {
	t.Parallel()
	const maxRetries = 10
	readErr := fmt.Errorf("bd show gt-x: database is locked")
	shows, updates, sleeps := 0, 0, 0
	stores := slingStores{pinned: func(string) slingStore {
		return readFailsStore{slingFake: slingFake{beadsfake.New()}, err: readErr, shows: &shows, updates: &updates}
	}}
	err := stores.hookWithRetryOn(func(time.Duration) { sleeps++ }, nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
	if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "reading bead before its hook write") {
		t.Fatalf("error %v, want the read error wrapped as reading bead before its hook write", err)
	}
	// One read per attempt plus the final lost-write read-back; no write; one backoff between attempts.
	if shows != maxRetries+1 || updates != 0 || sleeps != maxRetries-1 {
		t.Fatalf("Show %d, Update %d, backoffs %d; want %d, 0, %d", shows, updates, sleeps, maxRetries+1, maxRetries-1)
	}
}

// TestHookWithRetryRefusesABeadClosedBeforeItsWrite: a closed bead gets no write (gt-cyu2d7).
func TestHookWithRetryRefusesABeadClosedBeforeItsWrite(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"closed", "tombstone"} {
		db := beadsfake.New()
		db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: status})
		var updates []beads.UpdateOptions
		stores := slingStores{pinned: func(string) slingStore { return countingUpdates{slingFake{db}, &updates} }}
		err := stores.hookWithRetryOn(func(time.Duration) {}, nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
		if !errors.Is(err, errSlingBeadMoved) || hookWriteLanded(err) || len(updates) != 0 {
			t.Errorf("%s: error %v after %d writes, want errSlingBeadMoved, not a landed write, after no write", status, err, len(updates))
		}
	}
}

// TestHookWithRetryGuardNotHeldIsOneWriteWithNoBackoff: a guard that no longer
// holds is one refused write, no backoff, not a landed write (gt-cyu2d7).
func TestHookWithRetryGuardNotHeldIsOneWriteWithNoBackoff(t *testing.T) {
	t.Parallel()
	calls, sleeps := 0, 0
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
	guard := fmt.Errorf("bd update gt-x: status is closed, not open: %w", beads.ErrGuardNotHeld)
	stores := slingStores{pinned: func(string) slingStore { return updateFailsStore{slingFake{db}, guard, &calls} }}
	err := stores.hookWithRetryOn(func(time.Duration) { sleeps++ }, nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
	if !errors.Is(err, errSlingBeadMoved) || hookWriteLanded(err) || calls != 1 || sleeps != 0 {
		t.Fatalf("error %v after %d writes and %d backoffs, want errSlingBeadMoved after one write and no backoff", err, calls, sleeps)
	}
}

// TestHookWithRetryWriteCarriesTheStatusItRead: a write is guarded by its read (gt-cyu2d7).
func TestHookWithRetryWriteCarriesTheStatusItRead(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
	var updates []beads.UpdateOptions
	stores := slingStores{pinned: func(string) slingStore { return countingUpdates{slingFake{db}, &updates} }}
	if err := stores.hookWithRetry(nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil); err != nil {
		t.Fatalf("hookWithRetry: %v", err)
	}
	if len(updates) != 1 || updates[0].IfStatus != "open" {
		t.Fatalf("updates = %+v, want one write guarded by the status read, open", updates)
	}
}

// TestHookWriteGuardsOnTheAssigneeRead: IfAssignee is the claim-time assignee, or its own read's when none.
func TestHookWriteGuardsOnTheAssigneeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder, want string
		claim              *string
	}{
		{"claim-time holder", "town/crew/dunlin", "town/crew/dunlin", ptr("town/crew/dunlin")},
		{"claim-time unassigned", "", "", ptr("")},
		{"own read holder", "town/crew/dunlin", "town/crew/dunlin", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := beadsfake.New()
			db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open", Assignee: row.holder})
			var updates []beads.UpdateOptions
			stores := slingStores{pinned: func(string) slingStore { return countingUpdates{slingFake{db}, &updates} }}
			if err := stores.hookWithRetryExpectingOn(func(time.Duration) {}, nil, "gt-x", "gastown/polecats/rust", t.TempDir(), nil, row.claim); err != nil {
				t.Fatalf("hook: %v", err)
			}
			if len(updates) != 1 || updates[0].IfAssignee == nil || *updates[0].IfAssignee != row.want {
				t.Fatalf("updates = %+v, want one guarded on IfAssignee %q", updates, row.want)
			}
		})
	}
}

// TestSlingRollsBackASeatWhoseHookWasRefusedForTheAssignee: a changed assignee
// is refused, changes nothing, is not retried, and unwinds the spawned seat.
func TestSlingRollsBackASeatWhoseHookWasRefusedForTheAssignee(t *testing.T) {
	t.Parallel()
	const beadID, holder = "gt-assignee-guard", "town/crew/dunlin"
	h := newSlingHarness(t)
	h.addBead(beadID, beadInfo{Status: "open"})
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: beadID, Title: "t", Status: "open", Assignee: holder})
	var updates []beads.UpdateOptions
	stores := slingStores{pinned: func(string) slingStore { return countingUpdates{slingFake{db}, &updates} }}
	sleeps := 0
	h.run.hook = func(id, agent, hookDir, _ string, fields *beadFieldUpdates, expectAssignee *string) error {
		return stores.hookWithRetryExpectingOn(func(time.Duration) { sleeps++ }, nil, id, agent, hookDir, fields, expectAssignee)
	}
	if err := h.sling(beadID, "gastown"); !errors.Is(err, errSlingBeadMoved) {
		t.Fatalf("sling error = %v, want one wrapping errSlingBeadMoved", err)
	}
	if len(updates) != 1 || sleeps != 0 {
		t.Fatalf("hook writes = %d, backoffs = %d; want one refused write and no retry", len(updates), sleeps)
	}
	if got, _ := db.Show(beadID); got.Status != "open" || got.Assignee != holder {
		t.Fatalf("bead = %s/%s, want it left open with %s", got.Status, got.Assignee, holder)
	}
	h.wantCalls("rollback", "rollback Toast bead="+beadID)
}

// TestHookWithRetryHeldRefusalAfterALandedWriteKeepsTheLandedWrapper: a held
// refusal after bd accepted an earlier hook write still reports that write as
// landed, so a rollback hands the bead back guarded (gt-moxlb).
func TestHookWithRetryHeldRefusalAfterALandedWriteKeepsTheLandedWrapper(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
	store := &hookThenFailStore{slingFake: slingFake{db}, err: heldByOverseer}
	stores := slingStores{pinned: func(string) slingStore { return store }}
	verify := func(string) (*beadInfo, error) { return nil, fmt.Errorf("read back failed") }
	err := stores.hookWithRetryOn(func(time.Duration) {}, verify, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
	if !hookWriteLanded(err) || !errors.Is(err, ErrBeadHeld) {
		t.Fatalf("error %v, want a landed write that wraps ErrBeadHeld", err)
	}
}

// TestHookWithRetryClosedAfterALandedWriteKeepsTheLandedWrapper: a close seen
// on a retry after bd accepted the hook write reports that write as landed, so
// the rollback hands the bead back guarded (gt-cyu2d7, gt-moxlb).
func TestHookWithRetryClosedAfterALandedWriteKeepsTheLandedWrapper(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
	stores := slingStores{pinned: func(string) slingStore { return slingFake{db} }}
	verify := func(id string) (*beadInfo, error) {
		closed := "closed"
		if err := db.Update(id, beads.UpdateOptions{Status: &closed}); err != nil {
			return nil, fmt.Errorf("closing %s: %w", id, err)
		}
		return nil, fmt.Errorf("read back failed")
	}
	err := stores.hookWithRetryOn(func(time.Duration) {}, verify, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
	if !hookWriteLanded(err) || !errors.Is(err, errSlingBeadMoved) {
		t.Fatalf("error %v, want a landed write that wraps errSlingBeadMoved", err)
	}
}

// TestHookWithRetryGuardNotHeldAfterALandedWriteKeepsTheLandedWrapper: a guard
// refusal on a retry after bd accepted the hook write reports that write as
// landed (gt-cyu2d7, gt-moxlb).
func TestHookWithRetryGuardNotHeldAfterALandedWriteKeepsTheLandedWrapper(t *testing.T) {
	t.Parallel()
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-x", Title: "t", Status: "open"})
	guard := fmt.Errorf("bd update gt-x: status is closed, not open: %w", beads.ErrGuardNotHeld)
	store := &hookThenFailStore{slingFake: slingFake{db}, err: guard}
	stores := slingStores{pinned: func(string) slingStore { return store }}
	verify := func(string) (*beadInfo, error) { return nil, fmt.Errorf("read back failed") }
	err := stores.hookWithRetryOn(func(time.Duration) {}, verify, "gt-x", "gastown/polecats/rust", t.TempDir(), nil)
	if !hookWriteLanded(err) || !errors.Is(err, errSlingBeadMoved) {
		t.Fatalf("error %v, want a landed write that wraps errSlingBeadMoved", err)
	}
}

// hookEditStore scripts a slingFake: mutate on the first Show, fail one Show call, and refuse the first revision-guarded write.
type hookEditStore struct {
	slingFake
	mutate   func(id string) error
	failShow int
	refuse   bool
	shows    int
}

func (s *hookEditStore) Show(id string) (*beads.Issue, error) {
	s.shows++
	if s.shows == s.failShow {
		return nil, fmt.Errorf("bd show %s: database is locked", id)
	}
	issue, err := s.slingFake.Show(id)
	if err == nil && s.mutate != nil && s.shows == 1 {
		err = s.mutate(id)
	}
	return issue, err
}

func (s *hookEditStore) Update(id string, opts beads.UpdateOptions) error {
	if s.refuse && opts.IfRevision != nil {
		s.refuse = false
		return fmt.Errorf("bd update %s: revision moved: %w", id, beads.ErrGuardNotHeld)
	}
	return s.slingFake.Update(id, opts)
}

func revisionDB() *beadsfake.Fake {
	db := beadsfake.New()
	db.Seed(beads.Issue{ID: "gt-r", Title: "t", Status: "open", Description: "Goal: do it"})
	return db
}

func hookRevision(t *testing.T, store slingStore, sleep func(time.Duration)) error {
	return slingStores{pinned: func(string) slingStore { return store }}.hookWithRetryOn(sleep, nil, "gt-r", "gastown/polecats/rust", t.TempDir(), &beadFieldUpdates{Dispatcher: "daemon/spec-dispatch", AttachedFormula: "mol-polecat-work"})
}

// TestHookRevisionEditBetweenReadAndWriteSurvives: an edit between the hook's read and write is kept beside the attachment fields.
func TestHookRevisionEditBetweenReadAndWriteSurvives(t *testing.T) {
	t.Parallel()
	db := revisionDB()
	edited := "Goal: do it\n\nedited"
	store := &hookEditStore{slingFake: slingFake{db}, mutate: func(id string) error { return db.Update(id, beads.UpdateOptions{Description: &edited}) }}
	if err := hookRevision(t, store, func(time.Duration) {}); err != nil {
		t.Fatalf("hook: %v", err)
	}
	got, _ := db.Show("gt-r")
	if af := beads.ParseAttachmentFields(got); !strings.Contains(got.Description, "edited") || af == nil || af.AttachedFormula != "mol-polecat-work" || af.DispatchedBy != "daemon/spec-dispatch" {
		t.Fatalf("description %q fields %+v, want the edit and the attachment fields", got.Description, af)
	}
}

// TestHookRevisionStatusMoveRefuses: a status move between the read and the write still returns errSlingBeadMoved and writes nothing.
func TestHookRevisionStatusMoveRefuses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, status string }{
		{"closed", "closed"},
		{"blocked", "blocked"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := revisionDB()
			status := tt.status
			store := &hookEditStore{slingFake: slingFake{db}, mutate: func(id string) error { return db.Update(id, beads.UpdateOptions{Status: &status}) }}
			err := hookRevision(t, store, func(time.Duration) {})
			got, _ := db.Show("gt-r")
			if !errors.Is(err, errSlingBeadMoved) || hookWriteLanded(err) || got.Assignee != "" || got.Description != "Goal: do it" || got.Status != tt.status {
				t.Fatalf("err %v, bead %+v, want errSlingBeadMoved, status %q and no hook write", err, got, tt.status)
			}
		})
	}
}

// TestHookRevisionGuardRefusalsExhaust: refusing every guarded write with the status unchanged returns the guard error after 10 writes.
func TestHookRevisionGuardRefusalsExhaust(t *testing.T) {
	t.Parallel()
	db := revisionDB()
	calls, sleeps, guard := 0, 0, fmt.Errorf("bd update gt-r: revision moved: %w", beads.ErrGuardNotHeld)
	err := hookRevision(t, updateFailsStore{slingFake{db}, guard, &calls}, func(time.Duration) { sleeps++ })
	if !errors.Is(err, beads.ErrGuardNotHeld) || hookWriteLanded(err) || calls != 10 || sleeps != 9 {
		t.Fatalf("err %v after %d writes and %d backoffs, want ErrGuardNotHeld after 10 writes", err, calls, sleeps)
	}
}

// TestHookRevisionFailedReReadRetries: a failed re-read after a guard refusal goes on to the next attempt.
func TestHookRevisionFailedReReadRetries(t *testing.T) {
	t.Parallel()
	store := &hookEditStore{slingFake: slingFake{revisionDB()}, failShow: 2, refuse: true}
	if err := hookRevision(t, store, func(time.Duration) {}); err != nil || store.shows != 3 {
		t.Fatalf("err %v after %d shows, want the hook landed on attempt 2", err, store.shows)
	}
}

func TestIsHeldRefusal(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{heldByOverseer, true},
		{fmt.Errorf("optimistic lock failed"), false},
		{fmt.Errorf("Dolt circuit breaker is open: server appears down"), false},
	} {
		if got := isHeldRefusal(tt.err); got != tt.want {
			t.Errorf("isHeldRefusal(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

// TestLoadRigCommandVarsReadsRigRootMergeQueue reproduces gt-me9t: operators
// following docs/onboard-repo write merge_queue.{build,test,lint}_command
// into <rig>/config.json (the rig root config, alongside default_branch and
// beads.prefix). loadRigCommandVars must surface those commands as formula
// vars, not just the ones from settings/config.json or the repo-committed
// .gastown/settings.json.
func TestLoadRigCommandVarsReadsRigRootMergeQueue(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigDir := filepath.Join(townRoot, "gastown")
	if err := os.MkdirAll(rigDir, 0o755); err != nil {
		t.Fatalf("mkdir rig dir: %v", err)
	}

	rigConfig := `{
  "type": "rig",
  "version": 1,
  "name": "gastown",
  "git_url": "https://github.com/example/gastown.git",
  "default_branch": "main",
  "beads": {"prefix": "gt"},
  "merge_queue": {
    "build_command": "make build",
    "test_command": "make test",
    "lint_command": "make lint"
  }
}`
	if err := os.WriteFile(filepath.Join(rigDir, "config.json"), []byte(rigConfig), 0o644); err != nil {
		t.Fatalf("write rig config.json: %v", err)
	}

	vars := loadRigCommandVars(townRoot, "gastown")

	want := map[string]string{
		"build_command": "make build",
		"test_command":  "make test",
		"lint_command":  "make lint",
	}
	got := make(map[string]string, len(vars))
	for _, v := range vars {
		if eq := strings.Index(v, "="); eq > 0 {
			got[v[:eq]] = v[eq+1:]
		}
	}
	for key, wantVal := range want {
		if gotVal, ok := got[key]; !ok || gotVal != wantVal {
			t.Errorf("loadRigCommandVars() var %q = %q, want %q (vars: %v)", key, gotVal, wantVal, vars)
		}
	}
}

// TestLoadRigCommandVarsPrecedence verifies the merge order mandated by
// gt-e50d's narrowed fix: rig root config.json is the floor and rig-local
// settings/config.json has the final say. The repo-committed
// .gastown/settings.json is main's copy (gt-yj6g1), and this rig has no repo
// whose main carries one, so the clone's copy is not read and the floor
// answers. The repo tier's precedence over the floor is pinned by the rig
// package's ResolveMergeQueueConfigIn tests, which read it through a fake repo.
func TestLoadRigCommandVarsPrecedence(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	rigDir := filepath.Join(townRoot, "gastown")
	repoRoot := filepath.Join(rigDir, "mayor", "rig")
	gastownDir := filepath.Join(repoRoot, ".gastown")
	settingsDir := filepath.Join(rigDir, "settings")
	for _, dir := range []string{gastownDir, settingsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	// Floor: rig root config.json sets all three commands.
	rigConfig := `{
  "type": "rig",
  "version": 1,
  "name": "gastown",
  "git_url": "https://github.com/example/gastown.git",
  "default_branch": "main",
  "beads": {"prefix": "gt"},
  "merge_queue": {
    "build_command": "make build-root",
    "test_command": "make test-root",
    "lint_command": "make lint-root"
  }
}`
	if err := os.WriteFile(filepath.Join(rigDir, "config.json"), []byte(rigConfig), 0o644); err != nil {
		t.Fatalf("write rig config.json: %v", err)
	}

	// Settings the clone holds for the repo tier. They are not main's copy, so
	// they must not override the floor.
	repoSettings := `{
  "type": "rig-settings",
  "version": 1,
  "merge_queue": {
    "build_command": "make build-repo",
    "test_command": "make test-repo"
  }
}`
	if err := os.WriteFile(filepath.Join(gastownDir, "settings.json"), []byte(repoSettings), 0o644); err != nil {
		t.Fatalf("write repo settings.json: %v", err)
	}

	// Rig-local operator override has the final say, but only touches build.
	localSettings := `{
  "type": "rig-settings",
  "version": 1,
  "merge_queue": {
    "build_command": "make build-local"
  }
}`
	if err := os.WriteFile(filepath.Join(settingsDir, "config.json"), []byte(localSettings), 0o644); err != nil {
		t.Fatalf("write settings/config.json: %v", err)
	}

	vars := loadRigCommandVars(townRoot, "gastown")

	got := make(map[string]string, len(vars))
	for _, v := range vars {
		if eq := strings.Index(v, "="); eq > 0 {
			got[v[:eq]] = v[eq+1:]
		}
	}

	want := map[string]string{
		"build_command": "make build-local", // rig-local wins over both repo and root
		"test_command":  "make test-root",   // the clone's repo settings are not read — root floor
		"lint_command":  "make lint-root",   // nothing else sets it — root floor
	}
	for key, wantVal := range want {
		if gotVal, ok := got[key]; !ok || gotVal != wantVal {
			t.Errorf("loadRigCommandVars() var %q = %q, want %q (vars: %v)", key, gotVal, wantVal, vars)
		}
	}
}

func TestShouldAcceptPermissionWarning_ResolvedPreset(t *testing.T) {
	t.Parallel()
	claude := config.GetAgentPresetByName("claude")
	if !shouldAcceptPermissionWarning("deepseek-flash", claude, true) {
		t.Error("custom agent resolved to claude must accept the bypass-permissions warning")
	}
	if shouldAcceptPermissionWarning("mystery", nil, false) {
		t.Error("unresolved agent must not accept")
	}
	if !shouldAcceptPermissionWarning("", nil, false) {
		t.Error("session without GT_AGENT is Claude by default")
	}
}

func TestFormulaShowHasBody(t *testing.T) {
	t.Parallel()
	for out, want := range map[string]bool{
		"":                    false,
		"\n":                  false,
		"null\n":              false,
		`{"formula":"mol-x"}`: true,
		"formula: mol-x\n":    true,
	} {
		if got := formulaShowHasBody([]byte(out)); got != want {
			t.Errorf("formulaShowHasBody(%q) = %v, want %v", out, got, want)
		}
	}
}

// TestVerifyFormulaTriesMolPrefixAndChecksBody: a formula is found under its
// own name or with the mol- prefix, in the town's formula engine at workDir;
// a show that prints no formula does not count.
func TestVerifyFormulaTriesMolPrefixAndChecksBody(t *testing.T) {
	t.Parallel()
	fake := &fakeCook{show: func(name string) []byte {
		switch name {
		case "mol-widget":
			return []byte(`{"formula":"mol-widget"}`)
		case "ghost", "mol-ghost":
			return []byte("null\n")
		}
		return nil
	}}
	f := formulaBD{open: fake.open}
	if err := f.verifyFormula("widget", "/town/gastown", "/town"); err != nil {
		t.Fatalf("widget via mol-widget: %v", err)
	}
	if got, want := fake.log(), "formula show widget\nformula show mol-widget"; got != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if site := fake.calls[0].site; site.dir != "/town/gastown" || site.townRoot != "/town" {
		t.Errorf("site = %+v, want dir /town/gastown in town /town", site)
	}
	if err := f.verifyFormula("ghost", "", "/town"); err == nil || !strings.Contains(err.Error(), "formula 'ghost' not found") {
		t.Errorf("ghost: err = %v, want not found", err)
	}
}

// recordingBdRunner stands in for bd in a client built with
// beads.WithDirRunner: it records every call that is not the --allow-stale
// probe and fails any call the test did not allow. A production path that
// writes through its store therefore cannot do so unseen.
type recordingBdRunner struct {
	allowUpdateOn map[string]bool
	calls         [][]string
}

func (r *recordingBdRunner) run(_ context.Context, _ string, args []string) ([]byte, []byte, error) {
	if len(args) == 2 && args[0] == "--allow-stale" && args[1] == "version" {
		// Answer the capability probe without the flag, so a call's argv
		// stays the verb the test reads.
		return nil, []byte("unknown flag: --allow-stale\n"), nil
	}
	r.calls = append(r.calls, append([]string(nil), args...))
	if len(args) >= 2 && args[0] == "update" && r.allowUpdateOn[args[1]] {
		return nil, nil, nil
	}
	return nil, []byte("unexpected bd call: " + strings.Join(args, " ")), errors.New("unexpected bd call")
}

// callsNaming lists the recorded calls whose argv names id.
func (r *recordingBdRunner) callsNaming(id string) []string {
	var out []string
	for _, call := range r.calls {
		for _, arg := range call {
			if arg == id {
				out = append(out, strings.Join(call, " "))
				break
			}
		}
	}
	return out
}

// recordingStore is a bead store that records the ids its writes name, so a
// test can see what a production path changed through the store it holds.
type recordingStore struct {
	beads.Client
	comments []string
	updates  []string
}

func (r *recordingStore) AddComment(id, text string) error {
	r.comments = append(r.comments, id)
	return r.Client.AddComment(id, text)
}

func (r *recordingStore) Update(id string, opts beads.UpdateOptions) error {
	r.updates = append(r.updates, id)
	return r.Client.Update(id, opts)
}

// wrote reports every id either write named.
func (r *recordingStore) wrote() []string {
	return append(append([]string(nil), r.comments...), r.updates...)
}

// TestAgentBeadRetireSlingWritesNoAgentBead: a force-reassign sling and a
// polecat work release take the seat's state from its intent record and make
// no agent-bead write (gt-ei8sun).
//
// The source scan is the guard: the reassignment subtest runs a harness that
// replaces the sling's stores, so a restored production clear would never
// reach its recording store. The scan reads every non-test .go file of
// internal/cmd and fails when one names the deleted clear or slot reset. The
// subtests prove what the two paths do record: the reassignment on the work
// bead and the release of the work bead.
func TestAgentBeadRetireSlingWritesNoAgentBead(t *testing.T) {
	t.Parallel()

	t.Run("a reassigning sling writes no agent bead", func(t *testing.T) {
		t.Parallel()
		runner := &recordingBdRunner{allowUpdateOn: map[string]bool{}}
		db := beadsfake.New(beadsfake.WithPrefix("gt"))
		db.Seed(beads.Issue{ID: slingBead, Title: "work", Status: string(beads.StatusHooked)})
		rec := &recordingStore{Client: db}
		stores := slingStores{
			pinned: func(string) slingStore { return rec },
			routed: func(string) slingStore { return rec },
			opts:   []beads.Option{beads.WithDirRunner(runner.run)},
		}

		h := newSlingHarness(t)
		// Run the reassignment record the sling now makes over the recorded
		// store, rather than the harness's log line, to prove where the
		// reassignment lands: on the work bead. This subtest is not the guard
		// against a restored clear (the harness replaces the sling's stores);
		// the source scan is.
		h.run.recordReassignment = func(townRoot, id, from, to, requester string) {
			h.record("reassign %s %s -> %s", id, from, to)
			stores.recordReassignment(func(string, string) []string { return nil }, io.Discard, townRoot, id, from, to, requester)
		}
		h.addBead(slingBead, beadInfo{Status: "hooked", Assignee: "gastown/polecats/Nux"})
		p := executeParams()
		p.Force = true
		if _, err := h.run.executeSling(p); err != nil {
			t.Fatalf("executeSling: %v", err)
		}
		h.wantCalls("reassign", "reassign gt-abc123 gastown/polecats/Nux -> gastown/polecats/Toast")
		if !slices.Contains(rec.comments, slingBead) {
			t.Fatalf("the reassignment was not recorded on the work bead: writes %v", rec.wrote())
		}
		client := agentIDToBeadID("gastown/polecats/Nux", slingTestTown)
		if slices.Contains(rec.wrote(), client) {
			t.Errorf("the reassigning sling wrote the agent bead %s: %v", client, rec.wrote())
		}
		if calls := runner.callsNaming(client); len(calls) != 0 {
			t.Errorf("the reassigning sling touched the agent bead %s: %v", client, calls)
		}
	})

	t.Run("a work release writes no agent bead", func(t *testing.T) {
		t.Parallel()
		const me = "gastown/polecats/basalt"
		townRoot := t.TempDir()
		runner := &recordingBdRunner{allowUpdateOn: map[string]bool{"gt-x": true}}
		db := beadsfake.New(beadsfake.WithPrefix("gt"))
		db.Seed(beads.Issue{ID: "gt-x", Title: "work", Status: string(beads.StatusHooked), Assignee: me})

		rel := bdPolecatWorkReleaser{
			townRoot:    townRoot,
			hookWorkDir: t.TempDir(),
			stores: slingStores{
				pinned: func(string) slingStore { return db },
				opts:   []beads.Option{beads.WithDirRunner(runner.run)},
			},
		}
		out := releasePolecatWork(rel, me, "gt-x")
		if !out.Released {
			t.Fatalf("release = %+v, want the bead released", out)
		}
		client := agentIDToBeadID(me, townRoot)
		if calls := runner.callsNaming(client); len(calls) != 0 {
			t.Errorf("the work release touched the agent bead %s: %v", client, calls)
		}
	})

	t.Run("sling sources name no deleted agent-bead write", func(t *testing.T) {
		t.Parallel()
		repoRoot := modroot.Root(t)
		tree := gosrc.For(repoRoot)
		dir := filepath.Join(repoRoot, "internal", "cmd")
		// The clear this change deleted and the slot reset it removed, matched
		// as a call, a selector or an alias. Every non-test file of the
		// package is read, so a restored clear fails wherever it is put back.
		isRemoved := func(name string) bool {
			return strings.HasPrefix(name, "clearReassigned") ||
				strings.HasPrefix(name, "ClearReassigned") ||
				name == "ResetSlot"
		}
		entries, err := tree.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		scanned := 0
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := tree.Parse(filepath.Join(dir, name), 0)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			scanned++
			ast.Inspect(file, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || !isRemoved(id.Name) {
					return true
				}
				t.Errorf("%s names the removed agent-bead write %s; the seat's state lives in its intent record",
					tree.FileSet().Position(id.Pos()).String(), id.Name)
				return true
			})
		}
		if scanned == 0 {
			t.Fatalf("read no non-test Go files under %s: the guard would pass vacuously", dir)
		}
	})
}
