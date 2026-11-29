package cmd

import "testing"

// TestDoneAgentFromTheCommonWorkPath pins how gt done resolves a sandbox
// seat's agent: the worktree path alone names the polecat, the shared link
// /sandbox/gt/work a seat may be standing in names no rig of its own, so an
// incomplete GT_ROLE leaves the rig empty rather than filling it with "work"
// (gt-fc82u2), and the seat's complete environment names the same agent from
// either directory (gt-u12jff, gt-f80lq2). The directory and the environment
// are arguments, so the test reads no town tree and no host environment.
func TestDoneAgentFromTheCommonWorkPath(t *testing.T) {
	t.Parallel()

	const (
		townRoot = "/sandbox/gt"
		worktree = "/sandbox/gt/gastown/polecats/slit/gastown"
		common   = "/sandbox/gt/work"
		actor    = "gastown/polecats/slit"
	)
	noEnv := envMap(nil)
	seatEnv := envMap(map[string]string{
		"GT_ROLE":    actor,
		"GT_RIG":     "gastown",
		"GT_POLECAT": "slit",
	})

	t.Run("the worktree path alone names the polecat", func(t *testing.T) {
		t.Parallel()

		agent, gotActor, ok := detectDoneAgent(worktree, townRoot, noEnv)
		if !ok {
			t.Fatalf("detection from %s failed; want the path to name the polecat", worktree)
		}
		if agent.Role != RolePolecat || agent.Rig != "gastown" || agent.Polecat != "slit" {
			t.Fatalf("agent from %s = %+v; want the role, rig and polecat the path names", worktree, agent)
		}
		if gotActor != actor {
			t.Fatalf("actor from %s = %q; want %q", worktree, gotActor, actor)
		}
	})

	t.Run("the common work link names no role", func(t *testing.T) {
		t.Parallel()

		agent, gotActor, ok := detectDoneAgent(common, townRoot, noEnv)
		if ok || agent.Role != RoleUnknown || gotActor != "" {
			t.Fatalf("agent from %s = %+v, actor %q, ok = %v; want no role from the link alone", common, agent, gotActor, ok)
		}
		if agent.Rig != "" {
			t.Fatalf("rig from %s = %q; want empty, not the link's directory name", common, agent.Rig)
		}
	})

	t.Run("an incomplete environment keeps the rig empty at the link", func(t *testing.T) {
		t.Parallel()

		agent, _, ok := detectDoneAgent(common, townRoot, envMap(map[string]string{"GT_ROLE": "polecat"}))
		if !ok || agent.Role != RolePolecat {
			t.Fatalf("agent from %s = %+v, ok = %v; want the polecat the environment names", common, agent, ok)
		}
		if agent.Rig != "" {
			t.Fatalf("rig from %s = %q; want empty, not \"work\" read from the link", common, agent.Rig)
		}
	})

	t.Run("the seat environment names the same agent from either directory", func(t *testing.T) {
		t.Parallel()

		real, realActor, realOK := detectDoneAgent(worktree, townRoot, seatEnv)
		linked, linkedActor, linkedOK := detectDoneAgent(common, townRoot, seatEnv)

		if !realOK || !linkedOK {
			t.Fatalf("detection ok = %v from %s, %v from %s; want true from both", realOK, worktree, linkedOK, common)
		}
		if real.WorkDir != worktree || linked.WorkDir != common {
			t.Fatalf("work dirs = %q, %q; want the directories each call was given", real.WorkDir, linked.WorkDir)
		}
		if real.Role != linked.Role || real.Rig != linked.Rig || real.Polecat != linked.Polecat || real.TownRoot != linked.TownRoot {
			t.Fatalf("agent from %s = %+v, from %s = %+v; want the same identity", worktree, real, common, linked)
		}
		if realActor != linkedActor || realActor != actor {
			t.Fatalf("actors = %q from %s, %q from %s; want %s from both", realActor, worktree, linkedActor, common, actor)
		}
	})
}
