package daemon

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/tiersweep"
)

type tierBudgetFaultStore struct {
	tierSweepFakeBeads
	failList, failFirst bool
	attempts            []string
}

func (s *tierBudgetFaultStore) List(beads.ListOptions) ([]*beads.Issue, error) {
	if s.failList {
		return nil, errors.New("bd: list refused")
	}
	return s.open, nil
}
func (s *tierBudgetFaultStore) Create(opts beads.CreateOptions) (*beads.Issue, error) {
	s.attempts = append(s.attempts, opts.Title)
	if s.failFirst && len(s.attempts) == 1 {
		return nil, errors.New("bd: create refused")
	}
	return s.tierSweepFakeBeads.Create(opts)
}
func TestTierBudgetFiles(t *testing.T) {
	t.Parallel()
	const a, b = "tier budget: internal/a over its time budget", "tier budget: internal/b over its time budget"
	d, _, bd, logs := newTierSweepDaemon(t, time.Now(), "gastown")
	tierSweepWriteTemplate(t, d)
	bd.open = []*beads.Issue{
		{ID: "gt-old", Title: a, Status: "closed", Labels: []string{tierBudgetLabel}},
		{ID: "gt-other", Title: b, Status: "open", Labels: []string{"other"}},
	}
	d.FileTierBudgetBeads(bd, tiersweep.BudgetRecord{SHA: "abc1234", Over: []tiersweep.BudgetOver{
		{Package: "internal/a", Kind: "cpu", Seconds: 20, Confirmed: true}, {Package: "internal/a", Kind: "wall", Seconds: 40, Confirmed: true}, {Package: "internal/b", Kind: "unmeasured", Seconds: 13.9, Confirmed: true},
	}})
	if len(bd.created) != 2 || bd.created[0].Title != a || bd.created[1].Title != b {
		t.Fatalf("created = %+v, want %q then %q, one bead per package", bd.created, a, b)
	}
	for i, c := range bd.created {
		if len(c.Labels) != 2 || c.Labels[0] != tierBudgetLabel || c.Labels[1] != tierBudgetOverseerLabel || c.Priority != 2 || c.Description == "" || c.Acceptance == "" {
			t.Errorf("created[%d] labels=%q priority=%d desc=%q acc=%q, want [%s %s] priority 2 and TierBudgetBead shapes", i, c.Labels, c.Priority, c.Description, c.Acceptance, tierBudgetLabel, tierBudgetOverseerLabel)
		}
	}
	bd.created, bd.open = nil, []*beads.Issue{{ID: "gt-open", Title: b, Status: "open", Labels: []string{tierBudgetLabel}}}
	d.FileTierBudgetBeads(bd, tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{{Package: "internal/u", Kind: "wall", Seconds: 30, Confirmed: false}, {Package: "internal/b", Kind: "cpu", Seconds: 12, Confirmed: true}}})
	if len(bd.created) != 0 {
		t.Fatalf("unconfirmed and open bead created = %+v, want none", bd.created)
	}
	badList := &tierBudgetFaultStore{failList: true}
	d.FileTierBudgetBeads(badList, tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{{Package: "internal/a", Kind: "cpu", Seconds: 20, Confirmed: true}}})
	if len(badList.created) != 0 || len(badList.attempts) != 0 || !strings.Contains(logs.String(), "listing tier-budget beads: bd: list refused") {
		t.Fatalf("refused list: created=%+v attempts=%q log=%q; want no create and the cause logged", badList.created, badList.attempts, logs.String())
	}
	logs.Reset()
	badCreate := &tierBudgetFaultStore{failFirst: true}
	d.FileTierBudgetBeads(badCreate, tiersweep.BudgetRecord{Over: []tiersweep.BudgetOver{{Package: "internal/a", Kind: "cpu", Seconds: 20, Confirmed: true}, {Package: "internal/b", Kind: "unmeasured", Seconds: 13.9, Confirmed: true}}})
	if len(badCreate.attempts) != 2 || len(badCreate.created) != 1 || badCreate.created[0].Title != b || !strings.Contains(logs.String(), "create refused: bd: create refused") {
		t.Fatalf("refused create: created=%+v attempts=%q log=%q; want %q filed and the cause logged", badCreate.created, badCreate.attempts, logs.String(), b)
	}
}

func TestTierBudgetWallNoBead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	d, _, bd, _ := newTierSweepDaemon(t, now, "gastown")
	tierSweepWriteTemplate(t, d)
	d.FileTierBudgetBeads(bd, tiersweep.BudgetRecord{SHA: "abc1234", Over: []tiersweep.BudgetOver{
		{Package: "internal/w", Kind: "wall", Seconds: 44.5, Confirmed: true},
		{Package: "internal/c", Kind: "cpu", Seconds: 21, Confirmed: true},
	}})
	if len(bd.created) != 1 || bd.created[0].Title != "tier budget: internal/c over its time budget" {
		t.Fatalf("created = %+v, want one bead for internal/c only", bd.created)
	}
	bd.created = nil
	d.FileTierBudgetBeads(bd, tiersweep.BudgetRecord{SHA: "abc1234", Over: []tiersweep.BudgetOver{
		{Package: "internal/w", Kind: "wall", Seconds: 44.5, Confirmed: true},
	}})
	if len(bd.created) != 0 {
		t.Fatalf("wall-only created = %+v, want none", bd.created)
	}
}
