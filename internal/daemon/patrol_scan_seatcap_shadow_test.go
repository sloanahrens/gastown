package daemon

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/patrolscan"
)

// gt-3dhwde: the seat cap census no longer shadows the intent record's work
// bead against the agent bead's hook. The census never decided on either
// field, so the comparison measured a fact it does not use.

const seatShadowSettings = `{"type":"town-settings","version":1,"polecat_pool":{"seats":{"deepseek-flash":{"cap":1}}}}`

// seatShadowTown is one town these tests read: a seat map, a fake store of
// agent beads, and the log the daemon writes to.
type seatShadowTown struct {
	t    *testing.T
	town string
	db   *beadsfake.Fake
	logs *bytes.Buffer
	host *patrolScanHost
}

func newSeatShadowTown(t *testing.T, settings string, sessions []sessionEnv) *seatShadowTown {
	t.Helper()
	town := t.TempDir()
	writeTownFile(t, town, "settings/config.json", settings)
	clk := newFixedClock()
	tm := newFakeTmux(clk)
	for _, s := range sessions {
		seatEnv(t, tm, s)
	}
	logs := &bytes.Buffer{}
	db := beadsfake.New()
	return &seatShadowTown{
		t:    t,
		town: town,
		db:   db,
		logs: logs,
		host: &patrolScanHost{
			d:                 &Daemon{config: &Config{TownRoot: town}, tmux: tm, clock: clk, logger: log.New(logs, "", 0)},
			openRecoveryBeads: func([]string) beads.Client { return db },
		},
	}
}

// agentBead creates the agent bead of rig/name, recording agent and hook. Production
// still reads this bead, so the bead that deletes that read deletes this seed.
func (s *seatShadowTown) agentBead(rig, name, agent, hook string) {
	s.t.Helper()
	id := beads.AgentBeadIDFor(constants.RolePolecat, rig, name, s.town)
	if id == "" {
		s.t.Fatalf("the town gives %s/%s no agent bead id", rig, name)
	}
	if _, err := s.db.Create(beads.CreateOptions{
		ID: id, Title: id, Labels: []string{"gt:agent"}, Priority: -1,
		Description: beads.FormatAgentDescription(id, &beads.AgentFields{
			RoleType: "polecat", Rig: rig, AgentState: "working", HookBead: hook, Agent: agent,
		}),
	}); err != nil {
		s.t.Fatal(err)
	}
}

// slung records the seat's intent record holding workBead, the bead a sling
// handed it.
func (s *seatShadowTown) slung(rig, name, workBead string) {
	s.t.Helper()
	seat := intent.Seat{Rig: rig, Role: constants.RolePolecat, Name: name}
	if err := intent.MarkSubmitted(s.town, seat, workBead, "test", testEpoch); err != nil {
		s.t.Fatal(err)
	}
}

func (s *seatShadowTown) seatCap(rig, name string) patrolscan.SeatCap {
	s.t.Helper()
	got, err := s.host.seatCap(rig, name)
	if err != nil {
		s.t.Fatalf("seatCap(%s, %s): %v", rig, name, err)
	}
	return got
}

// The seat cap census answers for a seat without reading its intent record
// against its agent bead's hook. A record and a bead that disagree leave the
// cap unchanged and write no agentbead_shadow line: the census decides on the
// recorded agent and the live count alone.
func TestAgentBeadRetireSeatCapWritesNoShadow(t *testing.T) {
	t.Parallel()
	s := newSeatShadowTown(t, seatShadowSettings,
		[]sessionEnv{{rig: "gastown", name: "pearl", agent: "deepseek-flash"}})
	s.agentBead("gastown", "pearl", "deepseek-flash", "")
	s.agentBead("gastown", "ruby", "deepseek-flash", "gt-bead")
	s.slung("gastown", "ruby", "gt-intent")

	want := patrolscan.SeatCap{Live: 1, Limit: 1, Key: "polecat_pool.seats.deepseek-flash.cap"}
	if got := s.seatCap("gastown", "ruby"); got != want {
		t.Fatalf("seatCap = %+v, want %+v: the disagreeing record must not move the cap", got, want)
	}
	if got := s.logs.String(); strings.Contains(got, "agentbead_shadow") {
		t.Fatalf("the cap read logged a shadow line it no longer measures:\n%s", got)
	}
}
