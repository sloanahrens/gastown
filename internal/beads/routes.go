// Package beads provides routing helpers for prefix-based beads resolution.
package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/bdgateway"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/townconfig"
)

// Route represents a prefix-to-path routing rule.
// This mirrors the structure in bd's internal/routing package.
type Route struct {
	Prefix string `json:"prefix"` // Issue ID prefix (e.g., "gt-")
	Path   string `json:"path"`   // Relative path to .beads directory from town root
	// Backend names the store that holds this rig's beads: BackendDolt (also
	// when empty) or BackendTracker. bd ignores the field; gt reads it when it
	// opens a rig (internal/beads/backend).
	Backend string `json:"backend,omitempty"`
}

// The stores a route can name.
const (
	BackendDolt    = "dolt"
	BackendTracker = "tracker"
)

// BackendName is the route's backend, with the default made explicit.
func (r Route) BackendName() string {
	if r.Backend == "" {
		return BackendDolt
	}
	return r.Backend
}

// RoutesFileName is the name of the routes configuration file.
const RoutesFileName = "routes.jsonl"

// RoutesTempPrefix is the os.CreateTemp prefix WriteRoutes uses to build its
// atomic-write temp in beadsDir, before renaming it over RoutesFileName.
// Exported so gt doctor's test-leaks check (gt-lqri) can recognize this temp's
// exact shape instead of duplicating ".routes-" as a second, driftable
// source of truth.
const RoutesTempPrefix = ".routes-"

// LoadRoutes loads routes from routes.jsonl in the given beads directory.
// Returns an empty slice if the file doesn't exist.
func LoadRoutes(beadsDir string) ([]Route, error) {
	routesPath := filepath.Join(beadsDir, RoutesFileName)
	data, err := os.ReadFile(routesPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // No routes file is not an error
		}
		return nil, err
	}
	return ParseRoutes(data, func(line int, err error) {
		fmt.Fprintf(os.Stderr, "Warning: skipping malformed route at %s:%d: %v\n", routesPath, line, err)
	}), nil
}

// ParseRoutes parses routes.jsonl contents. Blank lines and comments are
// skipped, and a malformed line is reported to warn (nil ignores it) and
// skipped. It takes the document rather than a path so a caller that already
// holds the bytes parses them without reading the file twice (gt-dmtmv); a
// byte slice cannot fail to read, so it returns no error.
func ParseRoutes(data []byte, warn func(line int, err error)) []Route {
	var routes []Route
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var route Route
		if err := json.Unmarshal([]byte(line), &route); err != nil {
			if warn != nil {
				warn(i+1, err)
			}
			continue
		}
		if route.Prefix != "" && route.Path != "" {
			routes = append(routes, route)
		}
	}
	return routes
}

// AppendRoute appends a route to routes.jsonl in the town's beads directory.
// If the prefix already exists, it updates the path.
func AppendRoute(townRoot string, route Route) error {
	beadsDir := filepath.Join(townRoot, ".beads")
	return AppendRouteToDir(beadsDir, route)
}

// AppendRouteToDir appends a route to routes.jsonl in the given beads directory.
// If the prefix already exists, it updates the path.
func AppendRouteToDir(beadsDir string, route Route) error {
	// Load existing routes
	routes, err := LoadRoutes(beadsDir)
	if err != nil {
		return fmt.Errorf("loading routes: %w", err)
	}

	// Check if prefix already exists
	found := false
	for i, r := range routes {
		if r.Prefix == route.Prefix {
			routes[i].Path = route.Path
			found = true
			break
		}
	}

	if !found {
		routes = append(routes, route)
	}

	// Write back
	return WriteRoutes(beadsDir, routes)
}

// RemoveRoute removes a route by prefix from routes.jsonl.
func RemoveRoute(townRoot string, prefix string) error {
	beadsDir := filepath.Join(townRoot, ".beads")

	// Load existing routes
	routes, err := LoadRoutes(beadsDir)
	if err != nil {
		return fmt.Errorf("loading routes: %w", err)
	}

	// Filter out the prefix
	var filtered []Route
	for _, r := range routes {
		if r.Prefix != prefix {
			filtered = append(filtered, r)
		}
	}

	// Write back
	return WriteRoutes(beadsDir, filtered)
}

