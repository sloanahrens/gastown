// Package reaper provides wisp and issue cleanup operations for Dolt databases.
//
// The daemon's wisp_reaper job and `gt reaper` call these. They select
// candidates with read-only SQL and write only through a bd Writer (bd close,
// bd delete), never with DML, so bd keeps is_blocked, the events journal and
// its own commits (gt-fcxe9.12). Events retention (events.go) is the one DML
// exception (gt-hk21d).
// They do not make eligibility decisions — the caller decides what to reap,
// purge, and auto-close.
package reaper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/tracker/api"
)

// validDBName matches safe database names (alphanumeric, underscore, hyphen).
var validDBName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// DefaultDatabases is the static fallback list of known production databases.
// Used only when SHOW DATABASES fails (server unreachable).
// GH#2385: Removed legacy "gt" and "bd" names — modern towns use "hq" (town
// beads) and rig-specific names. Those databases no longer exist in most
// installations and their presence in the fallback caused phantom DB errors.
var DefaultDatabases = []string{"hq"}

// StaleAutoCloseReason is the close reason AutoClose hands bd, the same
// text the reaper's SQL used to write into close_reason.
const StaleAutoCloseReason = "stale:auto-closed by reaper"

// isTableNotFound returns true if the error indicates a missing table.
// This happens when beads stores its data on a separate Dolt instance from
// the gt Dolt server, so tables like issues/labels/dependencies don't exist
// on the server the reaper connects to.
func isTableNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "table not found") || strings.Contains(msg, "doesn't exist")
}

// ScanResult holds the results of scanning a database for reaper candidates.
type ScanResult struct {
	Database               string `json:"database"`
	ReapCandidates         int    `json:"reap_candidates"`
	MoleculeStepCandidates int    `json:"molecule_step_candidates,omitempty"`
	PurgeCandidates        int    `json:"purge_candidates"`
	MailCandidates         int    `json:"mail_candidates"`
	StaleCandidates        int    `json:"stale_candidates"`
	// Floored reports that the stale-age asked for sat below MinStaleIssueAge,
	// so StaleCandidates is the count at that threshold — the set auto-close's
	// refusal names for the same flag — rather than at the floor.
	Floored bool `json:"floored,omitempty"`
	// FlooredAt is the stale-age that was asked for when Floored is set.
	FlooredAt              time.Duration `json:"floored_at,omitempty"`
	AbsentParentCandidates int           `json:"absent_parent_candidates,omitempty"`
	OpenWisps              int           `json:"open_wisps"`
	Anomalies              []Anomaly     `json:"anomalies,omitempty"`
}

// ReapResult holds the results of a reap operation.
type ReapResult struct {
	Database            string    `json:"database"`
	Reaped              int       `json:"reaped"`
	MoleculeStepsClosed int       `json:"molecule_steps_closed,omitempty"`
	AbsentParentClosed  int       `json:"absent_parent_closed,omitempty"`
	OpenRemain          int       `json:"open_remain"`
	DryRun              bool      `json:"dry_run,omitempty"`
	Anomalies           []Anomaly `json:"anomalies,omitempty"`
}

// PurgeResult holds the results of a purge operation.
type PurgeResult struct {
	Database    string    `json:"database"`
	WispsPurged int       `json:"wisps_purged"`
	MailPurged  int       `json:"mail_purged"`
	DryRun      bool      `json:"dry_run,omitempty"`
	Anomalies   []Anomaly `json:"anomalies,omitempty"`
	// FailedChunks names each bd delete chunk that failed, so a purge that
	// deleted part of its set reports the part it could not (gt-2wesb).
	FailedChunks []PurgeChunkFailure `json:"failed_chunks,omitempty"`
	// RetriedChunks is how many delete chunks failed on a transient error and
	// then succeeded on a retry, so a purge that rode out a write conflict
	// says so (gt-ujklm).
	RetriedChunks int `json:"retried_chunks,omitempty"`
}

// PurgeChunkFailure is one bd delete chunk that failed: the ids it covered and
// bd's error. bd deletes a chunk all or nothing, so none of it was deleted.
type PurgeChunkFailure struct {
	FirstID string `json:"first_id"`
	LastID  string `json:"last_id"`
	Error   string `json:"error"`
}

// ClosedEntry records an individual issue closure with details for logging.
type ClosedEntry struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	AgeDays  int    `json:"age_days"`
	Database string `json:"database"`
}

// AutoCloseResult holds the results of an auto-close operation.
type AutoCloseResult struct {
	Database      string        `json:"database"`
	Closed        int           `json:"closed"`
	ClosedEntries []ClosedEntry `json:"closed_entries,omitempty"`
	DryRun        bool          `json:"dry_run,omitempty"`
	// MaxCloses is the per-run cap that applied to this operation.
	MaxCloses int `json:"max_closes,omitempty"`
	// PreviewHash fingerprints the candidate set this operation selected. A dry
	// run returns it so the caller can hand it back to the live run
	// (AutoCloseOptions.PreviewHash) — the preview authorizes the write, and
	// this is the token that carries the authorization (gt-39bu).
	PreviewHash string `json:"preview_hash,omitempty"`
	// Floored reports that the caller asked for a stale-age below
	// MinStaleIssueAge: the sweep refused, so Closed is 0 and ClosedEntries
	// holds the set that threshold would take rather than the floor's.
	Floored bool `json:"floored,omitempty"`
	// FlooredAt is the stale-age that was asked for when Floored is set.
	FlooredAt time.Duration `json:"floored_at,omitempty"`
	Anomalies []Anomaly     `json:"anomalies,omitempty"`
}

// AutoCloseOptions parameterizes an AutoClose sweep.
type AutoCloseOptions struct {
	// StaleAge is how long an issue may sit untouched before it is stale.
	// Values below MinStaleIssueAge are refused as a soft error — AutoClose
	// reports the set this threshold would take, closes nothing, and returns
	// ErrStaleAgeTooLow — unless Force is set.
	StaleAge time.Duration
	// DryRun reports candidates without writing.
	DryRun bool
	// MaxCloses caps how many issues one call may close. Zero means
	// DefaultAutoCloseMaxPerRun. Exceeding it refuses the whole run unless
	// Force is set.
	MaxCloses int
	// PreviewHash authorizes a live run: it is the AutoCloseResult.PreviewHash a
	// preceding dry run returned for this exact candidate set. A live run
	// without it, or with a hash for a different set, refuses and closes
	// nothing (gt-39bu). Force lifts it.
	PreviewHash string
	// Force lifts the StaleAge floor, the MaxCloses cap, and the PreviewHash
	// requirement. Reserved for a human operator who has looked at the
	// candidate list.
	Force bool
}

// Anomaly represents an unexpected condition found during reaper operations.
type Anomaly struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Count   int    `json:"count,omitempty"`
}

const (
	// DefaultQueryTimeout is the timeout for individual reaper SQL queries.
	DefaultQueryTimeout = 30 * time.Second
	// DefaultBatchSize is the number of rows per batch DELETE operation.
	DefaultBatchSize = 100

	// DefaultMRProtectionTTL caps how long a cleanup wisp stays protected from
	// age-based reaping by its state:merge-requested label, measured from when
	// the state was last set (wisp_events label_set row, else created_at).
	// A merge the refinery handles lands in minutes, so 24h of silence is "MR
	// genuinely lost". Callers pass 0 to mrProtectedJoin for unbounded
	// protection (gt-apam).
	DefaultMRProtectionTTL = 24 * time.Hour

	// MinStaleIssueAge is the shortest stale-age AutoClose will act on without
	// Force. The 2026-09-16 reaper incident ran at 7d, which was short enough to
	// sweep eight-day-old agent beads; anything below a week cannot distinguish
	// "abandoned" from "waiting its turn" in a town that moves this fast.
	// A below-floor request is refused instead, and the refusal reports the set
	// the threshold asked for would take (gt-ecpj): a shorter age reaches
	// further back, so the floor's own set is the smaller one, and reporting it
	// would hide the blast radius an operator has to see before passing Force.
	// Both results carry that refusal in a Floored flag rather than a
	// FlooredAt > 0 test, which would read a requested threshold of zero as
	// "not floored". See gt-2qzr.
	MinStaleIssueAge = 7 * 24 * time.Hour

	// DefaultAutoCloseMaxPerRun caps how many issues a single AutoClose call
	// may close. A run that exceeds it refuses outright rather than closing a
	// prefix of the list. The incident run closed 102 beads across four
	// databases in one cycle; a cap this side of that turns a mis-set threshold
	// into a refusal an operator can read. See gt-2qzr.
	DefaultAutoCloseMaxPerRun = 20
)

var (
	// ErrStaleAgeTooLow is a soft error: AutoClose is asked below
	// MinStaleIssueAge without Force, so it refuses the write while reporting
	// the set the threshold would take in the result it returns alongside this
	// error (gt-ecpj). Refusal and candidates ride along in the same call, so a
	// caller reports them and exits 0 rather than stopping the cycle. Force
	// lifts the floor.
	ErrStaleAgeTooLow = errors.New("stale-age below minimum")
	// ErrTooManyCloses is returned when a sweep would exceed its per-run cap
	// without Force. No issues are closed when this is returned.
	ErrTooManyCloses = errors.New("auto-close candidate count exceeds cap")
	// ErrPreviewRequired is returned when a live sweep arrives with no preview
	// hash, so the set it would close was never counted. No issues are closed
	// when this is returned.
	ErrPreviewRequired = errors.New("auto-close live run without a preview")
	// ErrPreviewMismatch is returned when the preview hash names a different
	// candidate set than the live run's: the sweep would close something the
	// dry run never showed. No issues are closed when this is returned.
	ErrPreviewMismatch = errors.New("auto-close preview does not match the candidate set")
)

