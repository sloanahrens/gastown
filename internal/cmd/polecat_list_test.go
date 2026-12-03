package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/polecat"
	"github.com/steveyegge/gastown/internal/rig"
)

// TestPolecatAgentMRDetails pins the text output: only what the join actually
// found is claimed, and a polecat with neither agent nor MR adds no line.
func TestPolecatAgentMRDetails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		item PolecatListItem
		want string
	}{
		{name: "neither", item: PolecatListItem{Rig: "gastown", Name: "topaz"}, want: ""},
		{name: "agent only", item: PolecatListItem{Agent: "flash"}, want: "agent=flash"},
		{name: "agent and MR", item: PolecatListItem{Agent: "flash", MRID: "gt-mr1", MRStatus: "ready"}, want: "agent=flash mr=gt-mr1 ready"},
		{name: "MR without a status", item: PolecatListItem{MRID: "gt-mr1"}, want: "mr=gt-mr1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := polecatAgentMRDetails(tt.item); got != tt.want {
				t.Fatalf("polecatAgentMRDetails() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestPolecatSpawnGraceWindowFallsBack guards that an unreadable town root uses
// the compiled-in witness default instead of switching the grace off — grace
// only delays a stalled verdict, so losing the config must not lose the grace.
func TestPolecatSpawnGraceWindowFallsBack(t *testing.T) {
	t.Parallel()
	got := polecatSpawnGraceWindow("")
	if got <= 0 {
		t.Fatalf("polecatSpawnGraceWindow(\"\") = %s, want the compiled-in default", got)
	}
	if got != config.DefaultRecoveryHeartbeatStartupGrace {
		t.Fatalf("polecatSpawnGraceWindow(\"\") = %s, want %s", got, config.DefaultRecoveryHeartbeatStartupGrace)
	}
}

// TestPolecatSpawnGraceWindowReadsTownSettings drives the configured branch.
func TestPolecatSpawnGraceWindowReadsTownSettings(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	settingsDir := filepath.Join(townRoot, "settings")
	if err := os.MkdirAll(settingsDir, 0755); err != nil {
		t.Fatalf("mkdir settings: %v", err)
	}
	settings := `{"type":"town-settings","version":1,"operational":{"witness":{"heartbeat_startup_grace":"90s"}}}`
	if err := os.WriteFile(filepath.Join(settingsDir, "config.json"), []byte(settings), 0644); err != nil {
		t.Fatalf("write town settings: %v", err)
	}

	if got := polecatSpawnGraceWindow(townRoot); got != 90*time.Second {
		t.Fatalf("polecatSpawnGraceWindow(configured) = %s, want 90s", got)
	}
}

// TestPolecatListJSONAddsAgentAndMRFields pins the additive contract for the
// dashboard consumer (gt-kqi2): the new fields are present when known and
// omitted when not, so existing JSON readers keep working.
func TestPolecatListJSONAddsAgentAndMRFields(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(PolecatListItem{
		Rig: "gastown", Name: "topaz", State: polecat.StateWorking,
		Agent: "flash", MRID: "gt-mr1", MRStatus: "ready",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"agent":"flash"`, `"mr_id":"gt-mr1"`, `"mr_status":"ready"`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("json %s missing %s", encoded, want)
		}
	}

	encoded, err = json.Marshal(PolecatListItem{Rig: "gastown", Name: "topaz", State: polecat.StateIdle})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, unwanted := range []string{"agent", "mr_id", "mr_status"} {
		if strings.Contains(string(encoded), unwanted) {
			t.Errorf("json %s should omit %s for a polecat with none", encoded, unwanted)
		}
	}
}

// TestPolecatListReportsSeatAgentFromIntentRecord is gt-kztn5c: `gt polecat
// list --json` names the agent the seat's intent record says it was slung on,
// never the live session's GT_AGENT. A sandbox seat's session environment
// cannot be read from the host (8 of 13 working seats showed no agent while
// their records named one), so the lister here answers no GT_AGENT at all and
// the record names sbx-haiku.
func TestPolecatListReportsSeatAgentFromIntentRecord(t *testing.T) {
	t.Parallel()
	rigPath := routeRigTown(t, beads.BackendTracker)
	if err := os.MkdirAll(filepath.Join(rigPath, "polecats", "ember"), 0o755); err != nil {
		t.Fatalf("lay out the polecat: %v", err)
	}
	townRoot := filepath.Dir(rigPath)
	// The record goes where the seat's own path helper puts it, so the test
	// lays it out the way the sling's writer does rather than by a filename
	// the convention could change under (gt-5pl4gi, finding 559d5869a526).
	recordPath := polecatIntentSeat("gastown", "ember").Path(townRoot)
	if err := os.MkdirAll(filepath.Dir(recordPath), 0o755); err != nil {
		t.Fatalf("lay out the intent record directory: %v", err)
	}
	if err := os.WriteFile(recordPath, []byte(`{"agent":"sbx-haiku"}`), 0o644); err != nil {
		t.Fatalf("write the intent record: %v", err)
	}

	bd := beads.New(rigPath, beads.WithDirRunner((&seatCallLog{}).run))
	lister := &recordingSessionLister{fakeSessionLister: fakeSessionLister{sessions: []string{"gt-ember"}}}
	sessions := newPolecatSessionSetFromNames(polecatTestRegistry(), lister, []string{"gt-ember"})
	seats := buildRigSeatsOn(&bytes.Buffer{}, bd, &rig.Rig{Name: "gastown", Path: rigPath}, sessions, time.Minute, time.Now(), "")

	payload, err := json.Marshal(resolvePolecatSeats(seats))
	if err != nil {
		t.Fatalf("marshal the list: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(payload, &rows); err != nil {
		t.Fatalf("unmarshal the list: %v", err)
	}
	for _, row := range rows {
		if row["name"] != "ember" {
			continue
		}
		if got := row["agent"]; got != "sbx-haiku" {
			t.Fatalf("gt polecat list --json reports agent %v for ember, want sbx-haiku from its intent record: %s", got, payload)
		}
		return
	}
	t.Fatalf("gt polecat list --json reported no ember row: %s", payload)
}

// TestPolecatStatusAgreesWithListOnStaleAgentState pins gt-aj7: an agent bead
// still saying agent_state=working, with no assigned issue and no live session,
// is a stall to `gt polecat list`. Manager.Get sees no issue and reports idle,
// so `gt polecat status` used to print the opposite verdict for the same
// polecat. Status now takes the list row's state and issue.
func TestPolecatStatusAgreesWithListOnStaleAgentState(t *testing.T) {
	t.Parallel()

	row := buildPolecatSeatItem("gastown", "jade",
		&beads.AgentFields{AgentState: string(beads.AgentStateWorking), CleanupStatus: string(polecat.CleanupClean)},
		nil, nil, polecatSessionSet{}, polecatInventoryEnv{})
	if row.State != polecat.StateStalled {
		t.Fatalf("list row state = %q, want %q", row.State, polecat.StateStalled)
	}

	// What Manager.Get returns for the same polecat: no issue, so idle.
	p := &polecat.Polecat{Name: "jade", Rig: "gastown", State: polecat.StateIdle}
	reconcilePolecatWithListRow(p, row)
	if p.State != row.State || p.Issue != row.Issue {
		t.Errorf("status reads state=%q issue=%q, list row reads state=%q issue=%q", p.State, p.Issue, row.State, row.Issue)
	}
}

func TestFilterPolecatNames(t *testing.T) {
	t.Parallel()
	names := []string{"jade", "pearl", "quartz"}
	if got := filterPolecatNames(names, "pearl"); len(got) != 1 || got[0] != "pearl" {
		t.Errorf("filterPolecatNames(pearl) = %v, want [pearl]", got)
	}
	if got := filterPolecatNames(names, "nope"); len(got) != 0 {
		t.Errorf("filterPolecatNames(nope) = %v, want none", got)
	}
}

// TestPolecatListRigArgNote covers the note runPolecatList writes to stderr
// when --all discards a rig argument, and its absence whenever none is
// discarded: a bare --all and a bare rig both list what they say.
func TestPolecatListRigArgNote(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		all  bool
		args []string
		want string
	}{
		{"all with a rig", true, []string{"gastown"}, "--all lists every rig; the rig argument gastown is ignored"},
		{"all alone", true, nil, ""},
		{"rig alone", false, []string{"gastown"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := polecatListRigArgNote(tc.all, tc.args); got != tc.want {
				t.Errorf("polecatListRigArgNote(%v, %v) = %q, want %q", tc.all, tc.args, got, tc.want)
			}
		})
	}
}
