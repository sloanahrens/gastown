package doctor

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/atomicfile"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/townconfig"
)

type serverModeRig struct {
	name     string
	database string
}

// DoltMetadataCheck verifies that all rig .beads/metadata.json files have
// proper Dolt server configuration (backend, dolt_mode, dolt_database).
// Missing or incomplete metadata causes the split-brain problem where bd
// opens isolated local databases instead of the centralized Dolt server.
type DoltMetadataCheck struct {
	FixableCheck
	missingMetadata []string // Cached during Run for use in Fix
}

// NewDoltMetadataCheck creates a new dolt metadata check.
func NewDoltMetadataCheck() *DoltMetadataCheck {
	return &DoltMetadataCheck{
		FixableCheck: FixableCheck{
			BaseCheck: BaseCheck{
				CheckName:        "dolt-metadata",
				CheckDescription: "Check that metadata.json has Dolt server config",
				CheckCategory:    CategoryConfig,
			},
		},
	}
}

// Run checks if all rig metadata.json files have dolt server config.
func (c *DoltMetadataCheck) Run(ctx *CheckContext) *CheckResult {
	c.missingMetadata = nil

	// Check if dolt data directory exists (no point checking if dolt isn't in use)
	doltDataDir := filepath.Join(ctx.TownRoot, ".dolt-data")
	if _, err := os.Stat(doltDataDir); os.IsNotExist(err) {
		return &CheckResult{
			Name:     c.Name(),
			Status:   StatusOK,
			Message:  "No Dolt data directory (dolt not in use)",
			Category: c.CheckCategory,
		}
	}

	var missing []string
	var ok int

	// Check town-level beads (hq database)
	townBeadsDir := filepath.Join(ctx.TownRoot, ".beads")
	if _, err := os.Stat(filepath.Join(doltDataDir, "hq")); err == nil {
		if !c.hasDoltMetadata(townBeadsDir, "hq") {
			missing = append(missing, "hq (town root .beads/)")
			c.missingMetadata = append(c.missingMetadata, "hq")
		} else {
			ok++
		}
	}

	// Check rig-level beads
	rigsPath := filepath.Join(ctx.TownRoot, "mayor", "rigs.json")
	rigs := c.loadRigs(rigsPath)
	for rigName := range rigs {
		expectedDB, onServer := expectedRigDatabase(ctx.TownRoot, rigName)
		if !onServer {
			continue // No database under any of the rig's names
		}

		beadsDir := c.findRigBeadsDir(ctx.TownRoot, rigName)
		if beadsDir == "" {
			missing = append(missing, rigName+" (no .beads directory)")
			c.missingMetadata = append(c.missingMetadata, rigName)
			continue
		}

		if !c.hasDoltMetadata(beadsDir, expectedDB) {
			relPath, _ := filepath.Rel(ctx.TownRoot, beadsDir)
			missing = append(missing, rigName+" ("+relPath+")")
			c.missingMetadata = append(c.missingMetadata, rigName)
		} else {
			ok++
		}
	}

	if len(missing) == 0 {
		return &CheckResult{
			Name:     c.Name(),
			Status:   StatusOK,
			Message:  fmt.Sprintf("All %d rig(s) have Dolt server metadata", ok),
			Category: c.CheckCategory,
		}
	}

	details := make([]string, len(missing))
	for i, m := range missing {
		details[i] = "Missing dolt config: " + m
	}

	return &CheckResult{
		Name:     c.Name(),
		Status:   StatusWarning,
		Message:  fmt.Sprintf("%d rig(s) missing Dolt server metadata", len(missing)),
		Details:  details,
		FixHint:  "Run 'gt dolt fix-metadata' to update all metadata.json files",
		Category: c.CheckCategory,
	}
}

// Fix updates metadata.json for all rigs with missing dolt config.
func (c *DoltMetadataCheck) Fix(ctx *CheckContext) error {
	if len(c.missingMetadata) == 0 {
		return nil
	}

	for _, rigName := range c.missingMetadata {
		if err := c.writeDoltMetadata(ctx.TownRoot, rigName); err != nil {
			return fmt.Errorf("fixing %s: %w", rigName, err)
		}
	}

	return nil
}

