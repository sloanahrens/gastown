package cmd

import (
	"fmt"
	"io"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/workspace"
)

// slingStore is the bead store surface sling's reads, rollback and molecule
// burn use: the shared Client. *beads.Beads implements it, and so does the
// tracker, which keeps no SQL.
type slingStore interface {
	beads.Client
}

// sqlStore is a slingStore that also answers declared SQL reads (bd's
// database). Sling asks for SQL only through this interface: bd's dependency
// read does not answer external targets, so a bd-backed rig reads them by
// ExternalMoleculesAttachedTo. A store with no SQL answers them through
// DepListUp instead, so it runs no SQL at all.
type sqlStore interface {
	SQLCSV(query beadsql.Query) ([][]string, error)
}

// slingStores opens the bead stores sling works in. The zero value is bd;
// unit tests answer from beadsfake databases and carry their own warning sink.
type slingStores struct {
	// pinned opens the database in beadsDir alone, with no prefix routing;
	// nil is beads.NewPinned.
	pinned func(beadsDir string) slingStore
	// routed opens a store at dir that routes each ID by its prefix; nil is
	// beads.NewWithBeadsDir.
	routed func(dir string) slingStore
	// opts are the construction options every bd store sling opens gets. The
	// spec sling binds the tick trace's call observer here, so each store it
	// opens counts its bd calls on the step that spends them (gt-h3bka5). A
	// fake store (pinned or routed non-nil) answers its calls itself and takes
	// none of them.
	opts []beads.Option
	// unguarded is told the bead of each description write that goes out with
	// no revision guard, because its read gave no revision; nil does nothing.
	unguarded func(beadID string)
}

// slingStoresOn is the stores one sling's bd calls count on: each store opened
// from it observes trace. extra are additional construction options a caller
// needs (a test's bd seam); production passes none. A nil trace counts
// nothing, so a caller that is not timing a sling passes the zero slingStores
// instead.
func slingStoresOn(trace *session.SandboxTrace, extra ...beads.Option) slingStores {
	return slingStores{opts: append([]beads.Option{beads.WithCallObserver(trace.CountBD)}, extra...), unguarded: trace.Unguarded}
}

// withUnguardedPrinter returns s with an unguarded description write reported
// on w once, naming the bead and the rig rigOf gives it. A store set that
// already has an unguarded func keeps it, and nothing is written to w.
func withUnguardedPrinter(s slingStores, w io.Writer, rigOf func(beadID string) string) slingStores {
	if s.unguarded != nil {
		return s
	}
	printed := false
	s.unguarded = func(beadID string) {
		if printed {
			return
		}
		printed = true
		fmt.Fprintf(w, "unguarded description write: rig %s bead %s: the store gives no revision\n", rigOf(beadID), beadID)
	}
	return s
}

// noteUnguarded tells the unguarded hook beadID's write has no revision guard.
func (s slingStores) noteUnguarded(beadID string) {
	if s.unguarded != nil {
		s.unguarded(beadID)
	}
}

// open is the bd store at dir built with this sling's construction options.
func (s slingStores) open(dir string) *beads.Beads {
	return beads.New(dir, s.opts...)
}

// openPinned is the bd store pinned to beadsDir, built with this sling's
// construction options plus extra (a site's own workdir or environment).
func (s slingStores) openPinned(beadsDir string, extra ...beads.Option) *beads.Beads {
	return beads.NewPinned(beadsDir, append(append([]beads.Option(nil), s.opts...), extra...)...)
}

// pinnedDB is the database in beadsDir alone.
func (s slingStores) pinnedDB(beadsDir string) slingStore {
	if s.pinned != nil {
		return s.pinned(beadsDir)
	}
	return s.openPinned(beadsDir)
}

// pinnedAt is dir's resolved database alone.
func (s slingStores) pinnedAt(dir string) slingStore {
	return s.pinnedDB(beads.ResolveBeadsDir(dir))
}

// routedFrom routes each ID by prefix from dir.
func (s slingStores) routedFrom(dir string) slingStore {
	if s.routed != nil {
		return s.routed(dir)
	}
	return beads.NewWithBeadsDir(dir, "", s.opts...)
}

// show reads beadID from its own rig's database, then, when that fails, by
// prefix routing from the town root. An empty townRoot is the cwd's town.
func (s slingStores) show(townRoot, beadID string) (*beads.Issue, error) {
	if townRoot == "" {
		if root, err := workspace.FindFromCwdOrError(); err == nil {
			townRoot = root
		}
	}
	issue, err := s.pinnedAt(resolveBeadDirFromTownRoot(townRoot, beadID)).Show(beadID)
	if err == nil {
		return issue, nil
	}
	if townRoot != "" {
		if routed, routedErr := s.routedFrom(townRoot).Show(beadID); routedErr == nil {
			return routed, nil
		}
	}
	return nil, err
}

// children reads beadID's direct children from its own rig's database, the way
// show reads the bead. It is bd's parent-child view (`bd show --children`,
// which unions the issue and wisp tables), never the raw dependency scan: a
// parent-child edge is stored child → parent, so a "down" scan of that table
// answers a leaf bead with its PARENT (gt-gektq).
func (s slingStores) children(townRoot, beadID string) ([]*beads.Issue, error) {
	if townRoot == "" {
		if root, err := workspace.FindFromCwdOrError(); err == nil {
			townRoot = root
		}
	}
	return s.pinnedAt(resolveBeadDirFromTownRoot(townRoot, beadID)).Children(beadID)
}

// comments reads beadID's comments the way show reads the bead: from the
// database that owns it. Used to find the submission a rework bead came back
// from (gt-lid6d).
func (s slingStores) comments(townRoot, beadID string) ([]beads.Comment, error) {
	if townRoot == "" {
		if root, err := workspace.FindFromCwdOrError(); err == nil {
			townRoot = root
		}
	}
	return s.pinnedAt(resolveBeadDirFromTownRoot(townRoot, beadID)).Comments(beadID)
}

// beadInfo is show as the sling guards read it.
func (s slingStores) beadInfo(townRoot, beadID string) (*beadInfo, error) {
	issue, err := s.show(townRoot, beadID)
	if err != nil {
		return nil, fmt.Errorf("bead '%s' not found", beadID)
	}
	return beadInfoOf(issue), nil
}

// beadInfoOf is the part of issue the sling guards read.
func beadInfoOf(issue *beads.Issue) *beadInfo {
	return &beadInfo{
		Title:        issue.Title,
		Status:       issue.Status,
		Assignee:     issue.Assignee,
		Description:  issue.Description,
		Design:       issue.Design,
		Notes:        issue.Notes,
		Labels:       issue.Labels,
		Dependencies: issue.Dependencies,
		IssueType:    issue.Type,
		Acceptance:   issue.AcceptanceCriteria,
		Priority:     issue.Priority,
		CreatedAt:    issue.CreatedAt,
	}
}

// showBead is slingStores.show over bd.
func showBead(townRoot, beadID string) (*beads.Issue, error) {
	return slingStores{}.show(townRoot, beadID)
}