// FloorNotice is the operator-facing sentence for a below-floor stale-age
// refusal: the threshold that was asked for, the floor it sat under, and how
// many candidates that threshold would take (gt-ecpj). Callers prefix it with
// the database and print it wherever they report the refusal.
//
// candidates is the asked-for threshold's count, not the floor's: the floor
// takes the smaller set, so its count would understate what --force authorizes.
func FloorNotice(askedFor time.Duration, candidates int) string {
	return fmt.Sprintf("stale-age %s is below the %s floor (pass --force to override); nothing closed — reporting the %d candidate(s) that threshold would take",
		askedFor, MinStaleIssueAge, candidates)
}

// PreviewHash fingerprints the candidate set a sweep is about to close: the
// database, the stale-age that selected it, and the issue ids, sorted so query
// order cannot change the hash.
//
// A hash the dry run produces and the live run demands is what makes "count
// first, then close" structural instead of an instruction order the caller can
// invert (gt-39bu).
func PreviewHash(dbName string, staleAge time.Duration, ids []string) string {
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)

	h := sha256.New()
	// NUL separators keep the fields apart, so no two different (db, age, ids)
	// triples can hash alike — "a"+"b" never encodes the same as "ab"+"".
	fmt.Fprintf(h, "db=%s\x00stale_age=%s\x00ids=%s", dbName, staleAge, strings.Join(sorted, "\x00"))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ValidateDBName returns an error if the database name is unsafe.
func ValidateDBName(dbName string) error {
	if !validDBName.MatchString(dbName) {
		return fmt.Errorf("invalid database name: %q", dbName)
	}
	return nil
}

// OpenDB opens a read-only connection to one database on the Dolt server
// (beadsql.Open). It refuses a database at a bd schema level other than
// beadsql.SchemaVersion, and one with no schema_migrations table
// (beadsql.ErrNotBeads), which callers skip like a database without the
// reaper schema.
//
// userInfo is the user[:password] part of the DSN (doltserver.Config.UserDSN).
func OpenDB(userInfo, host string, port int, dbName string, readTimeout, writeTimeout time.Duration) (*beadsql.DB, error) {
	if err := ValidateDBName(dbName); err != nil {
		return nil, err
	}
	dsn := openDSN(userInfo, host, port, dbName, readTimeout, writeTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout+5*time.Second)
	defer cancel()
	return beadsql.Open(ctx, dsn, dbName)
}

// openDSN is the DSN OpenDB connects with.
func openDSN(userInfo, host string, port int, dbName string, readTimeout, writeTimeout time.Duration) string {
	return fmt.Sprintf("%s@tcp(%s)/%s?parseTime=true&timeout=5s&readTimeout=%s&writeTimeout=%s",
		userInfo, net.JoinHostPort(host, strconv.Itoa(port)), dbName,
		fmt.Sprintf("%ds", int(readTimeout.Seconds())),
		fmt.Sprintf("%ds", int(writeTimeout.Seconds())))
}

// parentExcludeJoin returns a LEFT JOIN clause and WHERE condition that restricts
// results to wisps whose parent molecule is closed, missing, or nonexistent.
//
// This replaces the previous parentCheckWhere() which used 3 correlated EXISTS
// subqueries per row, causing O(n*m) query cost on large wisp tables (gt-jd1z).
// The LEFT JOIN approach runs the subquery once and hash-joins: O(n+m).
//
// Semantics (unchanged from parentCheckWhere):
//   - No parent-child dependency → eligible (orphan wisps)
//   - Parent status is 'closed' → eligible (parent already reaped)
//   - Parent row missing (dangling ref) → eligible (parent already purged)
//
// The inverse is simpler: exclude wisps that have an OPEN parent.
//
// Usage:
//
//	join, where := parentExcludeJoin(dbName)
//	query := fmt.Sprintf("SELECT ... FROM wisps w %s WHERE ... AND %s", dbName, join, where)
func parentExcludeJoin(dbName string) (joinClause, whereCondition string) {
	joinClause = `LEFT JOIN (
		SELECT DISTINCT wd.issue_id
		FROM wisp_dependencies wd
		LEFT JOIN wisps pw ON pw.id = wd.depends_on_wisp_id LEFT JOIN issues pi ON pi.id = wd.depends_on_issue_id
		WHERE wd.type = 'parent-child'
		AND (pw.status IN ('open', 'hooked', 'in_progress') OR pi.status IN ('open', 'hooked', 'in_progress') OR wd.depends_on_external IS NOT NULL)
	) open_parent ON open_parent.issue_id = w.id`
	whereCondition = "open_parent.issue_id IS NULL"
	return
}

const openWispStatusWhere = "w.status IN ('open', 'hooked', 'in_progress')"

// cleanupWispProtectedJoin is the half of mrProtectedJoin that protects
// cleanup wisps tracking an outstanding MR: labels cleanup +
// state:merge-requested. The protection lapses maxProtection after the state
// was last set — the wisp_events row bd journals when it adds the label
// (event_type='label_added', comment 'Added label: state:merge-requested'),
// or a legacy witness-written label_set row, when one exists; the wisp's
// created_at otherwise — so a wisp whose MERGED signal never
// arrived becomes reapable instead of immortal (gt-apam). The caller supplies
// the cutoff; the clause renders it as a literal so the TTL is one bind per
// query, not one per protected wisp.
//
// Like parentExcludeJoin, the two return values are a LEFT JOIN clause and a
// WHERE-clause fragment: the caller MUST introduce the WHERE keyword itself
// before appending whereCondition. Appending it straight onto the last JOIN's
// ON clause instead is a silent no-op — a LEFT JOIN never drops a left-side
// row over its own ON predicate — which let every wisp through as
// "protected" and disabled all age-based reaping (gt-apam rejection).
func cleanupWispProtectedJoin(maxProtection time.Duration, cutoff time.Time) (joinClause, whereCondition string) {
	joinClause = `LEFT JOIN (
		SELECT issue_id FROM wisp_labels WHERE label = 'cleanup'
	) wisp_cleanup ON wisp_cleanup.issue_id = w.id
	LEFT JOIN (
		SELECT issue_id, MAX(created_at) AS last_requested_at
		FROM wisp_events
		WHERE (event_type = 'label_set' AND old_value = 'state:merge-requested')
		   OR (event_type = 'label_added' AND comment = 'Added label: state:merge-requested')
		GROUP BY issue_id
	) mr_requested ON mr_requested.issue_id = w.id
	LEFT JOIN (
		SELECT issue_id FROM wisp_labels WHERE label = 'state:merge-requested'
	) mr_label ON mr_label.issue_id = w.id`

	whereCondition = "wisp_cleanup.issue_id IS NOT NULL AND mr_label.issue_id IS NOT NULL"
	if maxProtection > 0 {
		whereCondition += fmt.Sprintf(
			" AND COALESCE(mr_requested.last_requested_at, w.created_at) >= '%s'",
			cutoff.Format("2006-01-02 15:04:05"))
	}
	return joinClause, whereCondition
}

// mrProtectedJoin returns a LEFT JOIN clause and WHERE condition that excludes
// wisps actively participating in the merge queue from age-based reaping:
//   - MR wisps (label gt:merge-request): beads status doesn't distinguish
//     ready/claimed/mid-batch phases, so any open MR wisp must be protected
//     regardless of age.
//   - cleanup wisps tracking an outstanding MR (labels cleanup +
//     state:merge-requested).
//
// A dormant town (e.g. Dolt down for days) can leave a genuinely live MR
// older than max-age, so age alone must never be sufficient to close these
// classes (gt-4okk: reaper age-sweep closed a live MR wisp during a 5-day
// Dolt outage, and the witness gc purged it irrecoverably two minutes later).
//
// The cleanup-wisp branch lapses maxProtection after the state was last set
// (gt-apam). The TTL cutoff renders as a SQL literal, not a bind arg, so the
// caller passes cutoff = now - maxProtection and keeps binding only the age
// cutoff and the live-reference IDs.
func mrProtectedJoin(maxProtection time.Duration, cutoff time.Time) (joinClause, whereCondition string) {
	cleanupJoin, cleanupWhere := cleanupWispProtectedJoin(maxProtection, cutoff)
	joinClause = `LEFT JOIN (
		SELECT DISTINCT issue_id FROM wisp_labels WHERE label = 'gt:merge-request'
		UNION
		SELECT w.id FROM wisps w
		` + cleanupJoin + `
		WHERE ` + cleanupWhere + `
		AND w.status IN ('open', 'hooked', 'in_progress')
	) mr_protected ON mr_protected.issue_id = w.id`
	whereCondition = "mr_protected.issue_id IS NULL"
	return
}