// pushWorkspaceFunc is how a routes write reaches the bd gateway's workspace.
// It is a parameter rather than a package variable, so a caller and a test each
// name the push they mean without swapping package state.
type pushWorkspaceFunc func(ctx context.Context, townRoot string) (string, error)

// WriteRoutes writes routes to routes.jsonl, overwriting existing content, and
// tells the bd gateway the file changed.
func WriteRoutes(beadsDir string, routes []Route) error {
	return writeRoutes(beadsDir, routes, bdgateway.PushWorkspace)
}

// writeRoutes is WriteRoutes with the gateway push named by the caller: the
// real one in WriteRoutes, a fake in a test.
func writeRoutes(beadsDir string, routes []Route, push pushWorkspaceFunc) error {
	// Ensure beads directory exists
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		return fmt.Errorf("creating beads directory: %w", err)
	}

	routesPath := filepath.Join(beadsDir, RoutesFileName)

	tmp, err := os.CreateTemp(beadsDir, ".routes-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp routes file: %w", err)
	}
	tmpPath := tmp.Name()

	for _, r := range routes {
		data, err := json.Marshal(r)
		if err != nil {
			tmp.Close()
			os.Remove(tmpPath)
			return fmt.Errorf("marshaling route: %w", err)
		}
		if _, err := tmp.Write(data); err != nil {
			tmp.Close()
			os.Remove(tmpPath)
			return fmt.Errorf("writing route: %w", err)
		}
		if _, err := tmp.WriteString("\n"); err != nil {
			tmp.Close()
			os.Remove(tmpPath)
			return fmt.Errorf("writing newline: %w", err)
		}
	}

	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("syncing routes file: %w", err)
	}

	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("closing routes file: %w", err)
	}

	if err := os.Rename(tmpPath, routesPath); err != nil {
		return err
	}
	return pushWorkspaceAfterRoutesWrite(beadsDir, push)
}

// pushWorkspaceAfterRoutesWrite tells the bd gateway the route table changed. A
// routes file is the town's own, so its town root is the directory holding
// .beads. A failed push is returned: the container would otherwise keep routing
// the prefixes the file no longer names.
func pushWorkspaceAfterRoutesWrite(beadsDir string, push pushWorkspaceFunc) error {
	if _, err := push(context.Background(), filepath.Dir(beadsDir)); err != nil {
		return fmt.Errorf("routes.jsonl is written, but the bd gateway's workspace was not updated: %w", err)
	}
	return nil
}

// GetTownBeadsPath returns the path to town-level beads directory.
// Town beads store hq-* prefixed issues including Deacon and role beads.
// The townRoot should be the Gas Town root directory (e.g., ~/gt).
func GetTownBeadsPath(townRoot string) string {
	return filepath.Join(townRoot, ".beads")
}

// GetPrefixForRig returns the beads prefix for a given rig name.
// The prefix is returned without the trailing hyphen (e.g., "bd" not "bd-").
// If the rig is not found in routes, returns "gt" as the default, also when
// rigs.json is unreadable: this function's callers build ids and paths from
// the result without an empty check. A caller that can refuse a guess uses
// config.GetRigPrefix, which returns "" there.
// The townRoot should be the Gas Town root directory (e.g., ~/gt).
func GetPrefixForRig(townRoot, rigName string) string {
	beadsDir := filepath.Join(townRoot, ".beads")
	routes, err := LoadRoutes(beadsDir)
	if err != nil || routes == nil {
		return rigPrefixOrDefault(townRoot, rigName)
	}

	// Look for a route where the path starts with the rig name
	// Routes paths are like "gastown/mayor/rig" or "beads/mayor/rig"
	for _, r := range routes {
		parts := strings.SplitN(r.Path, "/", 2)
		if len(parts) > 0 && parts[0] == rigName {
			// Return prefix without trailing hyphen
			return strings.TrimSuffix(r.Prefix, "-")
		}
	}

	return rigPrefixOrDefault(townRoot, rigName)
}

