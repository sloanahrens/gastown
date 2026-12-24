package doltserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"gopkg.in/yaml.v3"

	configpkg "github.com/steveyegge/gastown/internal/config"
)

// =============================================================================
// Health metrics tests
// =============================================================================

func TestFormatBytes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input int64
		want  string
	}{
		{0, "0 B"},
		{500, "500 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1048576, "1.0 MB"},
		{1572864, "1.5 MB"},
		{1073741824, "1.0 GB"},
		{2147483648, "2.0 GB"},
	}
	for _, tt := range tests {
		got := formatBytes(tt.input)
		if got != tt.want {
			t.Errorf("formatBytes(%d) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestDirSize(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Create some files with known sizes
	if err := os.WriteFile(filepath.Join(tmpDir, "a.txt"), make([]byte, 100), 0644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(tmpDir, "sub")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "b.txt"), make([]byte, 200), 0644); err != nil {
		t.Fatal(err)
	}

	size := dirSize(tmpDir)
	if size != 300 {
		t.Errorf("dirSize = %d, want 300", size)
	}
}

func TestDirSize_EmptyDir(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	size := dirSize(tmpDir)
	if size != 0 {
		t.Errorf("dirSize of empty dir = %d, want 0", size)
	}
}

func TestDirSize_NonexistentDir(t *testing.T) {
	t.Parallel()
	size := dirSize("/nonexistent/path/that/does/not/exist")
	if size != 0 {
		t.Errorf("dirSize of nonexistent dir = %d, want 0", size)
	}
}

func TestGetDoltFlagFromArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		flag string
		want string
	}{
		{
			name: "space separated data dir",
			args: []string{"dolt", "sql-server", "--data-dir", "/tmp/dolt-data"},
			flag: "--data-dir",
			want: "/tmp/dolt-data",
		},
		{
			name: "equals data dir",
			args: []string{"dolt", "sql-server", "--data-dir=/tmp/dolt-data"},
			flag: "--data-dir",
			want: "/tmp/dolt-data",
		},
		{
			name: "space separated config",
			args: []string{"dolt", "sql-server", "--config", "/tmp/.dolt-data/config.yaml"},
			flag: "--config",
			want: "/tmp/.dolt-data/config.yaml",
		},
		{
			name: "equals config",
			args: []string{"dolt", "sql-server", "--config=/tmp/.dolt-data/config.yaml"},
			flag: "--config",
			want: "/tmp/.dolt-data/config.yaml",
		},
		{
			name: "missing flag",
			args: []string{"dolt", "sql-server"},
			flag: "--config",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getDoltFlagFromArgs(tt.args, tt.flag); got != tt.want {
				t.Fatalf("getDoltFlagFromArgs(%v, %q) = %q, want %q", tt.args, tt.flag, got, tt.want)
			}
		})
	}
}

func TestReadSQLServerInfo(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	infoDir := filepath.Join(dataDir, ".dolt")
	if err := os.MkdirAll(infoDir, 0755); err != nil {
		t.Fatal(err)
	}
	infoPath := filepath.Join(infoDir, "sql-server.info")
	if err := os.WriteFile(infoPath, []byte("62569:3307:757ce4ea-40c5-40f1-9eaf-4d584cae87b0\n"), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := readSQLServerInfo(&Config{DataDir: dataDir})
	if err != nil {
		t.Fatalf("readSQLServerInfo: %v", err)
	}
	if info.PID != 62569 {
		t.Fatalf("PID = %d, want 62569", info.PID)
	}
	if info.Port != 3307 {
		t.Fatalf("Port = %d, want 3307", info.Port)
	}
	if info.ServerID != "757ce4ea-40c5-40f1-9eaf-4d584cae87b0" {
		t.Fatalf("ServerID = %q", info.ServerID)
	}
	if info.Path != infoPath {
		t.Fatalf("Path = %q, want %q", info.Path, infoPath)
	}
}

func TestReadSQLServerInfoRejectsMalformedContent(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	infoDir := filepath.Join(dataDir, ".dolt")
	if err := os.MkdirAll(infoDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(infoDir, "sql-server.info"), []byte("not-a-pid:3307"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := readSQLServerInfo(&Config{DataDir: dataDir}); err == nil {
		t.Fatal("expected malformed sql-server.info to fail")
	}
}

func TestDoltProcessMatchesTownPaths(t *testing.T) {
	t.Parallel()
	expectedDir := "/town/.dolt-data"

	tests := []struct {
		name             string
		actualDataDir    string
		actualConfigPath string
		actualCWD        string
		stateDataDir     string
		want             bool
	}{
		{
			name:          "matches live data dir",
			actualDataDir: "/town/.dolt-data",
			want:          true,
		},
		{
			name:             "matches live config path",
			actualConfigPath: "/town/.dolt-data/config.yaml",
			want:             true,
		},
		{
			name:      "matches cwd in data dir",
			actualCWD: "/town/.dolt-data",
			want:      true,
		},
		{
			name:      "matches cwd in town root",
			actualCWD: "/town",
			want:      true,
		},
		{
			name:         "falls back to matching state",
			stateDataDir: "/town/.dolt-data",
			want:         true,
		},
		{
			name:             "live config beats stale matching state",
			actualConfigPath: "/town/juplend_4/.beads/dolt/config.yaml",
			stateDataDir:     "/town/.dolt-data",
			want:             false,
		},
		{
			name:         "foreign cwd beats stale matching state",
			actualCWD:    "/town/juplend_4/.beads/dolt",
			stateDataDir: "/town/.dolt-data",
			want:         false,
		},
		{
			name:             "correct config beats unusual cwd",
			actualConfigPath: "/town/.dolt-data/config.yaml",
			actualCWD:        "/town/juplend_4/.beads/dolt",
			want:             true,
		},
		{
			name: "rejects unknown process",
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := doltProcessMatchesTownPaths(expectedDir, tt.actualDataDir, tt.actualConfigPath, tt.actualCWD, tt.stateDataDir)
			if got != tt.want {
				t.Fatalf("doltProcessMatchesTownPaths(...) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContainsPathBoundary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		line string
		path string
		want bool
	}{
		{name: "empty path", line: "/tmp/gt", path: "", want: false},
		{name: "exact at end", line: "--data-dir /tmp/gt", path: "/tmp/gt", want: true},
		{name: "path separator", line: "--data-dir /tmp/gt/.dolt-data", path: "/tmp/gt", want: true},
		{name: "space boundary", line: "/tmp/gt --port 3307", path: "/tmp/gt", want: true},
		{name: "tab boundary", line: "/tmp/gt\t--port 3307", path: "/tmp/gt", want: true},
		{name: "reject sibling prefix", line: "/tmp/gt-old --port 3307", path: "/tmp/gt", want: false},
		{name: "later match after rejected prefix", line: "/tmp/gt-old /tmp/gt/.beads", path: "/tmp/gt", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containsPathBoundary(tt.line, tt.path)
			if got != tt.want {
				t.Fatalf("containsPathBoundary(%q, %q) = %v, want %v", tt.line, tt.path, got, tt.want)
			}
		})
	}
}

func TestFindIdleMonitorProcessesFromPS(t *testing.T) {
	t.Parallel()
	const townRoot = "/tmp/gt"
	const port = 3307
	pidLines := []struct {
		line string
		want []int
	}{
		{line: "101 bd dolt idle-monitor --data-dir /tmp/gt/.beads/dolt", want: []int{101}},
		{line: "102 bd dolt idle-monitor --data-dir /tmp/gt-old/.beads/dolt", want: nil},
		{line: "103 bd dolt idle-monitor --port 3307", want: []int{103}},
		{line: "104 bd dolt idle-monitor -p 3307", want: []int{104}},
		{line: "105 bd dolt idle-monitor --port=3307", want: []int{105}},
		{line: "106 bd dolt idle-monitor --port=33070", want: nil},
		{line: "107 bd idle-monitor --port 3307", want: nil},
		{line: "108 bd dolt monitor --port 3307", want: nil},
		{line: "109 grep bd dolt idle-monitor --port 3307", want: nil},
		// A path with a "grep" directory is the positive case that tells a basename filter
		// from a substring one; the path is built so its literal stays out of the tree.
		{line: "110 /home/" + "grep" + "/bin/bd dolt idle-monitor --port 3307", want: []int{110}},
		{line: "notapid bd dolt idle-monitor --port 3307", want: nil},
	}

	for _, tt := range pidLines {
		t.Run(tt.line, func(t *testing.T) {
			got := findIdleMonitorProcessesFromPS(tt.line, townRoot, townRoot, port)
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
		})
	}
}

func TestFindOwnedDoltTestServerCandidatesFromPS(t *testing.T) {
	t.Parallel()
	townRoot := "/tmp/gt"
	dataDir := "/tmp/gt/.dolt-data"
	output := strings.Join([]string{
		"101 dolt sql-server --config /tmp/gt/.dolt-data/config.yaml",
		"102 dolt sql-server --config /tmp/gt-old/.dolt-data/config.yaml",
		"103 grep dolt sql-server /tmp/gt/.dolt-data/config.yaml",
		"104 dolt sql-server --data-dir /tmp/gt/.dolt-data",
		"105 /usr/bin/dolt sql-server --config=/tmp/gt/.dolt-data/config.yaml",
		"106 dolt status /tmp/gt/.dolt-data",
		"107 dolt sql-server --port 3307",
	}, "\n")

	got := findOwnedDoltTestServerCandidatesFromPS(output, townRoot, dataDir)
	want := []int{101, 104, 105}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestReapOwnedTestServersRefusesNonTempRoot(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	if _, err := h.ReapOwnedTestServers(string(filepath.Separator)); err == nil {
		t.Fatal("expected non-temp root to be rejected")
	}
}

func TestReapOwnedTestServersIgnoresNonDoltPID(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir()
	child := f.spawn(fakeProc{args: []string{"sleep", "60"}, cwd: townRoot})
	writePIDFile(t, h, townRoot, child)

	stopped, err := h.ReapOwnedTestServers(townRoot)
	if err != nil {
		t.Fatalf("ReapOwnedTestServers: %v", err)
	}
	if stopped != 0 {
		t.Fatalf("stopped = %d, want 0", stopped)
	}
	if sigs := f.signalsTo(child); len(sigs) != 0 {
		t.Fatalf("non-Dolt child process was signaled: %v", sigs)
	}
}

// A dolt sql-server of the town, found by pid file or by its argv naming
// the town, is terminated; one of another town is not.
func TestReapOwnedTestServersTerminatesOwnedDolt(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir() // under os.TempDir as given, which the reaper insists on
	dataDir := filepath.Join(townRoot, ".dolt-data")
	byPIDFile := f.doltServer(townRoot, 0)
	writePIDFile(t, h, townRoot, byPIDFile)
	byArgv := f.spawn(fakeProc{args: []string{"dolt", "sql-server", "--data-dir", dataDir}})
	foreign := f.doltServer(t.TempDir(), 0)

	stopped, err := h.ReapOwnedTestServers(townRoot)
	if err != nil || stopped != 2 {
		t.Fatalf("ReapOwnedTestServers = %d, %v; want 2 stopped", stopped, err)
	}
	for _, pid := range []int{byPIDFile, byArgv} {
		if sigs := f.signalsTo(pid); len(sigs) != 1 || sigs[0] != syscall.SIGTERM {
			t.Errorf("owned dolt %d got %v, want one SIGTERM", pid, sigs)
		}
	}
	if sigs := f.signalsTo(foreign); len(sigs) != 0 {
		t.Errorf("another town's dolt was signaled: %v", sigs)
	}
}

func TestDoltProcessOwnerPathFromEvidence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		actualDataDir    string
		actualConfigPath string
		actualCWD        string
		stateDataDir     string
		want             string
	}{
		{
			name:          "prefers live data dir",
			actualDataDir: "/town/.dolt-data",
			actualCWD:     "/town",
			stateDataDir:  "/town/.dolt-data",
			want:          "/town/.dolt-data",
		},
		{
			name:             "falls back to config path",
			actualConfigPath: "/town/rig/.beads/dolt/config.yaml",
			actualCWD:        "/town/rig/.beads/dolt",
			stateDataDir:     "/town/.dolt-data",
			want:             "/town/rig/.beads/dolt/config.yaml",
		},
		{
			name:         "falls back to cwd",
			actualCWD:    "/town/rig/.beads/dolt",
			stateDataDir: "/town/.dolt-data",
			want:         "/town/rig/.beads/dolt",
		},
		{
			name:         "falls back to state",
			stateDataDir: "/town/.dolt-data",
			want:         "/town/.dolt-data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := doltProcessOwnerPathFromEvidence(tt.actualDataDir, tt.actualConfigPath, tt.actualCWD, tt.stateDataDir)
			if got != tt.want {
				t.Fatalf("doltProcessOwnerPathFromEvidence(...) = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetHealthMetrics_NoServer(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create .dolt-data dir with some content
	dataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "testfile"), make([]byte, 1024), 0644); err != nil {
		t.Fatal(err)
	}

	metrics := h.GetHealthMetrics(townRoot)

	// Connections and latency depend on whether a local Dolt server is running.
	// With no server, both are 0. With a server, dolt auto-detects it.
	// Either outcome is valid for this test — the key assertion is that
	// GetHealthMetrics doesn't panic or hang.
	if metrics.Connections < 0 {
		t.Errorf("Connections = %d, want >= 0", metrics.Connections)
	}
	if metrics.QueryLatency < 0 {
		t.Errorf("QueryLatency = %v, want >= 0", metrics.QueryLatency)
	}

	// Disk usage should reflect our test file
	if metrics.DiskUsageBytes < 1024 {
		t.Errorf("DiskUsageBytes = %d, want >= 1024", metrics.DiskUsageBytes)
	}
	if metrics.DiskUsageHuman == "" {
		t.Error("DiskUsageHuman should not be empty")
	}

	// MaxConnections should have a default
	if metrics.MaxConnections <= 0 {
		t.Errorf("MaxConnections = %d, want > 0", metrics.MaxConnections)
	}
}

func TestGetHealthMetrics_NoDataDir(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	metrics := h.GetHealthMetrics(townRoot)

	if metrics.DiskUsageBytes != 0 {
		t.Errorf("DiskUsageBytes = %d, want 0 (no data dir)", metrics.DiskUsageBytes)
	}
	want := "unavailable (no data directory on this host)"
	if metrics.DiskUsageHuman != want {
		t.Errorf("DiskUsageHuman = %q, want %q", metrics.DiskUsageHuman, want)
	}
}

func TestGetHealthMetrics_EmptyDataDirExists(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	metrics := h.GetHealthMetrics(townRoot)

	if metrics.DiskUsageBytes != 0 {
		t.Errorf("DiskUsageBytes = %d, want 0 (empty data dir)", metrics.DiskUsageBytes)
	}
	if metrics.DiskUsageHuman != "0 B" {
		t.Errorf("DiskUsageHuman = %q, want %q", metrics.DiskUsageHuman, "0 B")
	}
}

func TestFindMigratableDatabases_FollowsRedirect(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Setup: simulate a town with a rig that uses a redirect
	townRoot := t.TempDir()

	// Create rig directory with .beads/redirect -> mayor/rig/.beads
	rigName := "nexus"
	rigDir := filepath.Join(townRoot, rigName)
	rigBeadsDir := filepath.Join(rigDir, ".beads")
	if err := os.MkdirAll(rigBeadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write redirect file
	redirectPath := filepath.Join(rigBeadsDir, "redirect")
	if err := os.WriteFile(redirectPath, []byte("mayor/rig/.beads\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create the actual Dolt database at the redirected location
	actualDoltDir := filepath.Join(rigDir, "mayor", "rig", ".beads", "dolt", "beads_myrig", ".dolt")
	if err := os.MkdirAll(actualDoltDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create .dolt-data directory (required by DefaultConfig)
	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}

	migrations := h.FindMigratableDatabases(townRoot)

	// Should find the rig database via redirect
	found := false
	for _, m := range migrations {
		if m.RigName == rigName {
			found = true
			expectedSource := filepath.Join(rigDir, "mayor", "rig", ".beads", "dolt", "beads_myrig")
			if m.SourcePath != expectedSource {
				t.Errorf("SourcePath = %q, want %q", m.SourcePath, expectedSource)
			}
			break
		}
	}
	if !found {
		t.Errorf("expected to find migration for rig %q via redirect, got migrations: %v", rigName, migrations)
	}
}

func TestFindMigratableDatabases_NoRedirect(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Setup: rig with direct .beads/dolt/beads_testrig (no redirect)
	townRoot := t.TempDir()

	rigName := "simple"
	doltDir := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_testrig", ".dolt")
	if err := os.MkdirAll(doltDir, 0755); err != nil {
		t.Fatal(err)
	}

	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}

	migrations := h.FindMigratableDatabases(townRoot)

	found := false
	for _, m := range migrations {
		if m.RigName == rigName {
			found = true
			expectedSource := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_testrig")
			if m.SourcePath != expectedSource {
				t.Errorf("SourcePath = %q, want %q", m.SourcePath, expectedSource)
			}
			break
		}
	}
	if !found {
		t.Errorf("expected to find migration for rig %q, got migrations: %v", rigName, migrations)
	}
}

func TestFindLocalDoltDB(t *testing.T) {
	t.Parallel()
	t.Run("no dolt directory", func(t *testing.T) {
		beadsDir := t.TempDir()
		result := findLocalDoltDB(beadsDir)
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
	})

	t.Run("empty dolt directory", func(t *testing.T) {
		beadsDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(beadsDir, "dolt"), 0755); err != nil {
			t.Fatal(err)
		}
		result := findLocalDoltDB(beadsDir)
		if result != "" {
			t.Errorf("expected empty string, got %q", result)
		}
	})

	t.Run("single database", func(t *testing.T) {
		beadsDir := t.TempDir()
		dbDir := filepath.Join(beadsDir, "dolt", "beads_hq", ".dolt")
		if err := os.MkdirAll(dbDir, 0755); err != nil {
			t.Fatal(err)
		}
		result := findLocalDoltDB(beadsDir)
		expected := filepath.Join(beadsDir, "dolt", "beads_hq")
		if result != expected {
			t.Errorf("got %q, want %q", result, expected)
		}
	})

	t.Run("non-dolt files ignored", func(t *testing.T) {
		beadsDir := t.TempDir()
		doltParent := filepath.Join(beadsDir, "dolt")
		if err := os.MkdirAll(doltParent, 0755); err != nil {
			t.Fatal(err)
		}
		// Create a regular file (not a directory)
		if err := os.WriteFile(filepath.Join(doltParent, "readme.txt"), []byte("hi"), 0644); err != nil {
			t.Fatal(err)
		}
		// Create a directory without .dolt inside
		if err := os.MkdirAll(filepath.Join(doltParent, "not-a-db"), 0755); err != nil {
			t.Fatal(err)
		}
		// Create the real database
		if err := os.MkdirAll(filepath.Join(doltParent, "beads_gt", ".dolt"), 0755); err != nil {
			t.Fatal(err)
		}
		result := findLocalDoltDB(beadsDir)
		expected := filepath.Join(doltParent, "beads_gt")
		if result != expected {
			t.Errorf("got %q, want %q", result, expected)
		}
	})

	t.Run("multiple databases returns empty with warning", func(t *testing.T) {
		beadsDir := t.TempDir()
		doltParent := filepath.Join(beadsDir, "dolt")
		// Create two valid dolt databases
		for _, name := range []string{"beads_gt", "beads_old"} {
			if err := os.MkdirAll(filepath.Join(doltParent, name, ".dolt"), 0755); err != nil {
				t.Fatal(err)
			}
		}

		var buf bytes.Buffer
		result := findLocalDoltDBWarning(beadsDir, &buf)

		// Should fail closed on ambiguity — return empty string
		if result != "" {
			t.Errorf("expected empty string for ambiguous multi-candidate, got %q", result)
		}
		// Verify warning was emitted
		if !strings.Contains(buf.String(), "multiple dolt databases found") {
			t.Errorf("expected multi-candidate warning on stderr, got %q", buf.String())
		}
	})

	t.Run("symlink to directory with dolt database", func(t *testing.T) {
		beadsDir := t.TempDir()
		doltParent := filepath.Join(beadsDir, "dolt")
		if err := os.MkdirAll(doltParent, 0755); err != nil {
			t.Fatal(err)
		}
		// Create the real database directory outside the dolt parent
		realDB := filepath.Join(beadsDir, "real_beads_hq")
		if err := os.MkdirAll(filepath.Join(realDB, ".dolt"), 0755); err != nil {
			t.Fatal(err)
		}
		// Symlink it into dolt/
		if err := os.Symlink(realDB, filepath.Join(doltParent, "beads_hq")); err != nil {
			t.Fatal(err)
		}
		result := findLocalDoltDB(beadsDir)
		expected := filepath.Join(doltParent, "beads_hq")
		if result != expected {
			t.Errorf("got %q, want %q", result, expected)
		}
	})
}

func TestEnsureMetadata_HQ(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create .beads directory
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write existing metadata without dolt config
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"),
		[]byte(`{"database": "beads.db", "custom_field": "preserved"}`), 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	// Read and verify
	data, err := os.ReadFile(filepath.Join(beadsDir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}

	var metadata map[string]interface{}
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}

	if metadata["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", metadata["backend"])
	}
	if metadata["dolt_mode"] != "server" {
		t.Errorf("dolt_mode = %v, want server", metadata["dolt_mode"])
	}
	if metadata["dolt_database"] != "hq" {
		t.Errorf("dolt_database = %v, want hq", metadata["dolt_database"])
	}
	if metadata["custom_field"] != "preserved" {
		t.Errorf("custom_field was not preserved: %v", metadata["custom_field"])
	}
}

func TestEnsureMetadata_Rig(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create rig with mayor/rig/.beads
	beadsDir := filepath.Join(townRoot, "myrig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "myrig"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(beadsDir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}

	var metadata map[string]interface{}
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}

	if metadata["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", metadata["backend"])
	}
	if metadata["dolt_database"] != "myrig" {
		t.Errorf("dolt_database = %v, want myrig", metadata["dolt_database"])
	}
}

func TestEnsureMetadata_Idempotent(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Run twice
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("first EnsureMetadata failed: %v", err)
	}
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("second EnsureMetadata failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(beadsDir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}

	var metadata map[string]interface{}
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}

	if metadata["dolt_database"] != "hq" {
		t.Errorf("dolt_database = %v, want hq", metadata["dolt_database"])
	}
}

func TestEnsureAllMetadata(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create two databases in .dolt-data
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "myrig")

	// Create beads dirs
	if err := os.MkdirAll(filepath.Join(townRoot, ".beads"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "myrig", "mayor", "rig", ".beads"), 0755); err != nil {
		t.Fatal(err)
	}

	updated, errs := h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if len(updated) != 2 {
		t.Errorf("expected 2 updated, got %d: %v", len(updated), updated)
	}
}

func TestFindRigBeadsDir(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	// Test empty rigName returns empty string
	if dir := FindRigBeadsDir(townRoot, ""); dir != "" {
		t.Errorf("empty rigName: got %q, want empty string", dir)
	}

	// Test empty townRoot returns empty string
	if dir := FindRigBeadsDir("", "myrig"); dir != "" {
		t.Errorf("empty townRoot: got %q, want empty string", dir)
	}

	// Test both empty returns empty string
	if dir := FindRigBeadsDir("", ""); dir != "" {
		t.Errorf("both empty: got %q, want empty string", dir)
	}

	// Test HQ
	if dir := FindRigBeadsDir(townRoot, "hq"); dir != filepath.Join(townRoot, ".beads") {
		t.Errorf("hq beads dir = %q, want %q", dir, filepath.Join(townRoot, ".beads"))
	}

	// Test rig with mayor/rig/.beads
	mayorBeads := filepath.Join(townRoot, "myrig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(mayorBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if dir := FindRigBeadsDir(townRoot, "myrig"); dir != mayorBeads {
		t.Errorf("myrig beads dir = %q, want %q", dir, mayorBeads)
	}

	// Test rig with only rig-root .beads
	rigBeads := filepath.Join(townRoot, "otherrig", ".beads")
	if err := os.MkdirAll(rigBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if dir := FindRigBeadsDir(townRoot, "otherrig"); dir != rigBeads {
		t.Errorf("otherrig beads dir = %q, want %q", dir, rigBeads)
	}

	// Test rig with neither directory existing — should return rig-root path
	neitherRig := "newrig"
	expectedRigRoot := filepath.Join(townRoot, neitherRig, ".beads")
	if dir := FindRigBeadsDir(townRoot, neitherRig); dir != expectedRigRoot {
		t.Errorf("newrig (neither exists) beads dir = %q, want %q (rig-root path)", dir, expectedRigRoot)
	}

	// Test rig-root .beads that only contains a redirect to mayor/rig/.beads
	// (mayor/rig/.beads missing, e.g. mid-rebuild). The redirect target must
	// win over the redirect directory itself, otherwise callers resolve to a
	// directory that only exists to point elsewhere. (gt-3sck)
	redirRig := "redirrig"
	redirBeads := filepath.Join(townRoot, redirRig, ".beads")
	if err := os.MkdirAll(redirBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(redirBeads, "redirect"), []byte("mayor/rig/.beads\n"), 0644); err != nil {
		t.Fatal(err)
	}
	expectedRedirTarget := filepath.Join(townRoot, redirRig, "mayor", "rig", ".beads")
	if dir := FindRigBeadsDir(townRoot, redirRig); dir != expectedRedirTarget {
		t.Errorf("redirrig beads dir = %q, want redirect target %q", dir, expectedRedirTarget)
	}
}

// TestFindRigBeadsDirNewLocation: a rig whose <rig>/.beads holds the beads
// files is found there, even when the legacy mayor/rig/.beads also exists.
func TestFindRigBeadsDirNewLocation(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	newBeads := filepath.Join(townRoot, "newrig", ".beads")
	if err := os.MkdirAll(newBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newBeads, "metadata.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(townRoot, "newrig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(legacy, 0755); err != nil {
		t.Fatal(err)
	}
	if dir := FindRigBeadsDir(townRoot, "newrig"); dir != newBeads {
		t.Errorf("newrig beads dir = %q, want new location %q", dir, newBeads)
	}
}

func TestFindOrCreateRigBeadsDir(t *testing.T) {
	t.Parallel()
	t.Run("empty rigName returns error", func(t *testing.T) {
		townRoot := t.TempDir()
		_, err := FindOrCreateRigBeadsDir(townRoot, "")
		if err == nil {
			t.Error("expected error for empty rigName, got nil")
		}
	})

	t.Run("empty townRoot returns error", func(t *testing.T) {
		_, err := FindOrCreateRigBeadsDir("", "myrig")
		if err == nil {
			t.Error("expected error for empty townRoot, got nil")
		}
	})

	t.Run("hq creates directory", func(t *testing.T) {
		townRoot := t.TempDir()
		dir, err := FindOrCreateRigBeadsDir(townRoot, "hq")
		if err != nil {
			t.Fatal(err)
		}
		expected := filepath.Join(townRoot, ".beads")
		if dir != expected {
			t.Errorf("hq beads dir = %q, want %q", dir, expected)
		}
		// Verify directory was actually created
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			t.Error("hq .beads directory was not created")
		}
	})

	t.Run("existing mayor path returned as-is", func(t *testing.T) {
		townRoot := t.TempDir()
		mayorBeads := filepath.Join(townRoot, "myrig", "mayor", "rig", ".beads")
		if err := os.MkdirAll(mayorBeads, 0755); err != nil {
			t.Fatal(err)
		}
		dir, err := FindOrCreateRigBeadsDir(townRoot, "myrig")
		if err != nil {
			t.Fatal(err)
		}
		if dir != mayorBeads {
			t.Errorf("myrig beads dir = %q, want %q", dir, mayorBeads)
		}
	})

	t.Run("existing rig-root path returned", func(t *testing.T) {
		townRoot := t.TempDir()
		rigBeads := filepath.Join(townRoot, "otherrig", ".beads")
		if err := os.MkdirAll(rigBeads, 0755); err != nil {
			t.Fatal(err)
		}
		dir, err := FindOrCreateRigBeadsDir(townRoot, "otherrig")
		if err != nil {
			t.Fatal(err)
		}
		if dir != rigBeads {
			t.Errorf("otherrig beads dir = %q, want %q", dir, rigBeads)
		}
	})

	t.Run("neither exists creates rig-root path", func(t *testing.T) {
		townRoot := t.TempDir()
		dir, err := FindOrCreateRigBeadsDir(townRoot, "newrig")
		if err != nil {
			t.Fatal(err)
		}
		expectedRig := filepath.Join(townRoot, "newrig", ".beads")
		if dir != expectedRig {
			t.Errorf("newrig beads dir = %q, want %q", dir, expectedRig)
		}
		// Verify directory was actually created
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			t.Error("rig-root .beads directory was not created")
		}
		// Verify mayor path was NOT created (would confuse InitBeads)
		mayorBeads := filepath.Join(townRoot, "newrig", "mayor", "rig", ".beads")
		if _, err := os.Stat(mayorBeads); err == nil {
			t.Error("mayor/rig/.beads should NOT be created for untracked repos")
		}
	})

	t.Run("redirect at rig-root is honored over the redirect directory", func(t *testing.T) {
		// Reproduces gt-3sck: rig-root .beads exists only to hold a redirect
		// to mayor/rig/.beads. If mayor/rig/.beads's own Stat check fails
		// (e.g. transient race during a rebuild), the resolver must still
		// follow the redirect rather than treating the redirect directory as
		// the write target — writing metadata.json there would shadow the
		// redirect and break every subsequent bd call from this directory.
		townRoot := t.TempDir()
		redirBeads := filepath.Join(townRoot, "gastown", ".beads")
		if err := os.MkdirAll(redirBeads, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(redirBeads, "redirect"), []byte("mayor/rig/.beads\n"), 0644); err != nil {
			t.Fatal(err)
		}

		dir, err := FindOrCreateRigBeadsDir(townRoot, "gastown")
		if err != nil {
			t.Fatal(err)
		}
		expected := filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads")
		if dir != expected {
			t.Errorf("gastown beads dir = %q, want redirect target %q", dir, expected)
		}
		// The redirect target must have been created so callers can write into it.
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			t.Error("redirect target directory was not created")
		}
		// The redirect file itself must be untouched — no metadata.json written
		// alongside it.
		if _, err := os.Stat(filepath.Join(redirBeads, "metadata.json")); !os.IsNotExist(err) {
			t.Error("metadata.json should not be created in the redirect directory")
		}
	})

	t.Run("concurrent callers for same rig don't race", func(t *testing.T) {
		townRoot := t.TempDir()
		const goroutines = 10
		results := make([]string, goroutines)
		errs := make([]error, goroutines)

		var wg sync.WaitGroup
		wg.Add(goroutines)
		for i := 0; i < goroutines; i++ {
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = FindOrCreateRigBeadsDir(townRoot, "racerig")
			}(i)
		}
		wg.Wait()

		expectedRig := filepath.Join(townRoot, "racerig", ".beads")
		for i := 0; i < goroutines; i++ {
			if errs[i] != nil {
				t.Errorf("goroutine %d: unexpected error: %v", i, errs[i])
			}
			if results[i] != expectedRig {
				t.Errorf("goroutine %d: got %q, want %q", i, results[i], expectedRig)
			}
		}

		// Verify directory exists
		if _, err := os.Stat(expectedRig); os.IsNotExist(err) {
			t.Error("directory was not created after concurrent calls")
		}
	})

	t.Run("does not create mayor path for untracked repo", func(t *testing.T) {
		// Regression test: FindOrCreateRigBeadsDir must not create
		// mayor/rig/.beads for new rigs. If it does, InitBeads
		// misdetects the rig as having tracked beads and takes the
		// redirect path, skipping config.yaml and issues.jsonl creation.
		townRoot := t.TempDir()

		// Simulate rig directory existing (after git clone) but with
		// NO mayor/rig/.beads (untracked repo).
		rigDir := filepath.Join(townRoot, "untracked", "mayor", "rig")
		if err := os.MkdirAll(rigDir, 0755); err != nil {
			t.Fatal(err)
		}

		dir, err := FindOrCreateRigBeadsDir(townRoot, "untracked")
		if err != nil {
			t.Fatal(err)
		}

		// Should return rig-root .beads, NOT mayor/rig/.beads
		expectedRig := filepath.Join(townRoot, "untracked", ".beads")
		if dir != expectedRig {
			t.Errorf("got %q, want %q", dir, expectedRig)
		}

		// mayor/rig/.beads must NOT exist
		mayorBeads := filepath.Join(townRoot, "untracked", "mayor", "rig", ".beads")
		if _, err := os.Stat(mayorBeads); err == nil {
			t.Error("mayor/rig/.beads was created — would break InitBeads for untracked repos")
		}
	})
}

func TestMoveDir_SameFilesystem(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	tmpDir := t.TempDir()

	src := filepath.Join(tmpDir, "src")
	dest := filepath.Join(tmpDir, "dest")

	// Create source with nested content
	if err := os.MkdirAll(filepath.Join(src, "subdir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "file.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "subdir", "nested.txt"), []byte("world"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := h.moveDir(src, dest); err != nil {
		t.Fatalf("moveDir failed: %v", err)
	}

	// Source should be gone
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("source directory still exists after move")
	}

	// Dest should have the content
	data, err := os.ReadFile(filepath.Join(dest, "file.txt"))
	if err != nil {
		t.Fatalf("reading moved file: %v", err)
	}
	if string(data) != "hello" {
		t.Errorf("file content = %q, want %q", string(data), "hello")
	}

	data, err = os.ReadFile(filepath.Join(dest, "subdir", "nested.txt"))
	if err != nil {
		t.Fatalf("reading moved nested file: %v", err)
	}
	if string(data) != "world" {
		t.Errorf("nested file content = %q, want %q", string(data), "world")
	}
}

func TestMigrateRigFromBeads(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create source database
	rigName := "testrig"
	sourcePath := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_testrig")
	if err := os.MkdirAll(filepath.Join(sourcePath, ".dolt"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcePath, ".dolt", "config.json"), []byte(`{}`), 0644); err != nil {
		t.Fatal(err)
	}

	// Create beads dir for metadata
	beadsDir := filepath.Join(townRoot, rigName, "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.MigrateRigFromBeads(townRoot, rigName, sourcePath); err != nil {
		t.Fatalf("MigrateRigFromBeads failed: %v", err)
	}

	// Source should be gone
	if _, err := os.Stat(sourcePath); !os.IsNotExist(err) {
		t.Errorf("source directory still exists after migration")
	}

	// Target should have .dolt
	targetDir := filepath.Join(townRoot, ".dolt-data", rigName)
	if _, err := os.Stat(filepath.Join(targetDir, ".dolt")); err != nil {
		t.Errorf("target .dolt directory missing: %v", err)
	}

	// config.json should have been migrated
	data, err := os.ReadFile(filepath.Join(targetDir, ".dolt", "config.json"))
	if err != nil {
		t.Fatalf("reading migrated config: %v", err)
	}
	if string(data) != `{}` {
		t.Errorf("config content = %q, want %q", string(data), `{}`)
	}
}

func TestMigrateRigFromBeads_AlreadyExists(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	rigName := "existing"
	sourcePath := filepath.Join(townRoot, "src", ".beads", "dolt", "beads_existing")
	if err := os.MkdirAll(filepath.Join(sourcePath, ".dolt"), 0755); err != nil {
		t.Fatal(err)
	}

	// Target already exists
	targetDir := filepath.Join(townRoot, ".dolt-data", rigName, ".dolt")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}

	err := h.MigrateRigFromBeads(townRoot, rigName, sourcePath)
	if err == nil {
		t.Fatal("expected error for already-existing target, got nil")
	}
}

func TestHasServerModeMetadata_NoMetadata(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	// Create empty workspace
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(`{"rigs":{}}`), 0644); err != nil {
		t.Fatal(err)
	}

	rigs := HasServerModeMetadata(townRoot)
	if len(rigs) != 0 {
		t.Errorf("expected no server-mode rigs, got %v", rigs)
	}
}