var activeMRFieldPattern = regexp.MustCompile(`(?m)^active_mr:\s*(\S+)\s*$`)
var hookBeadFieldPattern = regexp.MustCompile(`(?m)^hook_bead:\s*(\S+)\s*$`)
var agentStateFieldPattern = regexp.MustCompile(`(?m)^agent_state:\s*(\S+)\s*$`)

// agentBeadWispQuery and agentBeadIssueQuery locate agent beads in the two stores
// they can occupy. Identity is the 'gt:agent' label: agent beads are created as
// issue_type='task' (internal/beads/beads_agent.go), so a type of 'agent' matches
// none of them, and their durable home is the issues table — wisps holds copies
// the retired gt dolt migrate-wisps command made. Reading the type
// from wisps alone matched zero rows in every rig database, leaving the
// reference protection below disarmed (gt-l6y9).
const (
	agentBeadWispQuery  = `SELECT description FROM wisps WHERE issue_type = 'agent' OR id IN (SELECT issue_id FROM wisp_labels WHERE label = 'gt:agent')`
	agentBeadIssueQuery = `SELECT description FROM issues WHERE issue_type = 'agent' OR id IN (SELECT issue_id FROM labels WHERE label = 'gt:agent')`
)

// liveAgentReferencedWispIDs returns the set of wisp IDs a live (non-nuked) agent
// bead still names as its active_mr or hook_bead. Both are durable pointers into
// the wisp tables, so a sweep that removes the target leaves the reference
// dangling and unreconcilable — the polecat then waits on work that cannot be
// looked up (gt-gyb6, gt-4okk). The protection lapses when the pointer does: on
// the agent's next MR, on hook release, or on nuke. Both agent-bead stores are
// read (agentBeadWispQuery, agentBeadIssueQuery).
func liveAgentReferencedWispIDs(ctx context.Context, db *beadsql.DB) (map[string]bool, error) {
	protected := make(map[string]bool)

	if err := collectAgentReferences(ctx, db, agentBeadWispQuery, protected); err != nil {
		return nil, err
	}

	// A database whose issues table is absent is tolerated here the way Scan
	// tolerates it for its mail count: beads may keep that table on a separate
	// Dolt instance.
	if err := collectAgentReferences(ctx, db, agentBeadIssueQuery, protected); err != nil && !isTableNotFound(err) {
		return nil, err
	}
	return protected, nil
}

// collectAgentReferences adds to protected every wisp ID named as active_mr or
// hook_bead by an agent bead in the rows query returns.
func collectAgentReferences(ctx context.Context, db *beadsql.DB, query string, protected map[string]bool) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("query agent beads for references: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var description string
		if err := rows.Scan(&description); err != nil {
			return fmt.Errorf("scan agent bead description: %w", err)
		}
		// A nuked agent is gone; its pointers stop holding wisps open.
		if m := agentStateFieldPattern.FindStringSubmatch(description); m != nil && m[1] == "nuked" {
			continue
		}
		for _, pattern := range []*regexp.Regexp{activeMRFieldPattern, hookBeadFieldPattern} {
			if m := pattern.FindStringSubmatch(description); m != nil && m[1] != "null" {
				protected[m[1]] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read agent bead descriptions: %w", err)
	}
	return nil
}

// TownRoot is the town whose seats' intent records protect a wisp, a distinct
// type from the database name beside it so the two cannot be swapped, and its
// zero value is a town-less run that reads no records (gt-arefvq).
type TownRoot string

// addIntentWorkBeads adds to set the work beads the seats' intent records under
// townRoot name. A record that cannot be read is an error, so no sweep acts on
// a partial set and closes or deletes a wisp a seat still points at
// (gt-arefvq). An empty townRoot is a town-less run: there are no records to
// read.
func addIntentWorkBeads(townRoot TownRoot, set map[string]bool) error {
	if townRoot == "" {
		return nil
	}
	workBeads, err := IntentWorkBeads(string(townRoot))
	if err != nil {
		return fmt.Errorf("read intent records: %w", err)
	}
	for id := range workBeads {
		set[id] = true
	}
	return nil
}

// wispExcludeClause renders a parameterized "AND w.id NOT IN (...)" clause
// for the wisp IDs in ids, plus its bind args in the same order. Returns ("", nil)
// when ids is empty so callers can append the result unconditionally.
func wispExcludeClause(ids map[string]bool) (clause string, args []interface{}) {
	if len(ids) == 0 {
		return "", nil
	}
	placeholders := make([]string, 0, len(ids))
	args = make([]interface{}, 0, len(ids))
	for id := range ids {
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	clause = fmt.Sprintf(" AND w.id NOT IN (%s)", strings.Join(placeholders, ","))
	return clause, args
}

// closedMoleculeStepSubquery selects step-wisps whose parent molecule has already closed.
// wisp_dependencies.issue_id is the child; depends_on_wisp_id is the parent molecule.
const closedMoleculeStepSubquery = `
	SELECT DISTINCT wd.issue_id
	FROM wisp_dependencies wd
	INNER JOIN wisps pm ON pm.id = wd.depends_on_wisp_id
	WHERE wd.type = 'parent-child'
	AND pm.issue_type = 'molecule'
	AND pm.status = 'closed'
	AND NOT EXISTS (
		SELECT 1 FROM wisp_dependencies open_dep
		LEFT JOIN wisps open_pw ON open_pw.id = open_dep.depends_on_wisp_id
		LEFT JOIN issues open_pi ON open_pi.id = open_dep.depends_on_issue_id
		WHERE open_dep.issue_id = wd.issue_id
		AND open_dep.type = 'parent-child'
		AND (open_pw.status IN ('open', 'hooked', 'in_progress') OR open_pi.status IN ('open', 'hooked', 'in_progress') OR open_dep.depends_on_external IS NOT NULL)
	)`

func closedMoleculeStepJoin(alias string) string {
	return fmt.Sprintf("INNER JOIN (%s) %s ON %s.issue_id = w.id", closedMoleculeStepSubquery, alias, alias)
}

func closedMoleculeStepExcludeJoin(alias string) string {
	return fmt.Sprintf("LEFT JOIN (%s) %s ON %s.issue_id = w.id", closedMoleculeStepSubquery, alias, alias)
}

// HasReaperSchema checks whether the database has the tables required for reaper
// operations (wisps and issues). Returns false (no error) when tables are missing
// — callers use this to skip databases that have incomplete beads schema (e.g.
// partially initialized databases on the central Dolt server).
func HasReaperSchema(db *beadsql.DB) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var count int
	err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_name IN ('wisps', 'issues', 'wisp_dependencies') AND table_schema = DATABASE()").Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check reaper schema: %w", err)
	}
	if count < 3 {
		return false, nil
	}

	hasWispDependencyColumns, err := hasColumns(ctx, db, "wisp_dependencies", "depends_on_issue_id", "depends_on_wisp_id", "depends_on_external")
	if err != nil || !hasWispDependencyColumns {
		return hasWispDependencyColumns, err
	}
	dependenciesExists, err := tableExists(ctx, db, "dependencies")
	if err != nil || !dependenciesExists {
		return !dependenciesExists, err
	}
	return hasColumns(ctx, db, "dependencies", "depends_on_issue_id", "depends_on_wisp_id", "depends_on_external")
}

func tableExists(ctx context.Context, db *beadsql.DB, table string) (bool, error) {
	var count int
	err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_name = ? AND table_schema = DATABASE()", table).Scan(&count)
	return count > 0, err
}

func hasColumns(ctx context.Context, db *beadsql.DB, table string, columns ...string) (bool, error) {
	if len(columns) == 0 {
		return true, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(columns)), ",")
	args := make([]interface{}, 0, len(columns)+1)
	args = append(args, table)
	for _, column := range columns {
		args = append(args, column)
	}
	var count int
	query := fmt.Sprintf("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name IN (%s)", placeholders)
	err := db.QueryRowContext(ctx, query, args...).Scan(&count)
	return count == len(columns), err
}

