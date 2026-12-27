package cmd

import (
	"strings"
	"testing"
)

// TestSlingCrewHolder: a crew holder is refused without --force in any status,
// even when agentDead answers true; --force and a dead polecat keep their paths.
func TestSlingCrewHolder(t *testing.T) {
	t.Parallel()
	const (
		crewHolder = "town/crew/overseer"
		crewTarget = "gastown/crew/operator"
		polecat    = "gastown/polecats/Nux"
	)
	cases := []struct {
		name, status, assignee, target string
		force, dead                    bool
		wantErr, wantHook, wantOut     string
	}{
		{name: "open crew holder", status: "open", assignee: crewHolder, target: crewTarget, wantErr: crewHolder},
		{name: "in_progress crew holder", status: "in_progress", assignee: crewHolder, target: crewTarget, dead: true, wantErr: crewHolder},
		{name: "hooked crew holder", status: "hooked", assignee: crewHolder, target: crewTarget, dead: true, wantErr: crewHolder},
		{name: "force takes crew-held bead", status: "hooked", assignee: crewHolder, target: crewTarget, force: true, wantHook: crewTarget},
		{name: "sling to the holder itself", status: "open", assignee: crewHolder, target: crewHolder, wantHook: crewHolder},
		{name: "dead polecat hooked bead auto-forces", status: "hooked", assignee: polecat, target: crewTarget, dead: true, wantHook: crewTarget, wantOut: "auto-forcing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(slingBead, beadInfo{Status: tc.status, Assignee: tc.assignee})
			h.run.opts.force = tc.force
			h.dead[tc.assignee] = tc.dead
			err := h.sling(slingBead, tc.target)
			if tc.wantErr != "" {
				wantSlingErr(t, err, tc.wantErr)
				wantSlingErr(t, err, "--force")
				h.wantNo("hook")
				h.wantNo("spawn")
				if strings.Contains(h.out.String(), "auto-forcing") {
					t.Errorf("output %q reports an auto-force", h.out.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("sling: %v", err)
			}
			h.wantCalls("hook", "hook "+slingBead+" "+tc.wantHook)
			if tc.wantOut != "" && !strings.Contains(h.out.String(), tc.wantOut) {
				t.Errorf("output %q does not contain %q", h.out.String(), tc.wantOut)
			}
		})
	}
}
