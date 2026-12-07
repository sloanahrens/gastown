// Package beads provides custom type management for agent beads.
package beads

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/townconfig"
	"github.com/steveyegge/gastown/internal/util"
	"github.com/steveyegge/gastown/internal/workspace"
)

// typesSentinel is a marker file indicating custom types have been configured.
// This persists across CLI invocations to avoid redundant bd config calls.
const typesSentinel = ".gt-types-configured"

// statusesSentinel is a marker file indicating custom statuses have been configured.
const statusesSentinel = ".gt-statuses-configured"

// ensuredDirs tracks which beads directories have been ensured this session.
// This provides fast in-memory caching for multiple creates in the same CLI run.
//
// ensuredMu guards the maps below and is held only for map access — never
// across the bd work. Serializing one directory's setup against itself is
// ensuredLocks' job (see lockEnsured), so setup work for distinct directories
// runs concurrently instead of queueing behind one process-wide lock
// (gt-ik4a1.4.11).
var (
	ensuredMu    sync.Mutex
	ensuredDirs  = make(map[string]bool)
	ensuredLocks = make(map[string]*dirLock)
)

// dirLock is the in-flight lock for one cache key. refs counts the callers
// holding or waiting for it so the entry can be dropped once the last one
// releases; an entry is created on demand and never outlives its holders.
type dirLock struct {
	mu   sync.Mutex
	refs int
}

// lockEnsured takes the per-directory lock for key: concurrent calls for the
// same beads dir serialize on it, calls for different dirs do not. The
// returned function releases it.
//
// Callers must re-check the ensuredDirs and sentinel fast paths while holding
// this lock. That re-check is what makes two concurrent calls for one dir run
// the bd work exactly once: the second waits, sees the first's result, and
// returns without repeating the subprocesses.
func lockEnsured(key string) func() {
	ensuredMu.Lock()
	l := ensuredLocks[key]
	if l == nil {
		l = &dirLock{}
		ensuredLocks[key] = l
	}
	l.refs++
	ensuredMu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		ensuredMu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(ensuredLocks, key)
		}
		ensuredMu.Unlock()
	}
}

// ensuredCached reports whether key's setup already completed this session,
// per the in-memory cache.
func ensuredCached(key string) bool {
	ensuredMu.Lock()
	defer ensuredMu.Unlock()
	return ensuredDirs[key]
}

// markEnsured records that key's setup completed this session.
func markEnsured(key string) {
	ensuredMu.Lock()
	defer ensuredMu.Unlock()
	ensuredDirs[key] = true
}

// FindTownRoot returns the Gas Town town root containing startDir: the
// outermost directory holding a mayor/town.json. The walk itself belongs to
// internal/workspace (gt-y3pgh.2) — this is beads' name for workspace.Find,
// so rig repos that were originally standalone towns (and still carry their
// own mayor/town.json) don't shadow the real town root above them.
//
// workspace.Find also accepts a bare mayor/ directory (its SecondaryMarker),
// which is not a town root here: FindTownRoot is defined by mayor/town.json
// (PrimaryMarker) and returns "" for such a tree.
//
// Returns "" when no town root exists above startDir. While the hermetic test
// harness forbids the live town, workspace.Find reports "no workspace" rather
// than naming it; FindTownRoot routes that refusal through
// workspace.RefuseForbiddenRoot so an in-process caller reaching production
// fails loudly under test, and a gt/bd subprocess falls back to its own beads
// dir instead of production (gt-dr664).
func FindTownRoot(startDir string) string {
	root, err := workspace.Find(startDir)
	if err != nil {
		return ""
	}
	if root == "" {
		// "" is either "no town above startDir" or the harness-forbidden live
		// town. Only the second is a refusal, and RefuseForbiddenRoot ignores
		// a dir outside the forbidden tree.
		_ = workspace.RefuseForbiddenRoot("beads.FindTownRoot", startDir)
		return ""
	}
	// A bare mayor/ (SecondaryMarker) is not a town root: require town.json.
	if _, err := os.Stat(filepath.Join(root, workspace.PrimaryMarker)); err != nil {
		return ""
	}
	return root
}