// RigOnTracker reports whether rigName has a route naming the tracker backend;
// a rig the table does not name reads beads through bd. Every route of the rig
// is checked, and a backend that is neither dolt nor tracker is an error naming
// it, even when another route of the rig is on the tracker. An unreadable route
// table is an error, never false: a caller revoking a seat's tracker token must
// not read a table it could not load as "this rig has no token" (gt-p85pw.86).
// A town root that is empty names no table, so it is not on the tracker.
func RigOnTracker(townRoot, rigName string) (bool, error) {
	if townRoot == "" {
		return false, nil
	}
	routes, err := LoadRoutes(GetTownBeadsPath(townRoot))
	if err != nil {
		return false, fmt.Errorf("reading the route table: %w", err)
	}
	onTracker := false
	for _, r := range routes {
		if !routeNamesRig(r, rigName) {
			continue
		}
		switch r.BackendName() {
		case BackendDolt:
		case BackendTracker:
			onTracker = true
		default:
			return false, fmt.Errorf("route %q of rig %q names backend %q; want %q or %q",
				r.Prefix, rigName, r.BackendName(), BackendDolt, BackendTracker)
		}
	}
	return onTracker, nil
}

// routeNamesRig reports whether r is one of rigName's routes.
func routeNamesRig(r Route, rigName string) bool {
	return rigName != "" && routeRigName(r) == rigName
}

// routeRigName is the rig r belongs to: a route names its rig as the first
// segment of its path ("gastown/mayor/rig" is rig "gastown").
func routeRigName(r Route) string {
	first, _, _ := strings.Cut(r.Path, "/")
	return first
}

// rigPrefixOrDefault returns the rig's prefix from rigs.json, or "gt" when
// config.GetRigPrefix returns "" for an unreadable rigs.json.
func rigPrefixOrDefault(townRoot, rigName string) string {
	if prefix := config.GetRigPrefix(townRoot, rigName); prefix != "" {
		return prefix
	}
	return "gt"
}

// RegisteredRigDatabases returns the Dolt databases the town's rigs own, which
// `gt rig add` must not drop as orphans (gt-1h1ea). registry is the caller's
// snapshot of the town registry and may be nil.
func RegisteredRigDatabases(townRoot string, registry map[string]config.RigEntry) (map[string]bool, error) {
	routes, err := LoadRoutes(filepath.Join(townRoot, ".beads"))
	if err != nil {
		return nil, fmt.Errorf("loading routes: %w", err)
	}

	// Both registries, so a rig either one names is counted: the caller's
	// snapshot may predate disk (a rig registered while a long clone ran) and
	// disk may postdate it.
	rigs := make(map[string]config.RigEntry, len(registry))
	for name, entry := range registry {
		rigs[name] = entry
	}
	onDisk, err := config.LoadRigsConfigOrEmpty(filepath.Join(townRoot, "mayor", "rigs.json"))
	if err != nil {
		return nil, fmt.Errorf("loading the rig registry: %w", err)
	}
	for name, entry := range onDisk.Rigs {
		// The database is what this function is after, so an entry that names
		// one beats an entry that does not.
		if current, ok := rigs[name]; !ok || (current.DoltDatabase == "" && entry.DoltDatabase != "") {
			rigs[name] = entry
		}
	}

	databases := make(map[string]bool, len(rigs))
	for name, entry := range rigs {
		db := entry.DoltDatabase
		if db == "" {
			db, _ = config.RigMetadataDatabase(townRoot, name)
		}
		if db == "" {
			// bd's default names a rig's database after the rig. Reading the
			// rig's name out of the recursion instead would match a rig whose
			// database differs from it, and the gastown rig keeps the "gt"
			// database.
			db = name
		}
		databases[db] = true
	}

	// A route is a rig's earliest record, written before it is registered, and
	// it carries a path and a prefix, never a database: a rig only a route
	// names is counted through its own workspace alone.
	for _, r := range routes {
		rig := strings.SplitN(r.Path, "/", 2)[0]
		if rig == "" || rig == "." {
			continue
		}
		if _, registered := rigs[rig]; registered {
			continue
		}
		if db, _ := config.RigMetadataDatabase(townRoot, rig); db != "" {
			databases[db] = true
		}
	}

	return databases, nil
}