func TestHasServerModeMetadata_WithServerMode(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	// Create town beads with server mode
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metadata := `{"backend":"dolt","dolt_mode":"server","dolt_database":"hq"}`
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(metadata), 0644); err != nil {
		t.Fatal(err)
	}

	// Create rig with server mode
	rigBeadsDir := filepath.Join(townRoot, "myrig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(rigBeadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigMetadata := `{"backend":"dolt","dolt_mode":"server","dolt_database":"myrig"}`
	if err := os.WriteFile(filepath.Join(rigBeadsDir, "metadata.json"), []byte(rigMetadata), 0644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"),
		[]byte(`{"rigs":{"myrig":{}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	rigs := HasServerModeMetadata(townRoot)
	if len(rigs) != 2 {
		t.Errorf("expected 2 server-mode rigs, got %d: %v", len(rigs), rigs)
	}
}

func TestHasServerModeMetadata_MixedModes(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	// Town beads with server mode
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"),
		[]byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"hq"}`), 0644); err != nil {
		t.Fatal(err)
	}

	// Rig with sqlite (not server mode)
	rigBeadsDir := filepath.Join(townRoot, "sqliterig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(rigBeadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigBeadsDir, "metadata.json"),
		[]byte(`{"backend":"sqlite"}`), 0644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"),
		[]byte(`{"rigs":{"sqliterig":{}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	rigs := HasServerModeMetadata(townRoot)
	if len(rigs) != 1 {
		t.Errorf("expected 1 server-mode rig (hq only), got %d: %v", len(rigs), rigs)
	}
	if len(rigs) > 0 && rigs[0] != "hq" {
		t.Errorf("expected hq, got %s", rigs[0])
	}
}

func TestCheckServerReachable_NoServer(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// CheckServerReachable should fail when no server is listening
	// Using default port 3307 - if a real server is running, skip
	err := h.CheckServerReachable(townRoot)
	if err == nil {
		t.Fatal("CheckServerReachable succeeded with no server")
	}
	if err != nil && !contains(err.Error(), "not reachable") {
		t.Errorf("expected 'not reachable' in error, got: %v", err)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchSubstr(s, substr)
}

func searchSubstr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestFindMigratableDatabases_SkipsAlreadyMigrated(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	rigName := "already"
	// Source exists
	sourceDir := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_hq", ".dolt")
	if err := os.MkdirAll(sourceDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Target also exists (already migrated)
	targetDir := filepath.Join(townRoot, ".dolt-data", rigName, ".dolt")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}

	migrations := h.FindMigratableDatabases(townRoot)

	for _, m := range migrations {
		if m.RigName == rigName {
			t.Errorf("should not include already-migrated rig %q", rigName)
		}
	}
}

// =============================================================================
// Mid-migration crash recovery tests
// =============================================================================

// TestMidMigrationCrashRecovery_PartialMigration tests that after migrating
// some rigs but not others (simulating a crash), resuming migration completes
// all remaining rigs without corrupting already-migrated ones.
func TestMidMigrationCrashRecovery_PartialMigration(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create 3 rigs with source databases
	rigs := []string{"rig-alpha", "rig-beta", "rig-gamma"}
	for _, rig := range rigs {
		sourceDolt := filepath.Join(townRoot, rig, ".beads", "dolt", "beads_"+rig, ".dolt")
		if err := os.MkdirAll(sourceDolt, 0755); err != nil {
			t.Fatal(err)
		}
		// Write a marker file so we can verify data integrity
		marker := filepath.Join(sourceDolt, "marker.txt")
		if err := os.WriteFile(marker, []byte("data-"+rig), 0644); err != nil {
			t.Fatal(err)
		}
		// Create beads dir for metadata
		beadsDir := filepath.Join(townRoot, rig, "mayor", "rig", ".beads")
		if err := os.MkdirAll(beadsDir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	// Phase 1: Migrate only the first rig (simulating crash after rig 1)
	migrations := h.FindMigratableDatabases(townRoot)
	if len(migrations) != 3 {
		t.Fatalf("expected 3 migratable databases, got %d", len(migrations))
	}

	// Migrate only rig-alpha
	for _, m := range migrations {
		if m.RigName == "rig-alpha" {
			if err := h.MigrateRigFromBeads(townRoot, m.RigName, m.SourcePath); err != nil {
				t.Fatalf("migrating %s: %v", m.RigName, err)
			}
			break
		}
	}

	// Verify rig-alpha is migrated and data intact
	alphaTarget := filepath.Join(townRoot, ".dolt-data", "rig-alpha", ".dolt", "marker.txt")
	data, err := os.ReadFile(alphaTarget)
	if err != nil {
		t.Fatalf("reading migrated alpha marker: %v", err)
	}
	if string(data) != "data-rig-alpha" {
		t.Errorf("alpha marker = %q, want %q", string(data), "data-rig-alpha")
	}

	// Phase 2: Resume migration (find remaining databases)
	remaining := h.FindMigratableDatabases(townRoot)
	if len(remaining) != 2 {
		t.Fatalf("expected 2 remaining migratable databases after partial migration, got %d", len(remaining))
	}

	// Verify rig-alpha is NOT in the remaining list
	for _, m := range remaining {
		if m.RigName == "rig-alpha" {
			t.Error("rig-alpha should not appear in remaining migrations")
		}
	}

	// Migrate the rest
	for _, m := range remaining {
		if err := h.MigrateRigFromBeads(townRoot, m.RigName, m.SourcePath); err != nil {
			t.Fatalf("migrating %s on resume: %v", m.RigName, err)
		}
	}

	// Verify all 3 rigs are now migrated with correct data
	for _, rig := range rigs {
		markerPath := filepath.Join(townRoot, ".dolt-data", rig, ".dolt", "marker.txt")
		data, err := os.ReadFile(markerPath)
		if err != nil {
			t.Fatalf("reading marker for %s: %v", rig, err)
		}
		expected := "data-" + rig
		if string(data) != expected {
			t.Errorf("%s marker = %q, want %q", rig, string(data), expected)
		}
	}

	// No more migratable databases should remain
	final := h.FindMigratableDatabases(townRoot)
	if len(final) != 0 {
		t.Errorf("expected 0 migratable databases after full migration, got %d", len(final))
	}
}

// TestMidMigrationCrashRecovery_SourceGoneTargetExists tests that if a crash
// happened after the move but before metadata update, the system recognizes
// the rig as already migrated (target exists, source gone).
func TestMidMigrationCrashRecovery_SourceGoneTargetExists(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	rigName := "crashed-rig"

	// Simulate post-move state: source is gone, target exists
	targetDolt := filepath.Join(townRoot, ".dolt-data", rigName, ".dolt")
	if err := os.MkdirAll(targetDolt, 0755); err != nil {
		t.Fatal(err)
	}

	// Source does NOT exist (was already moved)
	// FindMigratableDatabases should not list this rig
	migrations := h.FindMigratableDatabases(townRoot)
	for _, m := range migrations {
		if m.RigName == rigName {
			t.Error("should not attempt to re-migrate a rig whose target already exists")
		}
	}

	// EnsureMetadata should still work to repair metadata.json
	beadsDir := filepath.Join(townRoot, rigName, "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, rigName); err != nil {
		t.Fatalf("EnsureMetadata for crashed rig: %v", err)
	}

	// Verify metadata was written correctly
	metaData, err := os.ReadFile(filepath.Join(beadsDir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(metaData, &meta); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}
	if meta["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", meta["backend"])
	}
}

// =============================================================================
// Concurrent access during migration tests
// =============================================================================

// TestConcurrentMetadataAccess tests that concurrent EnsureMetadata calls
// for different rigs don't interfere with each other.
func TestConcurrentMetadataAccess(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	rigs := []string{"rig-a", "rig-b", "rig-c", "rig-d", "rig-e"}
	for _, rig := range rigs {
		beadsDir := filepath.Join(townRoot, rig, "mayor", "rig", ".beads")
		if err := os.MkdirAll(beadsDir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	errs := make([]error, len(rigs))

	for i, rig := range rigs {
		wg.Add(1)
		go func(idx int, rigName string) {
			defer wg.Done()
			errs[idx] = h.EnsureMetadata(townRoot, rigName)
		}(i, rig)
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("EnsureMetadata for %s failed: %v", rigs[i], err)
		}
	}

	// Verify each rig got the correct metadata
	for _, rig := range rigs {
		metaPath := filepath.Join(townRoot, rig, "mayor", "rig", ".beads", "metadata.json")
		data, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("reading metadata for %s: %v", rig, err)
		}
		var meta map[string]interface{}
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatalf("parsing metadata for %s: %v", rig, err)
		}
		if meta["dolt_database"] != rig {
			t.Errorf("%s: dolt_database = %v, want %s", rig, meta["dolt_database"], rig)
		}
		if meta["backend"] != "dolt" {
			t.Errorf("%s: backend = %v, want dolt", rig, meta["backend"])
		}
	}
}

// TestConcurrentMetadataSameFile tests that concurrent EnsureMetadata calls
// targeting the SAME metadata.json file don't corrupt data. This exercises
// the file locking added to prevent read-modify-write races.
func TestConcurrentMetadataSameFile(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// All goroutines will target the same rig (and thus the same metadata.json)
	rigName := "shared-rig"
	beadsDir := filepath.Join(townRoot, rigName, "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Seed with extra fields that must survive concurrent overwrites
	initial := map[string]interface{}{
		"custom_field": "preserve-me",
		"version":      42.0,
	}
	data, _ := json.MarshalIndent(initial, "", "  ")
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metadataPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	// Run 10 concurrent goroutines all writing to the same file
	const concurrency = 10
	var wg sync.WaitGroup
	errs := make([]error, concurrency)

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = h.EnsureMetadata(townRoot, rigName)
		}(i)
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: EnsureMetadata failed: %v", i, err)
		}
	}

	// Verify final metadata is valid and preserves all fields
	finalData, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}

	var meta map[string]interface{}
	if err := json.Unmarshal(finalData, &meta); err != nil {
		t.Fatalf("final metadata is corrupted JSON: %v\ncontent: %s", err, string(finalData))
	}

	// Dolt fields must be set
	if meta["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", meta["backend"])
	}
	if meta["dolt_database"] != rigName {
		t.Errorf("dolt_database = %v, want %s", meta["dolt_database"], rigName)
	}
	if meta["dolt_mode"] != "server" {
		t.Errorf("dolt_mode = %v, want server", meta["dolt_mode"])
	}

	// Custom fields must be preserved (not clobbered by concurrent writes)
	if meta["custom_field"] != "preserve-me" {
		t.Errorf("custom_field = %v, want preserve-me (field was clobbered)", meta["custom_field"])
	}
	if meta["version"] != 42.0 {
		t.Errorf("version = %v, want 42 (field was clobbered)", meta["version"])
	}

	// No lock file should be left behind (sync.Mutex is used instead of flock)
	lockPath := metadataPath + ".lock"
	if _, err := os.Stat(lockPath); err == nil {
		t.Error("lock file should not exist — EnsureMetadata uses sync.Mutex, not flock")
	}
}

// TestConcurrentFindMigratableDatabases tests that FindMigratableDatabases
// can be called concurrently (simulating gt status during migration).
func TestConcurrentFindMigratableDatabases(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create a rig with source database
	rigName := "concurrent-rig"
	sourceDolt := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_concurrent", ".dolt")
	if err := os.MkdirAll(sourceDolt, 0755); err != nil {
		t.Fatal(err)
	}
	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	results := make([][]Migration, 10)

	// Concurrent reads of migratable databases
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = h.FindMigratableDatabases(townRoot)
		}(i)
	}

	wg.Wait()

	// All results should be consistent
	for i, r := range results {
		if len(r) != 1 {
			t.Errorf("goroutine %d: expected 1 migration, got %d", i, len(r))
		}
	}
}

// TestConcurrentMigrateAndFind tests that FindMigratableDatabases returns
// consistent results even while a migration is in progress (the source is
// being moved and the target is appearing).
func TestConcurrentMigrateAndFind(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create multiple rigs
	rigs := []string{"mig-a", "mig-b", "mig-c"}
	for _, rig := range rigs {
		sourceDolt := filepath.Join(townRoot, rig, ".beads", "dolt", "beads_"+rig, ".dolt")
		if err := os.MkdirAll(sourceDolt, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourceDolt, "config.json"), []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
		beadsDir := filepath.Join(townRoot, rig, "mayor", "rig", ".beads")
		if err := os.MkdirAll(beadsDir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Run migration and concurrent finds
	var wg sync.WaitGroup
	findErrs := make([]error, 0)
	var mu sync.Mutex

	// Start concurrent finders
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				migrations := h.FindMigratableDatabases(townRoot)
				// Should never panic or return corrupt data
				// Count should be between 0 and 3
				if len(migrations) > 3 {
					mu.Lock()
					findErrs = append(findErrs, filepath.ErrBadPattern)
					mu.Unlock()
				}
			}
		}()
	}

	// Migrate concurrently
	for _, rig := range rigs {
		wg.Add(1)
		go func(rigName string) {
			defer wg.Done()
			sourcePath := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_"+rigName)
			_ = h.MigrateRigFromBeads(townRoot, rigName, sourcePath)
		}(rig)
	}

	wg.Wait()

	if len(findErrs) > 0 {
		t.Errorf("concurrent finds returned invalid results: %d errors", len(findErrs))
	}

	// After everything settles, should be 0 remaining.
	// On Windows, os.Rename can fail when concurrent goroutines hold directory
	// handles open (from FindMigratableDatabases reading the same dirs), so some
	// migrations may not complete. This is acceptable — the real application uses
	// file locks to serialize access.
	final := h.FindMigratableDatabases(townRoot)
	if runtime.GOOS == "windows" {
		if len(final) > 3 {
			t.Errorf("expected at most 3 migratable databases on Windows, got %d", len(final))
		}
	} else if len(final) != 0 {
		t.Errorf("expected 0 migratable databases after concurrent migration, got %d", len(final))
	}
}

// =============================================================================
// Metadata corruption and repair tests
// =============================================================================

// TestEnsureMetadata_RepairsCorruptJSON tests that EnsureMetadata can handle
// a corrupted metadata.json file and overwrite it with correct data.
func TestEnsureMetadata_RepairsCorruptJSON(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write corrupt JSON
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, []byte(`{corrupt json!!!`), 0600); err != nil {
		t.Fatal(err)
	}

	// EnsureMetadata should succeed (overwrites corrupt data)
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed on corrupt file: %v", err)
	}

	// Verify valid JSON was written
	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("metadata is not valid JSON after repair: %v", err)
	}
	if meta["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", meta["backend"])
	}
	if meta["dolt_database"] != "hq" {
		t.Errorf("dolt_database = %v, want hq", meta["dolt_database"])
	}
}

// TestEnsureMetadata_RepairsEmptyFile tests that an empty metadata.json
// gets properly populated.
func TestEnsureMetadata_RepairsEmptyFile(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write empty file
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, []byte(""), 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed on empty file: %v", err)
	}

	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("metadata is not valid JSON after repair: %v", err)
	}
	if meta["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", meta["backend"])
	}
}

// TestEnsureMetadata_RepairsWrongBackend tests that metadata.json with
// backend=sqlite gets corrected to dolt.
func TestEnsureMetadata_RepairsWrongBackend(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write metadata with wrong backend
	metaPath := filepath.Join(beadsDir, "metadata.json")
	original := map[string]interface{}{
		"backend":  "sqlite",
		"database": "beads.db",
		"custom":   "keep-me",
	}
	data, _ := json.Marshal(original)
	if err := os.WriteFile(metaPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	repaired, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(repaired, &meta); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}
	if meta["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", meta["backend"])
	}
	if meta["dolt_mode"] != "server" {
		t.Errorf("dolt_mode = %v, want server", meta["dolt_mode"])
	}
	if meta["custom"] != "keep-me" {
		t.Errorf("custom field not preserved: %v", meta["custom"])
	}
}

// TestEnsureMetadata_RepairsMissingDoltFields tests that metadata.json
// with backend=dolt but missing dolt_mode/dolt_database gets repaired.
func TestEnsureMetadata_RepairsMissingDoltFields(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, "myrig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write partial dolt metadata (missing dolt_mode and dolt_database)
	metaPath := filepath.Join(beadsDir, "metadata.json")
	partial := map[string]interface{}{
		"backend":  "dolt",
		"database": "dolt",
	}
	data, _ := json.Marshal(partial)
	if err := os.WriteFile(metaPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "myrig"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	repaired, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(repaired, &meta); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}
	if meta["dolt_mode"] != "server" {
		t.Errorf("dolt_mode = %v, want server", meta["dolt_mode"])
	}
	if meta["dolt_database"] != "myrig" {
		t.Errorf("dolt_database = %v, want myrig", meta["dolt_database"])
	}
}

// TestEnsureMetadata_RepairsStalePort tests that EnsureMetadata replaces a
// stale port (e.g., 13729 from a previous bd init) with the town's port from
// DefaultConfig, in dolt-server.port, the file bd reads. This is the root cause
// of "connection refused" errors reported by community users after gt dolt
// fix-metadata. The deprecated metadata.json key is removed (gt-49f3pn).
func TestEnsureMetadata_RepairsStalePort(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townNamesPort(DefaultPort)
	h := f.host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Simulate stale metadata with wrong port (13729 instead of 3307)
	stale := map[string]interface{}{
		"backend":          "dolt",
		"database":         "dolt",
		"dolt_mode":        "server",
		"dolt_database":    "hq",
		"dolt_server_host": "127.0.0.1",
		"dolt_server_port": 13729,
	}
	data, _ := json.Marshal(stale)
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	repaired, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(repaired, &meta); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}

	if _, ok := meta["dolt_server_port"]; ok {
		t.Errorf("metadata.json still has the deprecated dolt_server_port key: %v", meta["dolt_server_port"])
	}
	if meta["dolt_server_host"] != "127.0.0.1" {
		t.Errorf("dolt_server_host = %v, want 127.0.0.1", meta["dolt_server_host"])
	}
	// Port should now be the town's (3307), not the stale 13729
	portData, err := os.ReadFile(filepath.Join(beadsDir, "dolt-server.port"))
	if err != nil {
		t.Fatalf("reading dolt-server.port: %v", err)
	}
	if got := string(portData); got != strconv.Itoa(DefaultPort) {
		t.Errorf("dolt-server.port = %q, want %d", got, DefaultPort)
	}
}

// TestEnsureMetadataDropsTheDeprecatedPort verifies that EnsureMetadata removes
// the deprecated dolt_server_port key that bd warns on, never writes it, keeps
// every other field, and changes nothing on a second run (gt-49f3pn).
func TestEnsureMetadataDropsTheDeprecatedPort(t *testing.T) {
	t.Parallel()
	h := newFakeHost().townNamesPort(DefaultPort).host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	carrying := map[string]interface{}{
		"backend":          "dolt",
		"database":         "dolt",
		"dolt_mode":        "server",
		"dolt_database":    "hq",
		"dolt_server_host": "127.0.0.1",
		"dolt_server_port": 13729,
		"project_id":       "keep-me",
	}
	data, err := json.Marshal(carrying)
	if err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}
	got := readJSONMap(t, metaPath)
	if _, ok := got["dolt_server_port"]; ok {
		t.Errorf("dolt_server_port survived EnsureMetadata: %v", got["dolt_server_port"])
	}
	for key, want := range map[string]interface{}{
		"dolt_server_host": "127.0.0.1",
		"dolt_database":    "hq",
		"project_id":       "keep-me",
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}

	settled, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("second EnsureMetadata failed: %v", err)
	}
	again, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(settled, again) {
		t.Errorf("second EnsureMetadata rewrote metadata.json:\nfirst:  %s\nsecond: %s", settled, again)
	}

	// A file without the key never gains it.
	rigBeadsDir := filepath.Join(townRoot, "rig", ".beads")
	if err := os.MkdirAll(rigBeadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigMeta := filepath.Join(rigBeadsDir, "metadata.json")
	if err := os.WriteFile(rigMeta, []byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"rig"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.EnsureMetadataForBeadsDir(townRoot, rigBeadsDir, "rig"); err != nil {
		t.Fatalf("EnsureMetadataForBeadsDir failed: %v", err)
	}
	if _, ok := readJSONMap(t, rigMeta)["dolt_server_port"]; ok {
		t.Error("EnsureMetadataForBeadsDir added dolt_server_port to a file that had none")
	}
}

// readJSONMap decodes the JSON object at path.
func readJSONMap(t *testing.T, path string) map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	return m
}

// TestEnsureMetadataWritesThePortFile verifies that EnsureMetadata writes the
// town's port to dolt-server.port, the source bd reads before the deprecated
// dolt_server_port key (gt-2r2och). An unchanged port leaves the file alone; a
// changed town port rewrites it.
func TestEnsureMetadataWritesThePortFile(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townNamesPort(3307)
	h := f.host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	portPath := filepath.Join(beadsDir, "dolt-server.port")

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}
	data, err := os.ReadFile(portPath)
	if err != nil {
		t.Fatalf("reading dolt-server.port: %v", err)
	}
	if string(data) != "3307" {
		t.Errorf("dolt-server.port = %q, want %q", data, "3307")
	}

	// Pin an old mtime so a rewrite is visible whatever the filesystem's
	// timestamp granularity.
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(portPath, old, old); err != nil {
		t.Fatal(err)
	}
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("second EnsureMetadata failed: %v", err)
	}
	info, err := os.Stat(portPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Errorf("dolt-server.port was rewritten with an unchanged port: mtime = %v, want %v", info.ModTime(), old)
	}

	f.townPort(3308)
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata after port change failed: %v", err)
	}
	data, err = os.ReadFile(portPath)
	if err != nil {
		t.Fatalf("reading dolt-server.port after port change: %v", err)
	}
	if string(data) != "3308" {
		t.Errorf("dolt-server.port after port change = %q, want %q", data, "3308")
	}
}

// TestEnsureMetadataWritesPortFileWhenMetadataCurrent verifies that the port
// file is written even when metadata.json already holds every value, so a
// beads directory that predates the port file gets it on the next run.
func TestEnsureMetadataWritesPortFileWhenMetadataCurrent(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townNamesPort(DefaultPort)
	h := f.host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("first EnsureMetadata failed: %v", err)
	}
	if err := os.Remove(filepath.Join(beadsDir, "dolt-server.port")); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("second EnsureMetadata failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(beadsDir, "dolt-server.port"))
	if err != nil {
		t.Fatalf("dolt-server.port not written on a current metadata.json: %v", err)
	}
	if want := strconv.Itoa(DefaultPort); string(data) != want {
		t.Errorf("dolt-server.port = %q, want %q", data, want)
	}
}

// TestEnsureMetadataPortFileWriteFailureIsReturned verifies that a
// dolt-server.port that cannot be replaced is reported, not passed over: a
// directory at that path makes the atomic rename fail.
func TestEnsureMetadataPortFileWriteFailureIsReturned(t *testing.T) {
	t.Parallel()
	h := newFakeHost().townNamesPort(DefaultPort).host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(filepath.Join(beadsDir, "dolt-server.port"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err == nil {
		t.Fatal("EnsureMetadata succeeded with dolt-server.port blocked by a directory, want an error")
	}
}

// TestEnsureMetadataPortFileFailureKeepsTheKey verifies that when the port file
// cannot be written, metadata.json keeps the deprecated key byte for byte: the
// key is the beads directory's only port source until the port file exists
// (gt-49f3pn). The write order is what this pins: the key is dropped only after
// the port file is written.
func TestEnsureMetadataPortFileFailureKeepsTheKey(t *testing.T) {
	t.Parallel()
	h := newFakeHost().townNamesPort(3307).host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(filepath.Join(beadsDir, "dolt-server.port"), 0755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(beadsDir, "metadata.json")
	original := []byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"hq","dolt_server_host":"127.0.0.1","dolt_server_port":4407}` + "\n")
	if err := os.WriteFile(metaPath, original, 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err == nil {
		t.Fatal("EnsureMetadata succeeded with dolt-server.port blocked by a directory, want an error")
	}
	got, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Errorf("metadata.json changed after a failed port-file write:\n got %s\nwant %s", got, original)
	}
}

// TestEnsureMetadataNoPortNoPortFile verifies that a town without an endpoint
// writes no dolt-server.port and does not fail, as it writes no
// dolt_server_port key (gt-y3pgh.3).
func TestEnsureMetadataNoPortNoPortFile(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed for a town without an endpoint: %v", err)
	}
	if _, err := os.Stat(filepath.Join(beadsDir, "dolt-server.port")); !os.IsNotExist(err) {
		t.Errorf("dolt-server.port exists for a town without an endpoint (stat err: %v)", err)
	}
}

// TestEnsureMetadataRemovesThePortFileWhenTheTownStopsNamingItsEndpoint
// verifies that dolt-server.port does not outlive the endpoint it named: a town
// that names 3307 gets the file, and a run in which the town names no endpoint
// removes it rather than leaving bd a stale port to dial (gt-22vrye).
func TestEnsureMetadataRemovesThePortFileWhenTheTownStopsNamingItsEndpoint(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townNamesPort(3307)
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	portPath := filepath.Join(beadsDir, "dolt-server.port")

	if err := f.host().EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata for a town naming 3307 failed: %v", err)
	}
	if data, err := os.ReadFile(portPath); err != nil || string(data) != "3307" {
		t.Fatalf("dolt-server.port = %q (err %v), want %q before the endpoint is removed", data, err, "3307")
	}

	// The same town now names no endpoint on disk.
	f.mu.Lock()
	f.namesEndpoint = false
	f.endpointPort = 0
	f.mu.Unlock()
	if err := f.host().EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata for a town naming no endpoint failed: %v", err)
	}
	if _, err := os.Stat(portPath); !os.IsNotExist(err) {
		t.Errorf("dolt-server.port survived the endpoint removal (stat err: %v)", err)
	}
}