// Scan counts reaper candidates in a database without modifying anything.
func Scan(db *beadsql.DB, townRoot TownRoot, dbName string, maxAge, purgeAge, mailDeleteAge, staleIssueAge time.Duration) (*ScanResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultQueryTimeout)
	defer cancel()

	result := &ScanResult{Database: dbName}
	now := time.Now().UTC()
	parentJoin, parentWhere := parentExcludeJoin(dbName)
	moleculeStepJoin := closedMoleculeStepJoin("closed_molecule_step")
	moleculeStepExcludeJoin := closedMoleculeStepExcludeJoin("closed_molecule_step")
	mrJoin, mrWhere := mrProtectedJoin(DefaultMRProtectionTTL, now.Add(-DefaultMRProtectionTTL))
	referencedIDs, err := liveAgentReferencedWispIDs(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("compute live agent referenced ids: %w", err)
	}
	if err := addIntentWorkBeads(townRoot, referencedIDs); err != nil {
		return nil, err
	}
	referencedClause, referencedArgs := wispExcludeClause(referencedIDs)

	// Closed-molecule steps are counted with the same exclusions the phase that
	// closes them carries: a step-wisp of a closed molecule can also be an MR
	// wisp or the active_mr/hook_bead a live agent still points at, and the
	// preview must not promise a close the sweep will refuse (gt-u0zq0).
	moleculeStepQuery := fmt.Sprintf(
		"SELECT COUNT(*) FROM wisps w %s %s WHERE %s AND w.issue_type != 'agent' AND %s%s",
		moleculeStepJoin, mrJoin, openWispStatusWhere, mrWhere, referencedClause)
	if err := db.QueryRowContext(ctx, moleculeStepQuery, referencedArgs...).Scan(&result.MoleculeStepCandidates); err != nil {
		return nil, fmt.Errorf("count molecule step candidates: %w", err)
	}

	// Count reap candidates: open wisps past max_age with eligible parent status.
	// Must match Reap() eligibility semantics exactly, including the exclusion of
	// agent beads and live merge-queue wisps, otherwise scan can report candidates
	// that reap will never close.
	// Uses LEFT JOIN anti-pattern instead of correlated EXISTS to avoid O(n*m) cost (gt-jd1z).
	// Closed-molecule steps are counted separately above and excluded here so counts stay disjoint.
	reapQuery := fmt.Sprintf(
		"SELECT COUNT(*) FROM wisps w %s %s %s WHERE %s AND w.created_at < ? AND w.issue_type != 'agent' AND %s AND closed_molecule_step.issue_id IS NULL AND %s%s",
		parentJoin, moleculeStepExcludeJoin, mrJoin, openWispStatusWhere, parentWhere, mrWhere, referencedClause)
	reapArgs := []interface{}{now.Add(-maxAge)}
	reapArgs = append(reapArgs, referencedArgs...)
	if err := db.QueryRowContext(ctx, reapQuery, reapArgs...).Scan(&result.ReapCandidates); err != nil {
		return nil, fmt.Errorf("count reap candidates: %w", err)
	}

	// Count purge candidates: closed wisps past purge_age.
	// No parent check needed — closed wisps past the delete age are purgeable except
	// for the ones a live agent bead or a seat's intent record still references,
	// which Purge() also spares.
	// The parent check (correlated subqueries on wisp_dependencies) was causing O(n*m) query
	// cost with 1800+ closed wisps, leading to CPU spikes and connection timeouts (gt-wvd2).
	purgeQuery := fmt.Sprintf(
		"SELECT COUNT(*) FROM wisps w WHERE w.status = 'closed' AND w.closed_at < ?%s",
		referencedClause)
	purgeArgs := append([]interface{}{now.Add(-purgeAge)}, referencedArgs...)
	if err := db.QueryRowContext(ctx, purgeQuery, purgeArgs...).Scan(&result.PurgeCandidates); err != nil {
		return nil, fmt.Errorf("count purge candidates: %w", err)
	}

	// Count mail candidates.
	// The issues/labels tables may not exist on the gt Dolt server if beads
	// stores its data on a separate Dolt instance. Skip gracefully.
	mailQuery := "SELECT COUNT(*) FROM issues WHERE status = 'closed' AND closed_at < ? AND id IN (SELECT issue_id FROM labels WHERE label = 'gt:message')"
	if err := db.QueryRowContext(ctx, mailQuery, now.Add(-mailDeleteAge)).Scan(&result.MailCandidates); err != nil {
		if !isTableNotFound(err) {
			return nil, fmt.Errorf("count mail candidates: %w", err)
		}
		// issues/labels table not on this server — skip mail count
	}

	// Count stale issue candidates using the SAME eligibility clause as
	// AutoClose (gt-2qzr). Scan is the dog's preview of the sweep; if the two
	// diverge the count cannot be used to gate the write.
	// Same caveat: issues/dependencies tables may live on a separate Dolt instance.
	if staleIssueAge < MinStaleIssueAge {
		// Same threshold AutoClose refuses on, and the same choice of set:
		// the count stays at the threshold asked for so it can be read against
		// the refusal for the same flag.
		result.Floored = true
		result.FlooredAt = staleIssueAge
	}
	staleQuery := "SELECT COUNT(*) FROM issues i WHERE " + staleIssueEligibilityClause("")
	if err := db.QueryRowContext(ctx, staleQuery, now.Add(-staleIssueAge)).Scan(&result.StaleCandidates); err != nil {
		if !isTableNotFound(err) {
			return nil, fmt.Errorf("count stale candidates: %w", err)
		}
		// issues/dependencies table not on this server — skip stale count
	}

	// Total open wisps.
	openQuery := "SELECT COUNT(*) FROM wisps WHERE status IN ('open', 'hooked', 'in_progress')"
	if err := db.QueryRowContext(ctx, openQuery).Scan(&result.OpenWisps); err != nil {
		return nil, fmt.Errorf("count open wisps: %w", err)
	}

	// Anomaly detection: dangling parent references.
	danglingQuery := `
		SELECT COUNT(*) FROM wisp_dependencies wd
		LEFT JOIN wisps pw ON pw.id = wd.depends_on_wisp_id LEFT JOIN issues pi ON pi.id = wd.depends_on_issue_id
		WHERE wd.type = 'parent-child' AND wd.depends_on_external IS NULL AND (wd.depends_on_wisp_id IS NOT NULL OR wd.depends_on_issue_id IS NOT NULL) AND pw.id IS NULL AND pi.id IS NULL`
	var danglingCount int
	if err := db.QueryRowContext(ctx, danglingQuery).Scan(&danglingCount); err == nil && danglingCount > 0 {
		result.Anomalies = append(result.Anomalies, Anomaly{
			Type:    "dangling_parent_ref",
			Message: fmt.Sprintf("%d wisp(s) have parent dependency records pointing to purged/missing parents", danglingCount),
			Count:   danglingCount,
		})
		// Also count these as absent-parent candidates for the reaper's preview.
		// The Reap function will close these wisps.
		result.AbsentParentCandidates = danglingCount
	}

	// Anomaly detection: open steps whose molecule was deleted. A delete drops
	// the steps' parent edges, so the dangling scan above cannot see them; the
	// blocks edges between sibling steps survive. Warn only: nothing here is
	// closed, so a standalone chained wisp costs a false alarm, not a lost one
	// (gt-ogvp6).
	orphanedQuery := fmt.Sprintf(`
		SELECT COUNT(DISTINCT w.id) FROM wisps w
		INNER JOIN wisp_dependencies sib ON sib.issue_id = w.id AND sib.type = 'blocks' AND sib.depends_on_wisp_id IS NOT NULL
		LEFT JOIN wisp_dependencies pc ON pc.issue_id = w.id AND pc.type = 'parent-child'
		WHERE pc.issue_id IS NULL AND w.issue_type != 'agent' AND %s`, openWispStatusWhere)
	var orphanedCount int
	if err := db.QueryRowContext(ctx, orphanedQuery).Scan(&orphanedCount); err == nil && orphanedCount > 0 {
		result.Anomalies = append(result.Anomalies, Anomaly{
			Type:    "orphaned_step_wisps",
			Message: fmt.Sprintf("%d open wisp(s) wait on sibling steps but hang from no molecule; a molecule was deleted under them", orphanedCount),
			Count:   orphanedCount,
		})
	}

	return result, nil
}

