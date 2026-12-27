package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/doltserver"
)

// setupDoltDB creates a fake Dolt database directory under .dolt-data/.
func setupDoltDB(t *testing.T, townRoot, dbName string) {
	t.Helper()
	nomsDir := filepath.Join(townRoot, ".dolt-data", dbName, ".dolt", "noms")
	if err := os.MkdirAll(nomsDir, 0755); err != nil {
		t.Fatalf("creating noms dir for %s: %v", dbName, err)
	}
	if err := os.WriteFile(filepath.Join(nomsDir, "manifest"), []byte("test"), 0644); err != nil {
		t.Fatalf("writing manifest for %s: %v", dbName, err)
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

// setupServerMetadata creates a .beads/metadata.json with an optional host and
// writes the port to dolt-server.port, the file the port is read from.
func setupServerMetadata(t *testing.T, beadsDir, host string, port int) {
	t.Helper()
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatalf("creating beads dir: %v", err)
	}
	meta := map[string]interface{}{
		"backend":       "dolt",
		"dolt_mode":     "server",
		"dolt_database": "test",
	}
	if host != "" {
		meta["dolt_server_host"] = host
	}
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshaling metadata: %v", err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), data, 0644); err != nil {
		t.Fatalf("writing metadata: %v", err)
	}
	if port != 0 {
		writePortFile(t, beadsDir, port)
	}
}

// setupRigsJSON creates a minimal mayor/rigs.json for tests.
func setupRigsJSON(t *testing.T, townRoot string, rigNames []string) {
	t.Helper()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	rigs := "{"
	for i, name := range rigNames {
		if i > 0 {
			rigs += ","
		}
		rigs += `"` + name + `":{"git_url":"https://example.com/` + name + `.git","added_at":"2025-01-01T00:00:00Z"}`
	}
	rigs += "}"
	content := `{"version":1,"rigs":` + rigs + `}`
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// reachableCheck is a DoltServerReachableCheck with every address reachable
// and verify answering the database probe.
func reachableCheck(verify func(*doltserver.Config, []string) ([]string, []string, error)) *DoltServerReachableCheck {
	c := NewDoltServerReachableCheck()
	c.inContainer = func() bool { return false }
	c.dial = func(string) error { return nil }
	c.verify = verify
	return c
}

func TestGetServerAddr(t *testing.T) {
	t.Parallel()
	check := reachableCheck(nil)

	tests := []struct {
		name     string
		host     string
		port     int
		wantAddr string
		wantOK   bool
	}{
		{
			name:     "defaults to 127.0.0.1 and the town's port",
			wantAddr: "127.0.0.1:3307",
			wantOK:   true,
		},
		{
			name:     "explicit IPv4 host and port",
			host:     "10.0.0.5",
			port:     3308,
			wantAddr: "10.0.0.5:3308",
			wantOK:   true,
		},
		{
			name:     "IPv6 host gets bracketed",
			host:     "::1",
			wantAddr: "[::1]:3307",
			wantOK:   true,
		},
		{
			name:     "IPv6 host with explicit port",
			host:     "::1",
			port:     3309,
			wantAddr: "[::1]:3309",
			wantOK:   true,
		},
		{
			name:     "explicit host with default port",
			host:     "dolt.example.com",
			wantAddr: "dolt.example.com:3307",
			wantOK:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			townRoot := endpointTown(t) // the town's port is 3307
			beadsDir := filepath.Join(townRoot, ".beads")
			setupServerMetadata(t, beadsDir, tt.host, tt.port)

			addr, ok := check.getServerAddr(beadsDir, townRoot)
			if ok != tt.wantOK {
				t.Fatalf("getServerAddr() ok = %v, want %v", ok, tt.wantOK)
			}
			if addr != tt.wantAddr {
				t.Errorf("getServerAddr() = %q, want %q", addr, tt.wantAddr)
			}
		})
	}
}