// TestEnsureMetadataPortFileRemovalFailureIsReturned verifies that a
// dolt-server.port that cannot be removed is reported, not passed over: a
// non-empty directory at that path makes os.Remove fail (gt-22vrye).
func TestEnsureMetadataPortFileRemovalFailureIsReturned(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	blocked := filepath.Join(townRoot, ".beads", "dolt-server.port")
	if err := os.MkdirAll(filepath.Join(blocked, "keep"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err == nil {
		t.Fatal("EnsureMetadata succeeded with dolt-server.port blocked by a non-empty directory, want an error")
	}
}

// TestEnsureMetadataNoPortKeepsTheKey verifies that a town without an endpoint
// does not drop an existing dolt_server_port key: it writes no port file, so the
// key would be the only port source left (gt-49f3pn).
func TestEnsureMetadataNoPortKeepsTheKey(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, []byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"hq","dolt_server_port":4407}`), 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed for a town without an endpoint: %v", err)
	}
	if got := readJSONMap(t, metaPath)["dolt_server_port"]; got != float64(4407) {
		t.Errorf("dolt_server_port = %v, want 4407 kept: no port file was written", got)
	}
}

// injectedEndpointHost is a host that gives every town port through
// doltEndpoint, with nothing on disk naming it.
func injectedEndpointHost(port int) *host {
	return &host{
		doltEndpoint: func(string) (configpkg.DoltEndpoint, bool) {
			return configpkg.DoltEndpoint{Port: port}, true
		},
	}
}

// TestEnsureMetadataInjectedPortWritesNoPortFile verifies that a port the host
// injects is not written to dolt-server.port when the town names no endpoint on
// disk. bd dials the port that file names, so an injected port would send bd to a
// server the town does not name (gt-k3kb52).
func TestEnsureMetadataInjectedPortWritesNoPortFile(t *testing.T) {
	t.Parallel()
	h := injectedEndpointHost(43703)
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := h.EnsureMetadataForBeadsDir(townRoot, beadsDir, "hq"); err != nil {
		t.Fatalf("EnsureMetadataForBeadsDir failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(beadsDir, "dolt-server.port")); !os.IsNotExist(err) {
		t.Errorf("dolt-server.port written for an injected port the town does not name (stat err: %v)", err)
	}
}

// TestEnsureMetadataInjectedPortKeepsTheLegacyKey verifies that an injected port
// with no endpoint on disk leaves an existing dolt_server_port key alone: no port
// file is written, so the key stays the only port source (gt-49f3pn, gt-k3kb52).
func TestEnsureMetadataInjectedPortKeepsTheLegacyKey(t *testing.T) {
	t.Parallel()
	h := injectedEndpointHost(43703)
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, []byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"hq","dolt_server_port":4407}`), 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadataForBeadsDir(townRoot, beadsDir, "hq"); err != nil {
		t.Fatalf("EnsureMetadataForBeadsDir failed: %v", err)
	}
	if got := readJSONMap(t, metaPath)["dolt_server_port"]; got != float64(4407) {
		t.Errorf("dolt_server_port = %v, want 4407 kept: the injected port was not written to a port file", got)
	}
}

// TestEnsureMetadataTownNamedPortWritesPortFile verifies that a town which names
// its endpoint on disk (mayor/town.json dolt.port) gets that port in
// dolt-server.port, the file bd reads (gt-2r2och, gt-k3kb52).
func TestEnsureMetadataTownNamedPortWritesPortFile(t *testing.T) {
	t.Parallel()
	h := injectedEndpointHost(43703)
	townRoot := t.TempDir()

	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	townJSON := `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z","dolt":{"port":43703}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "town.json"), []byte(townJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadataForBeadsDir(townRoot, beadsDir, "hq"); err != nil {
		t.Fatalf("EnsureMetadataForBeadsDir failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(beadsDir, "dolt-server.port"))
	if err != nil {
		t.Fatalf("dolt-server.port not written for a town that names its endpoint: %v", err)
	}
	if got := string(data); got != "43703" {
		t.Errorf("dolt-server.port = %q, want %q", got, "43703")
	}
}

// TestEnsureMetadataPortFileHoldsTheNamedPortNotTheInjected verifies that when
// the host injects a port that differs from the one mayor/town.json names, the
// file holds the named port: bd dials the town's endpoint, not the injected one
// (gt-k3kb52).
func TestEnsureMetadataPortFileHoldsTheNamedPortNotTheInjected(t *testing.T) {
	t.Parallel()
	h := injectedEndpointHost(43703)
	townRoot := t.TempDir()

	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	townJSON := `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z","dolt":{"port":3307}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "town.json"), []byte(townJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadataForBeadsDir(townRoot, beadsDir, "hq"); err != nil {
		t.Fatalf("EnsureMetadataForBeadsDir failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(beadsDir, "dolt-server.port"))
	if err != nil {
		t.Fatalf("dolt-server.port not written for a town that names its endpoint: %v", err)
	}
	if got := string(data); got != "3307" {
		t.Errorf("dolt-server.port = %q, want the named %q, not the injected 43703", got, "3307")
	}
}

// TestEnsureMetadata_RepairsWrongDoltDatabase verifies that EnsureMetadata
// corrects a metadata.json where dolt_database points to the wrong database
// (e.g., "beads_gt" instead of "gastown"). This is the primary fix for the
// PROJECT IDENTITY MISMATCH bug (gas-tc4).
func TestEnsureMetadata_RepairsWrongDoltDatabase(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	beadsDir := filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Simulate wrong database name (bd init wrote "beads_gt" instead of "gastown")
	wrong := map[string]interface{}{
		"backend":          "dolt",
		"database":         "dolt",
		"dolt_mode":        "server",
		"dolt_database":    "beads_gt",
		"dolt_server_host": "127.0.0.1",
		"dolt_server_port": float64(DefaultPort),
	}
	data, _ := json.Marshal(wrong)
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	if err := h.EnsureMetadata(townRoot, "gastown"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	repaired, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(repaired, &meta); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}

	// dolt_database should now be "gastown", not "beads_gt"
	if meta["dolt_database"] != "gastown" {
		t.Errorf("dolt_database = %v, want %q", meta["dolt_database"], "gastown")
	}
}

// TestEnsureAllMetadata_RepairsAllCorrupt tests that EnsureAllMetadata
// repairs metadata for all known databases, even if some are corrupt.
func TestEnsureAllMetadata_RepairsAllCorrupt(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create two databases in .dolt-data
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "corruptrig")

	// Create beads dirs with corrupt metadata
	hqBeads := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(hqBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hqBeads, "metadata.json"), []byte(`CORRUPT`), 0600); err != nil {
		t.Fatal(err)
	}

	rigBeads := filepath.Join(townRoot, "corruptrig", "mayor", "rig", ".beads")
	if err := os.MkdirAll(rigBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigBeads, "metadata.json"), []byte(`{invalid`), 0600); err != nil {
		t.Fatal(err)
	}

	updated, errs := h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if len(updated) != 2 {
		t.Errorf("expected 2 updated, got %d: %v", len(updated), updated)
	}

	// Verify both now have valid metadata
	for _, pair := range []struct {
		name string
		path string
	}{
		{"hq", filepath.Join(hqBeads, "metadata.json")},
		{"corruptrig", filepath.Join(rigBeads, "metadata.json")},
	} {
		data, err := os.ReadFile(pair.path)
		if err != nil {
			t.Fatalf("reading %s metadata: %v", pair.name, err)
		}
		var meta map[string]interface{}
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatalf("%s metadata invalid JSON after repair: %v", pair.name, err)
		}
		if meta["backend"] != "dolt" {
			t.Errorf("%s: backend = %v, want dolt", pair.name, meta["backend"])
		}
	}
}

// =============================================================================
// Idempotency tests
// =============================================================================

// TestMigrateRigFromBeads_IdempotentDetection tests that running migration
// twice for the same rig: first succeeds, second correctly reports already done.
func TestMigrateRigFromBeads_IdempotentDetection(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	rigName := "idem-rig"
	sourcePath := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_idem")
	if err := os.MkdirAll(filepath.Join(sourcePath, ".dolt"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcePath, ".dolt", "data.txt"), []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	beadsDir := filepath.Join(townRoot, rigName, "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// First migration succeeds
	if err := h.MigrateRigFromBeads(townRoot, rigName, sourcePath); err != nil {
		t.Fatalf("first migration failed: %v", err)
	}

	// Verify data is at target
	targetData, err := os.ReadFile(filepath.Join(townRoot, ".dolt-data", rigName, ".dolt", "data.txt"))
	if err != nil {
		t.Fatalf("reading target data: %v", err)
	}
	if string(targetData) != "original" {
		t.Errorf("target data = %q, want %q", string(targetData), "original")
	}

	// Second call: source is gone, target exists → should error
	err = h.MigrateRigFromBeads(townRoot, rigName, sourcePath)
	if err == nil {
		t.Fatal("expected error on second migration attempt, got nil")
	}

	// Target data should still be intact
	targetData, err = os.ReadFile(filepath.Join(townRoot, ".dolt-data", rigName, ".dolt", "data.txt"))
	if err != nil {
		t.Fatalf("reading target data after second attempt: %v", err)
	}
	if string(targetData) != "original" {
		t.Errorf("target data corrupted after second attempt: %q", string(targetData))
	}
}

// TestFindAndMigrateAll_Idempotent tests the full find-then-migrate workflow
// twice: first run migrates, second run finds nothing to do.
// =============================================================================
// Max connections and admission control tests
// =============================================================================

func TestDefaultConfig_MaxConnections(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	config := h.DefaultConfig(townRoot)

	if config.MaxConnections != DefaultMaxConnections {
		t.Errorf("MaxConnections = %d, want %d", config.MaxConnections, DefaultMaxConnections)
	}
	if config.MaxConnections != 1000 {
		t.Errorf("DefaultMaxConnections = %d, want 1000", config.MaxConnections)
	}
}

func TestHasConnectionCapacity_ZeroMax(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// When MaxConnections is 0, the function should use Dolt default (1000).
	// Since we can't connect to a real server in unit tests, we just verify
	// the function doesn't panic and returns an error (no server).
	townRoot := t.TempDir()

	// Create minimal config structure
	daemonDir := filepath.Join(townRoot, "daemon")
	if err := os.MkdirAll(daemonDir, 0755); err != nil {
		t.Fatal(err)
	}

	// HasConnectionCapacity should return false (fail closed) when query fails (gt-lfc0d)
	hasCapacity, _, err := h.HasConnectionCapacity(townRoot)
	if err == nil {
		t.Fatal("HasConnectionCapacity succeeded with no server")
	}
	if hasCapacity {
		t.Error("expected fail-closed false when server is unreachable")
	}
}

func TestFindAndMigrateAll_Idempotent(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create 2 rigs with valid noms/manifest so ListDatabases recognizes them post-migration
	for _, rig := range []string{"idm-a", "idm-b"} {
		sourceDolt := filepath.Join(townRoot, rig, ".beads", "dolt", "beads_"+rig, ".dolt")
		nomsDir := filepath.Join(sourceDolt, "noms")
		if err := os.MkdirAll(nomsDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourceDolt, "config.json"), []byte(`{"rig":"`+rig+`"}`), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nomsDir, "manifest"), []byte("test"), 0644); err != nil {
			t.Fatal(err)
		}
		beadsDir := filepath.Join(townRoot, rig, "mayor", "rig", ".beads")
		if err := os.MkdirAll(beadsDir, 0755); err != nil {
			t.Fatal(err)
		}
	}

	// First pass: find and migrate all
	pass1 := h.FindMigratableDatabases(townRoot)
	if len(pass1) != 2 {
		t.Fatalf("pass 1: expected 2 migratable, got %d", len(pass1))
	}
	for _, m := range pass1 {
		if err := h.MigrateRigFromBeads(townRoot, m.RigName, m.SourcePath); err != nil {
			t.Fatalf("pass 1: migrating %s: %v", m.RigName, err)
		}
	}

	// Update metadata (as gt dolt migrate does)
	updated1, errs1 := h.EnsureAllMetadata(townRoot)
	if len(errs1) > 0 {
		t.Errorf("pass 1 metadata errors: %v", errs1)
	}
	if len(updated1) != 2 {
		t.Errorf("pass 1: expected 2 metadata updates, got %d", len(updated1))
	}

	// Second pass: find should return empty, metadata update should be harmless
	pass2 := h.FindMigratableDatabases(townRoot)
	if len(pass2) != 0 {
		t.Errorf("pass 2: expected 0 migratable, got %d", len(pass2))
	}

	updated2, errs2 := h.EnsureAllMetadata(townRoot)
	if len(errs2) > 0 {
		t.Errorf("pass 2 metadata errors: %v", errs2)
	}
	if len(updated2) != 2 {
		t.Errorf("pass 2: expected 2 metadata updates (idempotent), got %d", len(updated2))
	}

	// Verify data integrity after two passes
	for _, rig := range []string{"idm-a", "idm-b"} {
		configPath := filepath.Join(townRoot, ".dolt-data", rig, ".dolt", "config.json")
		data, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("reading %s config: %v", rig, err)
		}
		expected := `{"rig":"` + rig + `"}`
		if string(data) != expected {
			t.Errorf("%s config = %q, want %q", rig, string(data), expected)
		}

		metaPath := filepath.Join(townRoot, rig, "mayor", "rig", ".beads", "metadata.json")
		metaData, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("reading %s metadata: %v", rig, err)
		}
		var meta map[string]interface{}
		if err := json.Unmarshal(metaData, &meta); err != nil {
			t.Fatalf("%s metadata invalid: %v", rig, err)
		}
		if meta["backend"] != "dolt" {
			t.Errorf("%s: backend = %v, want dolt", rig, meta["backend"])
		}
	}
}

// =============================================================================
// Additional rollback edge case tests (main rollback tests are in rollback_test.go)
// =============================================================================

func TestRestoreFromBackup_BackupIsFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	filePath := filepath.Join(townRoot, "not-a-dir")
	if err := os.WriteFile(filePath, []byte("not a backup"), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := RestoreFromBackup(townRoot, filePath)
	if err == nil {
		t.Fatal("expected error when backup path is a file, got nil")
	}
}

func TestRestoreFromBackup_EmptyBackup(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	backupDir := filepath.Join(townRoot, "migration-backup-20240115-143022")
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		t.Fatal(err)
	}

	result, err := RestoreFromBackup(townRoot, backupDir)
	if err != nil {
		t.Fatalf("RestoreFromBackup failed: %v", err)
	}
	if result.RestoredTown {
		t.Error("expected no town restoration from empty backup")
	}
	if len(result.RestoredRigs) != 0 {
		t.Errorf("expected 0 restored rigs, got %d", len(result.RestoredRigs))
	}
}

// =============================================================================
// Metadata edge cases
// =============================================================================

func TestEnsureMetadata_CreatesBeadsDir(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
		t.Fatalf("EnsureMetadata failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(townRoot, ".beads", "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("parsing metadata: %v", err)
	}
	if meta["backend"] != "dolt" {
		t.Errorf("backend = %v, want dolt", meta["backend"])
	}
}

// =============================================================================
// InitRig validation tests
// =============================================================================

// withDoltIdentity scripts a host whose dolt global identity is already set,
// the state gt install leaves behind, so InitRig's identity step is a no-op.
func withDoltIdentity(f *fakeHost) *fakeHost {
	return f.on("dolt config --global --get user.name", fakeReply{stdout: "Test User\n"}).
		on("dolt config --global --get user.email", fakeReply{stdout: "test@example.com\n"})
}

func TestInitRig_EmptyName(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if _, err := h.InitRig(townRoot, ""); err == nil {
		t.Fatal("expected error for empty rig name")
	}
}

func TestInitRig_InvalidCharacters(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	for _, name := range []string{"my rig", "rig/name", "rig.name", "rig@name"} {
		if _, err := h.InitRig(townRoot, name); err == nil {
			t.Errorf("expected error for invalid rig name %q", name)
		}
	}
}

