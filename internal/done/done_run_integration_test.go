//go:build integration

package done

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/role"
)

// TestIntegrationRunAmbiguityErrorWritesCleanupStatus: gt done stops when the hook holds
// two beads and no --issue says which, and the stop still records the
// worktree's cleanup_status in the seat's intent record, not on the agent
// bead. The slot's reclaim reads that status and cannot repair a missing one
// (hq-vx224).
//
// Run needs real git (the unit tier runs none) and a bd on PATH; the stub
// logs every call and answers the three reads Run makes before it stops.
func TestIntegrationRunAmbiguityErrorWritesCleanupStatus(t *testing.T) {
	townRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(townRoot, "mayor", "town.json"), "{}\n")

	workDir := filepath.Join(townRoot, "gastown", "polecats", "refuge", "gastown")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, "", "init", "-b", "main", workDir)
	gitOut(t, workDir, "config", "user.email", "polecat@example.com")
	gitOut(t, workDir, "config", "user.name", "Polecat")
	commitFile(t, workDir, "README.md", "base")
	// A branch that names no issue, so only the hook can supply one.
	gitOut(t, workDir, "switch", "-c", "fix/add-retry")

	binDir := t.TempDir()
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "bd.log")
	// bodyPath collects the descriptions bd update reads from stdin.
	bodyPath := filepath.Join(logDir, "update-bodies")
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "--allow-stale" ]; then shift; fi
if [ "$1" = "version" ]; then echo "bd stub"; exit 0; fi
printf '%%s\n' "$*" >> %q
case "$1" in
show)
  echo '[{"id":"'"$2"'","title":"Polecat refuge","status":"open","issue_type":"agent","labels":["gt:agent"]}]'
  ;;
list)
  echo '[{"id":"gt-one","title":"one","status":"hooked","assignee":"gastown/polecats/refuge"},{"id":"gt-two","title":"two","status":"hooked","assignee":"gastown/polecats/refuge"}]'
  ;;
update)
  cat >> %q
  ;;
*)
  echo '[]'
  ;;