// Reap closes stale wisps in a database whose parent molecule is already closed.
// Candidates are selected with read-only SQL on db; every close goes through
// w (bd close --force), which may be nil only for a dry run.
func Reap(db *beadsql.DB, w Writer, townRoot TownRoot, dbName string, maxAge time.Duration, dryRun bool) (*ReapResult, error) {
	if !dryRun && w == nil {
		return nil, ErrNoWriter
	}
	// Use a longer timeout to accommodate batched processing across large tables.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	now := time.Now().UTC()
	cutoff := now.Add(-maxAge)
	parentJoin, parentWhere := parentExcludeJoin(dbName)
	moleculeStepJoin := closedMoleculeStepJoin("closed_molecule_step")
	moleculeStepExcludeJoin := closedMoleculeStepExcludeJoin("closed_molecule_step")
	mrJoin, mrWhere := mrProtectedJoin(DefaultMRProtectionTTL, now.Add(-DefaultMRProtectionTTL))
	referencedIDs, err := liveAgentReferencedWispIDs(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("compute live agent referenced ids: %w", err)
	}
	if err := addIntentWorkBeads(townRoot, referencedIDs); err != nil {
		return nil, err
	}
	referencedClause, referencedArgs := wispExcludeClause(referencedIDs)
	// Exclude agent beads (issue_type='agent') from reaping — they have persistent
	// identity and should not be closed by the wisp reaper regardless of age.
	// Exclude live merge-queue wisps (mrWhere) and any wisp a live agent still
	// references as active_mr or hook_bead, or that a seat still names as its
	// work bead (referencedClause) — age is never sufficient on its own to
	// close these, since a dormant town can make a live MR look stale
	// (gt-4okk). Every phase below carries both exclusions, the two immediate
	// ones included: the protection is about the wisp, not about how it became
	// a candidate (gt-u0zq0).
	// Closed-molecule steps are closed immediately through a separate path, so stale
	// max-age counts exclude them to keep dry-run and scan counts disjoint.
	whereClause := fmt.Sprintf(
		"%s AND w.created_at < ? AND w.issue_type != 'agent' AND %s AND closed_molecule_step.issue_id IS NULL AND %s%s",
		openWispStatusWhere, parentWhere, mrWhere, referencedClause)
	whereArgs := []interface{}{cutoff}
	whereArgs = append(whereArgs, referencedArgs...)

	// absentParentJoin and absentParentWhere are used for both dry-run counting
	// and real execution. Define them once here.
	absentParentJoin := `LEFT JOIN wisp_dependencies wd ON wd.issue_id = w.id
		LEFT JOIN wisps pm ON pm.id = wd.depends_on_wisp_id
		LEFT JOIN issues pi ON pi.id = wd.depends_on_issue_id`
	absentParentWhere := fmt.Sprintf("wd.type = 'parent-child' AND wd.depends_on_external IS NULL AND pm.id IS NULL AND pi.id IS NULL AND NOT EXISTS ("+
		"  SELECT 1 FROM wisp_dependencies open_dep"+
		"  LEFT JOIN wisps open_pw ON open_pw.id = open_dep.depends_on_wisp_id"+
		"  LEFT JOIN issues open_pi ON open_pi.id = open_dep.depends_on_issue_id"+
		"  WHERE open_dep.issue_id = wd.issue_id"+
		"  AND open_dep.type = 'parent-child'"+
		"  AND (open_pw.status IN ('open', 'hooked', 'in_progress') OR open_pi.status IN ('open', 'hooked', 'in_progress') OR open_dep.depends_on_external IS NOT NULL)"+
		") AND w.issue_type != 'agent' AND %s", openWispStatusWhere)

	result := &ReapResult{Database: dbName, DryRun: dryRun}

	if dryRun {
		moleculeStepCountQuery := fmt.Sprintf(
			"SELECT COUNT(*) FROM wisps w %s %s WHERE %s AND w.issue_type != 'agent' AND %s%s",
			moleculeStepJoin, mrJoin, openWispStatusWhere, mrWhere, referencedClause)
		if err := db.QueryRowContext(ctx, moleculeStepCountQuery, referencedArgs...).Scan(&result.MoleculeStepsClosed); err != nil {
			return nil, fmt.Errorf("dry-run molecule step count: %w", err)
		}

		// Count absent-parent candidates: open wisps whose parent molecule record is purged.
		absentParentCountQuery := fmt.Sprintf(
			"SELECT COUNT(*) FROM wisps w %s %s WHERE %s AND w.issue_type != 'agent' AND %s%s",
			absentParentJoin, mrJoin, absentParentWhere, mrWhere, referencedClause)
		if err := db.QueryRowContext(ctx, absentParentCountQuery, referencedArgs...).Scan(&result.AbsentParentClosed); err != nil {
			return nil, fmt.Errorf("dry-run absent-parent count: %w", err)
		}

		countQuery := fmt.Sprintf("SELECT COUNT(*) FROM wisps w %s %s %s WHERE %s", parentJoin, moleculeStepExcludeJoin, mrJoin, whereClause)
		if err := db.QueryRowContext(ctx, countQuery, whereArgs...).Scan(&result.Reaped); err != nil {
			return nil, fmt.Errorf("dry-run count: %w", err)
		}
		openQuery := "SELECT COUNT(*) FROM wisps WHERE status IN ('open', 'hooked', 'in_progress')"
		if err := db.QueryRowContext(ctx, openQuery).Scan(&result.OpenRemain); err != nil {
			return nil, fmt.Errorf("count open: %w", err)
		}
		return result, nil
	}

	moleculeStepIDQuery := fmt.Sprintf(
		"SELECT w.id FROM wisps w %s %s WHERE %s AND w.issue_type != 'agent' AND %s%s",
		moleculeStepJoin, mrJoin, openWispStatusWhere, mrWhere, referencedClause)
	// The phases run in order and stop at the first failure, as the single
	// transaction they replace did: each later SELECT assumes the earlier
	// phases' closes landed, and a failed phase's ids would otherwise be
	// re-selected by the next one under a different reason.
	//
	// Every phase carries the MR and live-reference protections (mrWhere,
	// referencedClause), not just the age sweep below: a step-wisp of a closed
	// molecule can also be an MR wisp or the active_mr/hook_bead a live agent
	// still points at, and closing it from this phase would dangle that
	// reference exactly as the age sweep would (gt-u0zq0).
	moleculeStepsClosed, err := closeWispsSelected(ctx, db, w, moleculeStepIDQuery, referencedArgs,
		"reaper: parent molecule closed", "closed molecule steps")
	result.MoleculeStepsClosed = moleculeStepsClosed
	if err != nil {
		return result, err
	}

	// Close wisps whose parent molecule record was purged (absent parent).
	// These are molecule step-wisps that the reaper should reap but the closedMoleculeStep
	// subquery misses because INNER JOIN wisps pm requires the parent row to exist.
	// Uses the same pattern as Scan's danglingQuery: both wisp and issue parents must be absent.
	absentParentIDQuery := fmt.Sprintf(
		"SELECT w.id FROM wisps w %s %s WHERE %s AND %s%s",
		absentParentJoin, mrJoin, absentParentWhere, mrWhere, referencedClause)
	absentParentClosed, err := closeWispsSelected(ctx, db, w, absentParentIDQuery, referencedArgs,
		"reaper: parent molecule purged", "absent-parent molecule steps")
	result.AbsentParentClosed = absentParentClosed
	if err != nil {
		return result, err
	}

	// Uses LEFT JOIN anti-pattern instead of correlated EXISTS to avoid O(n*m) cost (gt-jd1z).
	idQuery := fmt.Sprintf(
		"SELECT w.id FROM wisps w %s %s %s WHERE %s",
		parentJoin, moleculeStepExcludeJoin, mrJoin, whereClause)
	totalReaped, err := closeWispsSelected(ctx, db, w, idQuery, whereArgs,
		fmt.Sprintf("reaper: stale wisp past max-age %s", maxAge), "stale wisps")
	result.Reaped = totalReaped
	if err != nil {
		return result, err
	}

	openQuery := "SELECT COUNT(*) FROM wisps WHERE status IN ('open', 'hooked', 'in_progress')"
	if err := db.QueryRowContext(ctx, openQuery).Scan(&result.OpenRemain); err != nil {
		return result, fmt.Errorf("count open: %w", err)
	}
	return result, nil
}

// closeWispsSelected force-closes, through w, every wisp idQuery selects. The
// SELECT runs once; ids are closed in chunks. Force matches what the reaper
// always did: a stale wisp is closed whether or not it has open children.
// Unlike the UPDATE this replaced, nothing re-checks status at write time, so
// a wisp pinned or closed in the moment between SELECT and close is closed
// anyway; every query still excludes agent wisps, whose type never changes.
func closeWispsSelected(ctx context.Context, db *beadsql.DB, w Writer, idQuery string, queryArgs []interface{}, reason, description string) (int, error) {
	ids, err := selectIDs(ctx, db, idQuery, queryArgs...)
	if err != nil {
		return 0, fmt.Errorf("select %s: %w", description, err)
	}
	closed, err := closeInChunks(ids, func(chunk ...string) error {
		return w.ForceCloseWithReason(reason, chunk...)
	})
	if err != nil {
		return closed, fmt.Errorf("close %s: %w", description, err)
	}
	return closed, nil
}

// selectIDs runs a read-only query whose single column is an issue id.
func selectIDs(ctx context.Context, db *beadsql.DB, query string, args ...interface{}) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Purge deletes old closed wisps and mail from a database. Candidates are
// selected with read-only SQL on db; every delete goes through w
// (bd delete --force), which may be nil only for a dry run.
//
// A purge that fails part way still returns its result: the counts are what
// was deleted and FailedChunks names each chunk bd refused, so a caller can
// report the partial purge instead of a silent zero (gt-2wesb). A chunk that
// failed on a transient error is retried with backoff first, and
// RetriedChunks counts the chunks that succeeded only on a retry (gt-ujklm).
func Purge(db *beadsql.DB, w Writer, townRoot TownRoot, dbName string, purgeAge, mailDeleteAge time.Duration, dryRun bool) (*PurgeResult, error) {
	return purge(db, w, townRoot, dbName, purgeAge, mailDeleteAge, dryRun, time.Sleep)
}

// purge is Purge with the wait between delete retries injected, so a test
// drives the backoff on a fake and never sleeps (gt-ujklm).
func purge(db *beadsql.DB, w Writer, townRoot TownRoot, dbName string, purgeAge, mailDeleteAge time.Duration, dryRun bool, sleep func(time.Duration)) (*PurgeResult, error) {
	if !dryRun && w == nil {
		return nil, ErrNoWriter
	}
	result := &PurgeResult{Database: dbName, DryRun: dryRun}
	recordFailures := func(failed []PurgeChunkFailure) {
		result.FailedChunks = append(result.FailedChunks, failed...)
	}

	// Purge closed wisps.
	purged, anomalies, err := purgeClosedWisps(db, w, townRoot, purgeAge, dryRun, recordFailures, &result.RetriedChunks, sleep)
	result.WispsPurged = purged
	result.Anomalies = append(result.Anomalies, anomalies...)
	if err != nil {
		return result, fmt.Errorf("purge wisps: %w", err)
	}

	// Purge old mail.
	mailPurged, err := purgeOldMail(db, w, dbName, mailDeleteAge, dryRun, recordFailures, &result.RetriedChunks, sleep)
	result.MailPurged = mailPurged
	if err != nil {
		return result, fmt.Errorf("purge mail: %w", err)
	}

	return result, nil
}