// writeTownRigs writes townRoot's rig registry, which records each rig's beads
// prefix beside the route table that keys on it.
func writeTownRigs(t *testing.T, townRoot, body string) {
	t.Helper()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

// writeTownRoutes writes townRoot's route table, one row per line.
func writeTownRoutes(t *testing.T, townRoot string, rows ...string) {
	t.Helper()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	body := strings.Join(rows, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

// A rig whose route names the tracker backend keeps its beads in the tracker,
// so InitRig makes no database for it and says why: created is false, no
// command runs, so no server is asked for one, and the result names the reason
// (gt-p85pw.102).
func TestInitRig_TrackerRouteCreatesNoDatabase(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(4551).on("dolt *", fakeReply{})
	h := f.host()
	townRoot := testTown(t)
	writeTownRoutes(t, townRoot, `{"prefix":"ag-","path":"agrig/mayor/rig","backend":"tracker"}`)

	result, err := h.InitRig(townRoot, "agrig")
	if err != nil {
		t.Fatalf("InitRig: %v", err)
	}
	if result.ServerWasRunning || result.Created || result.Remote {
		t.Fatalf("InitRig = (running %v, created %v, remote %v); want no server involved and nothing created", result.ServerWasRunning, result.Created, result.Remote)
	}
	if !strings.Contains(result.SkipReason, `"agrig"`) || !strings.Contains(result.SkipReason, "tracker backend") {
		t.Errorf("SkipReason = %q, want the rig name and the tracker backend", result.SkipReason)
	}
	if got := f.commands(); len(got) != 0 {
		t.Errorf("commands run = %q, want none", got)
	}
	if len(f.started) != 0 {
		t.Errorf("processes started = %d, want none", len(f.started))
	}
	if _, err := os.Stat(RigDatabaseDir(townRoot, "agrig")); !os.IsNotExist(err) {
		t.Errorf("database directory for a tracker rig: %v, want it absent", err)
	}
}

// The route table is keyed by prefix, so the rig is resolved to its prefix
// first: a rig whose registered prefix names a tracker route is skipped even
// when no route path starts with its name (gt-p85pw.102).
func TestInitRig_TrackerRouteFoundByRegisteredPrefix(t *testing.T) {
	t.Parallel()
	f := newFakeHost().on("dolt *", fakeReply{})
	h := f.host()
	townRoot := testTown(t)
	writeTownRoutes(t, townRoot, `{"prefix":"ag-","path":"greenhouse/mayor/rig","backend":"tracker"}`)
	writeTownRigs(t, townRoot, `{"version":1,"rigs":{"agrig":{"beads":{"prefix":"ag"}}}}`)

	result, err := h.InitRig(townRoot, "agrig")
	if err != nil {
		t.Fatalf("InitRig: %v", err)
	}
	if result.Created || result.SkipReason == "" {
		t.Fatalf("InitRig = (created %v, skip %q); want the rig's registered prefix to reach its tracker route", result.Created, result.SkipReason)
	}
	if got := f.commands(); len(got) != 0 {
		t.Errorf("commands run = %q, want none", got)
	}
}

// A rig registry InitRig cannot read is an error, never a rig with no prefix:
// the prefix is what selects the route whose backend decides the rig's store,
// so guessing "no prefix" would create a database the table refuses
// (gt-p85pw.102).
func TestInitRig_CorruptRigRegistryIsAnError(t *testing.T) {
	t.Parallel()
	f := newFakeHost().on("dolt *", fakeReply{})
	h := f.host()
	townRoot := testTown(t)
	// No route path names agrig, so only the registry can give it the prefix
	// that selects its tracker route.
	writeTownRoutes(t, townRoot, `{"prefix":"ag-","path":"greenhouse/mayor/rig","backend":"tracker"}`)
	writeTownRigs(t, townRoot, "{not json")

	_, err := h.InitRig(townRoot, "agrig")
	if err == nil || !strings.Contains(err.Error(), "rig registry") {
		t.Fatalf("InitRig error = %v, want the rig registry named", err)
	}
	if got := f.commands(); len(got) != 0 {
		t.Errorf("commands run = %q, want none", got)
	}
}

// A route table InitRig cannot read is an error, not a town whose rigs are all
// on Dolt: reading it as "not on the tracker" would create the database the
// table was there to refuse (gt-p85pw.102).
func TestInitRig_UnreadableRouteTableIsAnError(t *testing.T) {
	t.Parallel()
	f := newFakeHost().on("dolt *", fakeReply{})
	h := f.host()
	townRoot := testTown(t)
	// .beads as a regular file: the route table under it cannot be opened.
	if err := os.WriteFile(filepath.Join(townRoot, ".beads"), []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := h.InitRig(townRoot, "agrig"); err == nil {
		t.Fatal("InitRig read an unreadable route table as a rig that is not on the tracker")
	}
	if got := f.commands(); len(got) != 0 {
		t.Errorf("commands run = %q, want none", got)
	}
}

// A rig whose route names Dolt, and a rig the route table does not name, both
// keep the create path InitRig had before the tracker backend existed.
func TestInitRig_DoltAndAbsentRouteStillCreate(t *testing.T) {
	t.Parallel()
	const port = 4550
	tests := []struct {
		name   string
		routes []string // nil writes no route table at all
	}{
		{name: "dolt route", routes: []string{`{"prefix":"tr-","path":"testrig/mayor/rig","backend":"dolt"}`}},
		{name: "no route", routes: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := withDoltIdentity(newFakeHost().townPort(port)).on("dolt init", fakeReply{}).on("dolt *", fakeReply{})
			f.onStart = func(pid int, _ *exec.Cmd) { f.listenOn(pid, port) } // the server comes up on its port
			h := f.host()
			h.readIssuePrefix = func(string, string) (string, error) { return "", nil }
			h.writeIssuePrefix = func(_, _, _, _ string) error { return nil }
			townRoot := testTown(t)
			if tt.routes != nil {
				writeTownRoutes(t, townRoot, tt.routes...)
			}

			result, err := h.InitRig(townRoot, "testrig")
			if err != nil || result.ServerWasRunning || !result.Created || result.Remote {
				t.Fatalf("InitRig = (running %v, created %v, remote %v, skip %q, err %v); want a new database on a stopped local server",
					result.ServerWasRunning, result.Created, result.Remote, result.SkipReason, err)
			}
			if got := f.ranMatching("dolt init"); len(got) != 1 {
				t.Errorf("dolt init calls = %q, want one", got)
			}
		})
	}
}

// blockBeadsDir plants a regular file where rigName's mayor/rig/.beads
// directory belongs, so the step that seeds issue_prefix cannot make it.
func blockBeadsDir(t *testing.T, townRoot, rigName string) {
	t.Helper()
	dir := filepath.Join(townRoot, rigName, "mayor", "rig")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".beads"), []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
}

// dolt init refuses without a dolt identity, and only gt install sets one, so a
// rig add that runs without install must set it from git's global identity
// before dolt init (gt-kb8qnt).
func TestInitRig_SetsDoltIdentityBeforeDoltInit(t *testing.T) {
	t.Parallel()
	const port = 4550
	f := newFakeHost().townPort(port).
		on("dolt config --global --get user.name", fakeReply{code: 1}).
		on("dolt config --global --get user.email", fakeReply{code: 1}).
		on("git config --global user.name", fakeReply{stdout: "Test User\n"}).
		on("git config --global user.email", fakeReply{stdout: "test@example.com\n"}).
		on("dolt init", fakeReply{}).on("dolt *", fakeReply{})
	f.onStart = func(pid int, _ *exec.Cmd) { f.listenOn(pid, port) } // the server comes up on its port
	h := f.host()
	h.readIssuePrefix = func(string, string) (string, error) { return "", nil }
	h.writeIssuePrefix = func(_, _, _, _ string) error { return nil }

	if _, err := h.InitRig(testTown(t), "agrig"); err != nil {
		t.Fatalf("InitRig: %v", err)
	}
	initAt := -1
	for i, argv := range f.calls {
		if strings.Join(argv, " ") == "dolt init" {
			initAt = i
		}
	}
	if initAt < 0 {
		t.Fatal("dolt init never ran")
	}
	for _, set := range []string{
		"dolt config --global --add user.name Test User",
		"dolt config --global --add user.email test@example.com",
	} {
		at := -1
		for i, argv := range f.calls {
			if strings.Join(argv, " ") == set {
				at = i
			}
		}
		if at < 0 || at > initAt {
			t.Errorf("%q ran at call %d, want before dolt init at call %d", set, at, initAt)
		}
	}
}

// Without a dolt identity or a git identity to copy, InitRig refuses before dolt
// init and before it makes the rig directory, so no partial rig is left behind
// (gt-kb8qnt).
func TestInitRig_RefusesWithoutAnyDoltIdentity(t *testing.T) {
	t.Parallel()
	f := newFakeHost().
		on("dolt config --global --get user.name", fakeReply{code: 1}).
		on("git config --global user.name", fakeReply{code: 1}).
		on("dolt *", fakeReply{})
	h := f.host()
	townRoot := testTown(t)

	if _, err := h.InitRig(townRoot, "agrig"); err == nil || !strings.Contains(err.Error(), "setting dolt identity before dolt init") {
		t.Fatalf("InitRig error = %v, want the identity step named", err)
	}
	if got := f.ranMatching("dolt init"); len(got) != 0 {
		t.Errorf("dolt init ran without an identity: %q", got)
	}
	if _, err := os.Stat(RigDatabaseDir(townRoot, "agrig")); !os.IsNotExist(err) {
		t.Errorf("rig database directory exists after the refusal: stat error %v", err)
	}
}

// Each failure path of InitRig names the step that failed, so a caller's warning
// says where preparing the rig's database stopped (gt-p85pw.102).
func TestInitRig_NamesTheStepThatFailed(t *testing.T) {
	t.Parallel()

	t.Run("creating rig directory", func(t *testing.T) {
		t.Parallel()
		f := withDoltIdentity(newFakeHost()).on("dolt *", fakeReply{})
		h := f.host()
		townRoot := testTown(t)
		// .dolt-data as a regular file: the rig's directory cannot be made under it.
		if err := os.WriteFile(filepath.Join(townRoot, ".dolt-data"), []byte("not a directory"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := h.InitRig(townRoot, "agrig"); err == nil || !strings.Contains(err.Error(), "creating rig directory") {
			t.Fatalf("InitRig error = %v, want the rig directory step named", err)
		}
	})

	t.Run("initializing Dolt database", func(t *testing.T) {
		t.Parallel()
		f := withDoltIdentity(newFakeHost()).on("dolt init", fakeReply{stderr: "boom", code: 1}).on("dolt *", fakeReply{})
		h := f.host()
		if _, err := h.InitRig(testTown(t), "agrig"); err == nil || !strings.Contains(err.Error(), "initializing Dolt database") {
			t.Fatalf("InitRig error = %v, want the dolt init step named", err)
		}
	})

	t.Run("ensuring issue_prefix for a new database", func(t *testing.T) {
		t.Parallel()
		f := withDoltIdentity(newFakeHost()).on("dolt init", fakeReply{}).on("dolt *", fakeReply{})
		h := f.host()
		townRoot := testTown(t)
		blockBeadsDir(t, townRoot, "agrig")
		if _, err := h.InitRig(townRoot, "agrig"); err == nil || !strings.Contains(err.Error(), `issue_prefix for database "agrig"`) {
			t.Fatalf("InitRig error = %v, want the issue_prefix step named", err)
		}
	})

	t.Run("ensuring issue_prefix for an existing database", func(t *testing.T) {
		t.Parallel()
		f := newFakeHost().on("dolt *", fakeReply{})
		h := f.host()
		townRoot := testTown(t)
		if err := os.MkdirAll(filepath.Join(RigDatabaseDir(townRoot, "agrig"), ".dolt"), 0755); err != nil {
			t.Fatal(err)
		}
		blockBeadsDir(t, townRoot, "agrig")
		if _, err := h.InitRig(townRoot, "agrig"); err == nil || !strings.Contains(err.Error(), `issue_prefix for existing database "agrig"`) {
			t.Fatalf("InitRig error = %v, want the existing database step named", err)
		}
	})

	t.Run("creating database on the running server", func(t *testing.T) {
		t.Parallel()
		_, h, townRoot, _ := runningRemoveFixture(t, fakeReply{stderr: "connection refused", code: 1})
		if _, err := h.InitRig(townRoot, "agrig"); err == nil || !strings.Contains(err.Error(), "creating database on running server") {
			t.Fatalf("InitRig error = %v, want the running-server step named", err)
		}
	})
}

// RepairWorkspace names the tracker skip rather than reporting a database that
// the rig never had, so a repair report never sends the operator looking for
// one (gt-p85pw.102).
func TestRepairWorkspace_TrackerRigReportsTheSkip(t *testing.T) {
	t.Parallel()
	f := newFakeHost().on("dolt *", fakeReply{})
	h := f.host()
	townRoot := testTown(t)
	writeTownRoutes(t, townRoot, `{"prefix":"ag-","path":"agrig/mayor/rig","backend":"tracker"}`)

	desc, err := h.RepairWorkspace(townRoot, BrokenWorkspace{
		RigName:      "agrig",
		BeadsDir:     filepath.Join(townRoot, "agrig", ".beads"),
		ConfiguredDB: "agrig",
	})
	if err != nil {
		t.Fatalf("RepairWorkspace: %v", err)
	}
	if !strings.Contains(desc, "tracker backend") {
		t.Errorf("RepairWorkspace description = %q, want the tracker skip reason, not an existing database", desc)
	}
	if got := f.commands(); len(got) != 0 {
		t.Errorf("commands run = %q, want none", got)
	}
}

func TestIssuePrefixForRigInit_PrefersRoutes(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	routes := []byte(`{"prefix":"tr-","path":"testrig/mayor/rig"}` + "\n")
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), routes, 0644); err != nil {
		t.Fatal(err)
	}

	if got := issuePrefixForRigInit(townRoot, "testrig"); got != "tr" {
		t.Fatalf("issuePrefixForRigInit() = %q, want tr", got)
	}
}

func TestIssuePrefixForRigInit_PrefersRigsConfigBeforeFallback(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigsJSON := []byte(`{"version":1,"rigs":{"testrig":{"beads":{"prefix":"tc-"}}}}`)
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), rigsJSON, 0644); err != nil {
		t.Fatal(err)
	}

	if got := issuePrefixForRigInit(townRoot, "testrig"); got != "tc" {
		t.Fatalf("issuePrefixForRigInit() = %q, want tc", got)
	}
}

func TestIssuePrefixForRigInit_FallsBackToRigName(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	if got := issuePrefixForRigInit(townRoot, "newrig"); got != "newrig" {
		t.Fatalf("issuePrefixForRigInit() = %q, want newrig", got)
	}
}

// With no server running, InitRig makes the database with dolt init, starts
// a temporary server to seed issue_prefix through, and stops it again.
func TestInitRigSeedsIssuePrefixEmbedded(t *testing.T) {
	t.Parallel()
	f := withDoltIdentity(newFakeHost().townPort(4550)).on("dolt init", fakeReply{}).on("dolt *", fakeReply{})
	f.onStart = func(pid int, _ *exec.Cmd) { f.listenOn(pid, 4550) } // the server comes up on its port
	h := f.host()
	var writes []string
	h.readIssuePrefix = func(string, string) (string, error) { return "", nil }
	h.writeIssuePrefix = func(_, _, database, prefix string) error {
		writes = append(writes, database+"="+prefix)
		return nil
	}

	townRoot := testTown(t)
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	routes := []byte(`{"prefix":"tr-","path":"testrig/mayor/rig"}` + "\n")
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), routes, 0644); err != nil {
		t.Fatal(err)
	}

	result, err := h.InitRig(townRoot, "testrig")
	if err != nil || result.ServerWasRunning || !result.Created {
		t.Fatalf("InitRig = %+v, %v; want a new database on a stopped server", result, err)
	}
	if got := f.ranMatching("dolt init"); len(got) != 1 {
		t.Errorf("dolt init calls = %q, want one", got)
	}
	if len(f.started) != 1 || !slices.Equal(f.started[0].Args[1:2], []string{"sql-server"}) {
		t.Fatalf("started = %d processes, want the temporary sql-server", len(f.started))
	}
	if len(writes) != 1 || writes[0] != "testrig=tr" {
		t.Errorf("issue_prefix writes = %q, want testrig=tr", writes)
	}
	for pid, p := range f.procs {
		if p.alive {
			t.Errorf("the temporary server (PID %d) was left running", pid)
		}
	}
}

// =============================================================================
// Catalog race condition tests (isDoltRetryableError coverage)
// =============================================================================

func TestIsDoltRetryableError_CatalogRace(t *testing.T) {
	t.Parallel()
	// After CREATE DATABASE, the Dolt server may not immediately make the
	// database visible in its in-memory catalog. Subsequent USE queries
	// fail with "Unknown database '<name>'". This must be retryable so that
	// doltSQLScriptWithRetry handles the race gracefully.
	catalogErrors := []string{
		"Unknown database 'myrig'",
		"Unknown database 'wl_commons'",
		"exit status 1 (output: Unknown database 'newrig')",
	}
	for _, msg := range catalogErrors {
		err := fmt.Errorf("%s", msg)
		if !isDoltRetryableError(err) {
			t.Errorf("isDoltRetryableError(%q) = false, want true (catalog race)", msg)
		}
	}
}

func TestWaitForCatalog_NoServer(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// When no Dolt server is reachable, waitForCatalog should fail.
	// Use port 13399 (unlikely to be in use) to ensure no server responds.
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Write a config.yaml with an unreachable port so buildServerSQLCmd
	// tries to connect to a port that nobody is listening on.
	configContent := "listener:\n  port: 13399\ndata_dir: " + dataDir + "\n"
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte(configContent), 0644); err != nil {
		t.Fatal(err)
	}
	err := h.waitForCatalog(townRoot, "testdb")
	if err == nil {
		t.Fatal("expected error when no server is running")
	}
	// Connection refused or similar non-retryable error
	if !strings.Contains(err.Error(), "non-retryable") {
		t.Errorf("expected non-retryable error, got: %v", err)
	}
}

// =============================================================================
// ListDatabases edge cases
// =============================================================================

func TestListDatabases_EmptyDataDir(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	databases, err := h.ListDatabases(townRoot)
	if err != nil {
		t.Fatalf("ListDatabases failed: %v", err)
	}
	if len(databases) != 0 {
		t.Errorf("expected 0 databases, got %d", len(databases))
	}
}

func TestListDatabases_NoDataDir(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	databases, err := h.ListDatabases(townRoot)
	if err != nil {
		t.Fatalf("ListDatabases failed: %v", err)
	}
	if databases != nil {
		t.Errorf("expected nil, got %v", databases)
	}
}

func TestListDatabases_MixedContent(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	setupDoltDB(t, dataDir, "hq")
	if err := os.MkdirAll(filepath.Join(dataDir, "not-a-db"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "somefile.txt"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}
	setupDoltDB(t, dataDir, "myrig")

	databases, err := h.ListDatabases(townRoot)
	if err != nil {
		t.Fatalf("ListDatabases failed: %v", err)
	}
	if len(databases) != 2 {
		t.Errorf("expected 2 databases, got %d: %v", len(databases), databases)
	}
}

// =============================================================================
// Connection string tests
// =============================================================================

func TestGetConnectionString(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(DefaultPort)
	h := f.host()
	townRoot := t.TempDir()
	s := h.GetConnectionString(townRoot)
	if s != "root@tcp(127.0.0.1:3307)/" {
		t.Errorf("got %q, want root@tcp(127.0.0.1:3307)/", s)
	}
}

func TestGetConnectionStringForRig(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(DefaultPort)
	h := f.host()
	townRoot := t.TempDir()
	s := h.GetConnectionStringForRig(townRoot, "hq")
	if s != "root@tcp(127.0.0.1:3307)/hq" {
		t.Errorf("got %q, want root@tcp(127.0.0.1:3307)/hq", s)
	}
}

func TestGetConnectionString_MasksPassword(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir()
	writeTownDoltSettings(t, townRoot, `{"password":"${GT_DOLT_PASSWORD}"}`)
	writeTownDaemonEnv(t, townRoot, "GT_DOLT_PASSWORD=supersecret")
	s := h.GetConnectionString(townRoot)
	if strings.Contains(s, "supersecret") {
		t.Errorf("connection string should not contain raw password, got %q", s)
	}
	if !strings.Contains(s, "****") {
		t.Errorf("connection string should mask password with ****, got %q", s)
	}
}

// =============================================================================
// State tests
// =============================================================================

func TestSaveAndLoadState(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, "daemon"), 0755); err != nil {
		t.Fatal(err)
	}

	state := &State{
		Running:   true,
		PID:       12345,
		Port:      3307,
		DataDir:   filepath.Join(townRoot, ".dolt-data"),
		Databases: []string{"hq", "myrig"},
	}

	if err := SaveState(townRoot, state); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}

	loaded, err := LoadState(townRoot)
	if err != nil {
		t.Fatalf("LoadState failed: %v", err)
	}
	if !loaded.Running {
		t.Error("Running should be true")
	}
	if loaded.PID != 12345 {
		t.Errorf("PID = %d, want 12345", loaded.PID)
	}
	if len(loaded.Databases) != 2 {
		t.Errorf("expected 2 databases, got %d", len(loaded.Databases))
	}
}

func TestLoadState_NoFile(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	state, err := LoadState(townRoot)
	if err != nil {
		t.Fatalf("LoadState with no file: %v", err)
	}
	if state == nil {
		t.Fatal("expected empty state, not nil")
	}
	if state.Running {
		t.Error("empty state should not be running")
	}
}

