package beads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func installMockBDFixedShowOutput(t *testing.T, showOutput string) {
	t.Helper()

	binDir := t.TempDir()
	if runtime.GOOS == "windows" {
		scriptPath := filepath.Join(binDir, "bd.cmd")
		script := "@echo off\r\n" +
			"setlocal EnableDelayedExpansion\r\n" +
			"set \"cmd=\"\r\n" +
			":findcmd\r\n" +
			"if \"%~1\"==\"\" goto havecmd\r\n" +
			"set \"arg=%~1\"\r\n" +
			"if /I \"!arg:~0,2!\"==\"--\" (\r\n" +
			"  shift\r\n" +
			"  goto findcmd\r\n" +
			")\r\n" +
			"set \"cmd=%~1\"\r\n" +
			":havecmd\r\n" +
			"if /I \"%cmd%\"==\"version\" exit /b 0\r\n" +
			"if /I \"%cmd%\"==\"show\" (\r\n" +
			"  echo(%MOCK_BD_SHOW_OUTPUT%\r\n" +
			"  exit /b 0\r\n" +
			")\r\n" +
			"exit /b 0\r\n"
		if err := os.WriteFile(scriptPath, []byte(script), 0644); err != nil {
			t.Fatalf("write mock bd: %v", err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("MOCK_BD_SHOW_OUTPUT", showOutput)
		return
	}

	script := `#!/bin/sh
cmd=""
for arg in "$@"; do
  case "$arg" in
    --*) ;;
    *) cmd="$arg"; break ;;
  esac
done

case "$cmd" in
  version)
    exit 0
    ;;
  show)
    printf '%s\n' "$MOCK_BD_SHOW_OUTPUT"
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
	scriptPath := filepath.Join(binDir, "bd")
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatalf("write mock bd: %v", err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MOCK_BD_SHOW_OUTPUT", showOutput)
}

func installMockBDShowRecorder(t *testing.T, showOutput string) string {
	t.Helper()

	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "bd.log")

	script := `#!/bin/sh
LOG_FILE='` + logPath + `'
printf '%s\n' "$*" >> "$LOG_FILE"

cmd=""
for arg in "$@"; do
  case "$arg" in
    --*) ;;
    *) cmd="$arg"; break ;;
  esac
done

case "$cmd" in
  version)
    exit 0
    ;;
  show)
    printf '%s\n' "$MOCK_BD_SHOW_OUTPUT"
    exit 0
    ;;
  update)
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
	scriptPath := filepath.Join(binDir, "bd")
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatalf("write mock bd: %v", err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MOCK_BD_SHOW_OUTPUT", showOutput)
	return logPath
}

func installMockBDRequireExplicitBeadsDir(t *testing.T, expectedBeadsDir string) {
	t.Helper()

	binDir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
cmd=""
for arg in "$@"; do
  case "$arg" in
    --*) ;;
    *) cmd="$arg"; break ;;
  esac
done

target="${BEADS_DIR:-$(pwd)/.beads}"
if [ "$target" != "%s" ]; then
  echo "wrong target $target" >&2
  exit 9
fi