// ResolveRoutingTarget determines which beads directory a bead ID will route to.
// It extracts the prefix from the bead ID and looks up the corresponding route.
// Returns the resolved beads directory path, following any redirects.
//
// If townRoot is empty or prefix is not found, falls back to the provided fallbackDir.
func ResolveRoutingTarget(townRoot, beadID, fallbackDir string) string {
	if townRoot == "" {
		return fallbackDir
	}

	// Extract prefix from bead ID (e.g., "gt-gastown-polecat-Toast" -> "gt-")
	prefix := ExtractPrefix(beadID)
	if prefix == "" {
		return fallbackDir
	}

	// Look up rig path for this prefix
	rigPath := GetRigPathForPrefix(townRoot, prefix)
	if rigPath == "" {
		fmt.Fprintf(os.Stderr, "Warning: no route found for prefix %q (bead %s), falling back to %s\n", prefix, beadID, fallbackDir)
		return fallbackDir
	}

	// Resolve redirects and get final beads directory
	beadsDir := ResolveBeadsDir(rigPath)
	if beadsDir == "" {
		fmt.Fprintf(os.Stderr, "Warning: could not resolve beads dir for rig %s (bead %s), falling back to %s\n", rigPath, beadID, fallbackDir)
		return fallbackDir
	}

	return beadsDir
}

// EnsureCustomTypes ensures the target beads directory has custom types configured.
// Uses a two-level caching strategy:
//   - In-memory cache for multiple creates in the same CLI invocation
//   - Sentinel file on disk for persistence across CLI invocations
//
// The sentinel file stores the configured custom and infra type lists. When
// either list changes, the sentinel is detected as stale and types are
// re-configured automatically (gt-zmy, gt-26f).
//
// This function is thread-safe and idempotent.
//
// If the beads database does not exist (e.g., after a fresh rig add), this function
// will attempt to initialize it automatically using bd init --server.
//
// Under a bd gateway (BD_GATEWAY_URL set) this function does nothing: the gateway
// owns the database, refuses bd init and bd config set, and rig add writes both
// type keys into the rig's config.yaml instead (gt-nxehan).
func EnsureCustomTypes(beadsDir string) error {
	return ensureCustomTypes(beadsDir, os.Getenv)
}

// gatewayURLEnv names the bd gateway. A non-empty value turns EnsureCustomTypes off.
const gatewayURLEnv = "BD_GATEWAY_URL"

// ensureCustomTypes is EnsureCustomTypes with the environment passed in, so a
// test can set the gateway without setting a process variable.
func ensureCustomTypes(beadsDir string, getenv func(string) string) error {
	if beadsDir == "" {
		return fmt.Errorf("empty beads directory")
	}

	// Under a gateway nothing here applies: no database check, no bd call, no
	// sentinel file. This runs before the lock and the caches, which are only
	// needed for the setup skipped here.
	if getenv(gatewayURLEnv) != "" {
		return nil
	}

	customTypes := strings.Join(constants.BeadsCustomTypesList(), ",")
	infraTypes := strings.Join(constants.BeadsInfraTypesList(), ",")
	sentinelValue := TypeConfigSentinelValue()

	// Serialize only this beads dir's setup: another dir's setup, including its
	// bd config subprocesses, runs concurrently.
	unlock := lockEnsured(beadsDir)
	defer unlock()

	// Fast path: in-memory cache (same CLI invocation). Re-checked here rather
	// than before the lock so a caller that waited behind this dir's setup
	// returns without repeating it.
	if ensuredCached(beadsDir) {
		return nil
	}

	// Fast path: sentinel file matches current types list (previous CLI invocation).
	// The sentinel stores the type configuration that was applied. If types have
	// changed, the sentinel won't match and we'll re-configure. Legacy "v1\n" and
	// custom-types-only sentinels also won't match.
	sentinelPath := filepath.Join(beadsDir, typesSentinel)
	if data, err := os.ReadFile(sentinelPath); err == nil {
		if strings.TrimSpace(string(data)) == sentinelValue {
			markEnsured(beadsDir)
			return nil
		}
		// Sentinel exists but is stale — fall through to re-configure
	}

	// Verify beads directory exists
	if _, err := os.Stat(beadsDir); os.IsNotExist(err) {
		return fmt.Errorf("beads directory does not exist: %s", beadsDir)
	}

	// Check if database exists and initialize if needed
	if err := ensureDatabaseInitialized(beadsDir); err != nil {
		return fmt.Errorf("ensure database initialized: %w", err)
	}

	// Configure custom and infra types via bd CLI. Rig is a durable custom type,
	// not an infra/wisp type.
	bdEnv := BuildMutationPinnedBDEnv(os.Environ(), beadsDir)
	if err := setBDConfig(beadsDir, bdEnv, "types.custom", customTypes); err != nil {
		return err
	}
	if err := setBDConfig(beadsDir, bdEnv, "types.infra", infraTypes); err != nil {
		return err
	}

	// Verify both keys were actually persisted in the database (GH#2637).
	// bd config set can exit 0 but fail to write if it targets the wrong
	// database (redirect mismatch, stale metadata, server not running).
	// Without this check, the sentinel file below would cache a lie,
	// causing all future EnsureCustomTypes calls to skip re-configuration.
	// One bd read confirms both keys (gt-ik4a1.4.13).
	if err := verifyBDConfigSet(beadsDir, bdEnv, []configExpectation{
		{key: "types.custom", want: customTypes},
		{key: "types.infra", want: infraTypes},
	}); err != nil {
		return err
	}

	// Write sentinel file with the type config for staleness detection. On next
	// invocation, if types have changed, the sentinel won't match and we'll
	// re-configure automatically.
	_ = os.WriteFile(sentinelPath, []byte(sentinelValue+"\n"), 0644)

	markEnsured(beadsDir)
	return nil
}