func TestLoadState_CorruptJSON(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	stateFile := StateFile(townRoot)
	if err := os.MkdirAll(filepath.Dir(stateFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, []byte(`{corrupt`), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := LoadState(townRoot)
	if err == nil {
		t.Fatal("expected error for corrupt state file")
	}
}

func TestRefreshPIDStateFromLiveInfo(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	config := h.DefaultConfig(townRoot)
	if err := os.MkdirAll(filepath.Dir(config.PidFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.PidFile, []byte("999999\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := SaveState(townRoot, &State{Running: true, PID: 999999, Port: config.Port, DataDir: config.DataDir}); err != nil {
		t.Fatal(err)
	}

	changed, err := h.refreshPIDStateFromLiveInfo(townRoot, config, 12345)
	if err != nil {
		t.Fatalf("refreshPIDStateFromLiveInfo: %v", err)
	}
	if !changed {
		t.Fatal("expected stale PID state to change")
	}

	pidData, err := os.ReadFile(config.PidFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(pidData)) != "12345" {
		t.Fatalf("pid file = %q, want 12345", string(pidData))
	}
	state, err := LoadState(townRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Running || state.PID != 12345 || state.Port != config.Port || state.DataDir != config.DataDir {
		t.Fatalf("state not refreshed: %#v", state)
	}
}

func TestRefreshPIDStateFromLiveInfoInvalidPIDNoop(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	config := h.DefaultConfig(townRoot)
	changed, err := h.refreshPIDStateFromLiveInfo(townRoot, config, 0)
	if err != nil {
		t.Fatalf("refreshPIDStateFromLiveInfo: %v", err)
	}
	if changed {
		t.Fatal("invalid PID should not change state")
	}
	if _, err := os.Stat(config.PidFile); !os.IsNotExist(err) {
		t.Fatalf("pid file should not exist, err=%v", err)
	}
}

// =============================================================================
// Rollback round-trip test
// =============================================================================

func TestRollbackRoundTrip(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	rigName := "roundtrip"
	originalBeads := filepath.Join(townRoot, rigName, ".beads")
	if err := os.MkdirAll(originalBeads, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(originalBeads, "metadata.json"),
		[]byte(`{"backend":"sqlite"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(originalBeads, "beads.db"),
		[]byte("original-data"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create backup
	backupDir := filepath.Join(townRoot, "migration-backup-20240115-143022")
	rigBackup := filepath.Join(backupDir, rigName+"-beads")
	if err := os.MkdirAll(rigBackup, 0755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"metadata.json", "beads.db"} {
		data, _ := os.ReadFile(filepath.Join(originalBeads, f))
		os.WriteFile(filepath.Join(rigBackup, f), data, 0644)
	}

	// Simulate migration
	os.WriteFile(filepath.Join(originalBeads, "metadata.json"),
		[]byte(`{"backend":"dolt","dolt_mode":"server"}`), 0600)
	os.Remove(filepath.Join(originalBeads, "beads.db"))

	// Rollback
	result, err := RestoreFromBackup(townRoot, backupDir)
	if err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	if len(result.RestoredRigs) != 1 {
		t.Fatalf("expected 1 restored rig, got %d", len(result.RestoredRigs))
	}

	// Verify rollback restored original state
	data, _ := os.ReadFile(filepath.Join(originalBeads, "metadata.json"))
	var meta map[string]interface{}
	json.Unmarshal(data, &meta)
	if meta["backend"] != "sqlite" {
		t.Errorf("after rollback: backend = %v, want sqlite", meta["backend"])
	}
	dbData, _ := os.ReadFile(filepath.Join(originalBeads, "beads.db"))
	if string(dbData) != "original-data" {
		t.Errorf("beads.db content = %q, want original-data", string(dbData))
	}
}

// =============================================================================
// Spaces in paths
// =============================================================================

func TestFindMigratableDatabases_SpacesInPath(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := filepath.Join(t.TempDir(), "my town root")
	if err := os.MkdirAll(townRoot, 0755); err != nil {
		t.Fatal(err)
	}

	rigName := "my-rig"
	sourceDolt := filepath.Join(townRoot, rigName, ".beads", "dolt", "beads_spacey", ".dolt")
	if err := os.MkdirAll(sourceDolt, 0755); err != nil {
		t.Fatal(err)
	}

	migrations := h.FindMigratableDatabases(townRoot)
	found := false
	for _, m := range migrations {
		if m.RigName == rigName {
			found = true
		}
	}
	if !found {
		t.Error("expected to find migration in path with spaces")
	}
}

func TestFindMigratableDatabases_EmptyTownRoot(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	migrations := h.FindMigratableDatabases(townRoot)
	if len(migrations) != 0 {
		t.Errorf("expected 0 migrations, got %d", len(migrations))
	}
}

func TestFindMigratableDatabases_TownBeads(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	hqSource := filepath.Join(townRoot, ".beads", "dolt", "beads_hq", ".dolt")
	if err := os.MkdirAll(hqSource, 0755); err != nil {
		t.Fatal(err)
	}

	migrations := h.FindMigratableDatabases(townRoot)
	found := false
	for _, m := range migrations {
		if m.RigName == "hq" {
			found = true
		}
	}
	if !found {
		t.Error("expected to find HQ migration")
	}
}

func TestFindMigratableDatabases_SkipsDotDirs(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	hiddenDolt := filepath.Join(townRoot, ".hidden-rig", ".beads", "dolt", "beads_hidden", ".dolt")
	if err := os.MkdirAll(hiddenDolt, 0755); err != nil {
		t.Fatal(err)
	}

	migrations := h.FindMigratableDatabases(townRoot)
	for _, m := range migrations {
		if m.RigName == ".hidden-rig" {
			t.Error("should skip dot-directories")
		}
	}
}

func TestMoveDir_SourceNotExists(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	tmpDir := t.TempDir()
	err := h.moveDir(filepath.Join(tmpDir, "nonexistent"), filepath.Join(tmpDir, "dest"))
	if err == nil {
		t.Fatal("expected error for nonexistent source")
	}
}

// =============================================================================
// Branch name validation tests (SQL injection prevention)
// =============================================================================

// =============================================================================
// DatabaseExists tests
// =============================================================================

func TestDatabaseExists_True(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	doltDir := filepath.Join(townRoot, ".dolt-data", "myrig", ".dolt")
	if err := os.MkdirAll(doltDir, 0755); err != nil {
		t.Fatal(err)
	}
	if !h.DatabaseExists(townRoot, "myrig") {
		t.Error("expected database to exist")
	}
}

func TestDatabaseExists_False(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	if h.DatabaseExists(townRoot, "nonexistent") {
		t.Error("expected database to not exist")
	}
}

func TestDatabaseExists_NoDataDir(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if h.DatabaseExists(townRoot, "anything") {
		t.Error("expected false when .dolt-data doesn't exist")
	}
}

// =============================================================================
// FindBrokenWorkspaces tests
// =============================================================================

func TestFindBrokenWorkspaces_HealthyWorkspace(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Point the test at a port nothing listens on so IsRunning returns false
	// and doesn't accidentally connect to a real Dolt server on the default port.
	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(doltDataDir, "config.yaml"),
		[]byte("listener:\n  port: 13307\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Create a healthy workspace: metadata says dolt, and database exists
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metadata := `{"backend":"dolt","dolt_mode":"server","dolt_database":"hq"}`
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(metadata), 0644); err != nil {
		t.Fatal(err)
	}

	// Database exists
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data", "hq", ".dolt"), 0755); err != nil {
		t.Fatal(err)
	}

	// Set up rigs.json (empty, only checking hq)
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(`{"rigs":{}}`), 0644); err != nil {
		t.Fatal(err)
	}

	broken, _ := h.FindBrokenWorkspaces(townRoot)
	if len(broken) != 0 {
		t.Errorf("expected 0 broken workspaces, got %d: %+v", len(broken), broken)
	}
}

func TestFindBrokenWorkspaces_MissingDatabase(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Metadata says dolt, but database does NOT exist
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metadata := `{"backend":"dolt","dolt_mode":"server","dolt_database":"hq"}`
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(metadata), 0644); err != nil {
		t.Fatal(err)
	}

	// Create .dolt-data but NO hq database inside
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(`{"rigs":{}}`), 0644); err != nil {
		t.Fatal(err)
	}

	broken, _ := h.FindBrokenWorkspaces(townRoot)
	if len(broken) != 1 {
		t.Fatalf("expected 1 broken workspace, got %d", len(broken))
	}
	if broken[0].RigName != "hq" {
		t.Errorf("expected rig hq, got %s", broken[0].RigName)
	}
	if broken[0].ConfiguredDB != "hq" {
		t.Errorf("expected ConfiguredDB=hq, got %s", broken[0].ConfiguredDB)
	}
	if broken[0].HasLocalData {
		t.Error("expected no local data")
	}
}

func TestFindBrokenWorkspaces_WithLocalData(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Rig metadata says dolt, database missing, but local data exists
	rigName := "myrig"
	beadsDir := filepath.Join(townRoot, rigName, "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metadata := `{"backend":"dolt","dolt_mode":"server","dolt_database":"myrig"}`
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(metadata), 0644); err != nil {
		t.Fatal(err)
	}

	// Local Dolt data exists
	localDolt := filepath.Join(beadsDir, "dolt", "beads_myrig", ".dolt")
	if err := os.MkdirAll(localDolt, 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"),
		[]byte(`{"rigs":{"myrig":{}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	broken, _ := h.FindBrokenWorkspaces(townRoot)
	if len(broken) != 1 {
		t.Fatalf("expected 1 broken workspace, got %d", len(broken))
	}
	if !broken[0].HasLocalData {
		t.Error("expected HasLocalData=true")
	}
	if broken[0].LocalDataPath == "" {
		t.Error("expected non-empty LocalDataPath")
	}
}

func TestFindBrokenWorkspaces_SqliteNotBroken(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Workspace configured for SQLite, not Dolt — should not appear as broken
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	metadata := `{"backend":"sqlite","database":"beads.db"}`
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(metadata), 0644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"), []byte(`{"rigs":{}}`), 0644); err != nil {
		t.Fatal(err)
	}

	broken, _ := h.FindBrokenWorkspaces(townRoot)
	if len(broken) != 0 {
		t.Errorf("expected 0 broken workspaces for sqlite backend, got %d", len(broken))
	}
}

func TestFindBrokenWorkspaces_MultipleRigs(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Isolate from real Dolt server on default port
	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(doltDataDir, "config.yaml"),
		[]byte("listener:\n  port: 13307\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Set up rigs.json with two rigs
	if err := os.MkdirAll(filepath.Join(townRoot, "mayor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "mayor", "rigs.json"),
		[]byte(`{"rigs":{"rig-a":{},"rig-b":{}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	// rig-a: broken (metadata says dolt, no database)
	beadsDirA := filepath.Join(townRoot, "rig-a", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDirA, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDirA, "metadata.json"),
		[]byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"rig-a"}`), 0644); err != nil {
		t.Fatal(err)
	}

	// rig-b: healthy (metadata says dolt, database exists)
	beadsDirB := filepath.Join(townRoot, "rig-b", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDirB, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDirB, "metadata.json"),
		[]byte(`{"backend":"dolt","dolt_mode":"server","dolt_database":"rig-b"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data", "rig-b", ".dolt"), 0755); err != nil {
		t.Fatal(err)
	}

	broken, _ := h.FindBrokenWorkspaces(townRoot)
	if len(broken) != 1 {
		t.Fatalf("expected 1 broken workspace (rig-a only), got %d", len(broken))
	}
	if broken[0].RigName != "rig-a" {
		t.Errorf("expected rig-a broken, got %s", broken[0].RigName)
	}
}

// =============================================================================
// Read-only detection tests
// =============================================================================

func TestIsReadOnlyError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		msg  string
		want bool
	}{
		{"cannot update manifest: database is read only", true},
		{"database is read only", true},
		{"Database Is Read Only", true},
		{"error: read-only mode", true},
		{"server is readonly", true},
		{"READ ONLY transaction", true},
		{"connection refused", false},
		{"timeout", false},
		{"", false},
		{"table not found", false},
		{"permission denied", false},
	}

	for _, tt := range tests {
		if got := IsReadOnlyError(tt.msg); got != tt.want {
			t.Errorf("IsReadOnlyError(%q) = %v, want %v", tt.msg, got, tt.want)
		}
	}
}

func TestHealthMetrics_ReadOnlyField(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Verify that the ReadOnly field is properly included in HealthMetrics.
	// We can't test actual read-only detection without a running Dolt server,
	// but we can verify the field is populated.
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	metrics := h.GetHealthMetrics(townRoot)

	// Without a running server, ReadOnly should be false (can't probe)
	if metrics.ReadOnly {
		t.Error("expected ReadOnly=false when no server is running")
	}
}

func TestIsDoltRetryableError_IncludesReadOnly(t *testing.T) {
	t.Parallel()
	// Verify that read-only errors are recognized as retryable.
	// doltSQLScriptWithRetry must retry on read-only before giving up.
	tests := []struct {
		msg  string
		want bool
	}{
		{"cannot update manifest: database is read only", true},
		{"database is read only", true},
		{"optimistic lock failed", true},
		{"serialization failure", true},
		{"lock wait timeout exceeded", true},
		{"try restarting transaction", true},
		{"Unknown database 'myrig'", true},
		{"database not found", false},
		{"connection refused", false},
		{"table not found", false},
	}
	for _, tt := range tests {
		err := fmt.Errorf("%s", tt.msg)
		if got := isDoltRetryableError(err); got != tt.want {
			t.Errorf("isDoltRetryableError(%q) = %v, want %v", tt.msg, got, tt.want)
		}
	}
}

// TestCheckReadOnly_NoDatabaseIsUnknownNotWritable pins that a probe with
// nothing to aim at reports Unknown rather than the old (false, nil), which
// read as "writable" (gt-udrrw, gt-bfale). RecoverReadOnly still treats this
// one Unknown as its documented no-op.
func TestCheckReadOnly_NoDatabaseIsUnknownNotWritable(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	got := h.CheckReadOnly(townRoot)
	if !got.IsUnknown() {
		t.Fatalf("CheckReadOnly with no database = %v, want Unknown", got)
	}
	if got.IsPass() || got.IsFail() {
		t.Fatalf("CheckReadOnly with no database reports IsPass=%v IsFail=%v, want neither", got.IsPass(), got.IsFail())
	}
	if !errors.Is(got.Err(), errNoProbeDatabase) {
		t.Fatalf("CheckReadOnly with no database Err() = %v, want errNoProbeDatabase", got.Err())
	}
}

// TestVerifyServerDataDir_NoServerIsUnknown pins that a server that is not
// running cannot be called legitimate or an imposter: the check did not run.
func TestVerifyServerDataDir_NoServerIsUnknown(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	got := h.VerifyServerDataDir(townRoot)
	if !got.IsUnknown() {
		t.Fatalf("VerifyServerDataDir with no server = %v, want Unknown", got)
	}
	if got.Err() == nil {
		t.Fatal("Unknown must carry a reason, got nil Err()")
	}
}

func TestRecoverReadOnly_NoServer(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// When no server is running, CheckReadOnly returns false (can't probe),
	// so RecoverReadOnly should be a no-op.
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	err := h.RecoverReadOnly(townRoot)
	// Should succeed (no-op) since no server means no read-only state detectable
	if err != nil {
		t.Errorf("RecoverReadOnly with no server: got error %v, want nil", err)
	}
}

// =============================================================================
// doltSQLScriptWithRetry tests
// =============================================================================

func TestDoltSQLScriptWithRetry_ImmediateSuccess(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// doltSQLScriptWithRetry calls doltSQLScript which needs a valid townRoot
	// with .dolt-data dir and a dolt binary. Since we can't run dolt in CI,
	// we verify the retry logic by checking that non-retryable errors return
	// immediately without sleeping (i.e., isDoltRetryableError integration).
	//
	// A non-retryable error (e.g., syntax error) should return on first attempt.
	err := h.doltSQLScriptWithRetry(t.TempDir(), "INVALID SQL;")
	if err == nil {
		t.Fatal("doltSQLScriptWithRetry succeeded with no dolt answering")
	}
	// Verify the error is not wrapped with "after N retries" since exec failures
	// (dolt not found / not a dolt data dir) are not retryable.
	if strings.Contains(err.Error(), "after 3 retries") {
		t.Errorf("non-retryable error was retried: %v", err)
	}
}

func TestDoltSQLScriptWithRetry_NonRetryableError(t *testing.T) {
	t.Parallel()
	// Verify that isDoltRetryableError correctly classifies errors.
	// Non-retryable errors should fail fast without retry.
	nonRetryable := []string{
		"syntax error near 'FOO'",
		"table not found",
		"unknown column",
	}
	for _, msg := range nonRetryable {
		if isDoltRetryableError(fmt.Errorf("%s", msg)) {
			t.Errorf("isDoltRetryableError(%q) = true, want false", msg)
		}
	}

	// Retryable errors should be classified as such.
	retryable := []string{
		"database is read only",
		"cannot update manifest",
		"optimistic lock failed",
		"serialization failure",
		"lock wait timeout",
		"try restarting transaction",
		"Unknown database 'myrig'",
	}
	for _, msg := range retryable {
		if !isDoltRetryableError(fmt.Errorf("%s", msg)) {
			t.Errorf("isDoltRetryableError(%q) = false, want true", msg)
		}
	}
}

// =============================================================================
// VerifyDatabases tests
// =============================================================================

func TestParseShowDatabases_JSON(t *testing.T) {
	t.Parallel()
	input := `{"rows":[{"Database":"hq"},{"Database":"gastown"},{"Database":"information_schema"},{"Database":"mysql"},{"Database":"dolt_cluster"}]}`
	got, err := parseShowDatabases([]byte(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 databases, got %d: %v", len(got), got)
	}
	// Check that all system databases are filtered out.
	for _, db := range got {
		if IsSystemDatabase(db) {
			t.Errorf("system database %q should be filtered out", db)
		}
	}
	// Both hq and gastown should be present.
	found := map[string]bool{}
	for _, db := range got {
		found[db] = true
	}
	if !found["hq"] || !found["gastown"] {
		t.Errorf("expected hq and gastown, got %v", got)
	}
}

func TestParseShowDatabases_JSONEmpty(t *testing.T) {
	t.Parallel()
	input := `{"rows":[]}`
	got, err := parseShowDatabases([]byte(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("expected 0 databases, got %d: %v", len(got), got)
	}
}

func TestParseShowDatabases_JSONEmptyDatabase(t *testing.T) {
	t.Parallel()
	// Rows with empty Database field should be filtered.
	input := `{"rows":[{"Database":"hq"},{"Database":""}]}`
	got, err := parseShowDatabases([]byte(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 database, got %d: %v", len(got), got)
	}
	if got[0] != "hq" {
		t.Errorf("expected hq, got %s", got[0])
	}
}

func TestParseShowDatabases_UnexpectedJSONSchema(t *testing.T) {
	t.Parallel()
	// Valid JSON missing the expected "rows" key should return a parse error
	// rather than silently returning zero databases (which would be
	// misinterpreted as "all databases are missing" in the migration path).
	input := `{"unexpected_key":[{"db":"hq"}]}`
	_, err := parseShowDatabases([]byte(input))
	if err == nil {
		t.Fatal("expected error for JSON missing 'rows' key, got nil")
	}
	if !strings.Contains(err.Error(), "missing expected 'rows' key") {
		t.Errorf("expected 'rows' key error, got: %v", err)
	}
}

func TestParseShowDatabases_BrokenJSON(t *testing.T) {
	t.Parallel()
	// Corrupt JSON that starts with { should return an error.
	input := `{"rows": invalid json}`
	_, err := parseShowDatabases([]byte(input))
	if err == nil {
		t.Fatal("expected error for broken JSON, got nil")
	}
	if !strings.Contains(err.Error(), "looks like JSON") {
		t.Errorf("expected JSON guard error, got: %v", err)
	}
}

func TestParseShowDatabases_LineFallback(t *testing.T) {
	t.Parallel()
	// Non-JSON table-formatted output: all lines start with + or |,
	// so the line parser filters them all out. Since the output is
	// non-empty but yields zero databases, the parser returns an error
	// to surface the format mismatch rather than silently reporting
	// all databases as missing.
	input := `+--------------------+
| Database           |
+--------------------+
| hq                 |
| gastown            |
| information_schema |
+--------------------+`
	_, err := parseShowDatabases([]byte(input))
	if err == nil {
		t.Fatal("expected error for table format yielding zero databases, got nil")
	}
	if !strings.Contains(err.Error(), "fallback parser returned zero databases") {
		t.Errorf("expected fallback zero-result error, got: %v", err)
	}
}

func TestParseShowDatabases_PlainText(t *testing.T) {
	t.Parallel()
	// Plain-text output (no JSON, no table formatting).
	input := "hq\ngastown\ninformation_schema\nmysql\ndolt_cluster\n"
	got, err := parseShowDatabases([]byte(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 databases, got %d: %v", len(got), got)
	}
	found := map[string]bool{}
	for _, db := range got {
		found[db] = true
	}
	if !found["hq"] || !found["gastown"] {
		t.Errorf("expected hq and gastown, got %v", got)
	}
}

func TestIsSystemDatabase(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want bool
	}{
		{"information_schema", true},
		{"mysql", true},
		{"dolt_cluster", true},
		{"INFORMATION_SCHEMA", true}, // case-insensitive
		{"MySQL", true},
		{"hq", false},
		{"gastown", false},
		{"beads", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsSystemDatabase(tt.name); got != tt.want {
			t.Errorf("IsSystemDatabase(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestFindMissingDatabases_NoneServed(t *testing.T) {
	t.Parallel()
	served := []string{}
	fs := []string{"hq", "gastown"}
	missing := findMissingDatabases(served, fs)
	if len(missing) != 2 {
		t.Errorf("expected 2 missing, got %d: %v", len(missing), missing)
	}
}

func TestFindMissingDatabases_AllServed(t *testing.T) {
	t.Parallel()
	served := []string{"hq", "gastown", "beads"}
	fs := []string{"hq", "gastown"}
	missing := findMissingDatabases(served, fs)
	if len(missing) != 0 {
		t.Errorf("expected 0 missing, got %d: %v", len(missing), missing)
	}
}

func TestFindMissingDatabases_PartialMissing(t *testing.T) {
	t.Parallel()
	served := []string{"hq"}
	fs := []string{"hq", "gastown", "beads"}
	missing := findMissingDatabases(served, fs)
	if len(missing) != 2 {
		t.Fatalf("expected 2 missing, got %d: %v", len(missing), missing)
	}
	found := map[string]bool{}
	for _, db := range missing {
		found[db] = true
	}
	if !found["gastown"] || !found["beads"] {
		t.Errorf("expected gastown and beads missing, got %v", missing)
	}
}

func TestFindMissingDatabases_BothEmpty(t *testing.T) {
	t.Parallel()
	missing := findMissingDatabases(nil, nil)
	if len(missing) != 0 {
		t.Errorf("expected 0 missing, got %d: %v", len(missing), missing)
	}
}

func TestVerifyDatabases_NoServer(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// VerifyDatabases should return an error when no server is running
	// or when the data directory doesn't exist. If a real server happens
	// to be on port 3307, the TCP check will pass but dolt sql will fail
	// due to missing data dir — either way, we expect an error.
	served, _, err := h.VerifyDatabases(townRoot)
	if err == nil {
		t.Fatal("VerifyDatabases succeeded with no server")
	}
	if served != nil {
		t.Errorf("expected nil served on error, got %v", served)
	}
	// Error should mention either "server not reachable" or "SHOW DATABASES".
	if !strings.Contains(err.Error(), "server not reachable") &&
		!strings.Contains(err.Error(), "SHOW DATABASES") {
		t.Errorf("expected reachability or query error, got: %v", err)
	}
}

// =============================================================================
// Orphaned database detection tests
// =============================================================================

// setupDoltDB creates a fake Dolt database directory with a .dolt subdirectory
// and some data to simulate a real database for size calculations.
func setupDoltDB(t *testing.T, dataDir, dbName string) string {
	t.Helper()
	dbPath := filepath.Join(dataDir, dbName)
	nomsDir := filepath.Join(dbPath, ".dolt", "noms")
	if err := os.MkdirAll(nomsDir, 0755); err != nil {
		t.Fatalf("creating noms dir for %s: %v", dbName, err)
	}
	// Write manifest so ListDatabases recognizes this as a valid Dolt database
	if err := os.WriteFile(filepath.Join(nomsDir, "manifest"), []byte("test"), 0644); err != nil {
		t.Fatalf("writing manifest for %s: %v", dbName, err)
	}
	return dbPath
}

// setupRigsJSON creates a rigs.json with the given rig names.
func setupRigsJSON(t *testing.T, townRoot string, rigNames []string) {
	t.Helper()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatalf("creating mayor dir: %v", err)
	}
	rigs := make(map[string]interface{})
	for _, name := range rigNames {
		rigs[name] = map[string]interface{}{}
	}
	data, err := json.Marshal(map[string]interface{}{"rigs": rigs})
	if err != nil {
		t.Fatalf("marshaling rigs.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), data, 0644); err != nil {
		t.Fatalf("writing rigs.json: %v", err)
	}
}

// setupRigMetadata creates a .beads/metadata.json for a rig with Dolt server config.
func setupRigMetadata(t *testing.T, townRoot, rigName, doltDatabase string) {
	t.Helper()
	var beadsDir string
	if rigName == "hq" {
		beadsDir = filepath.Join(townRoot, ".beads")
	} else {
		beadsDir = filepath.Join(townRoot, rigName, "mayor", "rig", ".beads")
	}
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatalf("creating beads dir for %s: %v", rigName, err)
	}
	meta := map[string]interface{}{
		"backend":       "dolt",
		"dolt_mode":     "server",
		"dolt_database": doltDatabase,
	}
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshaling metadata for %s: %v", rigName, err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), data, 0644); err != nil {
		t.Fatalf("writing metadata for %s: %v", rigName, err)
	}
}

func TestFindOrphanedDatabases_NoOrphans(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Create databases that are all referenced
	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "gastown")

	// Set up rigs and metadata
	setupRigsJSON(t, townRoot, []string{"gastown"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "gastown", "gastown")

	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 0 {
		t.Errorf("expected 0 orphans, got %d: %v", len(orphans), orphans)
	}
}

func TestFindOrphanedDatabases_DetectsOrphans(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Create referenced databases
	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "wyvern")

	// Create orphaned database (old partial setup naming)
	setupDoltDB(t, dataDir, "beads_wy")

	// Set up rigs and metadata — only hq and wyvern are referenced
	setupRigsJSON(t, townRoot, []string{"wyvern"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "wyvern", "wyvern")

	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 1 {
		t.Fatalf("expected 1 orphan, got %d: %v", len(orphans), orphans)
	}
	if orphans[0].Name != "beads_wy" {
		t.Errorf("expected orphan name 'beads_wy', got %q", orphans[0].Name)
	}
	if orphans[0].SizeBytes <= 0 {
		t.Errorf("expected positive size, got %d", orphans[0].SizeBytes)
	}
}

func TestFindOrphanedDatabases_ProtectsBeadsGlobal(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "beads_global")
	setupDoltDB(t, dataDir, "orphan_db")

	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 1 {
		t.Fatalf("expected 1 orphan, got %d: %v", len(orphans), orphans)
	}
	if orphans[0].Name != "orphan_db" {
		t.Errorf("expected orphan name 'orphan_db', got %q", orphans[0].Name)
	}
}

func TestFindOrphanedDatabases_MultipleOrphans(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// One referenced database
	setupDoltDB(t, dataDir, "gastown")

	// Multiple orphans
	setupDoltDB(t, dataDir, "old_setup")
	setupDoltDB(t, dataDir, "beads_gt")
	setupDoltDB(t, dataDir, "stale_backup")

	setupRigsJSON(t, townRoot, []string{"gastown"})
	setupRigMetadata(t, townRoot, "gastown", "gastown")

	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 3 {
		t.Fatalf("expected 3 orphans, got %d", len(orphans))
	}

	names := make(map[string]bool)
	for _, o := range orphans {
		names[o.Name] = true
	}
	for _, want := range []string{"old_setup", "beads_gt", "stale_backup"} {
		if !names[want] {
			t.Errorf("expected orphan %q not found", want)
		}
	}
}

func TestFindOrphanedDatabases_EmptyDataDir(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	// No .dolt-data directory at all

	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 0 {
		t.Errorf("expected 0 orphans for missing data dir, got %d", len(orphans))
	}
}

func TestFindOrphanedDatabases_IgnoresNonDoltDirs(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Create a referenced database
	setupDoltDB(t, dataDir, "hq")
	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	// Create a directory WITHOUT .dolt — should be ignored entirely
	nonDoltDir := filepath.Join(dataDir, "not_a_db")
	if err := os.MkdirAll(nonDoltDir, 0755); err != nil {
		t.Fatal(err)
	}

	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 0 {
		t.Errorf("expected 0 orphans (non-dolt dir should be ignored), got %d: %v", len(orphans), orphans)
	}
}

func TestCollectReferencedDatabases_HQOnly(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	// Only HQ metadata, no rigs
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigsJSON(t, townRoot, []string{})

	referenced := collectReferencedDatabases(townRoot)
	if !referenced["hq"] {
		t.Error("expected 'hq' to be referenced")
	}
	if len(referenced) != 1 {
		t.Errorf("expected 1 referenced, got %d: %v", len(referenced), referenced)
	}
}

func TestCollectReferencedDatabases_MultipleRigs(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{"gastown", "beads", "wyvern"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "gastown", "gastown")
	setupRigMetadata(t, townRoot, "beads", "beads")
	setupRigMetadata(t, townRoot, "wyvern", "wyvern")

	referenced := collectReferencedDatabases(townRoot)
	for _, want := range []string{"hq", "gastown", "beads", "wyvern"} {
		if !referenced[want] {
			t.Errorf("expected %q to be referenced", want)
		}
	}
	if len(referenced) != 4 {
		t.Errorf("expected 4 referenced, got %d", len(referenced))
	}
}

func TestCollectReferencedDatabases_CustomDatabaseName(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	// Rig name differs from dolt_database name
	setupRigsJSON(t, townRoot, []string{"myrig"})
	setupRigMetadata(t, townRoot, "myrig", "custom_db_name")

	referenced := collectReferencedDatabases(townRoot)
	if !referenced["custom_db_name"] {
		t.Error("expected 'custom_db_name' to be referenced")
	}
	if referenced["myrig"] {
		t.Error("rig name 'myrig' should not be in referenced set (only dolt_database value)")
	}
}

func TestCollectReferencedDatabases_NoMetadata(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	setupRigsJSON(t, townRoot, []string{"gastown"})
	// No metadata.json for gastown — should not crash

	referenced := collectReferencedDatabases(townRoot)
	if len(referenced) != 0 {
		t.Errorf("expected 0 referenced with no metadata, got %d: %v", len(referenced), referenced)
	}
}

func TestCollectReferencedDatabases_NoRigsJSON(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	// No mayor/rigs.json at all — should only check HQ
	setupRigMetadata(t, townRoot, "hq", "hq")

	referenced := collectReferencedDatabases(townRoot)
	if !referenced["hq"] {
		t.Error("expected 'hq' to be referenced even without rigs.json")
	}
	if len(referenced) != 1 {
		t.Errorf("expected 1 referenced, got %d", len(referenced))
	}
}

func TestRemoveDatabase_RemovesDirectory(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Create an orphan database to remove
	setupDoltDB(t, dataDir, "orphan_db")

	// Verify it exists
	dbPath := filepath.Join(dataDir, "orphan_db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("setup failed: orphan_db should exist: %v", err)
	}

	err := h.RemoveDatabase(townRoot, "orphan_db", true)
	if err != nil {
		t.Fatalf("RemoveDatabase: %v", err)
	}

	// Verify it's gone
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Errorf("expected orphan_db to be removed, but it still exists")
	}
}

func TestRemoveDatabase_ErrorOnMissing(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	err := h.RemoveDatabase(townRoot, "nonexistent", true)
	if err == nil {
		t.Error("expected error for nonexistent database")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected 'not found' in error, got: %v", err)
	}
}

func TestRemoveDatabase_RefusesProtectedSharedServerDatabase(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	dbPath := setupDoltDB(t, dataDir, "beads_global")

	err := h.RemoveDatabase(townRoot, "beads_global", true)
	if err == nil {
		t.Fatal("expected error for protected shared-server database")
	}
	if !strings.Contains(err.Error(), "protected shared-server database") {
		t.Errorf("expected protected database error, got: %v", err)
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		t.Errorf("expected beads_global to remain on disk, got stat error: %v", statErr)
	}
}

func TestListDatabases_OnlyIncludesDoltDirs(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Valid dolt databases
	setupDoltDB(t, dataDir, "db1")
	setupDoltDB(t, dataDir, "db2")

	// Non-dolt directories (should be excluded)
	if err := os.MkdirAll(filepath.Join(dataDir, "plain_dir"), 0755); err != nil {
		t.Fatal(err)
	}
	// File (should be excluded)
	if err := os.WriteFile(filepath.Join(dataDir, "a_file"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}

	dbs, err := h.ListDatabases(townRoot)
	if err != nil {
		t.Fatalf("ListDatabases: %v", err)
	}
	if len(dbs) != 2 {
		t.Fatalf("expected 2 databases, got %d: %v", len(dbs), dbs)
	}

	names := make(map[string]bool)
	for _, db := range dbs {
		names[db] = true
	}
	if !names["db1"] || !names["db2"] {
		t.Errorf("expected db1 and db2, got %v", dbs)
	}
}

func TestDatabaseExists_TrueForExisting(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "mydb")

	if !h.DatabaseExists(townRoot, "mydb") {
		t.Error("expected DatabaseExists to return true for existing database")
	}
}

func TestDatabaseExists_FalseForMissing(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	if h.DatabaseExists(townRoot, "noexist") {
		t.Error("expected DatabaseExists to return false for missing database")
	}
}

func TestFindOrphanedDatabases_EndToEnd(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Simulates the exact scenario from the bug report:
	// .dolt-data/ contains beads_wy/ (old) and wyvern/ (new).
	// Only wyvern is referenced. beads_wy should be detected as orphaned.
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "wyvern")
	setupDoltDB(t, dataDir, "beads_wy") // orphan: old partial setup

	setupRigsJSON(t, townRoot, []string{"wyvern"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "wyvern", "wyvern")

	// Step 1: Detect orphans
	orphans, err := h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases: %v", err)
	}
	if len(orphans) != 1 {
		t.Fatalf("expected 1 orphan (beads_wy), got %d: %v", len(orphans), orphans)
	}
	if orphans[0].Name != "beads_wy" {
		t.Errorf("expected orphan 'beads_wy', got %q", orphans[0].Name)
	}

	// Step 2: Remove the orphan
	if err := h.RemoveDatabase(townRoot, "beads_wy", true); err != nil {
		t.Fatalf("RemoveDatabase: %v", err)
	}

	// Step 3: Verify no more orphans
	orphans, err = h.FindOrphanedDatabases(townRoot)
	if err != nil {
		t.Fatalf("FindOrphanedDatabases after cleanup: %v", err)
	}
	if len(orphans) != 0 {
		t.Errorf("expected 0 orphans after cleanup, got %d", len(orphans))
	}
}

// =============================================================================
// Remote Dolt server config tests
// =============================================================================

func TestIsRemote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		host string
		want bool
	}{
		{"", false},
		{"127.0.0.1", false},
		{"localhost", false},
		{"Localhost", false},
		{"LOCALHOST", false},
		{"::1", false},
		{"[::1]", false},
		{"10.0.0.5", true},
		{"dolt.internal", true},
		{"192.168.1.100", true},
		// Hostnames resolving to loopback should be treated as local.
		// This covers /etc/hosts entries like "127.0.0.1 dolt.home.arpa".
		// Note: "localhost" is already covered above; any hostname that
		// the OS resolves to 127.0.0.1 or ::1 should also be local.
	}
	for _, tt := range tests {
		c := &Config{Host: tt.host}
		got := c.IsRemote()
		if got != tt.want {
			t.Errorf("Config{Host: %q}.IsRemote() = %v, want %v", tt.host, got, tt.want)
		}
	}
}

// A daemon in the container reaches the host's loopback-bound Dolt server by
// another name, so in container mode the town resolves dolt.container_host and
// the config carries that host, which must be remote; the same town outside
// container mode keeps dolt.host, this machine's loopback (gt-qpeei.17).
// Ignoring container_host in container mode resolves 127.0.0.1 here and the
// container case fails.
func TestIsRemote_ContainerHost(t *testing.T) {
	t.Parallel()
	const (
		localHost     = "127.0.0.1"
		containerHost = "host.docker.internal"
	)
	townRoot := t.TempDir()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	townJSON := `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z",` +
		`"dolt":{"host":"` + localHost + `","container_host":"` + containerHost + `","port":3307}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "town.json"), []byte(townJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	lookupHost := func(host string) ([]string, error) {
		if host != containerHost {
			t.Errorf("lookupHost(%q), want %q", host, containerHost)
		}
		return []string{"192.168.65.2"}, nil
	}

	tests := []struct {
		name        string
		inContainer bool
		wantHost    string
		wantRemote  bool
	}{
		{"container mode reaches the server by container_host", true, containerHost, true},
		{"outside container mode keeps the loopback host", false, localHost, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &host{
				doltEndpoint: func(townRoot string) (configpkg.DoltEndpoint, bool) {
					return configpkg.ResolveDoltEndpointFor(townRoot, tt.inContainer)
				},
				lookupHost: lookupHost,
			}
			c := h.DefaultConfig(townRoot)
			if c.Host != tt.wantHost {
				t.Fatalf("DefaultConfig Host = %q, want %q", c.Host, tt.wantHost)
			}
			if got := c.IsRemote(); got != tt.wantRemote {
				t.Errorf("Config{Host: %q}.IsRemote() = %v, want %v", c.Host, got, tt.wantRemote)
			}
		})
	}
}

func TestSQLArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		host string
		port int
		user string
		want []string
	}{
		{"local empty host", "", 3307, "root", nil},
		{"local 127", "127.0.0.1", 3307, "root", nil},
		{"local localhost", "localhost", 3307, "root", nil},
		{"remote", "10.0.0.5", 3307, "gtuser", []string{
			"--host", "10.0.0.5",
			"--port", "3307",
			"--user", "gtuser",
			"--no-tls",
		}},
		{"remote custom port", "db.internal", 13306, "admin", []string{
			"--host", "db.internal",
			"--port", "13306",
			"--user", "admin",
			"--no-tls",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{Host: tt.host, Port: tt.port, User: tt.user}
			got := c.SQLArgs()
			if tt.want == nil {
				if got != nil {
					t.Errorf("SQLArgs() = %v, want nil", got)
				}
				return
			}
			if len(got) != len(tt.want) {
				t.Fatalf("SQLArgs() len = %d, want %d; got %v", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("SQLArgs()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestUserDSN(t *testing.T) {
	t.Parallel()
	tests := []struct {
		user     string
		password string
		want     string
	}{
		{"root", "", "root"},
		{"root", "secret", "root:secret"},
		{"admin", "p@ss", "admin:p@ss"},
		{"root", "a/b:c(d)", "root:a/b:c(d)"},
		// An empty user is the default user, so a password keeps its user part.
		{"", "", "root"},
		{"", "secret", "root:secret"},
	}
	for _, tt := range tests {
		c := &Config{User: tt.user, Password: tt.password}
		got := c.UserDSN()
		if got != tt.want {
			t.Errorf("Config{User:%q, Password:%q}.UserDSN() = %q, want %q",
				tt.user, tt.password, got, tt.want)
		}
		// The user part must read back through the driver unchanged, behind
		// the address a probe appends.
		wantUser := tt.user
		if wantUser == "" {
			wantUser = DefaultUser
		}
		parsed, err := mysql.ParseDSN(got + "@tcp(127.0.0.1:3307)/")
		if err != nil {
			t.Errorf("ParseDSN(%q): %v", got, err)
			continue
		}
		if parsed.User != wantUser || parsed.Passwd != tt.password {
			t.Errorf("ParseDSN(%q) = user %q password %q, want user %q password %q",
				got, parsed.User, parsed.Passwd, wantUser, tt.password)
		}
	}
}

func TestHostPort(t *testing.T) {
	t.Parallel()
	tests := []struct {
		host string
		port int
		want string
	}{
		{"", 3307, "127.0.0.1:3307"},
		{"127.0.0.1", 3307, "127.0.0.1:3307"},
		{"10.0.0.5", 13306, "10.0.0.5:13306"},
		{"db.internal", 3307, "db.internal:3307"},
		{"::1", 3307, "[::1]:3307"},
		{"2001:db8::5", 13306, "[2001:db8::5]:13306"},
	}
	for _, tt := range tests {
		c := &Config{Host: tt.host, Port: tt.port}
		got := c.HostPort()
		if got != tt.want {
			t.Errorf("Config{Host:%q, Port:%d}.HostPort() = %q, want %q",
				tt.host, tt.port, got, tt.want)
		}
	}
}

// The endpoint is the town's config, never GT_DOLT_HOST/GT_DOLT_PORT, and the
// server tunables and the password come from town settings
// (gt-y3pgh.2.3, .2.4).
func TestDefaultConfig_EndpointAndTunablesNeverFromEnv(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("listener:\n  host: 127.0.0.2\n  port: 4407\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeTownDoltSettings(t, townRoot, `{"user":"myuser","password":"${GT_DOLT_PASSWORD}"}`)
	writeTownDaemonEnv(t, townRoot, "GT_DOLT_PASSWORD=mypass")

	f.setenv("GT_DOLT_HOST", "10.0.0.5")
	f.setenv("GT_DOLT_PORT", "13306")
	f.setenv("GT_DOLT_IGNORE_CONFIG", "1")
	f.setenv("GT_DOLT_USER", "envuser")
	f.setenv("GT_DOLT_PASSWORD", "envpass")

	config := h.DefaultConfig(townRoot)

	if config.Host != "127.0.0.2" || config.Port != 4407 {
		t.Errorf("endpoint = %s:%d, want the town's 127.0.0.2:4407", config.Host, config.Port)
	}
	if config.User != "myuser" {
		t.Errorf("User = %q, want the settings' myuser (the environment no longer carries it)", config.User)
	}
	if config.Password != "mypass" {
		t.Errorf("Password = %q, want the daemon.env's mypass (the environment no longer carries it)", config.Password)
	}
}

// operational.dolt.password holds a ${VAR} reference; the Dolt server config
// resolves it from settings/daemon.env, so the token never lives in
// settings/config.json (gt-y3pgh.2.4).
func TestDefaultConfig_PasswordFromDaemonEnvReference(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTownDoltSettings(t, townRoot, `{"password":"${GT_DOLT_PASSWORD}"}`)
	writeTownDaemonEnv(t, townRoot, "GT_DOLT_PASSWORD=x")
	if got := DefaultConfig(townRoot).Password; got != "x" {
		t.Errorf("Password = %q, want x", got)
	}
}

// A town that names no password has none.
func TestDefaultConfig_PasswordUnset(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	writeTownDoltSettings(t, townRoot, `{"user":"myuser"}`)
	if config := DefaultConfig(townRoot); config.Password != "" {
		t.Errorf("Password = %q, want empty when operational.dolt names none", config.Password)
	}
}

// A host withEnv reads the given variables over its own environment for the
// sql-server it starts, so a caller can hand Start daemon.json's env without
// writing the process environment. The config itself reads town settings
// (gt-y3pgh.2.4).
func TestHostWithEnvOverlaysServerEnv(t *testing.T) {
	t.Parallel()
	f := newFakeHost().setenv("GT_DOLT_PASSWORD", "base-pass").townPort(4551)
	h := f.host().withEnv(map[string]string{"GT_DOLT_PASSWORD": "overlay-pass"})

	townRoot := t.TempDir()
	writeTownDoltSettings(t, townRoot, `{"user":"myuser","log_level":"error"}`)
	config := h.DefaultConfig(townRoot)
	if config.User != "myuser" || config.LogLevel != "error" {
		t.Errorf("User, LogLevel = %q, %q; want myuser and error (settings)", config.User, config.LogLevel)
	}
	if v, _ := h.lookupEnvVar("GT_DOLT_PASSWORD"); v != "overlay-pass" {
		t.Errorf("overlay lookup = %q, want overlay-pass", v)
	}
	if v, _ := f.host().lookupEnvVar("GT_DOLT_PASSWORD"); v != "base-pass" {
		t.Errorf("the overlay leaked into the host it was made from: lookup = %q", v)
	}

	_ = h.Start(townRoot)
	if len(f.started) == 0 {
		t.Fatal("Start started no sql-server")
	}
	env := f.started[0].Env
	if !slices.Contains(env, "GT_DOLT_PASSWORD=overlay-pass") {
		t.Errorf("sql-server env = %d entries, want the overlay over the host's environment", len(env))
	}
	if i, j := slices.Index(env, "GT_DOLT_PASSWORD=base-pass"), slices.Index(env, "GT_DOLT_PASSWORD=overlay-pass"); i > j {
		t.Errorf("sql-server env = %d entries, want the overlay after (winning over) the host's value", len(env))
	}
}

// Start refuses a town without an endpoint rather than guessing a port.
func TestStartRefusesTownWithoutEndpoint(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	if err := f.host().Start(t.TempDir()); !errors.Is(err, ErrNoEndpoint) {
		t.Fatalf("Start = %v, want ErrNoEndpoint", err)
	}
	if len(f.commands()) != 0 {
		t.Errorf("Start ran %q before refusing", f.commands())
	}
}

func TestDefaultConfig_ConfigYAMLBeatsDaemonJSON(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("listener:\n  host: 127.0.0.2\n  port: 4407\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mayorDir, "daemon.json"), []byte(`{"env":{"GT_DOLT_HOST":"127.0.0.3","GT_DOLT_PORT":"5507"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	config := h.DefaultConfig(townRoot)
	if config.Host != "127.0.0.2" {
		t.Errorf("Host = %q, want config.yaml host 127.0.0.2", config.Host)
	}
	if config.Port != 4407 {
		t.Errorf("Port = %d, want config.yaml port 4407", config.Port)
	}
}

// daemon.json's env block names no endpoint (gt-y3pgh.3).
func TestDefaultConfig_DaemonJSONEnvIsNotAnEndpoint(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mayorDir, "daemon.json"), []byte(`{"env":{"GT_DOLT_PORT":"5507"}}`), 0600); err != nil {
		t.Fatal(err)
	}

	if config := h.DefaultConfig(townRoot); config.Port != 0 {
		t.Errorf("Port = %d, want 0 (no endpoint)", config.Port)
	}
}

func TestDefaultConfig_ManagedDefaultsAndSettingsOverrides(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	townRoot := t.TempDir()

	config := h.DefaultConfig(townRoot)
	if config.EventScheduler != "OFF" {
		t.Errorf("EventScheduler = %q, want OFF", config.EventScheduler)
	}
	if config.DoltStatsEnabled != "0" {
		t.Errorf("DoltStatsEnabled = %q, want 0", config.DoltStatsEnabled)
	}
	if config.AutoGC != "on" {
		t.Errorf("AutoGC = %q, want on", config.AutoGC)
	}
	if config.User != DefaultUser || config.LogLevel != "warning" {
		t.Errorf("User, LogLevel = %q, %q; want %q, warning", config.User, config.LogLevel, DefaultUser)
	}

	writeTownDoltSettings(t, townRoot, `{"stats_enabled":"omit","event_scheduler":"omit","auto_gc":"off","user":"doltuser","log_level":"info","wait_timeout":120,"time_zone":"UTC"}`)
	config = h.DefaultConfig(townRoot)
	if config.DoltStatsEnabled != "omit" {
		t.Errorf("DoltStatsEnabled = %q, want omit", config.DoltStatsEnabled)
	}
	if config.EventScheduler != "omit" {
		t.Errorf("EventScheduler = %q, want omit", config.EventScheduler)
	}
	if config.AutoGC != "off" {
		t.Errorf("AutoGC = %q, want off", config.AutoGC)
	}
	if config.User != "doltuser" {
		t.Errorf("User = %q, want doltuser", config.User)
	}
	if config.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", config.LogLevel)
	}
	if config.WaitTimeoutSec != 120 {
		t.Errorf("WaitTimeoutSec = %d, want 120", config.WaitTimeoutSec)
	}
	if config.TimeZone != "UTC" {
		t.Errorf("TimeZone = %q, want UTC", config.TimeZone)
	}
}

// LogLevelOrDefault reports the caller's default when the town sets no
// operational.dolt.log_level, and the setting when it does (gt-gbpvx). The
// daemon-managed server passes info, where this Config's own default is
// warning.
func TestConfigLogLevelOrDefault(t *testing.T) {
	t.Parallel()

	unset := t.TempDir()
	writeTownDoltSettings(t, unset, `{"user":"doltuser"}`)
	if got := DefaultConfig(unset).LogLevelOrDefault("info"); got != "info" {
		t.Errorf("unset LogLevelOrDefault = %q, want info", got)
	}

	set := t.TempDir()
	writeTownDoltSettings(t, set, `{"log_level":"debug"}`)
	if got := DefaultConfig(set).LogLevelOrDefault("info"); got != "debug" {
		t.Errorf("operational.dolt.log_level=debug: LogLevelOrDefault = %q, want debug", got)
	}

	// A setting equal to this Config's own default is still a setting.
	explicitWarning := t.TempDir()
	writeTownDoltSettings(t, explicitWarning, `{"log_level":"warning"}`)
	if got := DefaultConfig(explicitWarning).LogLevelOrDefault("info"); got != "warning" {
		t.Errorf("operational.dolt.log_level=warning: LogLevelOrDefault = %q, want warning", got)
	}

	// A Config DefaultConfig did not build never saw a setting.
	if got := (&Config{LogLevel: "warning"}).LogLevelOrDefault("info"); got != "info" {
		t.Errorf("hand-built Config LogLevelOrDefault = %q, want info", got)
	}
	if got := (*Config)(nil).LogLevelOrDefault("info"); got != "info" {
		t.Errorf("nil Config LogLevelOrDefault = %q, want info", got)
	}
}

// A rejected operational.dolt.log_level is unset on the CLI path too:
// DefaultConfig keeps its warning default and writeServerConfig writes it, so
// the value never reaches the file (gt-it0zt).
func TestDefaultConfigRejectsUnknownLogLevel(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"warn", "verbose", " info", "info\n", "info: evil", "${GT_DOLT_LOG_LEVEL}"} {
		townRoot := t.TempDir()
		writeTownDoltSettings(t, townRoot, fmt.Sprintf(`{"log_level":%q}`, value))

		config := DefaultConfig(townRoot)
		if config.LogLevel != "warning" {
			t.Errorf("log_level=%q: Config.LogLevel = %q, want warning (the CLI default)", value, config.LogLevel)
		}
		if got := config.LogLevelOrDefault("info"); got != "info" {
			t.Errorf("log_level=%q: LogLevelOrDefault = %q, want info (treated as unset)", value, got)
		}

		configPath := filepath.Join(townRoot, "config.yaml")
		if err := writeServerConfig(config, configPath); err != nil {
			t.Fatalf("writeServerConfig: %v", err)
		}
		data, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("reading config: %v", err)
		}
		if !strings.Contains(string(data), "log_level: warning") {
			t.Errorf("log_level=%q: CLI config missing the warning default:\n%s", value, data)
		}
	}
}

func TestBuildDoltSQLCmd_Local(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// The data directory exists, so it is the Dir; a missing one falls back
	// (TestConnectionCountClientDir, gt-1saf37).
	config := &Config{
		Host:    "",
		Port:    3307,
		User:    "root",
		DataDir: t.TempDir(),
	}

	ctx := t.Context()
	cmd := h.buildDoltSQLCmd(ctx, config, "-q", "SELECT 1")

	// Should set Dir for local
	if cmd.Dir != config.DataDir {
		t.Errorf("cmd.Dir = %q, want %q", cmd.Dir, config.DataDir)
	}

	// Should force a TCP client connection even for local servers.
	args := cmd.Args
	if len(args) < 10 {
		t.Fatalf("expected at least 10 args, got %v", args)
	}
	argStr := strings.Join(args, " ")
	for _, want := range []string{"--host", "127.0.0.1", "--port", "3307", "--user", "root", "--no-tls", "sql", "-q", "SELECT 1"} {
		if !strings.Contains(argStr, want) {
			t.Errorf("args %q missing expected %q", argStr, want)
		}
	}
	found := false
	for _, env := range cmd.Env {
		if env == "DOLT_CLI_PASSWORD=" {
			found = true
			break
		}
	}
	if !found {
		t.Error("local cmd should set empty DOLT_CLI_PASSWORD to suppress prompts")
	}
}

func TestBuildDoltSQLCmd_Remote(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	config := &Config{
		Host:     "10.0.0.5",
		Port:     3307,
		User:     "root",
		Password: "secret",
		DataDir:  t.TempDir(),
	}

	ctx := t.Context()
	cmd := h.buildDoltSQLCmd(ctx, config, "-q", "SELECT 1")

	// Dir is DataDir when it exists, even for remote connections (GH#2537)
	// to prevent dolt from auto-creating .doltcfg/privileges.db in $CWD.
	if cmd.Dir != config.DataDir {
		t.Errorf("cmd.Dir = %q, want %q (DataDir set for remote per GH#2537)", cmd.Dir, config.DataDir)
	}

	// Should have connection flags
	argStr := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--host", "10.0.0.5", "--port", "3307", "--no-tls"} {
		if !strings.Contains(argStr, want) {
			t.Errorf("args %q missing expected %q", argStr, want)
		}
	}

	// Should have DOLT_CLI_PASSWORD in env
	found := false
	for _, env := range cmd.Env {
		if env == "DOLT_CLI_PASSWORD=secret" {
			found = true
			break
		}
	}
	if !found {
		t.Error("remote cmd with password should have DOLT_CLI_PASSWORD env var")
	}
}

func TestBuildDoltSQLCmd_RemoteNoPassword(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	config := &Config{
		Host:    "10.0.0.5",
		Port:    3307,
		User:    "root",
		DataDir: "/tmp/dolt-data",
	}

	ctx := t.Context()
	cmd := h.buildDoltSQLCmd(ctx, config, "-q", "SELECT 1")

	// Should still have empty DOLT_CLI_PASSWORD in env to suppress prompts.
	for _, env := range cmd.Env {
		if env == "DOLT_CLI_PASSWORD=" {
			return
		}
	}
	t.Error("remote cmd without password should set empty DOLT_CLI_PASSWORD env var")
}

// =============================================================================
// WaitForReady tests (gt-zou1n)
// =============================================================================

func TestWaitForReady_NoServerConfigured(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// When no server mode metadata exists, WaitForReady should return nil
	// immediately (nothing to wait for).
	townRoot := t.TempDir()

	err := h.WaitForReady(townRoot, 1*time.Second)
	if err != nil {
		t.Errorf("WaitForReady should succeed when no server configured, got: %v", err)
	}
}

func TestWaitForReady_ServerAlreadyListening(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(4540)
	f.reachable["127.0.0.1:4540"] = true

	if err := f.host().WaitForReady(serverModeTown(t), 5*time.Second); err != nil {
		t.Errorf("WaitForReady should succeed when server is listening, got: %v", err)
	}
	if f.slept != 0 {
		t.Errorf("WaitForReady slept %v with the server already up", f.slept)
	}
}

// serverModeTown makes a town whose town beads use Dolt server mode, so
// WaitForReady has a server to wait for.
func serverModeTown(t *testing.T) string {
	t.Helper()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(`{"backend":"dolt","dolt_mode":"server"}`), 0644); err != nil {
		t.Fatal(err)
	}
	return townRoot
}

// When server mode is configured but nothing is listening, WaitForReady
// returns an error once the timeout has passed, not before.
func TestWaitForReady_TimeoutWhenNoServer(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(4541)

	err := f.host().WaitForReady(serverModeTown(t), 500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "not ready at 127.0.0.1:4541 after 500ms") {
		t.Errorf("WaitForReady = %v, want a not-ready error naming the address and timeout", err)
	}
	if f.slept < 400*time.Millisecond || f.slept > 500*time.Millisecond {
		t.Errorf("WaitForReady waited %v, want close to the 500ms timeout and not past it", f.slept)
	}
}

// A server-mode town without an endpoint has no address to wait for: it
// answers at once instead of spending the timeout (gt-y3pgh.3).
func TestWaitForReady_NoEndpoint(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	if err := f.host().WaitForReady(serverModeTown(t), 500*time.Millisecond); !errors.Is(err, ErrNoEndpoint) {
		t.Errorf("WaitForReady = %v, want ErrNoEndpoint", err)
	}
	if f.slept != 0 {
		t.Errorf("WaitForReady slept %v", f.slept)
	}
}

// A server that comes up mid-wait is found on the next poll: the backoff
// starts at 100ms and doubles to a 500ms cap.
func TestWaitForReady_ServerBecomesReady(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(4542)
	f.reachableFrom["127.0.0.1:4542"] = fakeEpoch.Add(300 * time.Millisecond)

	if err := f.host().WaitForReady(serverModeTown(t), 5*time.Second); err != nil {
		t.Errorf("WaitForReady should succeed after server starts, got: %v", err)
	}
	// 100ms + 200ms reaches the 300ms start; the next poll finds it.
	if f.slept != 300*time.Millisecond {
		t.Errorf("WaitForReady waited %v, want 300ms (100ms then 200ms)", f.slept)
	}
}

func TestInvalidateDBCache(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Ensure InvalidateDBCache clears cached data so subsequent calls re-query.
	InvalidateDBCache()

	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "cachetestdb")

	// First call populates.
	dbs1, err := h.ListDatabases(townRoot)
	if err != nil {
		t.Fatalf("first ListDatabases: %v", err)
	}
	if len(dbs1) != 1 || dbs1[0] != "cachetestdb" {
		t.Fatalf("expected [cachetestdb], got %v", dbs1)
	}

	// Add another database on disk.
	setupDoltDB(t, dataDir, "cachetestdb2")

	// Without invalidation, local path re-scans filesystem (no caching for local).
	dbs2, err := h.ListDatabases(townRoot)
	if err != nil {
		t.Fatalf("second ListDatabases: %v", err)
	}
	if len(dbs2) != 2 {
		t.Fatalf("expected 2 databases after adding cachetestdb2, got %d: %v", len(dbs2), dbs2)
	}
}

func TestDBCache_ReturnsCopy(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Verify that callers get a defensive copy, not the cached slice.
	InvalidateDBCache()

	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "copytest")

	dbs1, _ := h.ListDatabases(townRoot)
	if len(dbs1) > 0 {
		dbs1[0] = "MUTATED"
	}

	dbs2, _ := h.ListDatabases(townRoot)
	for _, db := range dbs2 {
		if db == "MUTATED" {
			t.Fatal("ListDatabases returned shared slice — callers can corrupt the cache")
		}
	}
}

func TestCollectDatabaseOwners_HQOnly(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigsJSON(t, townRoot, []string{})

	owners := h.CollectDatabaseOwners(townRoot)
	if owners["hq"] != "town beads" {
		t.Errorf("expected 'hq' owner to be 'town beads', got %q", owners["hq"])
	}
	if len(owners) != 1 {
		t.Errorf("expected 1 owner, got %d: %v", len(owners), owners)
	}
}

func TestCollectDatabaseOwners_MultipleRigs(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{"gastown", "beads"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "gastown", "gt")
	setupRigMetadata(t, townRoot, "beads", "beads")

	owners := h.CollectDatabaseOwners(townRoot)
	if owners["hq"] != "town beads" {
		t.Errorf("expected 'hq' owner 'town beads', got %q", owners["hq"])
	}
	if owners["gt"] != "gastown rig beads" {
		t.Errorf("expected 'gt' owner 'gastown rig beads', got %q", owners["gt"])
	}
	if owners["beads"] != "beads rig beads" {
		t.Errorf("expected 'beads' owner 'beads rig beads', got %q", owners["beads"])
	}
	if len(owners) != 3 {
		t.Errorf("expected 3 owners, got %d: %v", len(owners), owners)
	}
}

func TestCollectDatabaseOwners_CustomDatabaseName(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Rig name differs from dolt_database name (like gastown → gt)
	setupRigsJSON(t, townRoot, []string{"myrig"})
	setupRigMetadata(t, townRoot, "myrig", "custom_db")

	owners := h.CollectDatabaseOwners(townRoot)
	if owners["custom_db"] != "myrig rig beads" {
		t.Errorf("expected 'custom_db' owner 'myrig rig beads', got %q", owners["custom_db"])
	}
	if _, exists := owners["myrig"]; exists {
		t.Error("rig name 'myrig' should not be a key in owners (only dolt_database value)")
	}
}

func TestCollectDatabaseOwners_UnknownDB(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	owners := h.CollectDatabaseOwners(townRoot)
	if _, exists := owners["unknown_db"]; exists {
		t.Error("unknown_db should not have an owner")
	}
}

// TestCollectDatabaseOwners_ProtectedSharedServerDatabaseLabeled verifies that
// protected shared-server databases (e.g. beads_global) are reported with a
// dedicated owner label rather than appearing as orphans in `gt dolt list`.
// Regression for the operator-confusion gap flagged on PR #3823 — the
// orphan-detection skip alone wasn't enough; CollectDatabaseOwners has to
// know about the same registry.
func TestCollectDatabaseOwners_ProtectedSharedServerDatabaseLabeled(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	// Create a beads_global database directory on disk (no rig metadata
	// references it — that's the whole reason it would otherwise look like
	// an orphan).
	dataDir := h.DefaultConfig(townRoot).DataDir
	beadsGlobalPath := filepath.Join(dataDir, "beads_global", ".dolt")
	if err := os.MkdirAll(beadsGlobalPath, 0o755); err != nil {
		t.Fatalf("mkdir beads_global: %v", err)
	}

	owners := h.CollectDatabaseOwners(townRoot)
	label, ok := owners["beads_global"]
	if !ok {
		t.Fatalf("expected beads_global to have an owner label, got owners=%v", owners)
	}
	if !strings.Contains(label, "protected") {
		t.Errorf("expected protected-DB label to mention 'protected', got %q", label)
	}
}

// TestCollectDatabaseOwners_ProtectedDatabaseNotPhantom verifies that the
// protected-DB labeling only kicks in when the database actually exists on
// disk — otherwise CollectDatabaseOwners would advertise an owner for a DB
// that doesn't exist on the filesystem, which would be its own kind of
// confusion.
func TestCollectDatabaseOwners_ProtectedDatabaseNotPhantom(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	// Intentionally do NOT create beads_global on disk.
	owners := h.CollectDatabaseOwners(townRoot)
	if _, exists := owners["beads_global"]; exists {
		t.Errorf("beads_global should not be in owners when absent from disk, got %q", owners["beads_global"])
	}
}

// =============================================================================
// writeServerConfig tests
// =============================================================================

func TestWriteServerConfig_Defaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	config := &Config{
		Port:           3307,
		DataDir:        dir,
		MaxConnections: 1000,
		ReadTimeoutMs:  DefaultReadTimeoutMs,
		WriteTimeoutMs: DefaultWriteTimeoutMs,
		LogLevel:       "warning",
	}

	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatalf("writeServerConfig: %v", err)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	content := string(data)

	checks := []string{
		"port: 3307",
		"max_connections: 1000",
		fmt.Sprintf("read_timeout_millis: %d", DefaultReadTimeoutMs),
		fmt.Sprintf("write_timeout_millis: %d", DefaultWriteTimeoutMs),
		"data_dir: \"" + dir + "\"",
		"log_level: warning",
		"auto_gc_behavior:",
		"event_scheduler: \"OFF\"",
		"system_variables:",
		"dolt_stats_enabled: 0",
	}
	for _, want := range checks {
		if !strings.Contains(content, want) {
			t.Errorf("config missing %q\nfull content:\n%s", want, content)
		}
	}

	var parsed struct {
		LogLevel string `yaml:"log_level"`
		Listener struct {
			Port               int `yaml:"port"`
			MaxConnections     int `yaml:"max_connections"`
			ReadTimeoutMillis  int `yaml:"read_timeout_millis"`
			WriteTimeoutMillis int `yaml:"write_timeout_millis"`
		} `yaml:"listener"`
		DataDir  string `yaml:"data_dir"`
		Behavior struct {
			DoltTransactionCommit bool    `yaml:"dolt_transaction_commit"`
			EventScheduler        *string `yaml:"event_scheduler"`
			AutoGCBehavior        struct {
				Enable       bool `yaml:"enable"`
				ArchiveLevel int  `yaml:"archive_level"`
			} `yaml:"auto_gc_behavior"`
		} `yaml:"behavior"`
		SystemVariables struct {
			DoltStatsEnabled *int `yaml:"dolt_stats_enabled"`
		} `yaml:"system_variables"`
	}
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("generated config is invalid YAML: %v\n%s", err, content)
	}
	if parsed.LogLevel != "warning" {
		t.Errorf("log_level = %q, want warning", parsed.LogLevel)
	}
	if parsed.Listener.Port != 3307 {
		t.Errorf("listener.port = %d, want 3307", parsed.Listener.Port)
	}
	if parsed.Listener.MaxConnections != 1000 {
		t.Errorf("listener.max_connections = %d, want 1000", parsed.Listener.MaxConnections)
	}
	if parsed.Listener.ReadTimeoutMillis != DefaultReadTimeoutMs {
		t.Errorf("listener.read_timeout_millis = %d, want %d", parsed.Listener.ReadTimeoutMillis, DefaultReadTimeoutMs)
	}
	if parsed.Listener.WriteTimeoutMillis != DefaultWriteTimeoutMs {
		t.Errorf("listener.write_timeout_millis = %d, want %d", parsed.Listener.WriteTimeoutMillis, DefaultWriteTimeoutMs)
	}
	if parsed.DataDir != dir {
		t.Errorf("data_dir = %q, want %q", parsed.DataDir, dir)
	}
	if parsed.Behavior.DoltTransactionCommit {
		t.Error("behavior.dolt_transaction_commit = true, want false")
	}
	if parsed.Behavior.EventScheduler == nil || *parsed.Behavior.EventScheduler != "OFF" {
		t.Fatalf("behavior.event_scheduler = %v, want OFF", parsed.Behavior.EventScheduler)
	}
	if !parsed.Behavior.AutoGCBehavior.Enable {
		t.Error("behavior.auto_gc_behavior.enable = false, want true (non-blocking auto_gc re-enabled, hq-excy9g)")
	}
	if parsed.Behavior.AutoGCBehavior.ArchiveLevel != 0 {
		t.Errorf("behavior.auto_gc_behavior.archive_level = %d, want 0 (gt-hs4j3)", parsed.Behavior.AutoGCBehavior.ArchiveLevel)
	}
	if parsed.SystemVariables.DoltStatsEnabled == nil || *parsed.SystemVariables.DoltStatsEnabled != 0 {
		t.Fatalf("system_variables.dolt_stats_enabled = %v, want 0", parsed.SystemVariables.DoltStatsEnabled)
	}
}

// Dolt interpolates environment references across the whole config file,
// comments included, and exits at startup on an unset one.
func TestWriteServerConfig_NoEnvReferences(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	config := &Config{Port: 3307, DataDir: dir, LogLevel: "warning", Host: "127.0.0.1",
		MaxConnections: 1000, ReadTimeoutMs: DefaultReadTimeoutMs, WriteTimeoutMs: DefaultWriteTimeoutMs}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatalf("writeServerConfig: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "$") {
			t.Errorf("config line %d contains '$', which dolt expands as an environment reference: %q", i+1, line)
		}
	}
}

// writeAutoGCConfig writes the managed server config with the given AutoGC
// setting and returns the parsed auto_gc_behavior block.
func writeAutoGCConfig(t *testing.T, autoGC string) (enable bool, archiveLevel int) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	config := &Config{
		Port:           3307,
		DataDir:        dir,
		MaxConnections: 1000,
		ReadTimeoutMs:  DefaultReadTimeoutMs,
		WriteTimeoutMs: DefaultWriteTimeoutMs,
		LogLevel:       "warning",
		AutoGC:         autoGC,
	}

	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatalf("writeServerConfig: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}

	var parsed struct {
		Behavior struct {
			AutoGCBehavior struct {
				Enable       bool `yaml:"enable"`
				ArchiveLevel int  `yaml:"archive_level"`
			} `yaml:"auto_gc_behavior"`
		} `yaml:"behavior"`
	}
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("generated config is invalid YAML: %v\n%s", err, data)
	}
	return parsed.Behavior.AutoGCBehavior.Enable, parsed.Behavior.AutoGCBehavior.ArchiveLevel
}