// CheckPrefixAvailable verifies that a prefix is not already used by a different rig.
// The prefix should include the trailing hyphen (e.g., "gt-").
// newPath is the path of the rig being added (e.g., "gastown" or "gastown/mayor/rig").
// Returns nil if the prefix is available or already maps to the same rig.
func CheckPrefixAvailable(townRoot string, prefix string, newPath string) error {
	beadsDir := filepath.Join(townRoot, ".beads")
	routes, err := LoadRoutes(beadsDir)
	if err != nil {
		return fmt.Errorf("loading routes: %w", err)
	}

	// Extract the rig name (first path component) for comparison,
	// since the same rig can have different path variants (e.g., "gastown" vs "gastown/mayor/rig").
	newRig := strings.SplitN(newPath, "/", 2)[0]

	for _, r := range routes {
		if r.Prefix == prefix {
			existingRig := strings.SplitN(r.Path, "/", 2)[0]
			if existingRig != newRig {
				return fmt.Errorf("prefix %q is already used by %s (path: %s); use --prefix to specify a different prefix", prefix, existingRig, r.Path)
			}
		}
	}

	// `gt rig add` drops the databases bd init leaves behind, named <prefix> and
	// beads_<prefix>, so a prefix that names another rig's database resolves to
	// that live database and takes its beads with it (gt-1h1ea). Routes carry no
	// database names, so compare against the databases the rigs record.
	databases, err := RegisteredRigDatabases(townRoot, nil)
	if err != nil {
		return err
	}
	stem := strings.TrimSuffix(prefix, "-")
	for _, candidate := range []string{stem, "beads_" + stem} {
		if candidate == newRig {
			continue // the rig being added owns any database named after it
		}
		if databases[candidate] {
			return fmt.Errorf("prefix %q names %q, the Dolt database of a registered rig, which `gt rig add` would drop as an orphan; use --prefix to specify a different prefix", prefix, candidate)
		}
	}

	return nil
}

// FindConflictingPrefixes checks for duplicate prefixes in routes.
// Returns a map of prefix -> list of paths that use it.
func FindConflictingPrefixes(beadsDir string) (map[string][]string, error) {
	routes, err := LoadRoutes(beadsDir)
	if err != nil {
		return nil, err
	}

	// Group by prefix
	prefixPaths := make(map[string][]string)
	for _, r := range routes {
		prefixPaths[r.Prefix] = append(prefixPaths[r.Prefix], r.Path)
	}

	// Filter to only conflicts (more than one path per prefix)
	conflicts := make(map[string][]string)
	for prefix, paths := range prefixPaths {
		if len(paths) > 1 {
			conflicts[prefix] = paths
		}
	}

	return conflicts, nil
}

// ExtractPrefix extracts the prefix from a bead ID.
// For example, "ap-qtsup.16" returns "ap-", "hq-cv-abc" returns "hq-".
// Returns empty string if no valid prefix found (empty input, no hyphen,
// or hyphen at position 0 which would indicate an invalid prefix).
func ExtractPrefix(beadID string) string {
	if beadID == "" {
		return ""
	}

	idx := strings.Index(beadID, "-")
	if idx <= 0 {
		return ""
	}

	return beadID[:idx+1]
}

// GetRigPathForPrefix returns the rig path for a given bead ID prefix.
// The townRoot should be the Gas Town root directory (e.g., ~/gt).
// Returns the full absolute path to the rig directory, or empty string if not found.
// For town-level beads (path="."), returns townRoot.
func GetRigPathForPrefix(townRoot, prefix string) string {
	beadsDir := filepath.Join(townRoot, ".beads")
	routes, err := LoadRoutes(beadsDir)
	if err != nil || routes == nil {
		return ""
	}

	for _, r := range routes {
		if r.Prefix == prefix {
			if r.Path == "." {
				return townRoot // Town-level beads
			}
			return filepath.Join(townRoot, r.Path)
		}
	}

	return ""
}