case "$cmd" in
  version)
    exit 0
    ;;
  show)
    printf '%%s\n' '[{"id":"gt-gastown-polecat-nux","title":"Polecat nux","issue_type":"agent","labels":["gt:agent"],"description":"role_type: polecat\nrig: gastown\nagent_state: idle\nhook_bead: null","agent_state":"idle"}]'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`, expectedBeadsDir)
	scriptPath := filepath.Join(binDir, "bd")
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatalf("write mock bd: %v", err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestGetAgentBead_PrefersDescriptionAgentState(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	installMockBDFixedShowOutput(t, `[{"id":"gt-gastown-polecat-nux","title":"Polecat nux","issue_type":"agent","labels":["gt:agent"],"description":"role_type: polecat\nrig: gastown\nagent_state: spawning\nhook_bead: null","agent_state":"idle"}]`)

	bd := NewIsolated(tmpDir)
	issue, fields, err := bd.GetAgentBead("gt-gastown-polecat-nux")
	if err != nil {
		t.Fatalf("GetAgentBead: %v", err)
	}
	if issue == nil {
		t.Fatal("GetAgentBead returned nil issue")
	}
	if fields == nil {
		t.Fatal("GetAgentBead returned nil fields")
	}
	if issue.AgentState != "idle" {
		t.Fatalf("issue.AgentState = %q, want %q", issue.AgentState, "idle")
	}
	// Description agent_state ("spawning") now takes priority over the legacy
	// structured column ("idle") per the bd 0.62+ contract.
	if fields.AgentState != "spawning" {
		t.Fatalf("fields.AgentState = %q, want %q (description should win)", fields.AgentState, "spawning")
	}
}

func TestGetAgentBead_FallsBackToDescriptionAgentState(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	installMockBDFixedShowOutput(t, `[{"id":"gt-gastown-polecat-nux","title":"Polecat nux","issue_type":"agent","labels":["gt:agent"],"description":"role_type: polecat\nrig: gastown\nagent_state: spawning\nhook_bead: null"}]`)

	bd := NewIsolated(tmpDir)
	_, fields, err := bd.GetAgentBead("gt-gastown-polecat-nux")
	if err != nil {
		t.Fatalf("GetAgentBead: %v", err)
	}
	if fields == nil {
		t.Fatal("GetAgentBead returned nil fields")
	}
	if fields.AgentState != "spawning" {
		t.Fatalf("fields.AgentState = %q, want %q", fields.AgentState, "spawning")
	}
}

func TestUpdateAgentState_UsesUpdateDescriptionPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mocks for bd")
	}
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	logPath := installMockBDShowRecorder(t, `[{"id":"gt-gastown-polecat-nux","title":"Polecat nux","issue_type":"agent","labels":["gt:agent"],"description":"role_type: polecat\nrig: gastown\nagent_state: spawning\nhook_bead: null"}]`)
	bd := NewIsolated(tmpDir)

	if err := UpdateAgentState(bd, "gt-gastown-polecat-nux", "working"); err != nil {
		t.Fatalf("UpdateAgentState: %v", err)
	}

	logOutput := readMockBDLog(t, logPath)
	if !strings.Contains(logOutput, "show gt-gastown-polecat-nux --json") {
		t.Fatalf("mock bd log %q missing show call", logOutput)
	}
	if !strings.Contains(logOutput, "update gt-gastown-polecat-nux") {
		t.Fatalf("mock bd log %q missing update call", logOutput)
	}
	// Should NOT use the obsolete bd agent state or bd set-state path
	if strings.Contains(logOutput, "agent state") || strings.Contains(logOutput, "set-state") {
		t.Fatalf("mock bd log %q unexpectedly used obsolete bd agent state / set-state path", logOutput)
	}
}

func TestClearAgentActiveMRIfMatchesClearsExactMatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mocks for bd")
	}
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	logPath := installMockBDShowRecorder(t, `[{"id":"gt-gastown-polecat-nux","title":"Polecat nux","issue_type":"agent","labels":["gt:agent"],"description":"role_type: polecat\nrig: gastown\nagent_state: working\nactive_mr: gt-wisp-old\ncleanup_status: clean"}]`)
	bd := NewIsolated(tmpDir)

	cleared, err := bd.ClearAgentActiveMRIfMatches("gt-gastown-polecat-nux", "gt-wisp-old")
	if err != nil {
		t.Fatalf("ClearAgentActiveMRIfMatches: %v", err)
	}
	if !cleared {
		t.Fatal("ClearAgentActiveMRIfMatches cleared = false, want true")
	}

	logOutput := readMockBDLog(t, logPath)
	if !strings.Contains(logOutput, "show gt-gastown-polecat-nux --json") || !strings.Contains(logOutput, "update gt-gastown-polecat-nux") {
		t.Fatalf("mock bd log %q missing show/update", logOutput)
	}
}

func TestClearAgentActiveMRIfMatchesNoopsWhenDifferent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mocks for bd")
	}
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	logPath := installMockBDShowRecorder(t, `[{"id":"gt-gastown-polecat-nux","title":"Polecat nux","issue_type":"agent","labels":["gt:agent"],"description":"role_type: polecat\nrig: gastown\nagent_state: working\nactive_mr: gt-wisp-new"}]`)
	bd := NewIsolated(tmpDir)

	cleared, err := bd.ClearAgentActiveMRIfMatches("gt-gastown-polecat-nux", "gt-wisp-old")
	if err != nil {
		t.Fatalf("ClearAgentActiveMRIfMatches: %v", err)
	}
	if cleared {
		t.Fatal("ClearAgentActiveMRIfMatches cleared = true, want false")
	}

	logOutput := readMockBDLog(t, logPath)
	if strings.Contains(logOutput, "update gt-gastown-polecat-nux") {
		t.Fatalf("mock bd log %q unexpectedly updated mismatched active_mr", logOutput)
	}
}

func TestClearAgentActiveMRIfMatchesRejectsNonAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mocks for bd")
	}
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".beads"), 0755); err != nil {
		t.Fatalf("mkdir .beads: %v", err)
	}

	logPath := installMockBDShowRecorder(t, `[{"id":"gt-task","title":"Task","issue_type":"task","labels":["gt:task"],"description":"active_mr: gt-wisp-old"}]`)
	bd := NewIsolated(tmpDir)

	cleared, err := bd.ClearAgentActiveMRIfMatches("gt-task", "gt-wisp-old")
	if err == nil {
		t.Fatal("ClearAgentActiveMRIfMatches expected non-agent error")
	}
	if cleared {
		t.Fatal("ClearAgentActiveMRIfMatches cleared = true, want false")
	}

	logOutput := readMockBDLog(t, logPath)
	if strings.Contains(logOutput, "update gt-task") {
		t.Fatalf("mock bd log %q unexpectedly updated non-agent", logOutput)
	}
}

func TestUpdateAgentState_UsesExplicitBeadsDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mocks for bd")
	}
	workDir := t.TempDir()
	targetBeadsDir := filepath.Join(t.TempDir(), ".beads")
	if err := os.MkdirAll(targetBeadsDir, 0755); err != nil {
		t.Fatalf("mkdir target .beads: %v", err)
	}

	installMockBDRequireExplicitBeadsDir(t, targetBeadsDir)

	bd := NewWithBeadsDir(workDir, targetBeadsDir)
	if err := UpdateAgentState(bd, "gt-gastown-polecat-nux", "spawning"); err != nil {
		t.Fatalf("UpdateAgentState: %v", err)
	}
}

func TestIsAgentBeadByID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		id   string
		want bool
	}{
		// Full-form IDs (prefix != rig): prefix-rig-role[-name]
		{name: "full witness", id: "gt-gastown-witness", want: false},   // witness role retired (gt-4k3fj.6.1)
		{name: "full refinery", id: "gt-gastown-refinery", want: false}, // refinery role removed (gt-v4ssj.6)
		{name: "full crew with name", id: "gt-gastown-crew-krystian", want: true},
		{name: "full polecat with name", id: "gt-gastown-polecat-Toast", want: true},
		{name: "full deacon", id: "sh-shippercrm-deacon", want: false}, // deacon role retired (gt-4k3fj.6.1)
		{name: "full mayor", id: "ax-axon-mayor", want: false},         // mayor role retired (gt-rwp7z.10)

		// Collapsed-form IDs (prefix == rig): prefix-role[-name]
		{name: "collapsed witness", id: "bcc-witness", want: false},   // witness role retired (gt-4k3fj.6.1)
		{name: "collapsed refinery", id: "bcc-refinery", want: false}, // refinery role removed (gt-v4ssj.6)
		{name: "collapsed crew with name", id: "bcc-crew-krystian", want: true},
		{name: "collapsed polecat with name", id: "bcc-polecat-obsidian", want: true},

		// Non-agent IDs
		{name: "regular issue", id: "gt-12345", want: false},
		{name: "task bead", id: "bcc-fix-button-color", want: false},
		{name: "single part", id: "witness", want: false},
		{name: "empty string", id: "", want: false},
		{name: "patrol molecule", id: "mol-patrol-abc123", want: false},
		{name: "merge request", id: "gt-mr-1234", want: false},

		// Edge cases
		{name: "role in first position", id: "witness-something", want: false},
		{name: "beads prefix mayor", id: "bd-beads-mayor", want: false}, // mayor role retired (gt-rwp7z.10)
		{name: "beads crew", id: "bd-beads-crew-krystian", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isAgentBeadByID(tt.id)
			if got != tt.want {
				t.Errorf("isAgentBeadByID(%q) = %v, want %v", tt.id, got, tt.want)
			}
		})
	}
}

func TestMergeAgentBeadSources(t *testing.T) {
	t.Parallel()
	t.Run("issues override duplicate wisp ids", func(t *testing.T) {
		issuesByID := map[string]*Issue{
			"hq-deacon": {ID: "hq-deacon", Type: "agent", Labels: []string{"gt:agent"}},
		}
		wispsByID := map[string]*Issue{
			"hq-deacon": {ID: "hq-deacon"},
		}

		merged := mergeAgentBeadSources(issuesByID, wispsByID)
		if len(merged) != 1 {
			t.Fatalf("len(merged) = %d, want 1", len(merged))
		}
		if merged["hq-deacon"].Type != "agent" {
			t.Fatalf("merged issue type = %q, want %q", merged["hq-deacon"].Type, "agent")
		}
		if len(merged["hq-deacon"].Labels) != 1 || merged["hq-deacon"].Labels[0] != "gt:agent" {
			t.Fatalf("merged labels = %v, want [gt:agent]", merged["hq-deacon"].Labels)
		}
	})

	t.Run("wisps are included when missing from issues", func(t *testing.T) {
		issuesByID := map[string]*Issue{
			"hq-mayor": {ID: "hq-mayor", Type: "agent", Labels: []string{"gt:agent"}},
		}
		wispsByID := map[string]*Issue{
			"bom-bti_ops_match-witness": {ID: "bom-bti_ops_match-witness"},
		}

		merged := mergeAgentBeadSources(issuesByID, wispsByID)
		if len(merged) != 2 {
			t.Fatalf("len(merged) = %d, want 2", len(merged))
		}
		if _, ok := merged["hq-mayor"]; !ok {
			t.Fatalf("expected hq-mayor in merged set")
		}
		if _, ok := merged["bom-bti_ops_match-witness"]; !ok {
			t.Fatalf("expected bom-bti_ops_match-witness in merged set")
		}
	})

	t.Run("handles nil maps", func(t *testing.T) {
		merged := mergeAgentBeadSources(nil, nil)
		if len(merged) != 0 {
			t.Fatalf("len(merged) = %d, want 0", len(merged))
		}
	})
}

// setupDualScopeTown creates a town fixture with one rig (gastown, prefix gt-)
// and a mock bd whose "show" succeeds only when BEADS_DIR equals homeBeadsDir —
// simulating an agent bead that exists in exactly one database. "create" answers
// that the bead already exists in that database and succeeds elsewhere.
// Returns townRoot, rig beads dir, town beads dir, and the bd invocation log.
func setupDualScopeTown(t *testing.T, home func(rigBeadsDir, townBeadsDir string) string) (string, string, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mock for bd")
	}

	townRoot, _ := filepath.EvalSymlinks(t.TempDir())
	townBeadsDir := filepath.Join(townRoot, ".beads")
	rigDir := filepath.Join(townRoot, "gastown", "mayor", "rig")
	rigBeadsDir := filepath.Join(rigDir, ".beads")
	for _, dir := range []string{filepath.Join(townRoot, "mayor"), townBeadsDir, rigBeadsDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "town.json"), []byte(`{"name":"test"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := WriteRoutes(townBeadsDir, []Route{{Prefix: "hq-", Path: "."}, {Prefix: "gt-", Path: "gastown/mayor/rig"}}); err != nil {
		t.Fatalf("write routes: %v", err)
	}
	for _, dir := range []string{townBeadsDir, rigBeadsDir} {
		if err := os.WriteFile(filepath.Join(dir, ".gt-types-configured"), []byte(TypeConfigSentinelValue()+"\n"), 0644); err != nil {
			t.Fatalf("write types sentinel: %v", err)
		}
	}

	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "bd.log")
	script := fmt.Sprintf(`#!/bin/sh
LOG=%q
HOME_DB=%q
printf 'beads_dir=%%s args=%%s\n' "${BEADS_DIR:-<unset>}" "$*" >> "$LOG"
cmd=""
for arg in "$@"; do
  case "$arg" in
    --*) ;;
    *) cmd="$arg"; break ;;
  esac
done
case "$cmd" in
  version|update|reopen)
    exit 0
    ;;
  create)
    if [ "${BEADS_DIR:-}" = "$HOME_DB" ]; then
      echo 'already exists' >&2
      exit 1
    fi
    printf '%%s\n' '{"id":"gt-gastown-polecat-rust","title":"new","issue_type":"task","status":"open"}'
    exit 0
    ;;
  show)
    if [ "${BEADS_DIR:-}" = "$HOME_DB" ]; then
      printf '%%s\n' '[{"id":"gt-gastown-polecat-rust","title":"old","issue_type":"task","labels":["gt:agent"],"status":"open","description":"role_type: polecat\nrig: gastown\nagent_state: idle\nhook_bead: old"}]'
      exit 0
    fi
    echo 'Error: issue not found' >&2
    exit 20
    ;;
  list)
    printf '%%s\n' '[]'
    exit 0
    ;;
  mol)
    printf '%%s\n' '{"wisps": [], "count": 0}'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`, logPath, home(rigBeadsDir, townBeadsDir))
	if err := os.WriteFile(filepath.Join(binDir, "bd"), []byte(script), 0755); err != nil {
		t.Fatalf("write mock bd: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return townRoot, rigBeadsDir, townBeadsDir, logPath
}

// TestGetAgentBead_DoesNotFallBackToLegacyTownBead: with no rig-local row,
// GetAgentBead returns not-found (nil, nil, nil) and never probes the town
// database. The legacy fallback is what let stale town rows answer for
// migrated agents (hq-kt9y1 census: 10/30 gastown polecats diverged).
func TestGetAgentBead_DoesNotFallBackToLegacyTownBead(t *testing.T) {
	_, rigBeadsDir, townBeadsDir, logPath := setupDualScopeTown(t,
		func(_, town string) string { return town })

	bd := NewWithBeadsDir(filepath.Dir(rigBeadsDir), rigBeadsDir).ForAgentBead()
	issue, fields, err := bd.GetAgentBead("gt-gastown-polecat-rust")
	if err != nil {
		t.Fatalf("GetAgentBead: %v", err)
	}
	if issue != nil || fields != nil {
		t.Fatalf("GetAgentBead returned the legacy town row (issue=%v); rig-prefixed IDs must resolve rig-local only", issue)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	if strings.Contains(string(logBytes), "beads_dir="+townBeadsDir+" args=show") {
		t.Fatalf("GetAgentBead probed the town database for a rig-prefixed ID; log:\n%s", logBytes)
	}
}

// TestForAgentBead_KeepsWrapperDatabaseForLists: ForAgentBead no longer
// re-roots the wrapper to the town database, so list-style operations on a
// rig wrapper list the rig database.
func TestForAgentBead_KeepsWrapperDatabaseForLists(t *testing.T) {
	_, rigBeadsDir, townBeadsDir, logPath := setupDualScopeTown(t,
		func(rig, _ string) string { return rig })

	bd := NewWithBeadsDir(filepath.Dir(rigBeadsDir), rigBeadsDir).ForAgentBead()
	if _, err := bd.ListAgentBeads(); err != nil {
		t.Fatalf("ListAgentBeads: %v", err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	logOutput := string(logBytes)
	if !strings.Contains(logOutput, "beads_dir="+rigBeadsDir+" args=list") {
		t.Fatalf("ListAgentBeads on a rig wrapper did not list the rig database; log:\n%s", logOutput)
	}
	if strings.Contains(logOutput, "beads_dir="+townBeadsDir+" args=list") {
		t.Fatalf("ListAgentBeads on a rig wrapper listed the town database; log:\n%s", logOutput)
	}
}

// TestActingAsKeepsOptions: ActingAs changes only the actor. The copy it
// returns makes its bd calls through the runner and counts them with the
// observer the original was built with, and its argv differs from the
// original's only in --actor. A sling step derives its actor-scoped stores
// through ActingAs, so a copy that dropped either option would send the step's
// calls to the real bd, or count none of them, without anything failing.
func TestActingAsKeepsOptions(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var ran [][]string
	observed := 0
	runner := func(_ context.Context, args []string) ([]byte, []byte, error) {
		if len(args) == 2 && args[0] == "--allow-stale" && args[1] == "version" {
			return nil, []byte("Error: unknown flag: --allow-stale\n"), nil
		}
		mu.Lock()
		ran = append(ran, append([]string(nil), args...))
		mu.Unlock()
		return []byte(`{"id":"gt-abc","title":"the bead"}`), nil, nil
	}
	observe := func() { mu.Lock(); observed++; mu.Unlock() }

	// The bin names a file that does not exist: the injected runner keeps
	// every call in-process, and a copy that dropped it fails here instead of
	// running the host's bd.
	workDir := t.TempDir()
	base := NewWithBeadsDir(workDir, filepath.Join(workDir, ".beads"),
		WithActor("base-actor"),
		WithBin(filepath.Join(workDir, "absent-bd")),
		WithRunner(runner),
		WithCallObserver(observe))
	as := base.ActingAs("copy-actor")
	if as == base {
		t.Fatal("ActingAs returned the wrapper itself, so the rows below prove nothing")
	}

	for _, c := range []struct {
		name string
		b    *Beads
	}{{"copy", as}, {"original", base}} {
		before := observed
		if _, err := c.b.Create(CreateOptions{Title: "the bead"}); err != nil {
			t.Fatalf("Create through the %s: %v", c.name, err)
		}
		if got := observed - before; got != 1 {
			t.Errorf("Create through the %s fired the observer %d times, want 1", c.name, got)
		}
	}

	if len(ran) != 2 {
		t.Fatalf("the runner recorded %d calls, want one per wrapper: %q", len(ran), ran)
	}
	copyArgv, baseArgv := ran[0], ran[1]
	if !slices.Contains(copyArgv, "--actor=copy-actor") || slices.Contains(copyArgv, "--actor=base-actor") {
		t.Errorf("copy argv = %q, want --actor=copy-actor and not the original's actor", copyArgv)
	}
	if !slices.Contains(baseArgv, "--actor=base-actor") {
		t.Errorf("original argv after ActingAs = %q, want its own actor unchanged", baseArgv)
	}
	stripActor := func(args []string) []string {
		var out []string
		for _, a := range args {
			if !strings.HasPrefix(a, "--actor=") {
				out = append(out, a)
			}
		}
		return out
	}
	if got, want := stripActor(copyArgv), stripActor(baseArgv); !slices.Equal(got, want) {
		t.Errorf("copy argv = %q, original argv = %q; they differ in more than --actor", copyArgv, baseArgv)
	}
}

// TestForAgentBeadKeepsOptions: ForAgentBead derives a copy that still makes
// its bd calls through the runner and counts them with the observer its input
// was built with, including when that input is an ActingAs copy. Agent-bead
// helpers route a client through ForAgentBead, and a crew submission builds
// its client through ActingAs, so a copy that dropped either option would
// send the submission's calls to the real bd, or count none of them, without
// anything failing.
func TestForAgentBeadKeepsOptions(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var ran [][]string
	observed := 0
	runner := func(_ context.Context, args []string) ([]byte, []byte, error) {
		if len(args) == 2 && args[0] == "--allow-stale" && args[1] == "version" {
			return nil, []byte("Error: unknown flag: --allow-stale\n"), nil
		}
		mu.Lock()
		ran = append(ran, append([]string(nil), args...))
		mu.Unlock()
		return []byte(`{"id":"gt-abc","title":"the bead"}`), nil, nil
	}
	observe := func() { mu.Lock(); observed++; mu.Unlock() }

	// The bin names a file that does not exist: the injected runner keeps
	// every call in-process, and a copy that dropped it fails here instead of
	// running the host's bd.
	workDir := t.TempDir()
	base := NewWithBeadsDir(workDir, filepath.Join(workDir, ".beads"),
		WithActor("base-actor"),
		WithBin(filepath.Join(workDir, "absent-bd")),
		WithRunner(runner),
		WithCallObserver(observe))
	as := base.ActingAs("step-actor")
	fb := as.ForAgentBead()
	if fb == as {
		t.Fatal("ForAgentBead returned the wrapper itself, so the rows below prove nothing")
	}

	for _, c := range []struct {
		name string
		b    *Beads
	}{{"ActingAs copy", as}, {"ForAgentBead copy", fb}} {
		before := observed
		if _, err := c.b.Create(CreateOptions{Title: "the bead"}); err != nil {
			t.Fatalf("Create through the %s: %v", c.name, err)
		}
		if got := observed - before; got != 1 {
			t.Errorf("Create through the %s fired the observer %d times, want 1", c.name, got)
		}
	}

	if len(ran) != 2 {
		t.Fatalf("the runner recorded %d calls, want one per copy: %q", len(ran), ran)
	}
	if !slices.Contains(ran[1], "--actor=step-actor") {
		t.Errorf("ForAgentBead copy argv = %q, want the actor derived through ActingAs", ran[1])
	}
}

// TestGetAgentBead_DualScopePrefersRigLocal verifies that when the bead exists
// rig-local, reads resolve there without needing the town fallback.
func TestGetAgentBead_DualScopePrefersRigLocal(t *testing.T) {
	_, rigBeadsDir, townBeadsDir, logPath := setupDualScopeTown(t,
		func(rig, _ string) string { return rig })

	bd := NewWithBeadsDir(filepath.Dir(rigBeadsDir), rigBeadsDir).ForAgentBead()
	issue, fields, err := bd.GetAgentBead("gt-gastown-polecat-rust")
	if err != nil {
		t.Fatalf("GetAgentBead: %v", err)
	}
	if issue == nil || fields == nil {
		t.Fatalf("GetAgentBead did not find rig-local bead (issue=%v fields=%v)", issue, fields)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	logOutput := string(logBytes)
	if strings.Contains(logOutput, "beads_dir="+townBeadsDir+" args=show") {
		t.Fatalf("GetAgentBead probed the town database despite a rig-local bead; log:\n%s", logOutput)
	}
}

// installMockRoutingBD simulates bd's real behavior once an ID is no longer
// present in the local store: `show`/`delete` fall back to routes.jsonl
// prefix routing and silently return/mutate a DIFFERENT database's row for
// the same ID, while `list --id` never does (gt-1361 — this rerouting is
// what deleted a live rig agent bead for real, once the legacy town copy
// under the same ID had already been removed). reroutedJSON is what a
// rerouting `show`/`delete` would find instead of "not found"; the ID is
// never present in this store's own `list` results.
func installMockRoutingBD(t *testing.T, reroutedJSON string) (logPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("test uses Unix shell script mock for bd")
	}

	binDir := t.TempDir()
	logPath = filepath.Join(binDir, "bd.log")
	script := fmt.Sprintf(`#!/bin/sh
LOG=%q
REROUTED='%s'
printf '%%s\n' "$*" >> "$LOG"
cmd=""
for arg in "$@"; do
  case "$arg" in
    --*) continue ;;
  esac
  cmd="$arg"
  break
done
case "$cmd" in
  version)
    exit 0
    ;;
  show)
    # Simulates routes.jsonl fallback: not found locally, routed elsewhere.
    printf '%%s\n' "$REROUTED"
    exit 0
    ;;
  delete)
    # A real rerouting bd would delete the routed (wrong) row here. The
    # fixed code must never reach this for an ID absent from the local
    # store, so any invocation is itself a test failure signal via the log.
    exit 0
    ;;
  list)
    printf '%%s\n' '[]'
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`, logPath, reroutedJSON)
	if err := os.WriteFile(filepath.Join(binDir, "bd"), []byte(script), 0755); err != nil {
		t.Fatalf("write mock bd: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func TestGetAgentBeadInStoreOnly_IgnoresReroutedShowResult(t *testing.T) {
	rerouted := map[string]any{
		"id":          "gt-gastown-polecat-garnet",
		"title":       "polecat garnet",
		"issue_type":  "task",
		"status":      "open",
		"labels":      []string{"gt:agent"},
		"description": "polecat garnet\n\nrole_type: polecat\nrig: gastown\nagent_state: done\n",
	}
	b, err := json.Marshal([]any{rerouted})
	if err != nil {
		t.Fatal(err)
	}
	installMockRoutingBD(t, string(b))

	store := NewRigLocal(t.TempDir())
	issue, fields, err := store.GetAgentBeadInStoreOnly("gt-gastown-polecat-garnet")
	if err != nil {
		t.Fatalf("GetAgentBeadInStoreOnly: %v", err)
	}
	if issue != nil || fields != nil {
		t.Fatalf("expected nil (absent from this store), got issue=%v fields=%v — a rerouted `show` result leaked through", issue, fields)
	}
}

// TestListAgentBeadsPassesNoLimit: bd list stops at 50 rows unless told
// otherwise, so ListAgentBeads must ask for all of them or the doctor checks
// report the agent beads past the page as missing.
func TestListAgentBeadsPassesNoLimit(t *testing.T) {
	t.Parallel()
	const total = 60 // past bd list's default page of 50
	rec := newRecorder(func(args []string) reply {
		if len(args) >= 3 && args[0] == "mol" && args[1] == "wisp" && args[2] == "list" {
			return reply{stdout: `{"wisps": [], "count": 0}`}
		}
		if len(args) == 0 || args[0] != "list" {
			return reply{}
		}
		limit := 50 // bd list's page size; --limit=0 lifts it
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--limit="); ok {
				limit, _ = strconv.Atoi(v)
			}
		}
		rows := total
		if limit > 0 {
			rows = min(rows, limit)
		}
		issues := make([]*Issue, 0, rows)
		for i := 0; i < rows; i++ {
			issues = append(issues, &Issue{ID: fmt.Sprintf("gt-r-polecat-p%02d", i), Labels: []string{"gt:agent"}})
		}
		out, _ := json.Marshal(issues)
		return reply{stdout: string(out)}
	})
	b := newRecordedBeads(t.TempDir(), rec)

	got, err := b.ListAgentBeads()
	if err != nil {
		t.Fatalf("ListAgentBeads: %v", err)
	}
	if len(got) != total {
		t.Errorf("ListAgentBeads returned %d agent beads, want all %d; argv: %q", len(got), total, rec.argvs())
	}
}

// TestListAgentBeadsWispReadFailure: a `bd mol wisp list` that failed is not
// "no wisp-backed agent beads". Only bd's not_found answer means that, and a
// missing wisps table is not a failure at all (bd answers exit 0 with an empty
// list). Every other failure leaves the answer unknown, so both functions
// return it and ListAgentBeads returns no map (gt-c07xhh).
func TestListAgentBeadsWispReadFailure(t *testing.T) {
	t.Parallel()
	const (
		issueBacked = "gt-r-polecat-from-issues"
		wispBacked  = "gt-r-polecat-from-wisps"
	)
	issueRows := `[{"id":"` + issueBacked + `","title":"from issues","status":"open","type":"agent","labels":["gt:agent"]}]`

	tests := []struct {
		name                 string
		wisps                reply
		wantErr              bool
		wantStoreUnavailable bool
		wantBeads            []string
	}{
		{
			name:                 "store unavailable exit 25",
			wisps:                reply{stderr: "Error: database did not answer", err: exitError{code: bdStoreUnavailableExit}},
			wantErr:              true,
			wantStoreUnavailable: true,
		},
		{
			name:    "untyped failure exit 1 with stderr",
			wisps:   reply{stderr: "Error: something broke", err: exitError{code: 1}},
			wantErr: true,
		},
		{
			name:    "stdout that is not json",
			wisps:   reply{stdout: "Error: the wisps table is locked, try again"},
			wantErr: true,
		},
		{
			name:    "empty stdout",
			wisps:   reply{stdout: ""},
			wantErr: true,
		},
		{
			name:      "not_found envelope",
			wisps:     reply{stdout: `{"error":{"kind":"not_found"}}`, err: exitError{code: bdNotFoundExit}},
			wantBeads: []string{issueBacked},
		},
		{
			name:      "empty wisps list for a missing table",
			wisps:     reply{stdout: `{"wisps": [], "count": 0}`},
			wantBeads: []string{issueBacked},
		},
		{
			name:      "wisp read still merges as fallback",
			wisps:     reply{stdout: `{"wisps": [{"id":"` + wispBacked + `","status":"open","type":"agent"}], "count": 1}`},
			wantBeads: []string{issueBacked, wispBacked},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := newRecorder(func(args []string) reply {
				if len(args) >= 3 && args[0] == "mol" && args[1] == "wisp" && args[2] == "list" {
					return tt.wisps
				}
				if len(args) > 0 && args[0] == "list" {
					return reply{stdout: issueRows}
				}
				return reply{}
			})
			b := newRecordedBeads(t.TempDir(), rec)

			gotWisps, err := b.ListAgentBeadsFromWisps()
			if (err != nil) != tt.wantErr {
				t.Fatalf("ListAgentBeadsFromWisps() error = %v, want error = %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if gotWisps != nil {
					t.Errorf("ListAgentBeadsFromWisps() = %v, want no map when the read failed", gotWisps)
				}
				if !errors.Is(err, ErrUnavailable) {
					t.Errorf("ListAgentBeadsFromWisps() error = %v, want ErrUnavailable", err)
				}
				if got := IsStoreUnavailable(err); got != tt.wantStoreUnavailable {
					t.Errorf("IsStoreUnavailable(ListAgentBeadsFromWisps() error) = %v, want %v", got, tt.wantStoreUnavailable)
				}
			}

			got, err := b.ListAgentBeads()
			if (err != nil) != tt.wantErr {
				t.Fatalf("ListAgentBeads() error = %v, want error = %v (argv: %q)", err, tt.wantErr, rec.argvs())
			}
			if tt.wantErr {
				if got != nil {
					t.Errorf("ListAgentBeads() = %v, want no map when the wisps read failed", got)
				}
				if !errors.Is(err, ErrUnavailable) {
					t.Errorf("ListAgentBeads() error = %v, want ErrUnavailable", err)
				}
				return
			}
			if len(got) != len(tt.wantBeads) {
				t.Fatalf("ListAgentBeads() = %v, want %v", got, tt.wantBeads)
			}
			for _, id := range tt.wantBeads {
				if _, ok := got[id]; !ok {
					t.Errorf("ListAgentBeads() is missing %s: %v", id, got)
				}
			}
		})
	}
}