// InvalidateTypeConfigCache drops the cached type-configuration state for a
// beads directory — both the in-memory entry and the on-disk sentinel — so
// the next EnsureCustomTypes call re-configures and re-verifies against the
// database.
//
// Use this when the database rejects a custom type ("invalid issue type")
// despite the sentinel claiming types are configured: sentinels written by
// older gt versions (before the GH#2637 verify step) can cache a lie when
// bd config set silently targeted the wrong database (gt-8po).
func InvalidateTypeConfigCache(beadsDir string) {
	// Hold this dir's lock so an in-flight setup cannot re-populate the cache
	// behind the drop.
	unlock := lockEnsured(beadsDir)
	defer unlock()

	ensuredMu.Lock()
	delete(ensuredDirs, beadsDir)
	ensuredMu.Unlock()
	_ = os.Remove(filepath.Join(beadsDir, typesSentinel))
}

// TypeConfigSentinelValue returns the current type configuration fingerprint.
// Tests in other packages use this to avoid duplicating the sentinel format.
func TypeConfigSentinelValue() string {
	return fmt.Sprintf("types.custom=%s\ntypes.infra=%s",
		strings.Join(constants.BeadsCustomTypesList(), ","),
		strings.Join(constants.BeadsInfraTypesList(), ","))
}

// bdConfigExecFn executes one prepared bd config command. Tests swap in a fake
// that blocks and counts calls, so the per-directory locking in
// EnsureCustomTypes can be exercised without spawning bd (the XxxFn = Xxx seam
// convention). It wraps execution, not construction, so the bd argv stays a
// literal exec.Command the command-tree lint can still read.
var bdConfigExecFn = func(cmd *exec.Cmd) ([]byte, error) { return cmd.CombinedOutput() }

func setBDConfig(beadsDir string, env []string, key, value string) error {
	cmd := exec.Command("bd", "config", "set", key, value)
	cmd.Dir = beadsDir
	util.SetDetachedProcessGroup(cmd)
	// Set BEADS_DIR and BEADS_DOLT_SERVER_DATABASE explicitly to ensure bd
	// operates on the correct database. Strip inherited values first — getenv()
	// returns the first match (gt-uygpe).
	cmd.Env = env
	if output, err := bdConfigExecFn(cmd); err != nil {
		return fmt.Errorf("configure %s in %s: %s: %w", key, beadsDir, strings.TrimSpace(string(output)), err)
	}
	return nil
}

// configExpectation is one config key and the value the set that just ran must
// have left in the database.
type configExpectation struct {
	key  string
	want string
}