// TestGetServerAddrWithoutThePortKey verifies the probed address takes its port
// from dolt-server.port before the deprecated metadata.json key, and falls back
// to the town's port when there is neither (gt-49f3pn).
func TestGetServerAddrWithoutThePortKey(t *testing.T) {
	t.Parallel()
	check := reachableCheck(nil)

	tests := []struct {
		name     string
		metadata string
		portFile string // empty: no dolt-server.port
		wantAddr string
	}{
		{
			name:     "port file names the port",
			metadata: `{"dolt_mode":"server","dolt_server_host":"10.0.0.5"}`,
			portFile: "4411",
			wantAddr: "10.0.0.5:4411",
		},
		{
			name:     "no port file falls back to the town's port",
			metadata: `{"dolt_mode":"server","dolt_server_host":"10.0.0.5"}`,
			wantAddr: "10.0.0.5:3307",
		},
		{
			name:     "key and a different port file: the file wins",
			metadata: `{"dolt_mode":"server","dolt_server_port":4407}`,
			portFile: "4411",
			wantAddr: "127.0.0.1:4411",
		},
		{
			name:     "key only: the key is the fallback",
			metadata: `{"dolt_mode":"server","dolt_server_port":4407}`,
			wantAddr: "127.0.0.1:4407",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := endpointTown(t) // the town's port is 3307
			beadsDir := filepath.Join(townRoot, ".beads")
			if err := os.MkdirAll(beadsDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(tt.metadata), 0644); err != nil {
				t.Fatal(err)
			}
			if tt.portFile != "" {
				if err := os.WriteFile(filepath.Join(beadsDir, "dolt-server.port"), []byte(tt.portFile), 0644); err != nil {
					t.Fatal(err)
				}
			}

			addr, ok := check.getServerAddr(beadsDir, townRoot)
			if !ok {
				t.Fatal("getServerAddr() ok = false, want true")
			}
			if addr != tt.wantAddr {
				t.Errorf("getServerAddr() = %q, want %q", addr, tt.wantAddr)
			}
		})
	}
}

