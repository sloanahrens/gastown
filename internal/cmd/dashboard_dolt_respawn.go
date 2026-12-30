package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/polecat"
)

// The respawn section of the Dolt panel: the beads whose respawn counts have
// reached the limit the sling blocks on, then the beads one count under it, so
// the operator sees what the breaker is about to stop before it stops it. It
// lists polecat.RespawnCounts and resets nothing.

const (
	// doltRespawnTitle is the section's heading.
	doltRespawnTitle = "Beads at the respawn limit"
	// doltRespawnShown caps each group: the first at-limit beads, and the newest
	// one-under beads, before counting the rest as "+N more": enough to name
	// the storm without pushing the one-under group off the panel.
	doltRespawnShown = 10

	doltRespawnAtLimit  = "at limit"
	doltRespawnOneUnder = "one under"
)

func init() {
	registerDoltSection("respawn", newDoltRespawnSection(polecat.RespawnCounts, doltRespawnClosedBeads, time.Now))
}

// doltRespawnClosedTTL is how long one store's closed-bead answer is kept.
const doltRespawnClosedTTL = 5 * time.Minute

// newDoltRespawnSection returns the respawn section's read, keeping each store's
// closed-bead answer for doltRespawnClosedTTL. A failed store read is not kept, so
// the next read asks that store again; a bead counted after the last store read
// stays shown until that store is read again. Reads may come from several
// goroutines; mu guards cache.
func newDoltRespawnSection(counts func(townRoot string) ([]polecat.RespawnCount, error), closed func(townRoot, store string, ids []string) ([]*beads.Issue, error), now func() time.Time) doltSectionRead {
	var mu sync.Mutex
	type storeKey struct{ townRoot, store string }
	type answer struct {
		at     time.Time
		issues []*beads.Issue
	}
	cache := map[storeKey]answer{}
	read := func(townRoot, store string, ids []string) ([]*beads.Issue, error) {
		k := storeKey{townRoot: townRoot, store: store}
		at := now()
		mu.Lock()
		if kept, ok := cache[k]; ok && at.Sub(kept.at) < doltRespawnClosedTTL {
			mu.Unlock()
			return kept.issues, nil
		}
		mu.Unlock()
		issues, err := closed(townRoot, store, ids)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		cache[k] = answer{at: at, issues: issues}
		mu.Unlock()
		return issues, nil
	}
	return func(ctx context.Context, _ time.Time) (dashboard.DoltSection, error) {
		return readDoltRespawnSection(ctx, counts, read)
	}
}

// readDoltRespawnSection is the section's registered read. The count reader and
// the per-store closed-bead reader are injected so the rows are testable. A bead
// "hq" or a rig store reports closed is dropped. A store whose read fails drops
// nothing and adds an "unreadable" row naming it; the other stores still filter,
// while a failed route or registry read fails the section. A store is asked only
// its routed ids; an unrouted or unlisted-store id stays shown in one "unreadable" row.
func readDoltRespawnSection(ctx context.Context, counts func(townRoot string) ([]polecat.RespawnCount, error), closed func(townRoot, store string, ids []string) ([]*beads.Issue, error)) (dashboard.DoltSection, error) {
	townRoot, ok := doltTownRoot(ctx)
	if !ok {
		return dashboard.DoltSection{}, errors.New("the respawn section got no town root")
	}
	got, err := counts(townRoot)
	if err != nil {
		return dashboard.DoltSection{}, fmt.Errorf("reading the respawn counts: %w", err)
	}
	var ids []string
	for _, c := range got {
		if c.AtLimit || (c.Limit > 0 && c.Count == c.Limit-1) {
			ids = append(ids, c.Bead)
		}
	}
	var unreadable [][]string
	if len(ids) > 0 {
		sort.Strings(ids)
		routes, err := beads.LoadRoutes(filepath.Join(townRoot, ".beads"))
		if err != nil {
			return dashboard.DoltSection{}, fmt.Errorf("reading the routes: %w", err)
		}
		stores, err := dashFollowupStores(townRoot)
		if err != nil {
			return dashboard.DoltSection{}, fmt.Errorf("reading the closed beads: %w", err)
		}
		routeStore := map[string]string{}
		for _, r := range routes {
			routeStore[r.Prefix] = strings.Split(r.Path, "/")[0]
			if r.Path == "." {
				routeStore[r.Prefix] = "hq"
			}
		}
		byStore := map[string][]string{}
		var prefixes []string
		for _, id := range ids {
			prefix := beads.ExtractPrefix(id)
			if store := routeStore[prefix]; slices.Contains(stores, store) {
				byStore[store] = append(byStore[store], id)
				continue
			}
			if !slices.Contains(prefixes, prefix) {
				prefixes = append(prefixes, prefix)
			}
		}
		if len(prefixes) > 0 {
			sort.Strings(prefixes)
			unreadable = append(unreadable, []string{"unreadable", "no store in the routes for: " + strings.Join(prefixes, ", "), "", ""})
		}
		var issues []*beads.Issue
		for _, store := range stores {
			if len(byStore[store]) == 0 {
				continue
			}
			found, err := closed(townRoot, store, byStore[store])
			if err != nil {
				unreadable = append(unreadable, []string{"unreadable", store + ": " + dashWhy(err), "", ""})
				continue
			}
			issues = append(issues, found...)
		}
		closedIDs := make(map[string]bool, len(issues))
		for _, issue := range issues {
			closedIDs[issue.ID] = true
		}
		kept := make([]polecat.RespawnCount, 0, len(got))
		for _, c := range got {
			if !closedIDs[c.Bead] {
				kept = append(kept, c)
			}
		}
		got = kept
	}
	section := doltRespawnSection(got)
	section.Rows = append(section.Rows, unreadable...)
	if len(unreadable) > 0 {
		section.Note += "; closed beads are dropped in the stores that could be read, and an unreadable store is named below"
	} else {
		section.Note += "; closed beads are dropped in every store"
	}
	return section, nil
}