// verifyBDConfigSet confirms every expectation against the database the pinned
// env addresses, in ONE bd read (GH#2637; gt-ik4a1.4.13).
//
// bd config set returning 0 does not prove the write landed: it can silently
// target another database (redirect mismatch, stale metadata, server not
// running). The read-back is what catches that, and it reads the same stored
// settings table `bd config get` reads — bd reports config.yaml and the
// environment beside the stored values, never merged into them — so a set that
// landed elsewhere still comes back missing here.
//
// One `bd config list --json` names every stored setting at once, which is why
// both custom-type keys ride a single subprocess instead of one `config get`
// each. The payload arrives bare or inside bd's machine-mode envelope
// (BD_MACHINE=1 is on every call), so it is unwrapped by LegacyPayload first.
func verifyBDConfigSet(beadsDir string, env []string, expect []configExpectation) error {
	cmd := exec.Command("bd", "config", "list", "--json")
	cmd.Dir = beadsDir
	cmd.Env = env
	util.SetDetachedProcessGroup(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("verify custom types in %s: bd config list: %s: %w",
			beadsDir, strings.TrimSpace(stderr.String()), err)
	}
	values := configListValues(output)
	for _, e := range expect {
		if got := values[e.key]; got != e.want {
			return fmt.Errorf("%s not persisted in %s after bd config set (verify returned %q): db may be misconfigured", e.key, beadsDir, got)
		}
	}
	return nil
}

// configListValues returns the stored settings bd printed for
// `config list --json`, unwrapping the machine-mode envelope when bd wrote one.
// A nil map means the output was not a settings object at all (empty output, a
// diagnostic, an older bd's error text), which callers read as every key
// missing.
func configListValues(output []byte) map[string]string {
	payload := bytes.TrimSpace(LegacyPayload([]string{"config", "list"}, output))
	if len(payload) == 0 || payload[0] != '{' {
		return nil
	}
	var values map[string]string
	if json.Unmarshal(payload, &values) != nil {
		return nil
	}
	return values
}

// EnsureCustomTypesConfigYAML records Gas Town custom types directly in
// config.yaml. Fresh install uses this before invoking any bd config command so
// older cached bd binaries do not initialize legacy views against the new schema.
func EnsureCustomTypesConfigYAML(beadsDir string) error {
	if beadsDir == "" {
		return fmt.Errorf("empty beads directory")
	}
	if _, err := os.Stat(beadsDir); os.IsNotExist(err) {
		return fmt.Errorf("beads directory does not exist: %s", beadsDir)
	}

	customTypes := strings.Join(constants.BeadsCustomTypesList(), ",")
	infraTypes := strings.Join(constants.BeadsInfraTypesList(), ",")

	if err := EnsureConfigYAMLValue(beadsDir, "types.custom", customTypes); err != nil {
		return err
	}
	if err := EnsureConfigYAMLValue(beadsDir, "types.infra", infraTypes); err != nil {
		return err
	}
	return nil
}

