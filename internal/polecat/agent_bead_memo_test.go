package polecat

import (
	"errors"
	"sync"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
)

// showCounter counts the Show calls each agent bead receives. failOnce names
// the beads whose next Show fails, as a dropped bd call does.
type showCounter struct {
	*polecatDB

	mu       sync.Mutex
	shows    map[string]int
	failOnce map[string]bool
}

func newShowCounter(db *polecatDB) *showCounter {
	return &showCounter{polecatDB: db, shows: map[string]int{}, failOnce: map[string]bool{}}
}

func (c *showCounter) Show(id string) (*beads.Issue, error) {
	c.mu.Lock()
	c.shows[id]++
	fail := c.failOnce[id]
	delete(c.failOnce, id)
	c.mu.Unlock()
	if fail {
		return nil, errors.New("bd show: connection reset")
	}
	return c.polecatDB.Show(id)
}

func (c *showCounter) count(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shows[id]
}

// installShowCounter makes mgr read its beads through a counter over the same
// fake database canonicalWithPolecats built.
func installShowCounter(mgr *Manager, db *polecatDB) *showCounter {
	c := newShowCounter(db)
	mgr.beads = c
	mgr.agentBD = c
	return c
}

// idleSeatNames is the name of every seat IdlePolecats yields, in order.
func idleSeatNames(t *testing.T, mgr *Manager) []string {
	t.Helper()
	seats, err := mgr.IdlePolecats()
	if err != nil {
		t.Fatalf("IdlePolecats: %v", err)
	}
	var names []string
	for p := range seats {
		names = append(names, p.Name)
	}
	return names
}

// TestAgentBeadMemoEndDropsReads: once the end func runs, the Manager reads bd
// again, so a memo never outlives the sling that opened it.
func TestAgentBeadMemoEndDropsReads(t *testing.T) {
	t.Parallel()
	mgr, _, db, _, _ := canonicalWithPolecats(t, true, "p1")
	counter := installShowCounter(mgr, db)
	id := mgr.agentBeadID("p1")

	end := mgr.ShareAgentBeadReads()
	if _, _, err := mgr.readAgentBead(id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.readAgentBead(id); err != nil {
		t.Fatal(err)
	}
	if got := counter.count(id); got != 1 {
		t.Fatalf("two reads under the memo reached bd %d times, want 1", got)
	}
	end()
	if _, _, err := mgr.readAgentBead(id); err != nil {
		t.Fatal(err)
	}
	if got := counter.count(id); got != 2 {
		t.Errorf("a read after end reached bd %d times in total, want 2", got)
	}
}