// purgeClosedWisps deletes the closed wisps and hands each failed bd delete
// chunk to onFailedChunks, so a partial purge keeps the chunks it could not
// delete. It adds to *retriedChunks the chunks that succeeded only on a retry
// (gt-ujklm).
func purgeClosedWisps(db *beadsql.DB, w Writer, townRoot TownRoot, purgeAge time.Duration, dryRun bool, onFailedChunks func([]PurgeChunkFailure), retriedChunks *int, sleep func(time.Duration)) (int, []Anomaly, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	deleteCutoff := time.Now().UTC().Add(-purgeAge)
	var anomalies []Anomaly

	// A wisp a live agent bead or a seat's intent record still points at is
	// spared: deleting it strands the pointer where no lookup can resolve it,
	// which is the wedge — not the size of the table — that parks the polecat
	// (gt-gyb6). The close path already spares these, so without this the same
	// sweep deletes what the reap just protected.
	referencedIDs, err := liveAgentReferencedWispIDs(ctx, db)
	if err != nil {
		return 0, nil, fmt.Errorf("compute live agent referenced ids: %w", err)
	}
	if err := addIntentWorkBeads(townRoot, referencedIDs); err != nil {
		return 0, nil, err
	}
	referencedClause, referencedArgs := wispExcludeClause(referencedIDs)

	// Digest: count by wisp_type.
	// No parent check — closed wisps past the delete age are purgeable.
	// The parent check (correlated subqueries on wisp_dependencies) was causing O(n*m)
	// query cost with 1800+ closed wisps, leading to CPU spikes and timeouts (gt-wvd2).
	digestQuery := fmt.Sprintf(
		"SELECT COALESCE(w.wisp_type, 'unknown') AS wtype, COUNT(*) AS cnt FROM wisps w WHERE w.status = 'closed' AND w.closed_at < ?%s GROUP BY wtype",
		referencedClause) //nolint:gosec // G201: referencedClause is a parameterized NOT IN clause, never a value
	digestArgs := append([]interface{}{deleteCutoff}, referencedArgs...)
	rows, err := db.QueryContext(ctx, digestQuery, digestArgs...)
	if err != nil {
		return 0, nil, fmt.Errorf("digest query: %w", err)
	}
	digestTotal := 0
	for rows.Next() {
		var wtype string
		var cnt int
		if err := rows.Scan(&wtype, &cnt); err != nil {
			rows.Close()
			return 0, nil, fmt.Errorf("digest scan: %w", err)
		}
		digestTotal += cnt
	}
	rows.Close()

	if digestTotal == 0 {
		return 0, anomalies, nil
	}

	if dryRun {
		return digestTotal, anomalies, nil
	}

	// Status+age filter, plus the live-reference exclusion above.
	idQuery := fmt.Sprintf(
		"SELECT w.id FROM wisps w WHERE w.status = 'closed' AND w.closed_at < ?%s",
		referencedClause) //nolint:gosec // G201: referencedClause is a parameterized NOT IN clause, never a value
	ids, err := selectIDs(ctx, db, idQuery, digestArgs...)
	if err != nil {
		return 0, anomalies, fmt.Errorf("select closed wisps: %w", err)
	}
	totalDeleted, retried, failed, err := deleteInChunksSleeping(w, ids, sleep)
	*retriedChunks += retried
	if err != nil {
		onFailedChunks(failed)
		return totalDeleted, anomalies, fmt.Errorf("delete closed wisps: %w", err)
	}
	return totalDeleted, anomalies, nil
}

// purgeOldMail deletes the old mail and hands each failed bd delete chunk to
// onFailedChunks, so a partial purge keeps the chunks it could not delete. It
// adds to *retriedChunks the chunks that succeeded only on a retry (gt-ujklm).
func purgeOldMail(db *beadsql.DB, w Writer, dbName string, mailDeleteAge time.Duration, dryRun bool, onFailedChunks func([]PurgeChunkFailure), retriedChunks *int, sleep func(time.Duration)) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	mailCutoff := time.Now().UTC().Add(-mailDeleteAge)

	countQuery := fmt.Sprintf(
		"SELECT COUNT(*) FROM `%s`.issues WHERE status = 'closed' AND closed_at < ? AND id IN (SELECT issue_id FROM `%s`.labels WHERE label = 'gt:message')",
		dbName, dbName)
	var count int
	if err := db.QueryRowContext(ctx, countQuery, mailCutoff).Scan(&count); err != nil {
		if isTableNotFound(err) {
			return 0, nil // issues/labels not on this server
		}
		return 0, fmt.Errorf("count mail: %w", err)
	}
	if count == 0 {
		return 0, nil
	}

	if dryRun {
		return count, nil
	}

	idQuery := fmt.Sprintf(
		"SELECT DISTINCT i.id FROM `%s`.issues i INNER JOIN `%s`.labels l ON i.id = l.issue_id WHERE i.status = 'closed' AND i.closed_at < ? AND l.label = 'gt:message'",
		dbName, dbName)
	ids, err := selectIDs(ctx, db, idQuery, mailCutoff)
	if err != nil {
		return 0, fmt.Errorf("select mail: %w", err)
	}
	totalDeleted, retried, failed, err := deleteInChunksSleeping(w, ids, sleep)
	*retriedChunks += retried
	if err != nil {
		onFailedChunks(failed)
		return totalDeleted, fmt.Errorf("delete mail: %w", err)
	}
	return totalDeleted, nil
}

// staleIssueEligibilityClause is the single definition of which open issues
// are eligible for staleness auto-close, shared by Scan (candidate counting)
// and AutoClose (the write). Scan is the dog's preview of the sweep, so the
// two MUST agree; when they diverged the dog could not gate the write on the
// count it had just produced (gt-2qzr).
//
// dbQualifier is "" when the connection is already scoped to one database
// (Scan) or the backtick-quoted database name plus a dot when the statement
// resolves tables explicitly (AutoClose).
//
// Exclusions, and the incident each one answers:
//   - P0/P1 (priority > 1): incidents and criticals are never "stale".
//   - Infrastructure issue types (gt-2qzr): molecule beads ARE the patrol and
//     work molecules — closing one detaches live agent lifecycle. rig/agent are
//     standing identities, event/convoy/epic are lifecycle containers whose
//     retirement is status-driven, never staleness-driven (hq-jnap for convoys).
//   - Protection and runtime labels (gt-2qzr): gt:agent marks every
//     deacon, dog, witness, refinery, crew, and polecat bead. They are idle by
//     design, so staleness is meaningless for them, and closing one breaks
//     `gt agents resolve` for that role. The rest of the list mirrors
//     beads.ProtectedIssueLabel plus beads.InternalIssueLabel, and covers
//     plugin receipts (type:plugin-run), and work submitted for landing
//     (gt:ready-to-land), which the landing worker closes (gt-v4ssj.2).
//   - Agent id patterns (gt-2qzr): defense in depth for an agent bead that
//     somehow lost its label. `gt agents list` resolves these roles by id.
//   - Active dependency edges: an issue that is blocked by, or blocks, an open
//     issue is still in play.
func staleIssueEligibilityClause(dbQualifier string) string {
	table := func(name string) string { return dbQualifier + name }
	return fmt.Sprintf(`
		i.status IN ('open', 'in_progress')
		AND i.updated_at < ?
		AND i.priority > 1
		AND i.issue_type NOT IN ('epic', 'convoy', 'molecule', 'rig', 'agent', 'event')
		AND i.id NOT IN (
			SELECT DISTINCT l.issue_id FROM %s l
			WHERE l.label IN (
				'gt:standing-orders', 'gt:keep', 'gt:role', 'gt:rig', 'gt:agent',
				'gt:wisp', 'gt:message', 'gt:handoff', 'gt:merge-request',
				'gt:queue', 'gt:convoy', 'gt:formula', 'type:plugin-run',
				'gt:ready-to-land'
			)
		)
		AND i.id NOT LIKE '%%-witness' AND i.id NOT LIKE '%%-refinery'
		AND i.id NOT LIKE '%%-deacon'
		AND i.id NOT LIKE '%%-crew-%%' AND i.id NOT LIKE '%%-polecat-%%'
		AND i.id NOT LIKE '%%-dog-%%' AND i.id NOT LIKE '%%-dogs'
		AND i.id NOT IN (
			SELECT DISTINCT d.issue_id FROM %s d
			INNER JOIN %s dep ON d.depends_on_issue_id = dep.id
			WHERE dep.status IN ('open', 'in_progress')
		)
		AND i.id NOT IN (
			SELECT DISTINCT d.depends_on_issue_id FROM %s d
			INNER JOIN %s blocker ON d.issue_id = blocker.id
			WHERE d.depends_on_issue_id IS NOT NULL
			AND blocker.status IN ('open', 'in_progress')
		)`,
		table("labels"), table("dependencies"), table("issues"),
		table("dependencies"), table("issues"))
}