// doltRespawnClosedBeads reports which of the ids are closed in one store,
// opened the way doltDispatchRigIssues opens a rig. The caller walks the town's
// store ("hq") and every rig store; one store's answer is not another's.
func doltRespawnClosedBeads(townRoot, store string, ids []string) ([]*beads.Issue, error) {
	return beads.NewWithBeadsDir(townRoot, doltserver.FindRigBeadsDir(townRoot, store)).
		List(beads.ListOptions{Status: string(beads.StatusClosed), IDs: ids})
}

// doltRespawnSection draws the counts as two groups: the beads at the limit,
// the first doltRespawnShown with a "+N more" row when there are more, then the
// newest doltRespawnShown beads one count under it by LastRespawn, ties by bead
// id, with the same summary row. A bead over the limit counts as at the limit,
// because AtLimit is what the sling blocks on, not the ordering of the counts.
func doltRespawnSection(counts []polecat.RespawnCount) dashboard.DoltSection {
	section := dashboard.DoltSection{
		Title: doltRespawnTitle,
		Note:  "respawn counts from the town's state, and the limit the sling blocks on",
		Head:  []string{"group", "bead", "count", "limit"},
	}
	var atLimit, oneUnder []polecat.RespawnCount
	for _, c := range counts {
		switch {
		case c.AtLimit:
			atLimit = append(atLimit, c)
		case c.Limit > 0 && c.Count == c.Limit-1:
			oneUnder = append(oneUnder, c)
		}
	}
	shown := atLimit
	if len(shown) > doltRespawnShown {
		shown = shown[:doltRespawnShown]
	}
	for _, c := range shown {
		section.Rows = append(section.Rows, doltRespawnRow(doltRespawnAtLimit, c))
	}
	if more := len(atLimit) - len(shown); more > 0 {
		section.Rows = append(section.Rows, []string{doltRespawnAtLimit, fmt.Sprintf("+%d more", more), "", ""})
	}
	sort.Slice(oneUnder, func(i, j int) bool {
		if !oneUnder[i].LastRespawn.Equal(oneUnder[j].LastRespawn) {
			return oneUnder[i].LastRespawn.After(oneUnder[j].LastRespawn)
		}
		return oneUnder[i].Bead < oneUnder[j].Bead
	})
	shownUnder := oneUnder
	if len(shownUnder) > doltRespawnShown {
		shownUnder = shownUnder[:doltRespawnShown]
	}
	for _, c := range shownUnder {
		section.Rows = append(section.Rows, doltRespawnRow(doltRespawnOneUnder, c))
	}
	if more := len(oneUnder) - len(shownUnder); more > 0 {
		section.Rows = append(section.Rows, []string{doltRespawnOneUnder, fmt.Sprintf("+%d more", more), "", ""})
	}
	return section
}

// doltRespawnRow is one bead's row: its group, bead, count and limit.
func doltRespawnRow(group string, c polecat.RespawnCount) []string {
	return []string{group, c.Bead, strconv.Itoa(c.Count), strconv.Itoa(c.Limit)}
}