func TestGetServerAddr_NotServerMode(t *testing.T) {
	t.Parallel()
	check := reachableCheck(nil)
	beadsDir := filepath.Join(t.TempDir(), ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	meta := map[string]interface{}{
		"backend":   "dolt",
		"dolt_mode": "local",
	}
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	_, ok := check.getServerAddr(beadsDir, t.TempDir())
	if ok {
		t.Error("getServerAddr() returned ok=true for local mode, want false")
	}
}

func TestGetServerAddr_NoMetadata(t *testing.T) {
	t.Parallel()
	check := reachableCheck(nil)
	_, ok := check.getServerAddr(filepath.Join(t.TempDir(), "nonexistent"), t.TempDir())
	if ok {
		t.Error("getServerAddr() returned ok=true for missing metadata, want false")
	}
}

func TestGetServerAddr_UsesConfigYAMLPort(t *testing.T) {
	t.Parallel()
	check := reachableCheck(nil)
	townRoot := t.TempDir()

	// Create config.yaml with custom port
	doltDataDir := filepath.Join(townRoot, ".dolt-data")
	if err := os.MkdirAll(doltDataDir, 0755); err != nil {
		t.Fatal(err)
	}
	configYAML := "listener:\n  port: 13527\n  max_connections: 1000\n"
	if err := os.WriteFile(filepath.Join(doltDataDir, "config.yaml"), []byte(configYAML), 0644); err != nil {
		t.Fatal(err)
	}

	// Create metadata.json with no port (should read from config.yaml)
	beadsDir := filepath.Join(townRoot, ".beads")
	setupServerMetadata(t, beadsDir, "", 0)

	addr, ok := check.getServerAddr(beadsDir, townRoot)
	if !ok {
		t.Fatal("getServerAddr() returned ok=false, want true")
	}
	// Should use port from config.yaml, not default 3307
	if addr != "127.0.0.1:13527" {
		t.Errorf("getServerAddr() = %q, want %q (from config.yaml)", addr, "127.0.0.1:13527")
	}
}

func TestDoltServerReachableCheck_FailsWhenExpectedRigDatabaseMissing(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{"gastown"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "gastown", "gastown")

	host, port := "127.0.0.1", 13306
	beadsDir := filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads")
	setupServerMetadata(t, beadsDir, host, port)
	writeServerMetadata(t, beadsDir, "gastown", host, port)
	hqBeadsDir := filepath.Join(townRoot, ".beads")
	setupServerMetadata(t, hqBeadsDir, host, port)
	writeServerMetadata(t, hqBeadsDir, "hq", host, port)

	check := reachableCheck(func(_ *doltserver.Config, expected []string) ([]string, []string, error) {
		if len(expected) != 2 || expected[0] != "hq" || expected[1] != "gastown" {
			t.Fatalf("unexpected expected database list: %#v", expected)
		}
		return []string{"hq"}, []string{"gastown"}, nil
	})

	result := check.Run(&CheckContext{TownRoot: townRoot})
	if result.Status != StatusError {
		t.Fatalf("expected StatusError, got %v: %s", result.Status, result.Message)
	}
	if !strings.Contains(result.Message, "expected rig database") {
		t.Fatalf("expected missing database message, got %q", result.Message)
	}
	if len(result.Details) != 1 || result.Details[0] != "gastown (gastown)" {
		t.Fatalf("expected gastown missing detail, got %#v", result.Details)
	}
}

func TestDoltServerReachableCheck_FailsWhenDatabaseVerificationErrors(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{"gastown"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "gastown", "gastown")

	host, port := "127.0.0.1", 13306
	beadsDir := filepath.Join(townRoot, "gastown", "mayor", "rig", ".beads")
	setupServerMetadata(t, beadsDir, host, port)
	writeServerMetadata(t, beadsDir, "gastown", host, port)
	hqBeadsDir := filepath.Join(townRoot, ".beads")
	setupServerMetadata(t, hqBeadsDir, host, port)
	writeServerMetadata(t, hqBeadsDir, "hq", host, port)

	check := reachableCheck(func(_ *doltserver.Config, expected []string) ([]string, []string, error) {
		if len(expected) != 2 || expected[0] != "hq" || expected[1] != "gastown" {
			t.Fatalf("unexpected expected database list: %#v", expected)
		}
		return nil, nil, fmt.Errorf("panic from sibling db")
	})

	result := check.Run(&CheckContext{TownRoot: townRoot})
	if result.Status != StatusError {
		t.Fatalf("expected StatusError, got %v: %s", result.Status, result.Message)
	}
	if !strings.Contains(result.Message, "database verification failed") {
		t.Fatalf("expected verification failure message, got %q", result.Message)
	}
	if len(result.Details) != 1 || !strings.Contains(result.Details[0], "panic from sibling db") {
		t.Fatalf("expected verification error detail, got %#v", result.Details)
	}
}

func TestDoltServerReachableCheck_UsesConfiguredDatabaseNameNotRigName(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupRigsJSON(t, townRoot, []string{"laneassist"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "laneassist", "lc")

	host, port := "127.0.0.1", 13306
	beadsDir := filepath.Join(townRoot, "laneassist", "mayor", "rig", ".beads")
	writeServerMetadata(t, beadsDir, "lc", host, port)
	hqBeadsDir := filepath.Join(townRoot, ".beads")
	writeServerMetadata(t, hqBeadsDir, "hq", host, port)

	check := reachableCheck(func(_ *doltserver.Config, expected []string) ([]string, []string, error) {
		if len(expected) != 2 || expected[0] != "hq" || expected[1] != "lc" {
			t.Fatalf("unexpected expected database list: %#v", expected)
		}
		return []string{"hq", "lc"}, nil, nil
	})

	result := check.Run(&CheckContext{TownRoot: townRoot})
	if result.Status != StatusOK {
		t.Fatalf("expected StatusOK, got %v: %s", result.Status, result.Message)
	}
}

func writeServerMetadata(t *testing.T, beadsDir, database, host string, port int) {
	t.Helper()
	meta := map[string]interface{}{
		"backend":          "dolt",
		"dolt_mode":        "server",
		"dolt_database":    database,
		"dolt_server_host": host,
	}
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
	writePortFile(t, beadsDir, port)
}

func TestDoltOrphanedDatabaseCheck_NoOrphans(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupDoltDB(t, townRoot, "hq")
	setupDoltDB(t, townRoot, "gastown")

	setupRigsJSON(t, townRoot, []string{"gastown"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "gastown", "gastown")

	check := NewDoltOrphanedDatabaseCheck()
	ctx := &CheckContext{TownRoot: townRoot}

	result := check.Run(ctx)
	if result.Status != StatusOK {
		t.Errorf("expected StatusOK, got %v: %s", result.Status, result.Message)
	}
}

func TestDoltOrphanedDatabaseCheck_DetectsOrphans(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupDoltDB(t, townRoot, "hq")
	setupDoltDB(t, townRoot, "wyvern")
	setupDoltDB(t, townRoot, "beads_wy") // orphan

	setupRigsJSON(t, townRoot, []string{"wyvern"})
	setupRigMetadata(t, townRoot, "hq", "hq")
	setupRigMetadata(t, townRoot, "wyvern", "wyvern")

	check := NewDoltOrphanedDatabaseCheck()
	ctx := &CheckContext{TownRoot: townRoot}

	result := check.Run(ctx)
	if result.Status != StatusWarning {
		t.Fatalf("expected StatusWarning, got %v: %s", result.Status, result.Message)
	}
	if result.Message != "1 orphaned database(s) in .dolt-data/" {
		t.Errorf("unexpected message: %s", result.Message)
	}
	if len(result.Details) != 1 {
		t.Fatalf("expected 1 detail, got %d", len(result.Details))
	}
	if result.FixHint == "" {
		t.Error("expected a fix hint")
	}
}

func TestDoltOrphanedDatabaseCheck_Fix(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupDoltDB(t, townRoot, "hq")
	setupDoltDB(t, townRoot, "orphan1")
	setupDoltDB(t, townRoot, "orphan2")

	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	check := NewDoltOrphanedDatabaseCheck()
	ctx := &CheckContext{TownRoot: townRoot}

	// Run to populate orphan names
	result := check.Run(ctx)
	if result.Status != StatusWarning {
		t.Fatalf("expected StatusWarning, got %v: %s", result.Status, result.Message)
	}
	if len(check.orphanNames) != 2 {
		t.Fatalf("expected 2 cached orphan names, got %d", len(check.orphanNames))
	}

	// Fix should remove exactly the orphans, unforced, and never hq
	var removed []string
	check.removeDatabase = func(root, name string, force bool) error {
		if root != townRoot || force {
			t.Errorf("removeDatabase(%q, %q, %v), want this town and no force", root, name, force)
		}
		removed = append(removed, name)
		return nil
	}
	if err := check.Fix(ctx); err != nil {
		t.Fatalf("Fix: %v", err)
	}
	sort.Strings(removed)
	if strings.Join(removed, ",") != "orphan1,orphan2" {
		t.Errorf("removed %v, want [orphan1 orphan2]", removed)
	}
}

func TestDoltOrphanedDatabaseCheck_FixContinuesPastRefusal(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	setupDoltDB(t, townRoot, "hq")
	setupDoltDB(t, townRoot, "orphan1")
	setupDoltDB(t, townRoot, "orphan2")

	setupRigsJSON(t, townRoot, []string{})
	setupRigMetadata(t, townRoot, "hq", "hq")

	check := NewDoltOrphanedDatabaseCheck()
	ctx := &CheckContext{TownRoot: townRoot}
	check.Run(ctx)
	if len(check.orphanNames) != 2 {
		t.Fatalf("expected 2 cached orphan names, got %d", len(check.orphanNames))
	}
	refused, kept := check.orphanNames[0], check.orphanNames[1]

	// The remover refuses the first orphan; Fix must still remove the second.
	var removed []string
	check.removeDatabase = func(root, name string, force bool) error {
		if name == refused {
			return fmt.Errorf("has user tables")
		}
		removed = append(removed, name)
		return nil
	}
	if err := check.Fix(ctx); err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("Fix error = %v, want one naming %q", err, refused)
	}
	if strings.Join(removed, ",") != kept {
		t.Errorf("removed %v, want [%s]", removed, kept)
	}
}

func TestDoltOrphanedDatabaseCheck_NoDoltData(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()

	check := NewDoltOrphanedDatabaseCheck()
	ctx := &CheckContext{TownRoot: townRoot}

	result := check.Run(ctx)
	if result.Status != StatusOK {
		t.Errorf("expected StatusOK for missing .dolt-data/, got %v: %s", result.Status, result.Message)
	}
}

func TestDoltOrphanedDatabaseCheck_CanFix(t *testing.T) {
	t.Parallel()
	check := NewDoltOrphanedDatabaseCheck()
	if !check.CanFix() {
		t.Error("expected CanFix to return true")
	}
}

func TestDoltOrphanedDatabaseCheck_Name(t *testing.T) {
	t.Parallel()
	check := NewDoltOrphanedDatabaseCheck()
	if check.Name() != "dolt-orphaned-databases" {
		t.Errorf("expected name 'dolt-orphaned-databases', got %q", check.Name())
	}
}

// Metadata without a port in a town without an endpoint has nothing to
// probe: no guessed 3307 (gt-y3pgh.3).
func TestGetServerAddr_NoPortWithoutEndpoint(t *testing.T) {
	t.Parallel()
	check := reachableCheck(nil)
	townRoot := t.TempDir()
	beadsDir := filepath.Join(townRoot, ".beads")
	setupServerMetadata(t, beadsDir, "", 0)
	if addr, ok := check.getServerAddr(beadsDir, townRoot); ok {
		t.Errorf("getServerAddr() = %q, true; want no address", addr)
	}
}

// containerRun runs a reachable check over a 3307 town with one server-mode rig
// and a town.json naming containerHost when set (gt-8xg771).
func containerRun(t *testing.T, metadataHost, containerHost string, inContainer bool) (result *CheckResult, dialed, verified string) {
	t.Helper()
	townRoot := endpointTown(t)
	townJSON := `{"type":"town","version":2,"name":"t","dolt":{"host":"127.0.0.1","port":3307}}`
	if containerHost != "" {
		townJSON = `{"type":"town","version":2,"name":"t","dolt":{"host":"127.0.0.1","container_host":"` + containerHost + `","port":3307}}`
	}
	writeStrayFile(t, filepath.Join(townRoot, "mayor", "town.json"), townJSON)
	setupRigsJSON(t, townRoot, []string{"alpha"})
	setupServerMetadata(t, filepath.Join(townRoot, "alpha", ".beads"), metadataHost, 3307)
	check := NewDoltServerReachableCheck()
	check.inContainer = func() bool { return inContainer }
	check.dial = func(addr string) error { dialed = addr; return nil }
	check.verify = func(cfg *doltserver.Config, _ []string) ([]string, []string, error) {
		verified = cfg.Host
		return nil, nil, nil
	}
	return check.Run(&CheckContext{TownRoot: townRoot}), dialed, verified
}

// A doctor in the pod dials the container host, not the metadata loopback.
func TestDoltReachableContainerUsesContainerHost(t *testing.T) {
	t.Parallel()
	if result, dialed, _ := containerRun(t, "127.0.0.1", "ctr-host.test", true); result.Status != StatusOK || dialed != "ctr-host.test:3307" {
		t.Fatalf("status = %v, dialed %q; want OK at ctr-host.test:3307", result.Status, dialed)
	}
}

// Only a loopback metadata host inside the container is replaced (gt-8xg771).
func TestDoltReachableContainerKeepsOtherHosts(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		metadataHost, containerHost string
		inContainer                 bool
		wantAddr                    string
	}{
		{"127.0.0.1", "ctr-host.test", false, "127.0.0.1:3307"},
		{"10.0.0.5", "ctr-host.test", true, "10.0.0.5:3307"},
		{"127.0.0.1", "", true, "127.0.0.1:3307"},
	} {
		t.Run(tt.wantAddr+"/"+tt.metadataHost, func(t *testing.T) {
			t.Parallel()
			if result, dialed, _ := containerRun(t, tt.metadataHost, tt.containerHost, tt.inContainer); result.Status != StatusOK || dialed != tt.wantAddr {
				t.Fatalf("status = %v, dialed %q; want OK at %q", result.Status, dialed, tt.wantAddr)
			}
		})
	}
}

// The database probe runs against the host that was dialed (gt-8xg771).
func TestDoltReachableContainerVerifiesDialledHost(t *testing.T) {
	t.Parallel()
	if _, _, verified := containerRun(t, "127.0.0.1", "ctr-host.test", true); verified != "ctr-host.test" {
		t.Fatalf("verify host %q, want ctr-host.test", verified)
	}
}

// setupRigsJSONWithPrefix writes mayor/rigs.json with one rig carrying a beads prefix.
func setupRigsJSONWithPrefix(t *testing.T, townRoot, rigName, prefix string) {
	t.Helper()
	mayorDir := filepath.Join(townRoot, "mayor")
	if err := os.MkdirAll(mayorDir, 0755); err != nil {
		t.Fatal(err)
	}
	content := `{"version":1,"rigs":{"` + rigName + `":{"git_url":"https://example.com/` + rigName +
		`.git","added_at":"2025-01-01T00:00:00Z","beads":{"repo":"local","prefix":"` + prefix + `"}}}}`
	if err := os.WriteFile(filepath.Join(mayorDir, "rigs.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func readRigDoltDatabase(t *testing.T, beadsDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(beadsDir, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]interface{}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	db, _ := meta["dolt_database"].(string)
	return db
}

func TestDoltMetadataFixConverges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		dataDirs []string // directories under .dolt-data/
		existing string   // dolt_database already in metadata.json ("" = none)
		wantDB   string
	}{
		{"prefix database only, no value", []string{"hq", "lc"}, "", "lc"},
		{"prefix database only, rig name value", []string{"hq", "lc"}, "laneassist", "lc"},
		{"rig database only, no value", []string{"hq", "laneassist"}, "", "laneassist"},
		{"both databases, prefix value", []string{"hq", "laneassist", "lc"}, "lc", "laneassist"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			townRoot := t.TempDir()
			for _, db := range tt.dataDirs {
				setupDoltDB(t, townRoot, db)
			}
			setupRigsJSONWithPrefix(t, townRoot, "laneassist", "lc")
			setupRigMetadata(t, townRoot, "hq", "hq")
			setupRigMetadata(t, townRoot, "laneassist", tt.existing)
			beadsDir := filepath.Join(townRoot, "laneassist", "mayor", "rig", ".beads")
			// Server mode unset, so Run flags the rig whatever the name says.
			meta := filepath.Join(beadsDir, "metadata.json")
			if err := os.WriteFile(meta, []byte(`{"backend":"dolt","dolt_database":"`+tt.existing+`"}`), 0644); err != nil {
				t.Fatal(err)
			}

			check := NewDoltMetadataCheck()
			ctx := &CheckContext{TownRoot: townRoot}
			if res := check.Run(ctx); res.Status != StatusWarning {
				t.Fatalf("before Fix: status = %v, want warning (%v)", res.Status, res.Details)
			}
			if err := check.Fix(ctx); err != nil {
				t.Fatalf("Fix: %v", err)
			}
			if got := readRigDoltDatabase(t, beadsDir); got != tt.wantDB {
				t.Errorf("dolt_database after Fix = %q, want %q", got, tt.wantDB)
			}
			if res := check.Run(ctx); res.Status != StatusOK {
				t.Errorf("after Fix: status = %v, want OK (%v)", res.Status, res.Details)
			}
		})
	}
}