// AutoClose closes issues that have been open with no updates past
// opts.StaleAge. Eligibility is defined by staleIssueEligibilityClause.
//
// Three brakes guard against a mis-parameterized sweep (gt-2qzr, where a
// hardcoded 7d threshold closed 102 beads, including every agent bead in the
// town): a live run may not close more than opts.MaxCloses issues and must
// carry the preview hash of the set a dry run produced, both hard refusals —
// nothing is closed when they trip. A below-floor stale-age is a soft refusal
// (gt-ecpj): nothing is closed either, but the call reports the set the
// threshold would take alongside ErrStaleAgeTooLow, so the caller gets the
// operator notice without the cycle halting on exit status. All three are
// lifted by opts.Force.
func AutoClose(db *beadsql.DB, w Writer, dbName string, opts AutoCloseOptions) (*AutoCloseResult, error) {
	// A below-floor threshold refuses, and the refusal is the whole output:
	// nothing is closed, so what the caller has to act on is how much the
	// threshold would have taken. opts.StaleAge is left as asked for — the
	// query runs at it — rather than pulled up to the floor, whose smaller set
	// would hide exactly the blast radius the refusal is for.
	maxCloses := opts.MaxCloses
	if maxCloses <= 0 {
		maxCloses = DefaultAutoCloseMaxPerRun
	}

	ctx, cancel := context.WithTimeout(context.Background(), DefaultQueryTimeout)
	defer cancel()

	staleCutoff := time.Now().UTC().Add(-opts.StaleAge)
	result := &AutoCloseResult{Database: dbName, DryRun: opts.DryRun, MaxCloses: maxCloses}
	result.Floored = opts.StaleAge < MinStaleIssueAge && !opts.Force
	if result.Floored {
		// Recorded before the dry-run return below, so a preview of a
		// below-floor threshold is flagged for its caller too.
		result.FlooredAt = opts.StaleAge
	}

	whereClause := staleIssueEligibilityClause("`" + dbName + "`.")

	// Two-step SELECT-then-UPDATE to avoid self-referencing subquery in UPDATE,
	// which is not valid MySQL (Error 1093) and fragile in Dolt (dolthub/dolt#10600).
	selectQuery := fmt.Sprintf("SELECT i.id, i.title, i.updated_at FROM issues i WHERE %s", whereClause)
	rows, err := db.QueryContext(ctx, selectQuery, staleCutoff)
	if err != nil {
		if isTableNotFound(err) {
			return result, nil // issues/dependencies not on this server
		}
		return nil, fmt.Errorf("select stale: %w", err)
	}
	type candidate struct {
		id        string
		title     string
		updatedAt time.Time
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.title, &c.updatedAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan stale id: %w", err)
		}
		candidates = append(candidates, c)
	}
	rows.Close()

	// Build per-issue closure log entries.
	now := time.Now().UTC()
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.id
		result.ClosedEntries = append(result.ClosedEntries, ClosedEntry{
			ID:       c.id,
			Title:    c.title,
			AgeDays:  int(now.Sub(c.updatedAt).Hours() / 24),
			Database: dbName,
		})
	}

	result.PreviewHash = PreviewHash(dbName, opts.StaleAge, ids)

	if opts.DryRun {
		result.Closed = len(ids)
		return result, nil
	}

	if result.Floored {
		// Ahead of the empty check: the refusal is about the threshold, not
		// about what is stale today. Ahead of the preview guard too — nothing
		// is closed, so there is no write for a preview to authorize.
		return result, fmt.Errorf("%w: %s", ErrStaleAgeTooLow, FloorNotice(result.FlooredAt, len(ids)))
	}

	if len(ids) == 0 {
		// Nothing to close, so there is no write for a preview to authorize.
		return result, nil
	}

	// Counting has to precede closing however the caller ordered its commands:
	// a set the caller cannot show a preview for is not authorized, and neither
	// is one that moved since the preview (gt-39bu).
	if !opts.Force && opts.PreviewHash != result.PreviewHash {
		if opts.PreviewHash == "" {
			return result, fmt.Errorf(
				"%w: dry-run first, then pass its preview hash (--preview=%s) to close exactly this set",
				ErrPreviewRequired, result.PreviewHash)
		}
		return result, fmt.Errorf(
			"%w: preview %s, current set %s (%d candidates); re-run the dry run",
			ErrPreviewMismatch, opts.PreviewHash, result.PreviewHash, len(ids))
	}

	// Refuse-and-report rather than close-then-apologize: a sweep this large
	// means the threshold is wrong or a filter regressed, and the stop is the
	// designed signal (see the formula's Scope Boundary). Nothing is closed,
	// but the candidate list rides along so the operator can inspect the
	// refusal instead of re-running to see what it would have taken.
	if len(ids) > maxCloses && !opts.Force {
		return result, fmt.Errorf("%w: %d candidates in %s exceeds the per-run cap of %d (pass --force to override)",
			ErrTooManyCloses, len(ids), dbName, maxCloses)
	}

	if w == nil {
		return result, ErrNoWriter
	}
	// bd close without --force: the eligibility clause already excludes
	// issues with an open blocker or dependent, and bd refusing one anyway is
	// a disagreement to report, not to override on a durable issue.
	closed, err := closeInChunks(ids, func(chunk ...string) error {
		return w.CloseWithReason(StaleAutoCloseReason, chunk...)
	})
	result.Closed = closed
	if err != nil {
		return result, fmt.Errorf("auto-close: %w", err)
	}
	return result, nil
}

// ClosePluginReceiptResult holds the results of closing plugin run receipts.
type ClosePluginReceiptResult struct {
	Database  string    `json:"database"`
	Closed    int       `json:"closed"`
	DryRun    bool      `json:"dry_run,omitempty"`
	Anomalies []Anomaly `json:"anomalies,omitempty"`
}

// ClosePluginReceipts closes open issues labeled "type:plugin-run" that are
// older than maxAge. These are transient run receipts created by deacon dog
// plugins; they should be closed shortly after creation since they exist only
// for audit/cooldown-gate purposes. The standard AutoClose path requires 7 days
// of staleness, which lets plugin receipts accumulate into the hundreds.
func ClosePluginReceipts(db *beadsql.DB, w Writer, dbName string, maxAge time.Duration, dryRun bool) (*ClosePluginReceiptResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultQueryTimeout)
	defer cancel()

	cutoff := time.Now().UTC().Add(-maxAge)
	result := &ClosePluginReceiptResult{Database: dbName, DryRun: dryRun}

	// Find open issues with the "type:plugin-run" label older than maxAge.
	selectQuery := fmt.Sprintf(`
		SELECT i.id FROM `+"`%s`"+`.issues i
		INNER JOIN `+"`%s`"+`.labels l ON i.id = l.issue_id
		WHERE i.status IN ('open', 'in_progress')
		AND l.label = 'type:plugin-run'
		AND i.created_at < ?`, dbName, dbName)

	rows, err := db.QueryContext(ctx, selectQuery, cutoff)
	if err != nil {
		if isTableNotFound(err) {
			return result, nil
		}
		return nil, fmt.Errorf("select plugin receipts: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan plugin receipt id: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()

	result.Closed = len(ids)
	if len(ids) == 0 || dryRun {
		return result, nil
	}

	return closeSelected(w, result, ids, "reaper: plugin receipt past max-age", "plugin receipts")
}

// ClosePluginDispatches closes open dispatch mail beads created by the daemon
// when sending plugin instructions to dogs. These beads are labeled "gt:message"
// + "from:daemon" with a title prefix "Plugin:" and are never closed after the
// dog completes. Without this, they accumulate at ~288/day (one per 5-minute
// stuck-agent-dog run) and are only caught by AutoClose after 7 days.
func ClosePluginDispatches(db *beadsql.DB, w Writer, dbName string, maxAge time.Duration, dryRun bool) (*ClosePluginReceiptResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultQueryTimeout)
	defer cancel()

	cutoff := time.Now().UTC().Add(-maxAge)
	result := &ClosePluginReceiptResult{Database: dbName, DryRun: dryRun}

	// Find open issues with both "gt:message" and "from:daemon" labels whose
	// title starts with "Plugin:", older than maxAge.
	selectQuery := fmt.Sprintf(`
		SELECT i.id FROM `+"`%s`"+`.issues i
		INNER JOIN `+"`%s`"+`.labels l1 ON i.id = l1.issue_id
		INNER JOIN `+"`%s`"+`.labels l2 ON i.id = l2.issue_id
		WHERE i.status IN ('open', 'in_progress')
		AND l1.label = 'gt:message'
		AND l2.label = 'from:daemon'
		AND i.title LIKE 'Plugin:%%'
		AND i.created_at < ?`, dbName, dbName, dbName)

	rows, err := db.QueryContext(ctx, selectQuery, cutoff)
	if err != nil {
		if isTableNotFound(err) {
			return result, nil
		}
		return nil, fmt.Errorf("select plugin dispatches: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan plugin dispatch id: %w", err)
		}
		ids = append(ids, id)
	}
	rows.Close()

	result.Closed = len(ids)
	if len(ids) == 0 || dryRun {
		return result, nil
	}

	return closeSelected(w, result, ids, "reaper: plugin dispatch past max-age", "plugin dispatches")
}