// EnsureCustomStatuses ensures the target beads directory has custom statuses configured.
// Uses the same two-level caching strategy as EnsureCustomTypes:
//   - In-memory cache for multiple operations in the same CLI invocation
//   - Sentinel file on disk for persistence across CLI invocations
//
// This function is thread-safe and idempotent.
func EnsureCustomStatuses(beadsDir string) error {
	if beadsDir == "" {
		return fmt.Errorf("empty beads directory")
	}

	statusesList := strings.Join(constants.BeadsCustomStatusesList(), ",")

	cacheKey := beadsDir + ":statuses"

	// Same per-directory locking as EnsureCustomTypes, keyed on the beads dir
	// rather than the cache key so the two setups for one dir (types, statuses)
	// still serialize against each other — they share that dir's database and
	// its init. Statuses for another dir do not wait on them.
	unlock := lockEnsured(beadsDir)
	defer unlock()

	// Fast path: in-memory cache (same CLI invocation), re-checked under the lock
	if ensuredCached(cacheKey) {
		return nil
	}

	// Fast path: sentinel file matches current statuses list
	sentinelPath := filepath.Join(beadsDir, statusesSentinel)
	if data, err := os.ReadFile(sentinelPath); err == nil {
		if strings.TrimSpace(string(data)) == statusesList {
			markEnsured(cacheKey)
			return nil
		}
		// Sentinel exists but is stale — fall through to re-configure
	}

	// Verify beads directory exists
	if _, err := os.Stat(beadsDir); os.IsNotExist(err) {
		return fmt.Errorf("beads directory does not exist: %s", beadsDir)
	}

	// Check if database exists and initialize if needed
	if err := ensureDatabaseInitialized(beadsDir); err != nil {
		return fmt.Errorf("ensure database initialized: %w", err)
	}

	// Read current custom statuses and merge with required ones
	getCmd := exec.Command("bd", "config", "get", "status.custom")
	getCmd.Dir = beadsDir
	util.SetDetachedProcessGroup(getCmd)
	getEnv := BuildReadOnlyPinnedBDEnv(os.Environ(), beadsDir)
	getCmd.Env = getEnv
	existingOutput, _ := getCmd.Output()

	// Build merged set: existing + required
	statusSet := make(map[string]bool)
	if existing := ParseConfigOutput(existingOutput); existing != "" {
		for _, s := range strings.Split(existing, ",") {
			s = strings.TrimSpace(s)
			if s != "" {
				statusSet[s] = true
			}
		}
	}
	for _, s := range constants.BeadsCustomStatusesList() {
		statusSet[s] = true
	}

	// Build merged list (sorted for deterministic output)
	var merged []string
	for s := range statusSet {
		merged = append(merged, s)
	}
	sort.Strings(merged)
	mergedStr := strings.Join(merged, ",")

	// Configure custom statuses via bd CLI
	cmd := exec.Command("bd", "config", "set", "status.custom", mergedStr)
	cmd.Dir = beadsDir
	util.SetDetachedProcessGroup(cmd)
	setEnv := BuildMutationPinnedBDEnv(os.Environ(), beadsDir)
	cmd.Env = setEnv
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("configure custom statuses in %s: %s: %w",
			beadsDir, strings.TrimSpace(string(output)), err)
	}

	// Write sentinel file
	_ = os.WriteFile(sentinelPath, []byte(statusesList+"\n"), 0644)

	markEnsured(cacheKey)
	return nil
}