func TestDoltMetadataFixKeepsMatchingDatabase(t *testing.T) {
	t.Parallel()
	townRoot := t.TempDir()
	setupDoltDB(t, townRoot, "hq")
	setupDoltDB(t, townRoot, "lc")
	setupRigsJSONWithPrefix(t, townRoot, "laneassist", "lc")
	setupRigMetadata(t, townRoot, "hq", "hq")
	beadsDir := filepath.Join(townRoot, "laneassist", "mayor", "rig", ".beads")
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	// dolt_mode is missing, so Run flags the rig; dolt_database already matches.
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"),
		[]byte(`{"backend":"dolt","dolt_database":"lc"}`), 0644); err != nil {
		t.Fatal(err)
	}

	check := NewDoltMetadataCheck()
	ctx := &CheckContext{TownRoot: townRoot}
	if res := check.Run(ctx); res.Status != StatusWarning {
		t.Fatalf("before Fix: status = %v, want warning", res.Status)
	}
	if err := check.Fix(ctx); err != nil {
		t.Fatalf("Fix: %v", err)
	}
	if got := readRigDoltDatabase(t, beadsDir); got != "lc" {
		t.Errorf("dolt_database after Fix = %q, want lc unchanged", got)
	}
	if res := check.Run(ctx); res.Status != StatusOK {
		t.Errorf("after Fix: status = %v, want OK (%v)", res.Status, res.Details)
	}
}