// closeSelected closes the plugin beads a sweep selected through w and
// records how many bd actually closed.
func closeSelected(w Writer, result *ClosePluginReceiptResult, ids []string, reason, description string) (*ClosePluginReceiptResult, error) {
	if w == nil {
		return result, ErrNoWriter
	}
	closed, err := closeInChunks(ids, func(chunk ...string) error {
		return w.CloseWithReason(reason, chunk...)
	})
	result.Closed = closed
	if err != nil {
		return result, fmt.Errorf("close %s: %w", description, err)
	}
	return result, nil
}

// FormatJSON marshals any value to indented JSON.
func FormatJSON(v interface{}) string {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"error": %q}`, err.Error())
	}
	return string(data)
}

// TrackerWisps is the tracker surface a rig on the tracker is reaped through:
// the wisp reads (Count, ListAll) and the purge by id. *tracker/client.Client
// satisfies it; a test passes a fake.
type TrackerWisps interface {
	Count(ctx context.Context, f api.ListFilter) (int, error)
	ListAll(ctx context.Context, f api.ListFilter) ([]api.Issue, error)
	PurgeWisps(ctx context.Context, ids []string) (api.PurgeWispsResult, error)
}

// TrackerRig is a rig whose beads the route table puts on the tracker.
type TrackerRig struct {
	// Name is the rig's directory name, the first segment of its route path.
	Name string
	// Prefix is the rig's name on the tracker: its route prefix without the dash.
	Prefix string
	// Database is the Dolt database the rig's metadata names, or "" when none
	// does. The bd sweep must not reach it.
	Database string
}

// trackerOpenStatuses are the statuses an open tracker wisp carries.
var trackerOpenStatuses = []string{"open", "hooked", "in_progress"}

// TrackerRigs lists the rigs the route table puts on the tracker. A route table
// that cannot be read is an error: a caller that cannot tell the tracker rigs
// apart must not run the Dolt sweep over them.
func TrackerRigs(townRoot string) ([]TrackerRig, error) {
	routes, err := readTrackerRoutes(filepath.Join(beads.GetTownBeadsPath(townRoot), beads.RoutesFileName))
	if err != nil {
		return nil, fmt.Errorf("reading the route table: %w", err)
	}
	var rigs []TrackerRig
	for _, r := range routes {
		if r.BackendName() != beads.BackendTracker {
			continue
		}
		name, _, _ := strings.Cut(r.Path, "/")
		beadsDir := filepath.Join(townRoot, r.Path, ".beads")
		rigs = append(rigs, TrackerRig{
			Name:     name,
			Prefix:   strings.TrimSuffix(r.Prefix, "-"),
			Database: doltserver.DatabaseForBeadsDir(beadsDir),
		})
	}
	return rigs, nil
}

// readTrackerRoutes reads a route file strictly. beads.LoadRoutes skips a line
// that does not parse, which would hide a tracker route on that line and let the
// bd sweep reach its rig. Here any such line is an error, and so is a tracker
// route without its path or prefix. A missing file has no routes.
func readTrackerRoutes(path string) ([]beads.Route, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var routes []beads.Route
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var r beads.Route
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		if r.Prefix == "" || r.Path == "" {
			if r.BackendName() == beads.BackendTracker {
				return nil, fmt.Errorf("%s:%d: tracker route has no path or prefix", path, i+1)
			}
			continue
		}
		routes = append(routes, r)
	}
	return routes, nil
}

// WithoutTrackerDatabases drops the Dolt databases the tracker rigs own, so the
// bd sweep never reaches a rig the tracker answers for. A rig owns the database
// its metadata names and, when metadata names none, the database its own name
// gives: rig names are unique in the town, so a database sharing one is that
// rig's, and dropping it fails closed.
func WithoutTrackerDatabases(databases []string, rigs []TrackerRig) []string {
	owned := make(map[string]bool, 2*len(rigs))
	for _, r := range rigs {
		if r.Database != "" {
			owned[r.Database] = true
		}
		if r.Name != "" {
			owned[r.Name] = true
		}
	}
	kept := make([]string, 0, len(databases))
	for _, db := range databases {
		if !owned[db] {
			kept = append(kept, db)
		}
	}
	return kept
}

// trackerWispFilter selects the rig's ephemeral wisps in statuses, including the
// infra wisps the tracker hides by default, as the rig's own wisp reads do.
func trackerWispFilter(rig TrackerRig, statuses ...string) api.ListFilter {
	return api.ListFilter{Rig: rig.Prefix, Ephemeral: true, IncludeInfra: true, Statuses: statuses}
}

// ScanTracker counts a tracker rig's reaper candidates without writing. The
// reap on a tracker purges closed wisps past purgeAge, so those are the
// candidates the scan reports as purge candidates, and ReapCandidates stays
// zero: the reap never closes an open wisp. Open wisps past maxAge are counted
// into a tracker-open-stale anomaly, because trackerd's own loop closes them
// and the scan must say so rather than report them as something the reap does.
// Every open wisp counts as open. The counts come before the tracker's
// protections (merge requests, open parents, live agent references) take theirs
// out, so the purge can reap fewer than the scan reports.
//
// The tracker holds no mail and no stale issues in a rig's wisp reads, so those
// are not counted; the tracker-scope anomaly says so instead of a silent zero.
func ScanTracker(ctx context.Context, t TrackerWisps, rig TrackerRig, maxAge, purgeAge time.Duration, now time.Time) (*ScanResult, error) {
	result := &ScanResult{Database: rig.Name}

	open, err := t.Count(ctx, trackerWispFilter(rig, trackerOpenStatuses...))
	if err != nil {
		return nil, fmt.Errorf("count open wisps: %w", err)
	}
	result.OpenWisps = open

	stale := trackerWispFilter(rig, trackerOpenStatuses...)
	stale.CreatedBefore = now.Add(-maxAge)
	staleCount, err := t.Count(ctx, stale)
	if err != nil {
		return nil, fmt.Errorf("count stale wisps: %w", err)
	}

	expired := trackerWispFilter(rig, "closed")
	expired.ClosedBefore = now.Add(-purgeAge)
	if result.PurgeCandidates, err = t.Count(ctx, expired); err != nil {
		return nil, fmt.Errorf("count expired wisps: %w", err)
	}

	result.Anomalies = []Anomaly{
		{
			Type:    "tracker-scope",
			Message: "mail and stale issue candidates are not counted for a tracker rig",
		},
		{
			Type:    "tracker-open-stale",
			Message: fmt.Sprintf("%d open wisps are past max-age; trackerd's loop closes them, the reap does not", staleCount),
			Count:   staleCount,
		},
	}
	return result, nil
}

// ReapTracker reaps a tracker rig's expired wisps through the tracker's purge.
// The ids of its closed wisps past purgeAge go to the purge in batches of
// api.MaxPurgeWisps; the purge deletes the ones the policy still purges and
// keeps the rest with a reason. The purge never closes an open wisp, so the
// tracker's own loop (trackerd's hourly reap) keeps stale open wisps closed and
// max-age does not apply here.
//
// A dry run counts the same set and purges nothing.
//
// A purge that fails part way returns the result for the wisps purged before the
// failure, with the error: those wisps stay purged, so their count is kept. The
// open count is still taken; if that read fails too, the result carries an
// open-unknown anomaly and the purge error is returned.
func ReapTracker(ctx context.Context, t TrackerWisps, rig TrackerRig, purgeAge time.Duration, dryRun bool, now time.Time) (*ReapResult, error) {
	result := &ReapResult{Database: rig.Name, DryRun: dryRun}
	expired := trackerWispFilter(rig, "closed")
	expired.ClosedBefore = now.Add(-purgeAge)

	var purgeErr error
	if dryRun {
		n, err := t.Count(ctx, expired)
		if err != nil {
			return nil, fmt.Errorf("count expired wisps: %w", err)
		}
		result.Reaped = n
	} else {
		all, err := t.ListAll(ctx, expired)
		if err != nil {
			return nil, fmt.Errorf("list expired wisps: %w", err)
		}
		ids := make([]string, 0, len(all))
		for _, w := range all {
			ids = append(ids, w.ID)
		}
		kept := 0
		for start := 0; start < len(ids); start += api.MaxPurgeWisps {
			chunk := ids[start:min(start+api.MaxPurgeWisps, len(ids))]
			purged, err := t.PurgeWisps(ctx, chunk)
			if err != nil {
				purgeErr = fmt.Errorf("purge expired wisps after %d purged: %w", result.Reaped, err)
				break
			}
			result.Reaped += len(purged.Purged)
			kept += len(purged.Kept)
		}
		if kept > 0 {
			result.Anomalies = []Anomaly{{
				Type:    "purge-kept",
				Message: fmt.Sprintf("the tracker's purge kept %d of the %d expired wisps it was sent", kept, len(ids)),
				Count:   kept,
			}}
		}
	}

	open, err := t.Count(ctx, trackerWispFilter(rig, trackerOpenStatuses...))
	if err != nil {
		if purgeErr == nil {
			return nil, fmt.Errorf("count open wisps: %w", err)
		}
		result.Anomalies = append(result.Anomalies, Anomaly{
			Type:    "open-unknown",
			Message: "the open wisps could not be counted after the purge failed",
		})
		return result, purgeErr
	}
	result.OpenRemain = open
	return result, purgeErr
}