// GetRigDirForName returns the rig directory path for a named rig.
// The rig directory is the parent of the rig's .beads database and is the
// directory that contains the rig's .beads database. Returns empty string if the rig is not
// found in routes or is town-level (path=".").
func GetRigDirForName(townRoot, rigName string) string {
	beadsDir := filepath.Join(townRoot, ".beads")
	routes, err := LoadRoutes(beadsDir)
	if err != nil || routes == nil {
		return ""
	}
	for _, r := range routes {
		if r.Path == "." {
			continue // town-level, not a specific rig dir
		}
		parts := strings.SplitN(r.Path, "/", 2)
		if len(parts) > 0 && parts[0] == rigName {
			rigDir := filepath.Join(townRoot, r.Path)
			if !pathWithin(townRoot, rigDir) {
				continue
			}
			return rigDir
		}
	}
	return ""
}

// ResolveRepoAliasBeadsDir resolves a Gas Town repo alias to the .beads
// directory its workspace holds on disk. Bare aliases are route names like
// "gastown" plus the town aliases "hq" and "town"; path-like repo values are
// intentionally left unresolved so callers can preserve bd's native --repo
// path semantics.
//
// A rig the routes name but whose workspace this town does not hold is refused.
// Its callers open the result (sling's target-rig verification opens the
// target database, dispatch aims a sling at it), so an address the host cannot
// open would send them at whatever bd fell back to. A create resolves that case
// through ResolveRepoAliasBeadsDirForCreate.
func ResolveRepoAliasBeadsDir(townRoot, repo string) (string, bool) {
	beadsDir, ok := repoAliasBeadsDir(townRoot, repo)
	if !ok || !validRepoAliasBeadsDir(townRoot, beadsDir) {
		return "", false
	}
	return beadsDir, true
}

// ResolveRepoAliasBeadsDirForCreate is ResolveRepoAliasBeadsDir for a create,
// which pins bd to the target database by name instead of opening the
// workspace. It also resolves a rig whose workspace is not on disk: a sandbox
// seat's town skeleton holds the seat's own rig alone while routes.jsonl names
// every rig in the town, so a polecat there could not file a bead in another
// rig and filed it in hq instead, which the spec dispatcher never reads
// (gt-dmtmv).
//
// The absent case is narrower than the present one: the alias must be a rig the
// routes name, and the town registry must name that rig's database, so a create
// pinned to the result addresses that database and nothing else. An absent
// workspace stays absent: the returned directory is bd's address, and the
// create's own preparation writes only into a workspace that is already there.
func ResolveRepoAliasBeadsDirForCreate(townRoot, repo string) (string, bool) {
	beadsDir, ok := repoAliasBeadsDir(townRoot, repo)
	if !ok {
		return "", false
	}
	if validRepoAliasBeadsDir(townRoot, beadsDir) {
		return beadsDir, true
	}
	if absentRepoAliasBeadsDir(beadsDir) {
		return beadsDir, true
	}
	return "", false
}

// repoAliasBeadsDir maps a bare alias to the .beads directory its route names,
// or the town's for "hq" and "town", whether or not that directory exists. An
// alias no route names is refused, and so is a route path that leaves the town.
func repoAliasBeadsDir(townRoot, repo string) (string, bool) {
	if townRoot == "" || isRepoPathLike(repo) {
		return "", false
	}

	if repo == "hq" || repo == "town" {
		return filepath.Join(townRoot, ".beads"), true
	}

	rigDir := GetRigDirForName(townRoot, repo)
	if rigDir == "" || !pathWithin(townRoot, rigDir) {
		return "", false
	}

	beadsDir := ResolveBeadsDir(rigDir)
	if !pathWithin(townRoot, beadsDir) {
		return "", false
	}
	return beadsDir, true
}