// expectedRigDatabase names the database a rig's metadata.json must hold and
// reports whether that database is on the server. The registry's dolt_database,
// when recorded, is the rig's database (gt-y3pgh.11); otherwise the rig name,
// or, for rigs that use their prefix as the database name (e.g. "lc" for
// laneassist), the prefix when only that directory exists in .dolt-data/
// (gt-85w7). Run and Fix both resolve through here.
func expectedRigDatabase(townRoot, rigName string) (db string, onServer bool) {
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(townRoot, ".dolt-data", name))
		return !os.IsNotExist(err)
	}
	if reg := townconfig.RegistryDatabase(townRoot, rigName); reg != "" {
		return reg, exists(reg)
	}
	if exists(rigName) {
		return rigName, true
	}
	// An empty prefix (rigs.json unreadable) names no database, and a stat of
	// the data dir itself would read as one.
	if prefix := config.GetRigPrefix(townRoot, rigName); prefix != "" && exists(prefix) {
		return prefix, true
	}
	return rigName, false
}

// hasDoltMetadata checks if a beads directory has proper dolt server config.
func (c *DoltMetadataCheck) hasDoltMetadata(beadsDir, expectedDB string) bool {
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return false
	}

	var metadata struct {
		Backend  string `json:"backend"`
		DoltMode string `json:"dolt_mode"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return false
	}

	// bd reads metadata.json itself, so this compares bd's copy of the name.
	return metadata.Backend == "dolt" &&
		metadata.DoltMode == "server" &&
		config.BeadsMetadataDatabase(beadsDir) == expectedDB
}

// writeDoltMetadata writes dolt server config to a rig's metadata.json.
func (c *DoltMetadataCheck) writeDoltMetadata(townRoot, rigName string) error {
	// Use FindOrCreateRigBeadsDir to atomically resolve and create the directory,
	// avoiding the TOCTOU race in the stat-then-use pattern.
	beadsDir, err := c.findOrCreateRigBeadsDir(townRoot, rigName)
	if err != nil {
		return fmt.Errorf("resolving beads directory for rig %q: %w", rigName, err)
	}

	metadataPath := filepath.Join(beadsDir, "metadata.json")

	// Load existing metadata if present
	existing := make(map[string]interface{})
	if data, err := os.ReadFile(metadataPath); err == nil {
		_ = json.Unmarshal(data, &existing)
	}

	// Write the name Run compares against, so one Fix makes the next Run
	// pass. A rig with no database on the server falls back to its name.
	dbName, onServer := expectedRigDatabase(townRoot, rigName)
	if !onServer {
		dbName = rigName
	}

	// Set dolt server fields
	existing["database"] = "dolt"
	existing["backend"] = "dolt"
	existing["dolt_mode"] = "server"
	existing["dolt_database"] = dbName

	data, err := json.MarshalIndent(existing, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling metadata: %w", err)
	}

	if err := atomicfile.WriteFile(metadataPath, append(data, '\n'), 0600); err != nil {
		return fmt.Errorf("writing metadata.json: %w", err)
	}

	return nil
}

// findRigBeadsDir delegates to the canonical read-only implementation in doltserver.
func (c *DoltMetadataCheck) findRigBeadsDir(townRoot, rigName string) string {
	return doltserver.FindRigBeadsDir(townRoot, rigName)
}

// findOrCreateRigBeadsDir delegates to the atomic resolve-and-create implementation.
func (c *DoltMetadataCheck) findOrCreateRigBeadsDir(townRoot, rigName string) (string, error) {
	return doltserver.FindOrCreateRigBeadsDir(townRoot, rigName)
}

// loadRigs loads the rigs configuration from rigs.json.
func (c *DoltMetadataCheck) loadRigs(rigsPath string) map[string]struct{} {
	return loadRigNames(rigsPath)
}

// loadRigNames loads rig names from rigs.json.
func loadRigNames(rigsPath string) map[string]struct{} {
	rigs := make(map[string]struct{})

	rc, err := config.LoadRigsConfig(rigsPath)
	if err != nil {
		return rigs
	}

	for name := range rc.Rigs {
		rigs[name] = struct{}{}
	}
	return rigs
}

// DoltServerReachableCheck detects the split-brain risk: metadata.json says
// dolt_mode=server but the Dolt server is not actually accepting connections.
// In this state, bd commands may silently create isolated local databases
// instead of connecting to the centralized server.
type DoltServerReachableCheck struct {
	BaseCheck

	// dial reports whether a TCP connection to addr succeeds; nil dials.
	dial func(addr string) error
	// verify reports which expected databases the server at cfg serves;
	// nil is doltserver.VerifyExpectedDatabasesAtConfig.
	verify      func(cfg *doltserver.Config, expected []string) (present, missing []string, err error)
	inContainer func() bool // names the container mode; nil reads as false (gt-8xg771)
}

func (c *DoltServerReachableCheck) dialAddr(addr string) error {
	if c.dial != nil {
		return c.dial(addr)
	}
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	return conn.Close()
}

func (c *DoltServerReachableCheck) verifyDatabases(cfg *doltserver.Config, expected []string) ([]string, []string, error) {
	if c.verify != nil {
		return c.verify(cfg, expected)
	}
	return doltserver.VerifyExpectedDatabasesAtConfig(cfg, expected)
}

// NewDoltServerReachableCheck creates a check for split-brain risk detection.
func NewDoltServerReachableCheck() *DoltServerReachableCheck {
	return &DoltServerReachableCheck{
		BaseCheck: BaseCheck{
			CheckName:        "dolt-server-reachable",
			CheckDescription: "Check that Dolt server is reachable when server mode is configured",
			CheckCategory:    CategoryInfrastructure,
		},
		inContainer: config.InContainerMode,
	}
}

// Run checks if any rig has server-mode metadata but the server is unreachable.
func (c *DoltServerReachableCheck) Run(ctx *CheckContext) *CheckResult {
	// Find rigs configured for server mode, grouped by server address
	rigsByAddr := c.findServerModeRigs(ctx.TownRoot)
	if len(rigsByAddr) == 0 {
		return &CheckResult{
			Name:     c.Name(),
			Status:   StatusOK,
			Message:  "No rigs configured for Dolt server mode",
			Category: c.CheckCategory,
		}
	}

	// Check connectivity to each unique server address
	var unreachable []string
	var missingDatabases []string
	var details []string
	totalRigs := 0
	unreachableRigs := 0
	for addr, rigs := range rigsByAddr {
		totalRigs += len(rigs)
		if err := c.dialAddr(addr); err != nil {
			unreachable = append(unreachable, addr)
			unreachableRigs += len(rigs)
			var rigNames []string
			for _, rig := range rigs {
				rigNames = append(rigNames, rig.name)
			}
			details = append(details, fmt.Sprintf("Server %s unreachable (rigs: %s)", addr, strings.Join(rigNames, ", ")))
		} else {
			cfg := doltserver.DefaultConfig(ctx.TownRoot)
			cfg.Host = hostForAddr(addr)
			cfg.Port = portForAddr(addr)
			var expected []string
			for _, rig := range rigs {
				expected = append(expected, rig.database)
			}
			_, missing, verifyErr := c.verifyDatabases(cfg, expected)
			if verifyErr != nil {
				fixHint := "Check the configured Dolt server and verify the expected rig databases are being served"
				if isLocalDoltAddr(addr) {
					fixHint = "Repair or quarantine malformed databases in .dolt-data/ before relying on shared-server health"
				}
				return &CheckResult{
					Name:     c.Name(),
					Status:   StatusError,
					Message:  fmt.Sprintf("Dolt server reachable but database verification failed at %s", addr),
					Details:  []string{verifyErr.Error()},
					FixHint:  fixHint,
					Category: c.CheckCategory,
				}
			}
			if len(missing) > 0 {
				expected := make(map[string]string, len(rigs))
				for _, rig := range rigs {
					expected[rig.database] = rig.name
				}
				for _, db := range missing {
					if rigName, ok := expected[db]; ok {
						missingDatabases = append(missingDatabases, fmt.Sprintf("%s (%s)", db, rigName))
					}
				}
			}
		}
	}

	if len(unreachable) > 0 {
		return &CheckResult{
			Name:   c.Name(),
			Status: StatusError,
			Message: fmt.Sprintf("SPLIT-BRAIN RISK: %d rig(s) configured for Dolt server mode but server unreachable at %s",
				unreachableRigs, strings.Join(unreachable, ", ")),
			Details: append(details,
				"bd commands will fail or create isolated local databases",
				"This is the split-brain scenario — data written now may be invisible to the server later",
			),
			FixHint:  "Check dolt server connectivity or run 'gt dolt start' for local server",
			Category: c.CheckCategory,
		}
	}

	if len(missingDatabases) > 0 {
		return &CheckResult{
			Name:     c.Name(),
			Status:   StatusError,
			Message:  fmt.Sprintf("Dolt server reachable but %d expected rig database(s) are missing", len(missingDatabases)),
			Details:  missingDatabases,
			FixHint:  "Repair or recreate the missing rig databases before relying on shared-server health",
			Category: c.CheckCategory,
		}
	}

	return &CheckResult{
		Name:     c.Name(),
		Status:   StatusOK,
		Message:  fmt.Sprintf("Dolt server reachable (%d rig(s) in server mode)", totalRigs),
		Category: c.CheckCategory,
	}
}

// findServerModeRigs returns server-mode rigs grouped by their configured server address.
// Rigs without explicit host/port fall back to the port from config.yaml or daemon.json.
func (c *DoltServerReachableCheck) findServerModeRigs(townRoot string) map[string][]serverModeRig {
	result := make(map[string][]serverModeRig)

	// Check town-level beads (hq)
	townBeadsDir := filepath.Join(townRoot, ".beads")
	if addr, ok := c.getServerAddr(townBeadsDir, townRoot); ok {
		result[addr] = append(result[addr], serverModeRig{name: "hq", database: "hq"})
	}

	// Check rig-level beads
	rigsPath := filepath.Join(townRoot, "mayor", "rigs.json")
	rigs := loadRigNames(rigsPath)
	for rigName := range rigs {
		// The rig's beads directory as the readers resolve it: <rig>/.beads once
		// it owns the data, the legacy mayor/rig/.beads otherwise.
		beadsDir := constants.RigBeadsPath(filepath.Join(townRoot, rigName))
		if addr, ok := c.getServerAddr(beadsDir, townRoot); ok {
			result[addr] = append(result[addr], serverModeRig{name: rigName, database: c.getDoltDatabase(beadsDir, rigName)})
		}
	}

	return result
}

func isLoopbackDoltHost(host string) bool {
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
	return host == "" || strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

func isLocalDoltAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func hostForAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "127.0.0.1"
	}
	return host
}

func portForAddr(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return doltserver.DefaultPort
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return doltserver.DefaultPort
	}
	return port
}

func (c *DoltServerReachableCheck) getDoltDatabase(beadsDir, fallback string) string {
	if db := townconfig.DatabaseForBeadsDir(beadsDir); db != "" {
		return db
	}
	return fallback
}

// getServerAddr reads metadata.json and returns the configured server address if dolt_mode is "server".
// Returns the address string (host:port) and true if server mode is configured.
// townRoot is used to read the effective port from config.yaml when metadata.json
// doesn't specify one, avoiding a hardcoded fallback to 3307.
func (c *DoltServerReachableCheck) getServerAddr(beadsDir string, townRoot string) (string, bool) {
	metadataPath := filepath.Join(beadsDir, "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return "", false
	}
	var metadata struct {
		DoltMode       string `json:"dolt_mode"`
		DoltServerHost string `json:"dolt_server_host"`
		DoltServerPort int    `json:"dolt_server_port"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return "", false
	}
	if metadata.DoltMode != "server" {
		return "", false
	}

	host := metadata.DoltServerHost
	if host == "" {
		host = "127.0.0.1"
	}
	// In the container a loopback metadata host is the Mac's view of the server (gt-8xg771).
	if c.inContainer != nil && c.inContainer() && isLoopbackDoltHost(host) {
		if ep, ok := config.ResolveDoltEndpointFor(townRoot, true); ok && ep.Host != "" {
			host = ep.Host
		}
	}
	// The port file wins; the deprecated key is the fallback until a port file
	// exists (gt-49f3pn).
	port := 0
	if portData, err := os.ReadFile(filepath.Join(beadsDir, "dolt-server.port")); err == nil {
		if parsed, err := strconv.Atoi(strings.TrimSpace(string(portData))); err == nil && parsed > 0 {
			port = parsed
		}
	}
	if port == 0 {
		port = metadata.DoltServerPort
	}
	if port == 0 {
		// The town's endpoint, the port Start/Stop/Status use (gt-y3pgh.3).
		// A town without one has nothing to probe.
		port = doltserver.DefaultConfig(townRoot).Port
	}
	if port == 0 {
		return "", false
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), true
}

