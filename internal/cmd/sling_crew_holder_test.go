package cmd

import "testing"

// TestSlingCrewHolder: a crew holder is refused without --force in any status,
// even when agentDead answers true; --force, a self sling and a dead polecat keep theirs.
func TestSlingCrewHolder(t *testing.T) {
	t.Parallel()
	const (
		crewHolder = "town/crew/overseer"
		crewTarget = "gastown/crew/operator"
		polecat    = "gastown/polecats/Nux"
	)
	cases := []struct {
		name, status, assignee, self string
		args                         []string
		force, dead                  bool
		wantErr, wantHook            string
	}{
		{name: "open crew holder", args: []string{slingBead, crewTarget}, status: "open", assignee: crewHolder, wantErr: crewHolder},
		{name: "in_progress crew holder", args: []string{slingBead, crewTarget}, status: "in_progress", assignee: crewHolder, dead: true, wantErr: crewHolder},
		{name: "hooked crew holder", args: []string{slingBead, crewTarget}, status: "hooked", assignee: crewHolder, dead: true, wantErr: crewHolder},
		{name: "force takes crew-held bead", args: []string{slingBead, crewTarget}, status: "hooked", assignee: crewHolder, force: true, wantHook: crewTarget},
		{name: "sling to the holder itself", args: []string{slingBead, crewHolder}, status: "open", assignee: crewHolder, wantHook: crewHolder},
		{name: "self sling with dot target", args: []string{slingBead, "."}, status: "open", assignee: crewHolder, self: crewHolder, wantHook: crewHolder},
		{name: "three args last non-rig differs", args: []string{slingBead, crewHolder, crewTarget}, status: "open", assignee: crewHolder, wantErr: crewHolder},
		{name: "dead polecat hooked bead auto-forces", args: []string{slingBead, crewTarget}, status: "hooked", assignee: polecat, dead: true, wantHook: crewTarget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newSlingHarness(t)
			h.addBead(slingBead, beadInfo{Status: tc.status, Assignee: tc.assignee})
			h.run.opts.force = tc.force
			h.dead[tc.assignee] = tc.dead
			if tc.self != "" {
				h.run.resolveSelf = func() (string, string, string, error) { return tc.self, "", "", nil }
			}
			err := h.sling(tc.args...)
			if tc.wantErr != "" {
				wantSlingErr(t, err, tc.wantErr)
				wantSlingErr(t, err, "--force")
				h.wantNo("hook")
				h.wantNo("spawn")
				return
			}
			if err != nil {
				t.Fatalf("sling: %v", err)
			}
			h.wantCalls("hook", "hook "+slingBead+" "+tc.wantHook)
		})
	}
}