// absentRepoAliasBeadsDir reports whether beadsDir can be a rig route's beads
// directory although it is not on disk. GetRigDirForName only hands back a
// directory the routes name, and a directory the town registry cannot place on
// a database is refused: a create aimed there would have no database to name
// and would land in whatever bd fell back to, hq included.
func absentRepoAliasBeadsDir(beadsDir string) bool {
	if filepath.Base(filepath.Clean(beadsDir)) != ".beads" {
		return false
	}
	if _, err := os.Stat(beadsDir); !os.IsNotExist(err) {
		return false
	}
	return townconfig.DatabaseForBeadsDir(beadsDir) != ""
}

// RewriteBDCreateRepoAlias removes a single bd create --repo alias from argv
// and returns the canonical .beads target for callers to pin via BEADS_DIR.
// Unresolved, path-like, duplicate, or positional --repo values are preserved so
// bd keeps its native --repo behavior outside Gas Town aliases.
func RewriteBDCreateRepoAlias(townRoot string, argv []string) ([]string, string) {
	cmdIndex, ok := BDSubcommandIndex(argv)
	if !ok || argv[cmdIndex] != "create" {
		return argv, ""
	}
	if countBDRepoFlags(argv, cmdIndex+1) != 1 {
		return argv, ""
	}

	rewritten := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			rewritten = append(rewritten, argv[i:]...)
			break
		}

		if arg == "--repo" {
			if i+1 >= len(argv) {
				rewritten = append(rewritten, arg)
				continue
			}
			value := argv[i+1]
			if beadsDir, ok := ResolveRepoAliasBeadsDirForCreate(townRoot, value); ok {
				i++
				return append(rewritten, argv[i+1:]...), beadsDir
			}
			rewritten = append(rewritten, arg, value)
			i++
			continue
		}

		if strings.HasPrefix(arg, "--repo=") {
			value := strings.TrimPrefix(arg, "--repo=")
			if beadsDir, ok := ResolveRepoAliasBeadsDirForCreate(townRoot, value); ok {
				return append(rewritten, argv[i+1:]...), beadsDir
			}
		}

		rewritten = append(rewritten, arg)
	}

	return rewritten, ""
}

func countBDRepoFlags(argv []string, start int) int {
	count := 0
	for i := start; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			break
		}
		if arg == "--repo" {
			count++
			if i+1 < len(argv) {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--repo=") {
			count++
		}
	}
	return count
}

func isRepoPathLike(value string) bool {
	if value == "" || filepath.IsAbs(value) {
		return true
	}
	if strings.HasPrefix(value, ".") || strings.HasPrefix(value, "~") {
		return true
	}
	if strings.ContainsAny(value, `/\\`) || strings.Contains(value, "://") {
		return true
	}
	if len(value) >= 2 && value[1] == ':' {
		return true
	}
	return strings.Contains(value, "@") && strings.Contains(value, ":")
}

func validRepoAliasBeadsDir(townRoot, beadsDir string) bool {
	if filepath.Base(filepath.Clean(beadsDir)) != ".beads" {
		return false
	}
	info, err := os.Stat(beadsDir)
	if err != nil || !info.IsDir() {
		return false
	}
	return pathWithin(townRoot, beadsDir)
}

