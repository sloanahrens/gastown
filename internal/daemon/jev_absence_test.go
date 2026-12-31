package daemon

import (
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/config"
)

// TestDaemonHasNoJevScorecardStep holds that the retired scorecard refresh is
// gone from the daemon's heartbeat step list while tier-sweep stays.
func TestDaemonHasNoJevScorecardStep(t *testing.T) {
	t.Parallel()
	names := make([]string, 0, len(heartbeatSteps))
	for _, s := range heartbeatSteps {
		names = append(names, s.name)
	}
	if !slices.Contains(names, "tier-sweep") {
		t.Fatal("the heartbeat step list has no tier-sweep step, so the absence check proves nothing")
	}
	if slices.Contains(names, "jev-scorecard") {
		t.Error("the daemon still runs a jev-scorecard heartbeat step")
	}
}

// TestDaemonHasNoJevProgressStep holds that no jev-progress step remains.
func TestDaemonHasNoJevProgressStep(t *testing.T) {
	t.Parallel()
	for _, s := range heartbeatSteps {
		if s.name == "jev-progress" {
			t.Error("the daemon still runs a jev-progress heartbeat step")
		}
	}
}

// TestDaemonImportsNoJev holds that no .go file of this package imports
// internal/jev or a package under it.
func TestDaemonImportsNoJev(t *testing.T) {
	t.Parallel()
	const prefix = "github.com/steveyegge/gastown/internal/jev"
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, pkg := range pkgs {
		for name, f := range pkg.Files {
			scanned++
			for _, imp := range f.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("unquoting import in %s: %v", name, err)
				}
				if path == prefix || strings.HasPrefix(path, prefix+"/") {
					t.Errorf("%s imports %s", name, path)
				}
			}
		}
	}
	if scanned == 0 {
		t.Fatal("no .go files found in internal/daemon")
	}
}

// TestRetiredJevScorecardPatrolReadsOff holds that the retired jev_scorecard
// patrol reads as off whether or not a file still carries its block.
func TestRetiredJevScorecardPatrolReadsOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  *DaemonPatrolConfig
	}{
		{name: "nil config"},
		{name: "enabled block", cfg: &DaemonPatrolConfig{Patrols: &config.PatrolsConfig{JevScorecard: &config.JevScorecardConfig{Enabled: true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if IsPatrolEnabled(tc.cfg, "jev_scorecard") {
				t.Errorf("IsPatrolEnabled(%s, jev_scorecard) = true, want false", tc.name)
			}
		})
	}
}

// TestRetiredJevProgressPatrolReadsOff holds that the retired jev_progress
// patrol reads as off whether or not a file still carries its block.
func TestRetiredJevProgressPatrolReadsOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  *DaemonPatrolConfig
	}{
		{name: "nil config"},
		{name: "enabled block", cfg: &DaemonPatrolConfig{Patrols: &config.PatrolsConfig{JevProgress: &config.JevProgressConfig{Enabled: true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if IsPatrolEnabled(tc.cfg, "jev_progress") {
				t.Errorf("IsPatrolEnabled(%s, jev_progress) = true, want false", tc.name)
			}
		})
	}
}