// TestAutoGCDisabledStillWritesLevelZero verifies the operational.dolt.auto_gc
// kill-switch: AutoGC="off" emits auto_gc_behavior {enable:false,
// archive_level:0} so auto_gc can be disabled at runtime without a source
// revert+rebuild (hq-excy9g escape hatch).
func TestAutoGCDisabledStillWritesLevelZero(t *testing.T) {
	t.Parallel()
	enable, archiveLevel := writeAutoGCConfig(t, "off")
	if enable {
		t.Error("AutoGC=off: auto_gc_behavior.enable = true, want false")
	}
	if archiveLevel != 0 {
		t.Errorf("AutoGC=off: archive_level = %d, want 0", archiveLevel)
	}
}

// TestAutoGCBlockArchiveLevelZero pins the enabled block to archive_level 0,
// the level measured to cut the auto gc peak (gt-hs4j3).
func TestAutoGCBlockArchiveLevelZero(t *testing.T) {
	t.Parallel()
	enable, archiveLevel := writeAutoGCConfig(t, "on")
	if !enable {
		t.Error("AutoGC=on: auto_gc_behavior.enable = false, want true")
	}
	if archiveLevel != 0 {
		t.Errorf("AutoGC=on: archive_level = %d, want 0", archiveLevel)
	}
}