// DoltOrphanedDatabaseCheck detects databases in .dolt-data/ that are not
// referenced by any rig's metadata.json. These orphans waste disk space and
// are served unnecessarily by the Dolt server.
type DoltOrphanedDatabaseCheck struct {
	FixableCheck
	orphanNames []string // Cached during Run for use in Fix

	// removeDatabase removes one database from the town's Dolt; nil is
	// doltserver.RemoveDatabase, which asks whether the server is running.
	removeDatabase func(townRoot, name string, force bool) error
}

// NewDoltOrphanedDatabaseCheck creates a new orphaned database check.
func NewDoltOrphanedDatabaseCheck() *DoltOrphanedDatabaseCheck {
	return &DoltOrphanedDatabaseCheck{
		FixableCheck: FixableCheck{
			BaseCheck: BaseCheck{
				CheckName:        "dolt-orphaned-databases",
				CheckDescription: "Detect orphaned databases in .dolt-data/",
				CheckCategory:    CategoryCleanup,
			},
		},
	}
}

// DestructiveFix marks this repair as destructive (gt-638go.3): it drops Dolt databases.
func (c *DoltOrphanedDatabaseCheck) DestructiveFix() bool { return true }

// Run checks for orphaned databases.
func (c *DoltOrphanedDatabaseCheck) Run(ctx *CheckContext) *CheckResult {
	c.orphanNames = nil

	orphans, err := doltserver.FindOrphanedDatabases(ctx.TownRoot)
	if err != nil {
		return &CheckResult{
			Name:     c.Name(),
			Status:   StatusWarning,
			Message:  fmt.Sprintf("Could not check for orphaned databases: %v", err),
			Category: c.CheckCategory,
		}
	}

	if len(orphans) == 0 {
		return &CheckResult{
			Name:     c.Name(),
			Status:   StatusOK,
			Message:  "No orphaned databases in .dolt-data/",
			Category: c.CheckCategory,
		}
	}

	details := make([]string, len(orphans))
	for i, o := range orphans {
		details[i] = fmt.Sprintf("Orphaned: %s (%s)", o.Name, formatBytes(o.SizeBytes))
		c.orphanNames = append(c.orphanNames, o.Name)
	}

	return &CheckResult{
		Name:     c.Name(),
		Status:   StatusWarning,
		Message:  fmt.Sprintf("%d orphaned database(s) in .dolt-data/", len(orphans)),
		Details:  details,
		FixHint:  "Run 'gt dolt cleanup' to remove orphaned databases",
		Category: c.CheckCategory,
	}
}

// Fix removes orphaned databases without force, so the remover refuses one
// that holds user tables or that it cannot verify. A refusal does not stop the
// loop; every refusal is returned, each naming its database.
func (c *DoltOrphanedDatabaseCheck) Fix(ctx *CheckContext) error {
	remove := c.removeDatabase
	if remove == nil {
		remove = doltserver.RemoveDatabase
	}
	var errs []error
	for _, name := range c.orphanNames {
		if err := remove(ctx.TownRoot, name, false); err != nil {
			errs = append(errs, fmt.Errorf("removing orphaned database %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// formatBytes returns a human-readable size string.
func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