esac
`, logPath, bodyPath)
	if err := os.WriteFile(filepath.Join(binDir, "bd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	env := map[string]string{
		"GT_TOWN_ROOT": townRoot,
		"GT_ROLE":      "gastown/polecats/refuge",
		"GT_RIG":       "gastown",
		"GT_POLECAT":   "refuge",
		"BD_ACTOR":     "gastown/polecats/refuge",
	}
	err = Run(Options{
		Status: ExitCompleted,
		Env:    func(k string) string { return env[k] },
		Getwd:  func() (string, error) { return workDir, nil },
	})
	if err == nil || !strings.Contains(err.Error(), "multiple active assignments") {
		t.Fatalf("Run = %v, want the ambiguity error", err)
	}

	log, _ := os.ReadFile(logPath)
	bodies, _ := os.ReadFile(bodyPath)
	if strings.Contains(string(bodies), "cleanup_status") {
		t.Errorf("the ambiguity stop wrote cleanup_status to the agent bead; bd calls:\n%s\nupdate bodies:\n%s", log, bodies)
	}
	seat := intent.Seat{Rig: "gastown", Role: string(role.Polecat), Name: "refuge"}
	rec, err := intent.Read(townRoot, seat)
	if err != nil {
		t.Fatalf("read the intent record: %v", err)
	}
	if rec.CleanupStatus == "" {
		t.Errorf("the ambiguity stop recorded no cleanup_status in the seat's intent record; bd calls:\n%s", log)
	}
}

// A stand-in bd: TestMain runs this process as bd when fakeBDDirEnv is set, so
// a test links this binary into PATH as "bd" with no shell script. show answers
// the agent bead from the scenario file ("closed" or absent); create fails on a
// duplicate id, so a closed bead falls through to reopen. Each call is logged.
const (
	fakeBDDirEnv   = "DONE_TEST_FAKE_BD_DIR"
	fakeBDAgentEnv = "DONE_TEST_FAKE_BD_AGENT"
)

func serveFakeBD(dir string, args []string) int {
	if len(args) > 0 && args[0] == "--allow-stale" {
		args = args[1:]
	}
	if len(args) == 0 {
		return 0
	}
	if f, err := os.OpenFile(filepath.Join(dir, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = fmt.Fprintf(f, "%s\t%s\n", os.Getenv("BEADS_DIR"), strings.Join(args, " "))
		_ = f.Close()
	}
	if args[0] == "create" {
		fmt.Fprintln(os.Stderr, "Error: issue already exists")
		return 1
	}
	if args[0] != "show" {
		fmt.Println("[]")
		return 0
	}
	id := ""
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			id = a
			break
		}
	}
	s, _ := os.ReadFile(filepath.Join(dir, "scenario"))
	switch {
	case id != os.Getenv(fakeBDAgentEnv):
		fmt.Printf("[{\"id\":%q,\"status\":\"open\"}]\n", id)
	case strings.TrimSpace(string(s)) == "closed":
		fmt.Printf("[{\"id\":%q,\"status\":\"closed\",\"issue_type\":\"agent\"}]\n", id)
	default:
		fmt.Fprintln(os.Stderr, "Issue not found")
		return 1
	}
	return 0
}

// TestAgentBeadRetireNoRecreate pins that gt done leaves a deleted agent bead
// alone (gt-pb64nj). An ESCALATED exit reaches reportDone with no submission,
// so the run finishes its other steps while the stand-in bd records each call.
// Reinstating ensureAgentBeadExists makes Run create (or reopen) the bead here.
func TestAgentBeadRetireNoRecreate(t *testing.T) {
	for _, scenario := range []string{"absent", "closed"} {
		t.Run(scenario, func(t *testing.T) { runWithFakeBD(t, scenario) })
	}
}

func runWithFakeBD(t *testing.T, scenario string) {
	t.Helper()
	fatal := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	townRoot, err := filepath.EvalSymlinks(t.TempDir())
	fatal(err)
	fatal(os.MkdirAll(filepath.Join(townRoot, "mayor"), 0o755))
	writeTestFile(t, filepath.Join(townRoot, "mayor", "town.json"), "{}\n")
	workDir := filepath.Join(townRoot, "gastown", "polecats", "refuge", "gastown")
	fatal(os.MkdirAll(workDir, 0o755))
	runGitCmd(t, "", "init", "-b", "main", workDir)
	gitOut(t, workDir, "config", "user.email", "polecat@example.com")
	gitOut(t, workDir, "config", "user.name", "Polecat")
	commitFile(t, workDir, "README.md", "base")
	gitOut(t, workDir, "switch", "-c", "fix/add-retry")

	agentID := Agent{Role: role.Polecat, Rig: "gastown", Polecat: "refuge", TownRoot: townRoot}.BeadID()
	if agentID == "" {
		t.Fatalf("no agent bead id for gastown/polecats/refuge in %s", townRoot)
	}
	binDir, stateDir := t.TempDir(), t.TempDir()
	fatal(os.WriteFile(filepath.Join(stateDir, "scenario"), []byte(scenario), 0o644))
	self, err := os.Executable()
	fatal(err)
	fatal(os.Symlink(self, filepath.Join(binDir, "bd")))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakeBDDirEnv, stateDir)
	t.Setenv(fakeBDAgentEnv, agentID)
	beads.ResetBdAllowStaleCacheForTest()
	t.Cleanup(beads.ResetBdAllowStaleCacheForTest)

	// GT_DONE_FROM_HANDOFF keeps the run from tearing down a session that is not
	// there; it changes nothing about the agent-bead reads.
	env := map[string]string{
		"GT_TOWN_ROOT": townRoot, "GT_ROLE": "gastown/polecats/refuge",
		"GT_RIG": "gastown", "GT_POLECAT": "refuge", "BD_ACTOR": "gastown/polecats/refuge",
		EnvFromHandoff: "1",
	}
	if err := Run(Options{
		Status: ExitEscalated, Issue: "gt-work",
		Env:   func(k string) string { return env[k] },
		Getwd: func() (string, error) { return workDir, nil },
	}); err != nil {
		t.Fatalf("Run with a %s agent bead = %v, want its other steps", scenario, err)
	}

	// The run's other steps still happen: reportDone wrote the turn's end to the
	// seat's intent record after the point the recreate sat at.
	rec, err := intent.Read(townRoot, intent.Seat{Rig: "gastown", Role: string(role.Polecat), Name: "refuge"})
	fatal(err)
	if rec.TurnState != DoneTurnState(ExitEscalated) {
		t.Errorf("turn_state = %q, want %q; the run did not reach its other steps", rec.TurnState, DoneTurnState(ExitEscalated))
	}
	calls, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		argv := line[strings.IndexByte(line, '\t')+1:]
		if f := strings.Fields(argv); len(f) > 0 && (f[0] == "create" || f[0] == "reopen") && strings.Contains(argv, agentID) {
			t.Errorf("gt done ran `bd %s` on the retired agent bead %s\ncall: %s", f[0], agentID, line)
		}
	}
}