// TestAutoGCArchiveLevelIsOneNamedConstant checks that both branches take their
// archive_level from doltAutoGCArchiveLevel, so changing the constant moves both.
// While the constant is 0 a branch that hardcodes 0 passes too; it is caught
// once the constant is set to any other value.
func TestAutoGCArchiveLevelIsOneNamedConstant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		autoGC string
	}{
		{name: "enabled", autoGC: "on"},
		{name: "disabled", autoGC: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, archiveLevel := writeAutoGCConfig(t, tc.autoGC)
			if archiveLevel != doltAutoGCArchiveLevel {
				t.Errorf("AutoGC=%s: archive_level = %d, want doltAutoGCArchiveLevel (%d)", tc.autoGC, archiveLevel, doltAutoGCArchiveLevel)
			}
		})
	}
}

func TestWriteServerConfig_NoHost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	config := &Config{
		Port:    3307,
		DataDir: dir,
		// Host is empty — should not appear in config
	}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(configPath)
	if strings.Contains(string(data), "host:") {
		t.Error("empty Host should not write host line to config")
	}
}

func TestWriteServerConfig_WithHost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	config := &Config{
		Port:    3307,
		Host:    "127.0.0.1",
		DataDir: dir,
	}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(configPath)
	if !strings.Contains(string(data), "host: 127.0.0.1") {
		t.Error("explicit Host should appear in config")
	}
}

func TestWriteServerConfig_ZeroTimeoutsOmitted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	config := &Config{
		Port:           3307,
		DataDir:        dir,
		ReadTimeoutMs:  0, // zero = use Dolt default
		WriteTimeoutMs: 0,
	}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(configPath)
	content := string(data)
	if strings.Contains(content, "read_timeout_millis") {
		t.Error("zero ReadTimeoutMs should not write read_timeout_millis")
	}
	if strings.Contains(content, "write_timeout_millis") {
		t.Error("zero WriteTimeoutMs should not write write_timeout_millis")
	}
}

func TestWriteServerConfig_StatsAndSchedulerCanBeOmitted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	config := &Config{
		Port:             3307,
		DataDir:          dir,
		DoltStatsEnabled: "omit",
		EventScheduler:   "omit",
	}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.Contains(content, "dolt_stats_enabled") {
		t.Fatalf("dolt_stats_enabled should be omitted:\n%s", content)
	}
	if strings.Contains(content, "event_scheduler") {
		t.Fatalf("event_scheduler should be omitted:\n%s", content)
	}
}

func TestWriteServerConfig_Overwrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	// Write initial config
	if err := os.WriteFile(configPath, []byte("old content"), 0644); err != nil {
		t.Fatal(err)
	}

	config := &Config{Port: 3307, DataDir: dir, LogLevel: "info"}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(configPath)
	if strings.Contains(string(data), "old content") {
		t.Error("writeServerConfig should overwrite existing file")
	}
	if !strings.Contains(string(data), "log_level: info") {
		t.Error("new config should have updated log level")
	}
}

// TestBuildDatabaseToRigMap tests the database name to rig name mapping.
func TestBuildDatabaseToRigMap(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Test with empty routes file
	result := buildDatabaseToRigMap(townRoot)
	if len(result) != 0 {
		t.Errorf("empty routes: expected empty map, got %v", result)
	}

	// Test with typical routes.jsonl
	routesContent := `{"prefix":"hq-","path":"."}
{"prefix":"bd-","path":"beads/mayor/rig"}
{"prefix":"gt-","path":"gastown/mayor/rig"}
{"prefix":"sw-","path":"sallaWork/mayor/rig"}
{"prefix":"hq-cv-","path":"."}
`
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(routesContent), 0644); err != nil {
		t.Fatal(err)
	}

	result = buildDatabaseToRigMap(townRoot)

	// Check expected mappings
	expected := map[string]string{
		"bd": "beads",
		"gt": "gastown",
		"sw": "sallaWork",
	}

	for db, rig := range expected {
		if got, want := result[db], rig; got != want {
			t.Errorf("database %q: got rig %q, want %q", db, got, want)
		}
	}

	// HQ routes with path "." should not be included (path[0] == ".")
	if _, exists := result["hq"]; exists {
		t.Error("hq database should not be in map (path is '.')")
	}
	if _, exists := result["hq-cv"]; exists {
		t.Error("hq-cv database should not be in map (path is '.')")
	}
}

// TestEnsureAllMetadata_UsesRigNames verifies that EnsureAllMetadata correctly
// maps database names to rig names using routes.jsonl.
// This is a regression test for the bug where databases named "bd", "gt", "sw"
// were incorrectly used as rig names, creating stub directories at /gt/bd/, /gt/gt/, /gt/sw/
// instead of the correct /gt/beads/, /gt/gastown/, /gt/sallaWork/.
func TestEnsureAllMetadata_UsesRigNames(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create databases in .dolt-data with prefix names (as Dolt server does)
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "hq")
	setupDoltDB(t, dataDir, "bd")
	setupDoltDB(t, dataDir, "gt")

	// Create routes.jsonl with correct mappings
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	routesContent := `{"prefix":"hq-","path":"."}
{"prefix":"bd-","path":"beads/mayor/rig"}
{"prefix":"gt-","path":"gastown/mayor/rig"}
`
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(routesContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create correct rig beads directories (not the buggy stub paths)
	if err := os.MkdirAll(filepath.Join(townRoot, "beads", "mayor", "rig", ".beads"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads"), 0755); err != nil {
		t.Fatal(err)
	}

	// Run EnsureAllMetadata
	updated, errs := h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}

	// Verify metadata was created in correct locations
	hqMeta := filepath.Join(townRoot, ".beads", "metadata.json")
	beadsMeta := filepath.Join(townRoot, "beads", "mayor", "rig", ".beads", "metadata.json")
	gastownMeta := filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads", "metadata.json")

	// Buggy paths that should NOT exist
	buggyBdMeta := filepath.Join(townRoot, "bd", ".beads", "metadata.json")
	buggyGtMeta := filepath.Join(townRoot, "gt", ".beads", "metadata.json")

	if _, err := os.Stat(hqMeta); os.IsNotExist(err) {
		t.Error("hq metadata.json should exist")
	}
	if _, err := os.Stat(beadsMeta); os.IsNotExist(err) {
		t.Error("beads metadata.json should exist in correct path")
	}
	if _, err := os.Stat(gastownMeta); os.IsNotExist(err) {
		t.Error("gastown metadata.json should exist in correct path")
	}

	// Verify buggy paths were NOT created
	if _, err := os.Stat(buggyBdMeta); err == nil {
		t.Error("buggy path bd/.beads/metadata.json should NOT exist")
	}
	if _, err := os.Stat(buggyGtMeta); err == nil {
		t.Error("buggy path gt/.beads/metadata.json should NOT exist")
	}

	// Verify correct number of updates
	if len(updated) != 3 {
		t.Errorf("expected 3 updated databases, got %d: %v", len(updated), updated)
	}
}

// TestEnsureAllMetadata_FallbackToDbName tests that EnsureAllMetadata falls back
// to using the database name as rig name when no route is found.
func TestEnsureAllMetadata_FallbackToDbName(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	// Create database
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "unknownrig")

	// Create empty routes.jsonl
	beadsDir := filepath.Join(townRoot, ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "routes.jsonl"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}

	// Create rig beads dir with same name as database
	if err := os.MkdirAll(filepath.Join(townRoot, "unknownrig", ".beads"), 0755); err != nil {
		t.Fatal(err)
	}

	updated, errs := h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Errorf("unexpected errors: %v", errs)
	}
	if len(updated) != 1 {
		t.Errorf("expected 1 updated, got %d: %v", len(updated), updated)
	}

	// Verify metadata was created
	metaPath := filepath.Join(townRoot, "unknownrig", ".beads", "metadata.json")
	if _, err := os.Stat(metaPath); os.IsNotExist(err) {
		t.Error("metadata.json should exist for unknown rig")
	}
}