// prefixRe validates beads prefix format. Must start with a letter, contain only
// alphanumerics and hyphens, max 20 chars.
// NOTE: This MUST stay in sync with beadsPrefixRegexp in internal/rig/manager.go.
// Both exist because rig/manager.go cannot import internal/beads (circular dep).
var prefixRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]{0,19}$`)

// ensureDatabaseInitialized checks if a beads database exists and initializes it if needed.
// This handles the case where a rig was added but the database was never created,
// which causes Dolt panics when trying to create agent beads.
//
// Uses --server mode to match all production bd init callers (gastown uses a
// centralized Dolt sql-server). JSONL auto-import is handled by bd init itself.
func ensureDatabaseInitialized(beadsDir string) error {
	// If this beads dir has a redirect, the database lives elsewhere.
	// Never create a new database for a redirected location (polecats, crew, refinery).
	redirectFile := filepath.Join(beadsDir, "redirect")
	if _, err := os.Stat(redirectFile); err == nil {
		return nil
	}

	// Check for Dolt database directory (embedded mode)
	doltDir := filepath.Join(beadsDir, "dolt")
	if _, err := os.Stat(doltDir); err == nil {
		return nil
	}

	// Check for metadata.json (server mode — gastown's exclusive mode).
	// In server mode, .beads/ may contain only metadata.json with no local dolt/ dir.
	// This mirrors the deep check in bdDatabaseExists (internal/rig/manager.go):
	// parse metadata.json and verify the referenced database exists in .dolt-data/.
	// metadata.json can be git-tracked from another workspace where the Dolt server
	// had this database, but this may be a fresh server without it.
	metadataFile := filepath.Join(beadsDir, "metadata.json")
	if data, err := os.ReadFile(metadataFile); err == nil {
		var meta struct {
			DoltMode string `json:"dolt_mode"`
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			return nil // Can't parse — assume initialized (backward compat)
		}
		if db := townconfig.DatabaseForBeadsDir(beadsDir); meta.DoltMode == "server" && db != "" {
			townRoot := FindTownRoot(filepath.Dir(beadsDir))
			if townRoot == "" {
				return nil // Can't find town root — assume initialized
			}
			dbDir := filepath.Join(townRoot, ".dolt-data", db)
			if _, err := os.Stat(dbDir); !os.IsNotExist(err) {
				return nil // Database exists (or stat error — assume initialized)
			}
			// metadata.json exists but database doesn't — fall through to init
		} else {
			return nil // Non-server mode or no database ref — assume initialized
		}
	}

	// No database found — need to initialize. Name it: bd's own last resort is
	// its built-in default "beads", which it creates on whatever server the
	// environment points at (gt-170zk).
	dbName, err := InitDatabaseTarget(beadsDir)
	if err != nil {
		return err
	}
	prefix := detectPrefix(beadsDir)

	// bd init must run from the parent directory (not inside .beads/).
	// Use --server to match all production callers (rig/manager.go, doctor/rig_check.go, cmd/install.go).
	parentDir := filepath.Dir(beadsDir)
	initArgs := []string{"init"}
	if prefix != "" {
		initArgs = append(initArgs, "--prefix", prefix)
	}
	// --database is the authoritative selector: without it bd derives the name
	// from the prefix, from its cwd, or from its default "beads".
	initArgs = append(initArgs, "--database", dbName, "--server")
	cmd := exec.Command("bd", initArgs...)
	cmd.Dir = parentDir
	util.SetDetachedProcessGroup(cmd)
	initEnv := withDatabaseTarget(BuildMutationPinnedBDEnv(os.Environ(), beadsDir), dbName)
	// This init builds its own argv, outside the wrapper's env paths, so the
	// new-database opt-in is added here (be-d4v).
	cmd.Env = applyNewDatabaseOptIn(initEnv, initArgs)
	if output, err := cmd.CombinedOutput(); err != nil {
		// Handle "already initialized" gracefully, matching install.go behavior.
		// This can happen due to race conditions or if detection heuristics miss
		// a valid database state.
		outputStr := string(output)
		if strings.Contains(outputStr, "already initialized") {
			// Record the name even here: the workspace must not be left
			// naming no database (gt-170zk).
			return EnsureMetadataDatabase(beadsDir, dbName)
		}
		return fmt.Errorf("bd init: %s: %w", strings.TrimSpace(outputStr), err)
	}

	// Record the name the init used: bd init --server writes dolt_mode=server
	// without dolt_database (internal/rig/manager.go), leaving a workspace
	// where later bd opens fall back to the default "beads" (gt-170zk).
	if err := EnsureMetadataDatabase(beadsDir, dbName); err != nil {
		return err
	}

	// Explicitly set issue_prefix — bd init --prefix may not persist it
	// in newer versions (see rig/manager.go InitBeads).
	if prefix != "" {
		pfxCmd := exec.Command("bd", "config", "set", "issue_prefix", prefix)
		pfxCmd.Dir = parentDir
		util.SetDetachedProcessGroup(pfxCmd)
		pfxEnv := withDatabaseTarget(BuildMutationPinnedBDEnv(os.Environ(), beadsDir), dbName)
		pfxCmd.Env = pfxEnv
		_, _ = pfxCmd.CombinedOutput() // Best effort — crash prevention guard
	}

	// Run bd migrate to ensure the wisps table and auxiliary tables exist.
	// Without this, bd create --ephemeral crashes with a Dolt nil pointer
	// dereference when the wisps table is missing (GH#1769).
	//
	// After bd init --server, the Dolt SQL server may need time to register
	// the new database in its catalog. Retry once after a short delay if the
	// first migrate attempt fails (GH#1769).
	migrateEnv := withDatabaseTarget(BuildMutationPinnedBDEnv(os.Environ(), beadsDir), dbName)
	migrateCmd := exec.Command("bd", "migrate", "--yes")
	migrateCmd.Dir = parentDir
	migrateCmd.Env = migrateEnv
	util.SetDetachedProcessGroup(migrateCmd)
	if _, err := migrateCmd.CombinedOutput(); err != nil {
		// First attempt failed — server may not have registered the database yet.
		// Wait briefly and retry once.
		time.Sleep(500 * time.Millisecond)
		retryCmd := exec.Command("bd", "migrate", "--yes")
		retryCmd.Dir = parentDir
		retryCmd.Env = migrateEnv
		util.SetDetachedProcessGroup(retryCmd)
		_, _ = retryCmd.CombinedOutput() // Best effort on retry — its error is not observed here
	}

	return nil
}

// detectPrefix determines the beads prefix for a directory.
// Resolution order:
//  1. Town-level config: FindTownRoot → config.GetRigPrefix (authoritative source from rigs.json)
//  2. Local config.yaml: issue-prefix or prefix field
//  3. Default: "gt"
//
// All candidates are validated against prefixRe before use.
//
// Known limitation: when beadsDir is a routed path (e.g., mayor/rig/.beads
// via beads routing), filepath.Base(filepath.Dir(beadsDir)) yields "rig" not
// the actual rig name. GetRigPrefix will not find "rig" in rigs.json and
// returns the default "gt". This is a safe fallback — "gt" is the universal
// default prefix — but rigs with custom prefixes accessed via routed paths
// will silently use "gt" instead. Fixing this would require walking up the
// directory tree to resolve the actual rig name, which is out of scope for
// this crash-prevention guard.
func detectPrefix(beadsDir string) string {
	// 1. Try authoritative source: rigs.json via town root
	rigDir := filepath.Dir(beadsDir)
	if townRoot := FindTownRoot(rigDir); townRoot != "" {
		rigName := filepath.Base(rigDir)
		if prefix := config.GetRigPrefix(townRoot, rigName); prefix != "" && prefixRe.MatchString(prefix) {
			return prefix
		}
	}

	// 2. Fallback: read from config.yaml.
	// NOTE: Inside towns, this is reached only when rigs.json exists but is
	// unreadable (GetRigPrefix returns ""), because it returns the "gt" default
	// when a rig isn't found in rigs.json. It is primarily for standalone rigs
	// outside towns.
	configPath := filepath.Join(beadsDir, "config.yaml")
	if data, err := os.ReadFile(configPath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			for _, key := range []string{"issue-prefix:", "prefix:"} {
				if strings.HasPrefix(line, key) {
					parts := strings.SplitN(line, ":", 2)
					if len(parts) == 2 {
						candidate := strings.TrimSpace(parts[1])
						// Strip quotes first, then trailing dash — matches
						// detectBeadsPrefixFromConfig in rig/manager.go.
						candidate = stripYAMLQuotes(candidate)
						candidate = strings.TrimSuffix(candidate, "-")
						if candidate != "" && prefixRe.MatchString(candidate) {
							return candidate
						}
					}
				}
			}
		}
	}

	// 3. Default
	return "gt"
}

// stripYAMLQuotes removes surrounding single or double quotes from a string.
// Note: unlike strings.Trim in detectBeadsPrefixFromConfig (rig/manager.go),
// this only strips matching pairs — arguably more correct for well-formed YAML.
func stripYAMLQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// ResetEnsuredDirs clears the in-memory cache of ensured directories.
// This is primarily useful for testing.
func ResetEnsuredDirs() {
	ensuredMu.Lock()
	defer ensuredMu.Unlock()
	ensuredDirs = make(map[string]bool)
}

// ParseConfigOutput extracts the config value from `bd config get <key>` output,
// filtering out informational lines (`Note: ...`) and the unset sentinel
// (`<key> (not set)`). Returns "" when no value line is present.
//
// Without this filter, callers that merge the parsed value back into a
// `bd config set` would pollute the config with strings like
// "status.custom (not set)", which fail bd's regex validation (gt-kbi).
//
// Under machine mode bd prints {"key": ..., "value": ...} (value "" when the
// key is unset), bare or inside the envelope; both are read too.
func ParseConfigOutput(output []byte) string {
	if payload := LegacyPayload([]string{"config", "get"}, output); len(bytes.TrimSpace(payload)) > 0 && bytes.TrimSpace(payload)[0] == '{' {
		var got struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(payload, &got) == nil {
			return strings.TrimSpace(got.Value)
		}
	}
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "Note:") && !strings.Contains(line, "(not set)") {
			return line
		}
	}
	return ""
}
