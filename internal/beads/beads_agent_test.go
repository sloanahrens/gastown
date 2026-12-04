package beads

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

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

// TestForAgentBead_KeepsWrapperDatabaseForLists: ForAgentBead no longer
// re-roots the wrapper to the town database, so list-style operations on a
// rig wrapper list the rig database.
func TestForAgentBead_KeepsWrapperDatabaseForLists(t *testing.T) {
	_, rigBeadsDir, townBeadsDir, logPath := setupDualScopeTown(t,
		func(rig, _ string) string { return rig })

	bd := NewWithBeadsDir(filepath.Dir(rigBeadsDir), rigBeadsDir).ForAgentBead()
	if _, err := bd.List(ListOptions{Label: "gt:agent", IncludeInfra: true, Priority: -1}); err != nil {
		t.Fatalf("List: %v", err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	logOutput := string(logBytes)
	if !strings.Contains(logOutput, "beads_dir="+rigBeadsDir+" args=list") {
		t.Fatalf("List on a rig wrapper did not list the rig database; log:\n%s", logOutput)
	}
	if strings.Contains(logOutput, "beads_dir="+townBeadsDir+" args=list") {
		t.Fatalf("List on a rig wrapper listed the town database; log:\n%s", logOutput)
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

// TestAgentBeadRetireReadAPIIsGone proves the agent-bead read API is gone from
// the package's sources, not only from their callers: a FuncDecl carrying one
// of the four retired names is a declaration the deletion missed. Methods and
// free functions both match by name, so the Client-level twins fail it too.
func TestAgentBeadRetireReadAPIIsGone(t *testing.T) {
	t.Parallel()
	retired := map[string]bool{
		"GetAgentBead":            true,
		"GetAgentBeadInStoreOnly": true,
		"ListAgentBeads":          true,
		"ListAgentBeadsFromWisps": true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && retired[fn.Name.Name] {
				t.Errorf("%s declares %s, want the agent-bead read API retired", name, fn.Name.Name)
			}
		}
	}
}

// TestAgentBeadRetireUpdateAPIIsGone proves the update family is gone from the
// package's sources, not only from their callers: a FuncDecl carrying one of
// the eight retired names is a declaration the deletion missed. The check reads
// the package directory the test runs in, so a tree that still declares a
// helper fails it.
func TestAgentBeadRetireUpdateAPIIsGone(t *testing.T) {
	t.Parallel()
	retired := map[string]bool{
		"UpdateAgentDescriptionFields": true,
		"UpdateAgentState":             true,
		"UpdateAgentCleanupStatus":     true,
		"ClearAgentActiveMRIfMatches":  true,
		"UpdateAgentActiveMR":          true,
		"UpdateAgentNotificationLevel": true,
		"UpdateAgentCompletion":        true,
		"ClearAgentCompletion":         true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && retired[fn.Name.Name] {
				t.Errorf("%s declares %s, want the update API retired", name, fn.Name.Name)
			}
		}
	}
}