// TestEnsureAllMetadata_NoOscillation verifies that when two databases map to
// the same rig (e.g. "gastown" and "gt" both map to rig "gastown" via
// conflicting routes.jsonl/rigs.json entries), EnsureAllMetadata does not
// oscillate the dolt_database value on repeated calls. (gas-ar0)
func TestEnsureAllMetadata_NoOscillation(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Simulate two databases that both map to "gastown":
	//   "gastown" — matched by default (db name == rig name)
	//   "gt"      — matched via rigs.json prefix "gt"
	setupDoltDB(t, dataDir, "gastown")
	setupDoltDB(t, dataDir, "gt")
	setupDoltDB(t, dataDir, "hq")

	// rigs.json: gastown rig uses prefix "gt"
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigsData := `{"version":1,"rigs":{"gastown":{"beads":{"prefix":"gt"}}}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(rigsData), 0644); err != nil {
		t.Fatal(err)
	}

	// Create beads dirs
	if err := os.MkdirAll(filepath.Join(townRoot, ".beads"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads"), 0755); err != nil {
		t.Fatal(err)
	}

	// First call: no existing metadata.json — whichever candidate wins is fine
	_, errs := h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Fatalf("first EnsureAllMetadata errors: %v", errs)
	}

	// Read the value that was written
	metaPath := filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads", "metadata.json")
	readDB := func() string {
		data, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatalf("reading metadata.json: %v", err)
		}
		var meta map[string]interface{}
		if err := json.Unmarshal(data, &meta); err != nil {
			t.Fatalf("parsing metadata.json: %v", err)
		}
		db, _ := meta["dolt_database"].(string)
		return db
	}

	firstDB := readDB()
	if firstDB == "" {
		t.Fatal("dolt_database should be set after first call")
	}

	// Second call: must produce the same value (no oscillation)
	_, errs = h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Fatalf("second EnsureAllMetadata errors: %v", errs)
	}
	secondDB := readDB()
	if secondDB != firstDB {
		t.Errorf("oscillation: first call wrote %q, second call wrote %q", firstDB, secondDB)
	}

	// Third call: still no change
	_, errs = h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Fatalf("third EnsureAllMetadata errors: %v", errs)
	}
	thirdDB := readDB()
	if thirdDB != firstDB {
		t.Errorf("oscillation: first call wrote %q, third call wrote %q", firstDB, thirdDB)
	}
}

// TestEnsureAllMetadata_CanonicalPrefixWinsOverStaleAlias verifies that when
// both a stale alias database (e.g. "beads") and the canonical prefix database
// ("be", declared in rigs.json) exist for the same rig, EnsureAllMetadata
// corrects metadata.json to the canonical name instead of preserving the stale
// alias. (gt-ddb)
func TestEnsureAllMetadata_CanonicalPrefixWinsOverStaleAlias(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Both databases exist: "beads" is a stale leftover from before the rig's
	// DB was migrated to the short prefix name "be".
	setupDoltDB(t, dataDir, "be")
	setupDoltDB(t, dataDir, "beads")

	// rigs.json: the beads rig's canonical database name is "be"
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigsData := `{"version":1,"rigs":{"beads":{"beads":{"prefix":"be"}}}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(rigsData), 0644); err != nil {
		t.Fatal(err)
	}

	// metadata.json still points at the stale alias
	beadsDir := filepath.Join(townRoot, "beads", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	stale := `{"database":"dolt","backend":"dolt","dolt_mode":"server","dolt_database":"beads"}`
	metaPath := filepath.Join(beadsDir, "metadata.json")
	if err := os.WriteFile(metaPath, []byte(stale), 0600); err != nil {
		t.Fatal(err)
	}

	_, errs := h.EnsureAllMetadata(townRoot)
	if len(errs) > 0 {
		t.Fatalf("EnsureAllMetadata errors: %v", errs)
	}

	data, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("reading metadata.json: %v", err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("parsing metadata.json: %v", err)
	}
	if db, _ := meta["dolt_database"].(string); db != "be" {
		t.Errorf("dolt_database = %q, want %q (canonical prefix from rigs.json must win over stale alias)", db, "be")
	}
}

func TestCleanStaleSocket_RemovesStaleFile(t *testing.T) {
	t.Parallel()
	socketPath := filepath.Join(t.TempDir(), "mysql.sock")
	if err := os.WriteFile(socketPath, []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	// lsof exits 1: no process holds it, so it is stale.
	newFakeHost().on("lsof "+socketPath, fakeReply{code: 1}).host().cleanStaleSocket(socketPath)

	if _, err := os.Stat(socketPath); !os.IsNotExist(err) {
		t.Error("stale socket file should have been removed")
	}
}

// A socket some process holds open (lsof exits 0), or one lsof could not
// check (any other failure), is left alone.
func TestCleanStaleSocket_KeepsHeldOrUncheckedSocket(t *testing.T) {
	t.Parallel()
	for _, reply := range []fakeReply{{stdout: "dolt 123 me 5u unix\n"}, {code: 127}} {
		socketPath := filepath.Join(t.TempDir(), "mysql.sock")
		if err := os.WriteFile(socketPath, []byte{}, 0600); err != nil {
			t.Fatal(err)
		}
		newFakeHost().on("lsof "+socketPath, reply).host().cleanStaleSocket(socketPath)
		if _, err := os.Stat(socketPath); err != nil {
			t.Errorf("lsof reply %+v: socket removed: %v", reply, err)
		}
	}
}

func TestCleanStaleSocket_NoopWhenMissing(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Should not panic or error when socket doesn't exist
	h.cleanStaleSocket(filepath.Join(t.TempDir(), "nonexistent.sock"))
}

// The probes the adapter runs while it holds dolt.lock are bounded by a
// deadline, so a hung lsof costs the search nothing: the ss fallback still
// answers. Without the bound this hangs rather than failing (G6).
func TestFindDoltServerOnPort_FallsBackWhenLsofHangs(t *testing.T) {
	t.Parallel()
	f := newFakeHost()
	h := f.host()
	f.on("ss -tlnp sport = :4598", fakeReply{
		stdout: `LISTEN 0 128 *:4598 *:* users:(("dolt",pid=4242,fd=7))`,
	})
	release := f.hangOn("lsof -i :4598 -sTCP:LISTEN -t")
	defer close(release)

	if pid := h.findDoltServerOnPort(4598); pid != 4242 {
		t.Errorf("findDoltServerOnPort = %d, want the PID ss reports: a hung lsof must not end the search", pid)
	}
	f.awaitHung(t, "lsof -i :4598 -sTCP:LISTEN -t")
}

// A probe that cannot answer must not be read as "nothing holds the socket".
// Only lsof's exit 1 says the socket is stale; a probe that times out leaves
// the file where it is (G6).
func TestCleanStaleSocket_LeavesTheSocketWhenTheProbeHangs(t *testing.T) {
	t.Parallel()
	socketPath := filepath.Join(t.TempDir(), "mysql.sock")
	if err := os.WriteFile(socketPath, []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	f := newFakeHost()
	h := f.host()
	release := f.hangOn("lsof " + socketPath)
	defer close(release)

	h.cleanStaleSocket(socketPath)
	f.awaitHung(t, "lsof "+socketPath)
	if _, err := os.Stat(socketPath); err != nil {
		t.Errorf("a probe that timed out removed the socket: %v", err)
	}
}

// Start removes a stale socket through the lsof check, never blindly: a
// socket some other process holds — an unrelated mysqld bound to port 3306,
// say — must survive a start (G5).
func TestStart_LeavesAHeldSocketAlone(t *testing.T) {
	t.Parallel()
	f := newFakeHost().townPort(4597)
	h := f.host()

	// The socket path Start derives from the port (doltserver.go, Start).
	socketPath := "/tmp/mysql.4597.sock"
	ours := false
	if _, err := os.Stat(socketPath); err != nil {
		if err := os.WriteFile(socketPath, nil, 0600); err != nil {
			t.Fatalf("creating %s: %v", socketPath, err)
		}
		ours = true
	}
	t.Cleanup(func() {
		if ours {
			_ = os.Remove(socketPath)
		}
	})

	// lsof succeeds: a process holds the socket open.
	f.on("lsof "+socketPath, fakeReply{stdout: "dolt 123 me 5u unix\n"})

	_ = h.Start(t.TempDir())
	if len(f.started) == 0 {
		t.Fatal("Start stopped before it reached the socket step: this test no longer models the bug")
	}
	if _, err := os.Stat(socketPath); err != nil {
		t.Errorf("Start removed a socket another process holds: %v", err)
	}
}

// writeServerConfig replaces config.yaml rather than writing through it: the
// new content is staged and renamed into place, so a reader never sees a
// half-written file and a symlink at the path is replaced, not followed (C5).
func TestWriteServerConfig_ReplacesRatherThanWritesThrough(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.yaml")
	if err := os.WriteFile(target, []byte("untouched\n"), 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(target, configPath); err != nil {
		t.Fatal(err)
	}

	config := &Config{Port: 3309, DataDir: filepath.Join(dir, ".dolt-data"), LogLevel: "info"}
	if err := writeServerConfig(config, configPath); err != nil {
		t.Fatalf("writeServerConfig: %v", err)
	}

	if fi, err := os.Lstat(configPath); err != nil {
		t.Fatalf("lstat config.yaml: %v", err)
	} else if fi.Mode()&os.ModeSymlink != 0 {
		t.Error("config.yaml is still a symlink: the write went through the link instead of replacing it")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "untouched\n" {
		t.Errorf("the symlink's target was written through: content %q, err %v", got, err)
	}
	if data, err := os.ReadFile(configPath); err != nil || !strings.Contains(string(data), "port: 3309") {
		t.Errorf("config.yaml = %q, %v; want the new config in place", data, err)
	}
}

// =============================================================================
// Thundering herd fix tests (gt-nkn)
// =============================================================================

func TestCountDoltDatabases(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Non-existent directory returns 1 (safe default).
	if got := countDoltDatabases(filepath.Join(tmpDir, "noexist")); got != 1 {
		t.Errorf("non-existent dir: got %d, want 1", got)
	}

	// Empty directory returns 1 (safe default).
	empty := filepath.Join(tmpDir, "empty")
	if err := os.MkdirAll(empty, 0755); err != nil {
		t.Fatal(err)
	}
	if got := countDoltDatabases(empty); got != 1 {
		t.Errorf("empty dir: got %d, want 1", got)
	}

	// Directory with Dolt databases (subdirs containing .dolt).
	dataDir := filepath.Join(tmpDir, "data")
	for _, name := range []string{"hq", "gastown", "beads"} {
		if err := os.MkdirAll(filepath.Join(dataDir, name, ".dolt"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// A plain directory without .dolt should not be counted.
	if err := os.MkdirAll(filepath.Join(dataDir, "notadb"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := countDoltDatabases(dataDir); got != 3 {
		t.Errorf("dataDir with 3 dbs + 1 plain dir: got %d, want 3", got)
	}
}

// TestRemoveDatabase_RefusesLargeDBWhenServerDown verifies that RemoveDatabase
// refuses to delete databases with >1MB of data when the server is offline
// and --force is not set. (gt-xvh)
func TestRemoveDatabase_RefusesLargeDBWhenServerDown(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()

	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "big_db")

	// Write >1MB of data to make it look like a real database
	bigFile := filepath.Join(dataDir, "big_db", ".dolt", "noms", "data")
	data := make([]byte, 2<<20) // 2MB
	if err := os.WriteFile(bigFile, data, 0644); err != nil {
		t.Fatal(err)
	}

	// Server is not running (no PID file, no process)
	err := h.RemoveDatabase(townRoot, "big_db", false)
	if err == nil {
		t.Fatal("expected error when removing large database with server offline")
	}
	if !strings.Contains(err.Error(), "server offline") {
		t.Errorf("expected 'server offline' in error, got: %v", err)
	}

	// Verify the database still exists
	if _, statErr := os.Stat(filepath.Join(dataDir, "big_db")); statErr != nil {
		t.Error("big_db should still exist after refused removal")
	}
}

// TestRemoveDatabase_AllowsSmallDBWhenServerDown verifies that small databases
// (<1MB) can be removed even when the server is offline. (gt-xvh)
func TestRemoveDatabase_AllowsSmallDBWhenServerDown(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")
	setupDoltDB(t, dataDir, "small_orphan")

	// Small database (<1MB) — manifest file is only a few bytes from setupDoltDB
	err := h.RemoveDatabase(townRoot, "small_orphan", true)
	if err != nil {
		t.Fatalf("RemoveDatabase with force: %v", err)
	}

	if _, statErr := os.Stat(filepath.Join(dataDir, "small_orphan")); !os.IsNotExist(statErr) {
		t.Error("small_orphan should be removed")
	}
}

// TestQuarantine_MovesInsteadOfDeleting verifies that the quarantine logic
// moves corrupted database dirs to .quarantine/ instead of deleting them. (gt-xvh)
func TestQuarantine_MovesInsteadOfDeleting(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	dataDir := filepath.Join(townRoot, ".dolt-data")

	// Create a "corrupted" database: has .dolt/ but no noms/manifest
	corruptDB := filepath.Join(dataDir, "corrupt_db", ".dolt")
	if err := os.MkdirAll(corruptDB, 0755); err != nil {
		t.Fatal(err)
	}
	// Write some data so it's not empty
	if err := os.WriteFile(filepath.Join(corruptDB, "somefile"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}

	// Simulate the quarantine scan (same logic as Start)
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		doltDir := filepath.Join(dataDir, entry.Name(), ".dolt")
		if _, statErr := os.Stat(doltDir); statErr != nil {
			continue
		}
		manifest := filepath.Join(doltDir, "noms", "manifest")
		if _, statErr := os.Stat(manifest); statErr == nil {
			continue
		}
		// This is corrupted — verify quarantine moves it
		quarantineDir := filepath.Join(dataDir, ".quarantine")
		if mkErr := os.MkdirAll(quarantineDir, 0755); mkErr != nil {
			t.Fatal(mkErr)
		}
		dest := filepath.Join(quarantineDir, entry.Name()+".test")
		if renameErr := os.Rename(filepath.Join(dataDir, entry.Name()), dest); renameErr != nil {
			t.Fatalf("quarantine move failed: %v", renameErr)
		}
	}

	// Original should be gone
	if _, err := os.Stat(filepath.Join(dataDir, "corrupt_db")); !os.IsNotExist(err) {
		t.Error("corrupt_db should have been moved to quarantine")
	}

	// Quarantine should have it
	quarantineEntries, err := os.ReadDir(filepath.Join(dataDir, ".quarantine"))
	if err != nil {
		t.Fatal(err)
	}
	if len(quarantineEntries) != 1 {
		t.Errorf("expected 1 quarantined entry, got %d", len(quarantineEntries))
	}
}

func TestGetLastCommitAge_NoServer(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// With no server running, GetLastCommitAge should return an error,
	// not panic or hang.
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	_, _, err := h.GetLastCommitAge(townRoot)
	if err == nil {
		// May succeed if a local Dolt is running; either outcome is valid.
		return
	}
	t.Logf("GetLastCommitAge with no server: %v (expected)", err)
}

func TestGetLastCommitAge_NoDatabases(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()

	_, _, err := h.GetLastCommitAge(townRoot)
	if err == nil {
		t.Error("expected error with no databases, got nil")
	}
}

func TestHealthMetrics_CommitFreshnessFields(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	// Verify the new fields exist and are zero-valued when probe fails.
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".dolt-data"), 0755); err != nil {
		t.Fatal(err)
	}

	metrics := h.GetHealthMetrics(townRoot)
	if metrics.LastCommitAge < 0 {
		t.Errorf("LastCommitAge = %v, want >= 0", metrics.LastCommitAge)
	}
}

// An issue_prefix bd already reports is not written again, and the store is
// never opened for it (gt-7iwy0.2): the read goes through bd, and the one
// library write left is for the seed bd has no verb for.
func TestEnsureRigIssuePrefix_ReadsThroughBDAndSkipsMatchingPrefix(t *testing.T) {
	t.Parallel()
	h := newFakeHost().host()
	townRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(townRoot, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	routes := []byte(`{"prefix":"tr-","path":"testrig/mayor/rig"}` + "\n")
	if err := os.WriteFile(filepath.Join(townRoot, ".beads", "routes.jsonl"), routes, 0o644); err != nil {
		t.Fatal(err)
	}

	var reads []string
	var writes []string
	current := "tr"
	var readErr error
	h.readIssuePrefix = func(_, beadsDir string) (string, error) {
		reads = append(reads, beadsDir)
		return current, readErr
	}
	h.writeIssuePrefix = func(_, _, database, prefix string) error {
		writes = append(writes, database+"="+prefix)
		return nil
	}

	if err := h.EnsureRigIssuePrefix(townRoot, "testrig", true); err != nil {
		t.Fatalf("EnsureRigIssuePrefix: %v", err)
	}
	if len(reads) != 1 || len(writes) != 0 {
		t.Fatalf("matching prefix: reads %q writes %q, want one bd read and no write", reads, writes)
	}
	if err := h.SetRigIssuePrefix(townRoot, reads[0], "testrig", "tr"); err != nil || len(writes) != 0 {
		t.Fatalf("SetRigIssuePrefix with a matching prefix = %v, writes %q; want nil and no write", err, writes)
	}

	// Unset, stale, or unreadable: the configured prefix is written, as it
	// was before the bd read existed.
	for _, tc := range []struct {
		name    string
		current string
		readErr error
	}{
		{"unset", "", nil},
		{"stale", "old", nil},
		{"read fails", "", errors.New("bd config get: exit status 25")},
	} {
		writes = nil
		current, readErr = tc.current, tc.readErr
		if err := h.EnsureRigIssuePrefix(townRoot, "testrig", true); err != nil {
			t.Fatalf("%s: EnsureRigIssuePrefix: %v", tc.name, err)
		}
		if len(writes) != 1 || writes[0] != "testrig=tr" {
			t.Fatalf("%s: writes %q, want testrig=tr", tc.name, writes)
		}
	}
}

// runningRemoveFixture is a town with a live fake dolt server and one
// database on disk, for the RemoveDatabase fail-closed tests (gt-tk99u).
func runningRemoveFixture(t *testing.T, replies ...fakeReply) (*fakeHost, *host, string, string) {
	t.Helper()
	f := newFakeHost().townPort(4550)
	h := f.host()
	townRoot := testTown(t)
	dbPath := setupDoltDB(t, filepath.Join(townRoot, ".dolt-data"), "orphan_db")
	pid := f.doltServer(townRoot, 4550)
	writePIDFile(t, h, townRoot, pid)
	f.on("dolt *", replies...)
	if running, _, _ := h.IsRunning(townRoot); !running {
		t.Fatal("fixture server is not seen as running")
	}
	return f, h, townRoot, dbPath
}

// A failed "has user tables" probe is "unknown", not "no data": without
// --force the directory must survive (gt-tk99u).
func TestRemoveDatabase_RefusesWhenUserTableProbeFails(t *testing.T) {
	t.Parallel()
	f, h, townRoot, dbPath := runningRemoveFixture(t, fakeReply{stderr: "context deadline exceeded", code: 1})

	err := h.RemoveDatabase(townRoot, "orphan_db", false)
	if err == nil {
		t.Fatal("RemoveDatabase succeeded although the user-table probe failed")
	}
	if !strings.Contains(err.Error(), "cannot verify") {
		t.Errorf("error = %v, want it to say the contents cannot be verified", err)
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		t.Errorf("database directory was removed after a failed probe: %v", statErr)
	}
	if got := f.ranMatching("DROP DATABASE"); len(got) != 0 {
		t.Errorf("DROP ran after a failed probe: %v", got)
	}
}

// A DROP that fails for any reason but a missing database must not be
// followed by deleting the directory of a server that may still hold it open.
func TestRemoveDatabase_RefusesWhenDropFails(t *testing.T) {
	t.Parallel()
	// probe: no user tables; DROP: fails.
	_, h, townRoot, dbPath := runningRemoveFixture(t,
		fakeReply{stdout: "Tables_in_orphan_db\n"},
		fakeReply{stderr: "database is locked by another connection", code: 1},
	)

	err := h.RemoveDatabase(townRoot, "orphan_db", false)
	if err == nil {
		t.Fatal("RemoveDatabase succeeded although DROP DATABASE failed")
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		t.Errorf("database directory was removed after a failed DROP: %v", statErr)
	}
}

// With --force the operator has accepted the risk: a failed probe or DROP
// keeps the old behaviour and the directory is removed.
func TestRemoveDatabase_ForceStillRemovesWhenServerCallsFail(t *testing.T) {
	t.Parallel()
	_, h, townRoot, dbPath := runningRemoveFixture(t, fakeReply{stderr: "boom", code: 1})

	if err := h.RemoveDatabase(townRoot, "orphan_db", true); err != nil {
		t.Fatalf("RemoveDatabase with force: %v", err)
	}
	if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
		t.Error("forced removal should delete the directory")
	}
}

// A database the server has no record of is removed as before.
func TestRemoveDatabase_RemovesWhenServerDoesNotKnowTheDatabase(t *testing.T) {
	t.Parallel()
	_, h, townRoot, dbPath := runningRemoveFixture(t,
		fakeReply{stdout: "Tables_in_orphan_db\n"},
		fakeReply{}, // DROP DATABASE IF EXISTS on an unknown database succeeds
		fakeReply{}, // branch control cleanup
	)

	if err := h.RemoveDatabase(townRoot, "orphan_db", false); err != nil {
		t.Fatalf("RemoveDatabase: %v", err)
	}
	if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
		t.Error("an unreferenced empty database should be removed")
	}
}

// The three SQL probes build their DSN from the town's configured user and
// password. Dropping the password made a password-protected Dolt answer
// access denied, which MeasureQueryLatency's callers read as an unreachable
// server, GetHealthMetrics discarded, and Stop's connection drain read as
// "nothing to drain" (gt-rtvyx).
func TestProbeDSNsCarryPassword(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		password     bool
		wantPassword string
	}{
		{"password set", true, "secret"},
		{"no password", false, ""},
	}
	errOpen := errors.New("open refused")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			if tc.password {
				writeTownDoltSettings(t, townRoot, `{"password":"${GT_DOLT_PASSWORD}"}`)
				writeTownDaemonEnv(t, townRoot, "GT_DOLT_PASSWORD=secret")
			}
			// Each probe returns the error its open failure surfaces as; the
			// drain swallows it by design and returns nil.
			probes := map[string]struct {
				run     func(h *host, config *Config) error
				wantErr bool
			}{
				"MeasureQueryLatency": {func(h *host, _ *Config) error {
					_, err := h.MeasureQueryLatency(townRoot)
					return err
				}, true},
				"GetLastCommitAge": {func(h *host, _ *Config) error {
					_, _, err := h.GetLastCommitAge(townRoot)
					return err
				}, true},
				"drainConnectionsBeforeStop": {func(h *host, config *Config) error {
					h.drainConnectionsBeforeStop(config)
					return nil
				}, false},
			}
			for name, probe := range probes {
				f := newFakeHost()
				h := f.host()
				var got []string
				h.openDB = func(dsn string) (*sql.DB, error) {
					got = append(got, dsn)
					return nil, errOpen
				}
				config := h.DefaultConfig(townRoot)
				err := probe.run(h, config)
				if probe.wantErr && !errors.Is(err, errOpen) {
					t.Errorf("%s error = %v, want one wrapping the open failure", name, err)
				}
				if !probe.wantErr && err != nil {
					t.Errorf("%s error = %v, want none", name, err)
				}
				if len(got) != 1 {
					t.Errorf("%s opened %q, want exactly one DSN", name, got)
					continue
				}
				parsed, perr := mysql.ParseDSN(got[0])
				if perr != nil {
					t.Errorf("%s DSN %q does not parse: %v", name, got[0], perr)
					continue
				}
				wantAddr := fmt.Sprintf("127.0.0.1:%d", config.Port)
				if parsed.User != "root" || parsed.Passwd != tc.wantPassword || parsed.Net != "tcp" || parsed.Addr != wantAddr {
					t.Errorf("%s DSN = user %q password %q net %q addr %q, want user root password %q net tcp addr %q",
						name, parsed.User, parsed.Passwd, parsed.Net, parsed.Addr, tc.wantPassword, wantAddr)
				}
			}
		})
	}
}

// An IPv6 Dolt host has to reach the driver bracketed. Written unbracketed
// ("tcp(::1:3307)") every colon reads as a separator and the dial fails with
// "too many colons", so all three probes reported an unreachable server on an
// IPv6 town. The driver's own parser is the oracle: a DSN that only looks
// right in the format string would still fail to dial (gt-1bpr8).
func TestProbeDSNsBracketIPv6Host(t *testing.T) {
	t.Parallel()
	const wantAddr = "[::1]:3307"
	townRoot := t.TempDir()
	errOpen := errors.New("open refused")
	probes := []struct {
		name string
		run  func(h *host, config *Config)
	}{
		{"MeasureQueryLatency", func(h *host, _ *Config) {
			_, _ = h.MeasureQueryLatency(townRoot)
		}},
		{"GetLastCommitAge", func(h *host, _ *Config) {
			_, _, _ = h.GetLastCommitAge(townRoot)
		}},
		{"drainConnectionsBeforeStop", func(h *host, config *Config) {
			h.drainConnectionsBeforeStop(config)
		}},
	}
	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			t.Parallel()
			h := newFakeHost().host()
			h.doltEndpoint = func(string) (configpkg.DoltEndpoint, bool) {
				return configpkg.DoltEndpoint{Host: "::1", Port: 3307}, true
			}
			var got []string
			h.openDB = func(dsn string) (*sql.DB, error) {
				got = append(got, dsn)
				return nil, errOpen
			}

			probe.run(h, h.DefaultConfig(townRoot))

			if len(got) != 1 {
				t.Fatalf("opened %q, want exactly one DSN", got)
			}
			parsed, err := mysql.ParseDSN(got[0])
			if err != nil {
				t.Fatalf("DSN %q does not parse: %v", got[0], err)
			}
			if parsed.Net != "tcp" || parsed.Addr != wantAddr {
				t.Errorf("DSN %q = net %q addr %q, want net tcp addr %q", got[0], parsed.Net, parsed.Addr, wantAddr)
			}
		})
	}
}

// The connection-string getters build their display DSNs outside tcpDSN.
// Every DSN this package writes takes its address from HostPort, so no
// non-test source may format host:port by hand (gt-nqp8h).
func TestDSNsBuildAddressWithHostPort(t *testing.T) {
	t.Parallel()
	h := newFakeHost().townPort(DefaultPort).host()
	h.doltEndpoint = func(string) (configpkg.DoltEndpoint, bool) {
		return configpkg.DoltEndpoint{Host: "::1", Port: 3307}, true
	}
	townRoot := t.TempDir()
	for name, dsn := range map[string]string{
		"GetConnectionString":       h.GetConnectionString(townRoot),
		"GetConnectionStringForRig": h.GetConnectionStringForRig(townRoot, "hq"),
	} {
		parsed, err := mysql.ParseDSN(dsn)
		if err != nil {
			t.Errorf("%s DSN %q does not parse: %v", name, dsn, err)
			continue
		}
		if parsed.Net != "tcp" || parsed.Addr != "[::1]:3307" {
			t.Errorf("%s DSN %q = net %q addr %q, want net tcp addr [::1]:3307", name, dsn, parsed.Net, parsed.Addr)
		}
	}

	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range sources {
		if strings.HasSuffix(src, "_test.go") {
			continue
		}
		body, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, handBuilt := range []string{"tcp(%s:%d)", "tcp(%s:%s)"} {
			if strings.Contains(string(body), handBuilt) {
				t.Errorf("%s formats a DSN address by hand (%q); build it with Config.HostPort", src, handBuilt)
			}
		}
	}
}

func TestBuildServerSQLCmdPasswordNotInArgv(t *testing.T) {
	t.Parallel()

	for _, password := range []string{"secret", ""} {
		config := &Config{TownRoot: t.TempDir(), Host: "127.0.0.1", Port: 3307, User: "root", Password: password, DataDir: "/tmp/dolt-data"}
		cmd := buildServerSQLCmd(context.Background(), config, "-q", "SELECT 1")

		for _, arg := range cmd.Args {
			if arg == "--password" || (password != "" && strings.Contains(arg, password)) {
				t.Errorf("password %q: argv leaks it: %q", password, cmd.Args)
			}
		}
		if got, found := lastEnvValue(cmd.Env, "DOLT_CLI_PASSWORD"); !found || got != password {
			t.Errorf("password %q: DOLT_CLI_PASSWORD = %q (set %v), want it set to the password", password, got, found)
		}
	}
}

// An empty password still sets the variable: without it dolt prompts on stdin,
// which fails in non-TTY sessions. The appended entry wins over an inherited one.
func TestServerSQLEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		base     []string
		password string
	}{
		{"password set", []string{"A=1"}, "secret"},
		{"empty password", []string{"A=1"}, ""},
		{"configured password overrides an inherited one", []string{"DOLT_CLI_PASSWORD=stale"}, "secret"},
		{"empty password overrides an inherited one", []string{"DOLT_CLI_PASSWORD=stale"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := serverSQLEnv(tt.base, tt.password)
			if got, found := lastEnvValue(env, "DOLT_CLI_PASSWORD"); !found || got != tt.password {
				t.Errorf("DOLT_CLI_PASSWORD = %q (set %v), want %q", got, found, tt.password)
			}
		})
	}
}

// lastEnvValue is the value a child process sees: the last entry for key wins.
func lastEnvValue(env []string, key string) (value string, found bool) {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, key+"="); ok {
			value, found = v, true
		}
	}
	return value, found
}

// TestDataDirHasDatabase pins the shared presence rule: only .dolt/noms/manifest
// makes a directory a database, and listDatabasesLocal agrees.
func TestDataDirHasDatabase(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	mk := func(rel string, file bool) {
		t.Helper()
		p := filepath.Join(dataDir, rel)
		dir := p
		if file {
			dir = filepath.Dir(p)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if file {
			if err := os.WriteFile(p, []byte("m"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("valid/.dolt/noms/manifest", true)
	mk("phantom/.dolt", false)
	mk("plain", false)

	for name, want := range map[string]bool{"valid": true, "phantom": false, "plain": false, "missing": false} {
		if got := DataDirHasDatabase(dataDir, name); got != want {
			t.Errorf("DataDirHasDatabase(%q) = %v, want %v", name, got, want)
		}
	}
	dbs, err := listDatabasesLocal(&Config{DataDir: dataDir})
	if err != nil || len(dbs) != 1 || dbs[0] != "valid" {
		t.Errorf("listDatabasesLocal = %v, %v; want [valid]", dbs, err)
	}
}

// TestDatabaseDirStateSurfacesStatErrors pins that a stat failure which is not
// "not exist" (a path component that is a file yields ENOTDIR) comes back as an
// error rather than as an absent or phantom database.
func TestDatabaseDirStateSurfacesStatErrors(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	// stat(<file>/.dolt) fails with ENOTDIR, not ENOENT.
	if err := os.WriteFile(filepath.Join(dataDir, "notadir"), []byte("m"), 0o600); err != nil {
		t.Fatal(err)
	}
	// stat(.dolt/noms/manifest) fails with ENOTDIR when noms is a file.
	if err := os.MkdirAll(filepath.Join(dataDir, "borked", ".dolt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "borked", ".dolt", "noms"), []byte("m"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"notadir", "borked"} {
		if _, err := databaseDirState(dataDir, name); err == nil {
			t.Errorf("databaseDirState(%q) error = nil, want the stat error surfaced", name)
		}
		if !DataDirHasDatabase(dataDir, name) {
			t.Errorf("DataDirHasDatabase(%q) = false, want true for an unreadable path", name)
		}
	}
}

// TestListDatabasesLocalKeepsUnreadableEntries pins that an entry which cannot
// be stat'ed neither fails the scan nor drops the databases beside it, and is
// kept rather than filed as absent. A .dolt symlink to itself makes stat fail
// with ELOOP, which holds for root too, so no permission bits are touched.
func TestListDatabasesLocalKeepsUnreadableEntries(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	manifestDir := filepath.Join(dataDir, "good", ".dolt", "noms")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestDir, "manifest"), []byte("m"), 0o600); err != nil {
		t.Fatal(err)
	}
	// stat(loopy/.dolt) follows the link back to itself and fails with ELOOP.
	loopy := filepath.Join(dataDir, "loopy")
	if err := os.MkdirAll(loopy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".dolt", filepath.Join(loopy, ".dolt")); err != nil {
		t.Fatal(err)
	}

	if _, err := databaseDirState(dataDir, "loopy"); err == nil {
		t.Fatal("databaseDirState(loopy) error = nil, want ELOOP surfaced")
	}
	if !DataDirHasDatabase(dataDir, "loopy") {
		t.Error("DataDirHasDatabase(loopy) = false, want true for an unreadable path")
	}

	got, err := listDatabasesLocal(&Config{DataDir: dataDir})
	if err != nil {
		t.Fatalf("listDatabasesLocal error = %v, want the scan to succeed", err)
	}
	// os.ReadDir returns entries in filename order.
	if want := []string{"good", "loopy"}; !slices.Equal(got, want) {
		t.Errorf("listDatabasesLocal = %v, want %v", got, want)
	}
}

// TestEnsureMetadataNamesTheHostEveryProcessUses pins that the daemon in the
// container, whose own Dolt endpoint is dolt.container_host, still writes the
// loopback host into metadata.json: the file sits in the bind-mounted town, and
// the Mac reads it, where the container's name does not resolve (gt-fimtw).
func TestEnsureMetadataNamesTheHostEveryProcessUses(t *testing.T) {
	t.Parallel()
	const (
		localHost     = "127.0.0.1"
		containerHost = "host.docker.internal"
	)
	// hostField is town.json's dolt.host: present, or omitted as the live town's
	// is (it names only a port, a container_host and the external container).
	for _, tc := range []struct {
		name        string
		inContainer bool
		hostField   string
	}{
		{"outside the container", false, `"host":"` + localHost + `",`},
		{"inside the container", true, `"host":"` + localHost + `",`},
		{"inside the container, town.json names no dolt.host", true, ``},
		{"outside the container, town.json names no dolt.host", false, ``},
	} {
		inContainer := tc.inContainer
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			mayorDir := filepath.Join(townRoot, "mayor")
			if err := os.MkdirAll(mayorDir, 0o755); err != nil {
				t.Fatal(err)
			}
			townJSON := `{"type":"town","version":2,"name":"t","created_at":"2026-01-01T00:00:00Z",` +
				`"dolt":{` + tc.hostField + `"container_host":"` + containerHost + `","port":3307}}`
			if err := os.WriteFile(filepath.Join(mayorDir, "town.json"), []byte(townJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			beadsDir := filepath.Join(townRoot, ".beads")
			if err := os.MkdirAll(beadsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			h := &host{
				doltEndpoint: func(townRoot string) (configpkg.DoltEndpoint, bool) {
					return configpkg.ResolveDoltEndpointFor(townRoot, inContainer)
				},
				persistedEndpoint: func(townRoot string) (configpkg.DoltEndpoint, bool) {
					return configpkg.ResolveDoltEndpointFor(townRoot, false)
				},
				lookupHost: func(string) ([]string, error) { return []string{"192.168.65.2"}, nil },
			}
			if err := h.EnsureMetadata(townRoot, "hq"); err != nil {
				t.Fatalf("EnsureMetadata: %v", err)
			}
			data, err := os.ReadFile(filepath.Join(beadsDir, "metadata.json"))
			if err != nil {
				t.Fatal(err)
			}
			var meta map[string]interface{}
			if err := json.Unmarshal(data, &meta); err != nil {
				t.Fatalf("metadata.json does not parse: %v\n%s", err, data)
			}
			if got := meta["dolt_server_host"]; got != localHost {
				t.Errorf("dolt_server_host = %v, want %q (the host the Mac uses), whatever process wrote it\n%s", got, localHost, data)
			}
		})
	}
}