func pathWithin(root, path string) bool {
	root = filepath.Clean(resolveSymlinksBestEffort(root))
	path = filepath.Clean(resolveSymlinksBestEffort(path))
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// resolveSymlinksBestEffort resolves symlinks in p, tolerating the case where
// p (or a suffix of it) doesn't exist yet — e.g. a rig directory that hasn't
// been created. It walks up to the nearest existing ancestor, resolves that,
// and rejoins the non-existent suffix unchanged. Without this, comparing a
// resolved existing root against an unresolved nonexistent path would
// spuriously report the path as outside the root any time the platform's temp
// dir is itself a symlink (as on macOS), even though the two denote the same
// location.
func resolveSymlinksBestEffort(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	dir := filepath.Dir(p)
	if dir == p {
		return p
	}
	return filepath.Join(resolveSymlinksBestEffort(dir), filepath.Base(p))
}

// GetRigNameForPrefix returns the rig name that owns a given bead prefix.
// For example, "gt-" returns "gastown", "bd-" returns "beads".
// Returns empty string if the prefix is town-level (path=".") or not found in routes.
func GetRigNameForPrefix(townRoot, prefix string) string {
	beadsDir := filepath.Join(townRoot, ".beads")
	routes, err := LoadRoutes(beadsDir)
	if err != nil || routes == nil {
		return ""
	}

	for _, r := range routes {
		if r.Prefix == prefix {
			if r.Path == "." {
				return "" // Town-level bead, no specific rig
			}
			parts := strings.SplitN(r.Path, "/", 2)
			if len(parts) > 0 {
				return parts[0]
			}
		}
	}

	return ""
}

// ResolveBeadsDirForID resolves the correct .beads directory for a given bead ID
// based on prefix routing. currentBeadsDir is the caller's default beads directory
// (typically the town-level .beads). If the bead ID's prefix maps to a different
// rig via routes.jsonl, the resolved rig's beads directory is returned.
// Returns currentBeadsDir if no routing is needed or prefix can't be resolved.
func ResolveBeadsDirForID(currentBeadsDir, beadID string) string {
	prefix := ExtractPrefix(beadID)
	if prefix == "" {
		return currentBeadsDir
	}

	routesBeadsDir := currentBeadsDir
	routes, err := LoadRoutes(routesBeadsDir)
	if (err != nil || routes == nil) && currentBeadsDir != "" {
		if townRoot := FindTownRoot(filepath.Dir(currentBeadsDir)); townRoot != "" {
			townBeadsDir := filepath.Join(townRoot, ".beads")
			if townBeadsDir != currentBeadsDir {
				routesBeadsDir = townBeadsDir
				routes, err = LoadRoutes(routesBeadsDir)
			}
		}
	}
	if err != nil || routes == nil {
		return currentBeadsDir
	}

	for _, r := range routes {
		if r.Prefix == prefix {
			if r.Path == "." {
				return routesBeadsDir
			}
			// Rig-level bead — resolve to rig's beads directory.
			// Derive town root from the routes directory we actually used.
			townRoot := filepath.Dir(routesBeadsDir)
			rigDir := filepath.Join(townRoot, r.Path)
			return ResolveBeadsDir(rigDir)
		}
	}

	return currentBeadsDir
}

// ValidateRigPrefix checks that a newly created bead landed in the expected rig's
// database (gt-gpy). This is a POST-creation guard: the bead already exists, so
// callers MUST treat a non-nil return as a warning, not a hard failure.
//
// A mismatch means the bead's prefix doesn't match the expected rig prefix, which
// typically indicates the bd create routing resolved to the town-level database
// instead of the rig's database. Callers should log the warning and continue.
func ValidateRigPrefix(townRoot, rigName, beadID string) error {
	expectedPrefix := GetPrefixForRig(townRoot, rigName)           // e.g., "gt"
	actualPrefix := strings.TrimSuffix(ExtractPrefix(beadID), "-") // e.g., "gt"
	if actualPrefix == "" {
		return nil // Can't determine prefix — not an error
	}
	if actualPrefix != expectedPrefix {
		return fmt.Errorf("bead %s has prefix %q but rig %q expects prefix %q — bead may have landed in wrong database",
			beadID, actualPrefix, rigName, expectedPrefix)
	}
	return nil
}

// ResolveHookDir determines the directory for running bd update on a bead.
// Since bd update doesn't support routing or redirects, we must resolve the
// actual rig directory from the bead's prefix. hookWorkDir is only used as
// a fallback if prefix resolution fails.
func ResolveHookDir(townRoot, beadID, hookWorkDir string) string {
	// Always try prefix resolution first - bd update needs the actual rig dir
	prefix := ExtractPrefix(beadID)
	if rigPath := GetRigPathForPrefix(townRoot, prefix); rigPath != "" {
		return rigPath
	}
	// Fallback to hookWorkDir if provided
	if hookWorkDir != "" {
		return hookWorkDir
	}
	return townRoot
}
