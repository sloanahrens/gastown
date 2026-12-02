package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/agentpause"
	"github.com/steveyegge/gastown/internal/session"
	"github.com/steveyegge/gastown/internal/townstatus"
)

// TestCheckPauseGatedOnlyAllowsPolecat pins the whitelist (gt-ahik, om
// kgx0): gt agent pause must refuse a target no scanner honors instead of
// silently writing a marker nothing reads. Only the polecat zombie/stall
// paths and the stuck-agent dog's polecat loop consult the marker.
func TestCheckPauseGatedOnlyAllowsPolecat(t *testing.T) {
	t.Parallel()
	if err := checkPauseGated(session.RolePolecat); err != nil {
		t.Errorf("checkPauseGated(polecat) = %v, want nil", err)
	}

	for _, role := range []session.Role{
		session.RoleCrew,
	} {
		t.Run(string(role), func(t *testing.T) {
			err := checkPauseGated(role)
			if err == nil {
				t.Fatalf("checkPauseGated(%s) = nil, want a refusal (no scanner honors this role's marker)", role)
			}
			if !strings.Contains(err.Error(), string(role)) {
				t.Errorf("error %q does not name the refused role %q", err, role)
			}
		})
	}
}

// agentPauseAddresses are the forms an operator can hand to `gt agent
// pause`/`resume`: polecat as either the two-segment shorthand or the
// mail-style form, retired rig role names (now polecat names), and crew.
var agentPauseAddresses = []string{
	"gastown/flint",
	"gastown/polecats/flint",
	"gastown/witness",
	"gastown/refinery",
	"gastown/crew/opal",
}

// TestPauseTargetCoordinatesMatchStatus pins the two address parsers together:
// the marker `gt agent pause <address>` writes must be the marker `gt status`
// reads to show that agent's pause. They parse independently, so a divergence
// means the operator freezes an agent and the status line never says so.
func TestPauseTargetCoordinatesMatchStatus(t *testing.T) {
	t.Parallel()
	for _, address := range agentPauseAddresses {
		t.Run(address, func(t *testing.T) {
			target, err := parseAgentAddr(cmdTestRegistry(), address)
			if err != nil {
				t.Fatalf("parseAgentAddr(%q): %v", address, err)
			}
			role, name := target.roleAndName()

			statusRig, statusRole, statusName, ok := townstatus.MarkerTriple(address)
			if !ok {
				t.Fatalf("gt status does not recognize %q as a marker-backed agent", address)
			}
			if statusRig != target.Rig || statusRole != role || statusName != name {
				t.Errorf("pause target (%q, %q, %q) != status marker (%q, %q, %q) for %q",
					target.Rig, role, name, statusRig, statusRole, statusName, address)
			}
		})
	}
}

// TestPauseDisplayAddressIsCanonical pins the addressing fix from the om
// review on gt-wisp-6ajo: pause/resume output must name an agent the way the
// gt status banner does (one name per agent), and the name it prints must
// still parse back to the same agent so the "resume with" line is
// copy-pasteable.
func TestPauseDisplayAddressIsCanonical(t *testing.T) {
	t.Parallel()
	const townRoot = "/town"
	for _, address := range agentPauseAddresses {
		t.Run(address, func(t *testing.T) {
			target, err := parseAgentAddr(cmdTestRegistry(), address)
			if err != nil {
				t.Fatalf("parseAgentAddr(%q): %v", address, err)
			}
			role, name := target.roleAndName()
			display := target.displayAddress(role, name)

			// Same string the status banner derives from the marker path.
			markerPath := agentpause.FilePath(townRoot, target.Rig, role, name)
			if want := agentpause.AddressFromMarkerPath(markerPath); display != want {
				t.Errorf("display address = %q, but the status banner would say %q", display, want)
			}

			// Copy-pasteable: the printed address resolves back to the same
			// agent and the same marker coordinates.
			back, err := session.ParseAddressWithRegistry(display, cmdTestRegistry())
			if err != nil {
				t.Fatalf("printed address %q does not parse: %v", display, err)
			}
			if back.Rig != target.Rig || back.Name != name {
				t.Errorf("re-parsed %q = (%q, %q), want (%q, %q)", display, back.Rig, back.Name, target.Rig, name)
			}
			if addr := agentpause.AddressFor(back.Rig, string(back.Role), back.Name); addr != display {
				t.Errorf("re-parsed %q resolves to %q, want %q", display, addr, display)
			}
		})
	}
}

// TestAgentBeadRetirePauseNoBead: pausing writes the marker with no prior
// agent state and returns no error. The marker is the only source of truth,
// so pause neither reads nor writes the agent bead (gt-jetgoh); the
// compile-time absence of any bead client in agent_pause.go is the guard.
func TestAgentBeadRetirePauseNoBead(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	target, err := parseAgentAddr(cmdTestRegistry(), "gastown/flint")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := pauseAgent(&out, town, target, "hold"); err != nil {
		t.Fatalf("pauseAgent: %v", err)
	}
	role, name := target.roleAndName()
	paused, st, err := agentpause.IsPaused(town, target.Rig, role, name)
	if err != nil || !paused || st == nil {
		t.Fatalf("pauseAgent wrote no readable marker: paused=%v err=%v", paused, err)
	}
	if st.PriorAgentState != "" {
		t.Errorf("marker prior agent state = %q, want empty: pause no longer reads the agent bead", st.PriorAgentState)
	}
}

// TestAgentBeadRetirePauseRefusesUnwritableMarker: when the marker cannot be
// written, pause reports the error instead of claiming the seat is parked.
func TestAgentBeadRetirePauseRefusesUnwritableMarker(t *testing.T) {
	t.Parallel()
	town := t.TempDir()
	target, err := parseAgentAddr(cmdTestRegistry(), "gastown/flint")
	if err != nil {
		t.Fatal(err)
	}
	role, name := target.roleAndName()
	// A file where the marker's own directory belongs: the marker cannot be
	// created, so the write fails. Derive the directory from the marker path
	// rather than from the record's lock layout.
	markerDir := filepath.Dir(agentpause.FilePath(town, target.Rig, role, name))
	if err := os.MkdirAll(filepath.Dir(markerDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err = pauseAgent(&out, town, target, "hold")
	if err == nil || !strings.Contains(err.Error(), "writing pause marker") {
		t.Fatalf("pauseAgent with an unwritable marker = %v, want a writing pause marker error", err)
	}
}
