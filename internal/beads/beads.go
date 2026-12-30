// Package beads provides a wrapper for the bd (beads) CLI.
package beads

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beadsql"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/runtime"
	"github.com/steveyegge/gastown/internal/testdb"
	"github.com/steveyegge/gastown/internal/util"
	"github.com/steveyegge/gastown/internal/workspace"
)

// Common errors
// ZFC: Only define errors that don't require stderr parsing for decisions.
// ErrNotARepo and ErrSyncConflict were removed - agents should handle these directly.
var (
	ErrNotInstalled = errors.New("bd not installed: run 'pip install beads-cli' or see https://github.com/anthropics/beads")
	ErrNotFound     = errors.New("issue not found")
	ErrFlagTitle    = errors.New("title looks like a CLI flag (starts with '-'); use --title=\"...\" to set flag-like titles intentionally")
)

// bdAllowStale caches whether the installed bd supports --allow-stale.
// The cache is keyed by the resolved bd path so tests and subprocess stubs that
// replace bd on PATH get re-probed instead of reusing stale capability state.
var (
	bdAllowStaleMu sync.Mutex
	// bdAllowStaleProbeTimeout, when non-zero, overrides the capability-probe
	// timeout. Zero (the default) means "use defaultBdAllowStaleProbeTimeout".
	// Tests set this directly to exercise timeout handling without waiting for
	// the production default; it must stay a plain var read lazily inside the
	// probe (never resolved once at package-init time), otherwise a value
	// baked in before a test's hermetic env setup runs would leak ambient
	// state into the probe the same way this package's bd subprocess calls
	// must not (see gt-ele).
	bdAllowStaleProbeTimeout time.Duration
)

// defaultBdAllowStaleProbeTimeout bounds the capability probe so a wedged bd
// binary cannot hang higher-level commands such as gt status. This is
// intentionally much shorter than bdSubprocessTimeout: the probe is a fast
// fail-closed capability check (timeout means "treat as unsupported"), not a
// real command whose failure needs to surface to the caller. The prior 2s
// bound was too tight under full-suite CPU contention, where even a trivial
// subprocess spawn can exceed it — see gt-ele.
const defaultBdAllowStaleProbeTimeout = 10 * time.Second

// resolveBdAllowStaleProbeTimeout returns the effective probe timeout. It is
// called fresh on every probe rather than cached in a var initializer, so
// tests that set bdAllowStaleProbeTimeout ahead of a call are always honored.
func resolveBdAllowStaleProbeTimeout() time.Duration {
	bdAllowStaleMu.Lock()
	override := bdAllowStaleProbeTimeout
	bdAllowStaleMu.Unlock()
	if override > 0 {
		return override
	}
	return defaultBdAllowStaleProbeTimeout
}

// ResetBdAllowStaleCacheForTest clears the cached bd --allow-stale capability.
// It exists for tests that swap bd binaries on PATH within a single process.
func ResetBdAllowStaleCacheForTest() {
	bdAllowStale.reset()
}

// allowStaleCache remembers, per bd binary path, whether bd accepts
// --allow-stale.
type allowStaleCache struct {
	mu     sync.Mutex
	path   string
	result bool
}

// bdAllowStale is the process's cache for the bd on PATH.
var bdAllowStale allowStaleCache

func (c *allowStaleCache) reset() {
	c.mu.Lock()
	c.path, c.result = "", false
	c.mu.Unlock()
}

// supported answers for the bd at path, running probe on a cache miss.
// probe reports whether bd accepted the flag and whether that answer is
// definitive. Only a definitive answer is cached.
func (c *allowStaleCache) supported(path string, probe func() (supported, definitive bool)) bool {
	c.mu.Lock()
	if c.path == path {
		r := c.result
		c.mu.Unlock()
		return r
	}
	c.mu.Unlock()
	ok, definitive := probe()
	if !definitive {
		// A timeout says nothing about the flag: answer "unsupported" for
		// this call only, and probe again next time (gt-22hdp.27).
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path != path {
		c.path, c.result = path, ok
	}
	return c.result
}

// SetBdAllowStaleProbeTimeoutForTest overrides the capability-probe timeout
// and returns a func restoring the previous value (pass it to t.Cleanup). It
// exists for other packages' tests whose bd stub must be probed as
// supporting --allow-stale: the probe fails closed, so on a loaded host a
// stub that answers after the production bound is cached as unsupported and
// the call under test drops --allow-stale. Not for parallel tests: the
// override is process-wide.
func SetBdAllowStaleProbeTimeoutForTest(d time.Duration) (restore func()) {
	bdAllowStaleMu.Lock()
	prev := bdAllowStaleProbeTimeout
	bdAllowStaleProbeTimeout = d
	bdAllowStaleMu.Unlock()
	return func() {
		bdAllowStaleMu.Lock()
		bdAllowStaleProbeTimeout = prev
		bdAllowStaleMu.Unlock()
	}
}

// BdSupportsAllowStale returns true if the installed bd binary accepts --allow-stale.
func BdSupportsAllowStale() bool {
	return BdSupportsAllowStaleWithEnv(nil)
}

// BdSupportsAllowStaleWithEnv returns true if the installed bd binary accepts
// --allow-stale, probing with the provided environment when supplied.
func BdSupportsAllowStaleWithEnv(env []string) bool {
	return bdSupportsAllowStale("", env)
}

// bdSupportsAllowStale is BdSupportsAllowStaleWithEnv for the bd binary bin
// ("" is the bd on PATH).
func bdSupportsAllowStale(bin string, env []string) bool {
	bdPath, err := exec.LookPath(bdBinary(bin))
	if err != nil {
		return false
	}

	return bdAllowStale.supported(bdPath, func() (bool, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), resolveBdAllowStaleProbeTimeout())
		defer cancel()
		return probeAllowStale(ctx, bdPath, env)
	})
}

// probeAllowStale runs `bd --allow-stale version` until it exits or ctx ends
// (in production, the probe timeout). When ctx ends it kills bd's whole
// process group, not just bd.
// bd v0.60+ exits 0 even on an unknown flag, printing the error, so the
// output decides. The answer is definitive only when bd ran and exited
// within the timeout: a timeout or a failure to start says nothing about
// the flag, and fails closed (unsupported) for this call only.
func probeAllowStale(ctx context.Context, bdPath string, env []string) (supported, definitive bool) {
	cmd := exec.CommandContext(ctx, bdPath, "--allow-stale", "version") //nolint:gosec // G204: bd is a trusted internal tool
	util.SetProcessGroup(cmd)
	if env != nil {
		cmd.Env = env
	}
	var combinedOut bytes.Buffer
	cmd.Stdout = &combinedOut
	cmd.Stderr = &combinedOut
	err := cmd.Run()
	return allowStaleAnswer(ctx, err, combinedOut.String())
}

// allowStaleAnswer reads a probe's outcome: whether bd accepted
// --allow-stale, and whether that is a definitive answer worth caching. Three
// outcomes are: bd exited 0 (it ran the command, so it parsed the flag); bd
// said "unknown flag"; or the bd gateway refused --allow-stale with HTTP 403,
// gtwrap's wording for the flag being unplaceable (gt-d3v0iu). Any other
// failure (a timeout, a failure to start, or a nonzero exit over a lock or an
// unreachable database) says nothing about the flag, and is unsupported for
// this call only (gt-22hdp.27).
func allowStaleAnswer(ctx context.Context, err error, output string) (supported, definitive bool) {
	out := strings.TrimSpace(output)
	unknownFlag := strings.Contains(out, "unknown flag")
	// The gateway refuses --allow-stale because it is a flag of import only,
	// not a root flag. Caching that answer stops one wasted round trip per bd
	// call; the status and the flag name both have to be the gateway's.
	gatewayRefused := strings.Contains(out, "refused the call with HTTP 403") && strings.Contains(out, "--allow-stale")
	supported = err == nil && out != "" && !unknownFlag
	if ctx.Err() != nil {
		return false, false
	}
	var exit interface{ ExitCode() int }
	definitive = err == nil || (errors.As(err, &exit) && (unknownFlag || gatewayRefused))
	return supported && definitive, definitive
}

// MaybePrependAllowStale prepends --allow-stale to args if bd supports it.
// Exported for use by other packages that shell out to bd directly.
func MaybePrependAllowStale(args []string) []string {
	if BdSupportsAllowStale() {
		return append([]string{"--allow-stale"}, args...)
	}
	return args
}

// MaybePrependAllowStaleWithEnv prepends --allow-stale to args if bd supports it,
// probing with the provided environment when supplied.
func MaybePrependAllowStaleWithEnv(env []string, args []string) []string {
	if BdSupportsAllowStaleWithEnv(env) {
		return append([]string{"--allow-stale"}, args...)
	}
	return args
}

// InjectFlatForListJSON adds --flat to bd list commands that use --json.
// bd v0.59+ tree-format output ignores --json; --flat is required for JSON.
// Exported for use by other packages that call bd list directly.
func InjectFlatForListJSON(args []string) []string {
	// Only apply to top-level "bd list" commands (args[0] == "list"),
	// not subcommands like "bd dep list" where --flat is unsupported.
	if len(args) == 0 || args[0] != "list" {
		return args
	}
	hasJSON := false
	hasFlat := false
	for _, a := range args[1:] {
		switch {
		case a == "--json":
			hasJSON = true
		case a == "--flat":
			hasFlat = true
		}
	}
	if hasJSON && !hasFlat {
		return append(args, "--flat")
	}
	return args
}

// stripFlatFlag returns args without --flat, for retrying a bd command that
// rejected the flag as unknown. Callers must decide whether to retry with
// bdRejectedFlat first.
func stripFlatFlag(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != "--flat" {
			out = append(out, a)
		}
	}
	return out
}

// bdRejectedFlat reports whether bd's stderr says it does not understand
// --flat (bd < v0.59 and some forks), meaning the command should be retried
// without it. Every run path must apply this same fallback: InjectFlatForListJSON
// adds the flag unconditionally, so without the retry an older bd fails outright.
func bdRejectedFlat(stderr string) bool {
	return strings.Contains(stderr, "unknown flag: --flat")
}

// ExtractIssueID strips the external:prefix:id wrapper from bead IDs.
// bd dep add wraps cross-rig IDs as "external:prefix:id" for routing,
// but consumers need the raw bead ID for display and lookups.
func ExtractIssueID(id string) string {
	if strings.HasPrefix(id, "external:") {
		parts := strings.SplitN(id, ":", 3)
		if len(parts) == 3 {
			return parts[2]
		}
	}
	return id
}

// IsFlagLikeTitle returns true if the title looks like it was accidentally set
// from a CLI flag (e.g., "--help", "--json", "-v"). This catches a common
// mistake where `bd create --title --help` consumes --help as the title value
// instead of showing help. Titles with spaces (e.g., "Fix --help handling")
// are allowed since they're clearly intentional multi-word titles.
func IsFlagLikeTitle(title string) bool {
	if !strings.HasPrefix(title, "-") {
		return false
	}
	// Single-word flag-like strings: "--help", "-h", "--json", "--verbose"
	// Multi-word titles with flags embedded are fine: "Fix --help handling"
	return !strings.Contains(title, " ")
}

// Issue represents a beads issue.
type Issue struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Design      string   `json:"design,omitempty"`
	Notes       string   `json:"notes,omitempty"`
	Status      string   `json:"status"`
	Priority    int      `json:"priority"`
	Type        string   `json:"issue_type"`
	CreatedAt   string   `json:"created_at"`
	CreatedBy   string   `json:"created_by,omitempty"`
	UpdatedAt   string   `json:"updated_at"`
	ClosedAt    string   `json:"closed_at,omitempty"`
	DeferUntil  string   `json:"defer_until,omitempty"`  // When a deferred or open issue becomes workable again; empty when it has no deferral
	CloseReason string   `json:"close_reason,omitempty"` // Reason provided when closing (gt-pvwy: distinguishes finished/canceled/superseded)
	Parent      string   `json:"parent,omitempty"`
	ExternalRef string   `json:"external_ref,omitempty"`
	Assignee    string   `json:"assignee,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Children    []string `json:"children,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`
	Blocks      []string `json:"blocks,omitempty"`
	BlockedBy   []string `json:"blocked_by,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	Ephemeral   bool     `json:"ephemeral,omitempty"` // Wisp/ephemeral issues, not synced to git
	// WispType classifies an ephemeral wisp for TTL-based compaction (bd's
	// wisp_type). Empty for a durable issue and for an untyped wisp.
	WispType string `json:"wisp_type,omitempty"`

	// Event fields (issue_type "event" only): the namespaced kind and its
	// JSON payload, as CreateOptions.EventKind and EventPayload set them.
	EventKind string `json:"event_kind,omitempty"`
	Payload   string `json:"payload,omitempty"`

	// Content fields (parsed from bd show --json)
	AcceptanceCriteria string `json:"acceptance_criteria,omitempty"`

	// Agent bead slots (type=agent only)
	HookBead     string `json:"hook_bead,omitempty"`     // Current work attached to agent's hook
	AgentState   string `json:"agent_state,omitempty"`   // Agent lifecycle state (spawning, working, done, stuck)
	LastActivity string `json:"last_activity,omitempty"` // When the agent last reported activity (RFC 3339)
	// Note: role_bead field removed - role definitions are now config-based

	// Counts from list output
	CommentCount    int `json:"comment_count,omitempty"`
	DependencyCount int `json:"dependency_count,omitempty"`
	DependentCount  int `json:"dependent_count,omitempty"`
	BlockedByCount  int `json:"blocked_by_count,omitempty"`

	// DependenciesUnread is bd's report that it could not read this issue's
	// dependency list, so the list below is not the whole set. parseShowIssues
	// turns it into a blocking entry, so no reader takes it for unblocked
	// (gt-rxlpuq).
	DependenciesUnread bool `json:"dependencies_unread,omitempty"`

	// Detailed dependency info from show output
	Dependencies []IssueDep `json:"dependencies,omitempty"`
	Dependents   []IssueDep `json:"dependents,omitempty"`

	// Revision is bd's write counter for UpdateOptions.IfRevision; nil when unreported.
	Revision *int64 `json:"revision,omitempty"`

	// Arbitrary metadata blob (JSON object). Used for extension points such as
	// delegation state (delegated_from key) and merge-slot state (holder/waiters).
	// Populated by bd show --json.
	Metadata json.RawMessage `json:"metadata,omitempty"`
	Comments []Comment       `json:"comments,omitempty"`
}

// RevisionGuard returns Revision for UpdateOptions.IfRevision, or nil when the
// store reports none. Any int64 is a revision, 0 included.
func (i *Issue) RevisionGuard() *int64 {
	if i == nil || i.Revision == nil {
		return nil
	}
	return i.Revision
}

// Comment represents a beads issue comment needed by review evidence checks.
type Comment struct {
	ID        string `json:"id"`
	IssueID   string `json:"issue_id"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// HasLabel checks if an issue has a specific label.
func HasLabel(issue *Issue, label string) bool {
	for _, l := range issue.Labels {
		if l == label {
			return true
		}
	}
	return false
}

// ConcreteWorkIssueRejectReason returns why issue is not a concrete source/work
// issue suitable for completion or merge-request source tracking. Empty means OK.
func ConcreteWorkIssueRejectReason(issue *Issue) string {
	if issue == nil || strings.TrimSpace(issue.ID) == "" {
		return "source-missing"
	}
	if issue.Ephemeral {
		return "ephemeral"
	}
	issueID := strings.ToLower(strings.TrimSpace(issue.ID))
	if strings.Contains(issueID, "-wisp-") {
		return "wisp-id"
	}
	if strings.HasPrefix(issueID, "mol-") {
		return "formula-id"
	}
	if InternalIssueType(issue.Type) {
		return "internal-type:" + strings.ToLower(strings.TrimSpace(issue.Type))
	}
	// Each label family gets a full pass over the labels, in precedence
	// order, so the reason does not depend on which label the issue lists
	// first: ["gt:escalation", "gt:keep"] reports the protected label.
	for _, label := range issue.Labels {
		if InternalIssueLabel(label) {
			return "internal-label:" + strings.ToLower(strings.TrimSpace(label))
		}
	}
	for _, label := range issue.Labels {
		if ProtectedIssueLabel(label) {
			return "protected-label:" + strings.ToLower(strings.TrimSpace(label))
		}
	}
	for _, label := range issue.Labels {
		if nonDispatchableLabel(label) {
			return "internal-label:" + strings.ToLower(strings.TrimSpace(label))
		}
	}
	return ""
}

// InternalIssueType reports whether an issue type represents Gas Town runtime
// state rather than user/code work. The types are constants.NonDispatchableBeadTypes,
// the list the spec dispatcher skips, so the two cannot drift.
func InternalIssueType(issueType string) bool {
	issueType = strings.ToLower(strings.TrimSpace(issueType))
	for _, t := range constants.NonDispatchableBeadTypes {
		if issueType == t {
			return true
		}
	}
	return false
}

// nonDispatchableLabel reports whether label is in
// constants.NonDispatchableBeadLabels. InternalIssueLabel and
// ProtectedIssueLabel stay the narrower sets other callers rely on (the
// reaper's stale-issue clause, IsProtectedBead); the concrete-work check adds
// this one so it rejects every family the dispatcher skips.
func nonDispatchableLabel(label string) bool {
	label = strings.ToLower(strings.TrimSpace(label))
	for _, l := range constants.NonDispatchableBeadLabels {
		if label == l {
			return true
		}
	}
	return false
}

// InternalIssueLabel reports whether a label marks Gas Town runtime state.
func InternalIssueLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "gt:wisp", "gt:message", "gt:handoff", "gt:merge-request", "gt:agent", "gt:queue", "gt:convoy", "gt:formula":
		return true
	default:
		return false
	}
}

// ProtectedIssueLabel reports whether a label marks a bead that automated
// completion paths must not close as ordinary work.
func ProtectedIssueLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "gt:standing-orders", "gt:keep", "gt:role", "gt:rig":
		return true
	default:
		return false
	}
}

// AcceptanceText is the bead's acceptance text: its acceptance field when set,
// else the body of the description's acceptance section, chosen by
// AcceptanceSectionKey. The spec dispatcher shapes a work bead as one
// description carrying that section and leaves the field empty, so the section
// is the source nearly every landing has. This is the one definition of the
// text: land.CriteriaText hands it to om, UncheckedAcceptanceText counts boxes
// in it, and the spec lint counts its items through the same heading rule.
func AcceptanceText(issue *Issue) string {
	if issue == nil {
		return ""
	}
	if text := strings.TrimSpace(issue.AcceptanceCriteria); text != "" {
		return text
	}
	return acceptanceSection(issue.Description)
}

// AcceptanceSectionKey returns the key among headings that names the
// acceptance section, or "" when none does. The exact "acceptance" heading wins
// over a longer one; with no exact heading the lowest-sorting key with the
// "acceptance" prefix wins, so the section's position and map iteration order
// never decide. The match is on the prefix alone: "Acceptance criteria" counts,
// and "accepted" does not, since it lacks the prefix "acceptance". Keys are
// section headings, matched case-insensitively.
//
// This is the one definition of the rule: the submission refusal, the landing
// policy and the spec lint all choose the acceptance section through it, so a
// heading the lint accepts is a heading gt done counts (gt-a4ay1).
func AcceptanceSectionKey(headings []string) string {
	best := ""
	for _, heading := range headings {
		key := strings.ToLower(strings.TrimSpace(heading))
		if key == "acceptance" {
			return key
		}
		if strings.HasPrefix(key, "acceptance") && (best == "" || key < best) {
			best = key
		}
	}
	return best
}

// acceptanceSection is the body under the description's acceptance heading, as
// AcceptanceSectionKey chooses it, up to the next "## " heading or the end of
// the description. The heading itself is not part of the text. The first
// section with a repeated heading wins, as it does for the spec lint's
// Sections. A fenced code block is body text there too, so a "## " line inside
// one neither opens nor closes a section.
func acceptanceSection(description string) string {
	var headings []string
	bodies := map[string]string{}
	var current string
	var body []string
	flush := func() {
		if current == "" {
			return
		}
		if _, dup := bodies[current]; !dup {
			headings = append(headings, current)
			bodies[current] = strings.TrimSpace(strings.Join(body, "\n"))
		}
		body = nil
	}
	fence := ""
	for _, line := range strings.Split(description, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if marker := FenceMarker(trimmed); marker != "" && strings.HasPrefix(marker, fence) {
				fence = ""
			}
		} else if marker := FenceMarker(trimmed); marker != "" {
			// The fence line opens the block; nothing after it is a heading.
			fence = marker
		} else if strings.HasPrefix(trimmed, "## ") {
			// A deeper heading ("### a criterion") is body text: only a "## "
			// line opens or closes a section.
			flush()
			current = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
			continue
		}
		if current != "" {
			body = append(body, line)
		}
	}
	flush()
	return bodies[AcceptanceSectionKey(headings)]
}

// UncheckedCriteria returns the issue's unchecked acceptance criteria, one
// trimmed "- [ ] ..." line each, in order. Empty means all checked or none.
// It reads the acceptance field only: the close gates have always applied it
// to that field, so reading the description's section here would widen every
// gate that shares this predicate. A gate judging the bead's whole acceptance
// text counts UncheckedAcceptanceText instead (gt-zep4x).
func UncheckedCriteria(issue *Issue) []string {
	if issue == nil {
		return nil
	}
	return uncheckedBoxes(issue.AcceptanceCriteria)
}

// UncheckedAcceptanceText returns the unchecked boxes of AcceptanceText: the
// acceptance field when set, else the description's "## Acceptance" section.
// The submission refusal and the landing policy count through it, so a
// criterion the spec dispatcher shaped into the description refuses exactly as
// one in the field does (gt-1mrji).
func UncheckedAcceptanceText(issue *Issue) []string {
	return uncheckedBoxes(AcceptanceText(issue))
}

// uncheckedBoxes returns the trimmed unchecked list items of text, in order,
// whatever their marker: "- [ ]", "* [ ]", "+ [ ]" or "1. [ ]". A fenced
// block is example text and holds no criteria (AcceptanceItems).
func uncheckedBoxes(text string) []string {
	var lines []string
	for _, item := range AcceptanceItems(text) {
		if item.Boxed && !item.Checked {
			lines = append(lines, item.Line)
		}
	}
	return lines
}

// HasUncheckedCriteria counts the unchecked items in the issue's acceptance
// field (UncheckedCriteria). 0 means all checked or no field criteria.
func HasUncheckedCriteria(issue *Issue) int {
	return len(UncheckedCriteria(issue))
}

// IsAgentBead checks if an issue is an agent bead by checking for the gt:agent
// label (preferred) or the legacy type == "agent" field. This handles the migration
// from type-based to label-based agent identification (see gt-vja7b).
func IsAgentBead(issue *Issue) bool {
	if issue == nil {
		return false
	}
	// Check legacy type field first for backward compatibility
	if issue.Type == "agent" {
		return true
	}
	// Check for gt:agent label (current standard)
	return HasLabel(issue, "gt:agent")
}

// IsProtectedBead checks if a bead has any protection labels that should
// prevent automated status changes (AutoClose, unassign on polecat removal, etc.).
// Protected labels: gt:standing-orders, gt:keep, gt:role, gt:rig.
func IsProtectedBead(issue *Issue) bool {
	if issue == nil {
		return false
	}
	for _, l := range issue.Labels {
		if ProtectedIssueLabel(l) {
			return true
		}
	}
	return false
}

// IssueDep represents a dependency or dependent issue with its relation.
type IssueDep struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Status         string `json:"status"`
	Priority       int    `json:"priority"`
	Type           string `json:"issue_type"`
	DependencyType string `json:"dependency_type,omitempty"`
	CloseReason    string `json:"close_reason,omitempty"`

	// CreatedAt, CreatedBy and Metadata are the link's own record, not the
	// target's: when the relation was written, by whom, and its stored JSON.
	// A dependency read fills them; a read that only lists what an issue
	// depends on leaves them empty.
	//
	// Metadata is the value of a JSON string, or the raw text of any other JSON
	// value (gt-l40eg).
	CreatedAt string `json:"created_at,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	Metadata  string `json:"metadata,omitempty"`
}

// UnmarshalJSON accepts both bd dependency relation field names. Some lower-level
// dependency output uses "type" for the relation, while issue details also have
// an issue_type field that must remain distinct.
func (d *IssueDep) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID             string          `json:"id"`
		Title          string          `json:"title"`
		Status         string          `json:"status"`
		Priority       int             `json:"priority"`
		Type           string          `json:"issue_type"`
		DependencyType string          `json:"dependency_type,omitempty"`
		RelationType   string          `json:"type"`
		CloseReason    string          `json:"close_reason,omitempty"`
		CreatedAt      string          `json:"created_at,omitempty"`
		CreatedBy      string          `json:"created_by,omitempty"`
		Metadata       json.RawMessage `json:"metadata,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	d.ID = raw.ID
	d.Title = raw.Title
	d.Status = raw.Status
	d.Priority = raw.Priority
	d.Type = raw.Type
	d.DependencyType = raw.DependencyType
	d.CloseReason = raw.CloseReason
	d.CreatedAt = raw.CreatedAt
	d.CreatedBy = raw.CreatedBy
	d.Metadata = dependencyMetadataText(raw.Metadata)
	if strings.TrimSpace(d.DependencyType) == "" {
		d.DependencyType = knownDependencyRelation(raw.RelationType)
	}
	return nil
}

// dependencyMetadataText returns the text IssueDep.Metadata holds for raw: ""
// for an absent or null value, the unquoted value of a JSON string, and the
// raw JSON text of any other value. A string that does not unquote keeps its
// raw text, so no row's metadata fails the whole read.
func dependencyMetadataText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}
	return string(trimmed)
}

var blockingDependencyTypes = map[string]bool{
	"blocks":             true,
	"conditional-blocks": true,
	"waits-for":          true,
	"merge-blocks":       true,
}

var nonblockingDependencyTypes = map[string]bool{
	"tracks":          true,
	"parent-child":    true,
	"related":         true,
	"discovered-from": true,
	"thread":          true,
}

func knownDependencyRelation(depType string) string {
	depType = strings.ToLower(strings.TrimSpace(depType))
	if blockingDependencyTypes[depType] || nonblockingDependencyTypes[depType] {
		return depType
	}
	return ""
}

// UnreadDependencyID is the id of the blocking entry parseShowIssues appends
// to an issue whose dependency list bd could not read. It is not a bead: it
// names the failed read, so a caller that prints the blocker says why it
// refused the issue (gt-rxlpuq).
const UnreadDependencyID = "(dependency list unread)"

// HasUnresolvedBlockers reports whether an issue has any unresolved blocking
// dependencies. Detailed dependency data takes precedence over list counters.
func HasUnresolvedBlockers(issue *Issue) bool {
	_, count := unresolvedBlockingDependencyIDs(issue)
	return count > 0
}

// UnresolvedBlockerIDs names the blocking dependencies in deps that are not
// resolved — the edges bd's ready query keeps an issue off the board for. The
// input is a show's dependency list: a bd list row's entries carry no target
// status, so a caller reading one answers with no ids however blocked the issue
// looks, and must treat that as unread rather than unblocked.
func UnresolvedBlockerIDs(deps []IssueDep) []string {
	ids, _ := unresolvedBlockingDeps(deps)
	return ids
}

// unresolvedBlockingDeps reduces one dependency list to the unresolved blocking
// ids, deduped, and their count. The count keeps duplicate edges, since the
// caller that reads it only asks whether there are any.
func unresolvedBlockingDeps(deps []IssueDep) ([]string, int) {
	seen := make(map[string]bool, len(deps))
	ids := make([]string, 0, len(deps))
	count := 0
	for _, dep := range deps {
		if !IsBlockingDependencyType(dep.DependencyType) || isResolvedDependency(dep) || isIdOnlyExternal(dep) {
			continue
		}
		count++
		id := ExtractIssueID(dep.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, count
}

func unresolvedBlockingDependencyIDs(issue *Issue) ([]string, int) {
	if issue == nil {
		return nil, 0
	}
	if len(issue.Dependencies) == 0 {
		ids := normalizedIssueIDs(issue.BlockedBy)
		count := len(ids)
		if issue.BlockedByCount > count {
			count = issue.BlockedByCount
		}
		if issue.DependencyCount > count {
			count = issue.DependencyCount
		}
		return ids, count
	}
	return unresolvedBlockingDeps(issue.Dependencies)
}

func normalizedIssueIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		id = ExtractIssueID(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, id)
	}
	return result
}

// IsBlockingDependencyType reports whether a dependency relation type is one
// bd treats as blocking: blocks, conditional-blocks, waits-for, or
// merge-blocks. A relation bd does not recognize, including the empty string
// its older output leaves behind, does not block.
func IsBlockingDependencyType(depType string) bool {
	return blockingDependencyTypes[strings.ToLower(strings.TrimSpace(depType))]
}

// isIdOnlyExternal reports whether dep is an id-only entry for a target
// outside this database: a store that keeps the whole dependency set lists
// such a link as external:<rig>:<id>, with the target's fields empty. An
// external target never blocks — the tracker's link contract says so, and its
// close fence and ready board agree — so a blocker derived from a dependency
// list skips it. A dep that carries a status keeps the fail-closed rule, and
// an external ID with one (a hand-built list, or a resolved link) still counts.
func isIdOnlyExternal(dep IssueDep) bool {
	return dep.Status == "" && strings.HasPrefix(dep.ID, "external:")
}

func isResolvedDependency(dep IssueDep) bool {
	status := strings.ToLower(strings.TrimSpace(dep.Status))
	switch status {
	case "tombstone", "pinned":
		return true
	case "closed":
		if strings.EqualFold(strings.TrimSpace(dep.DependencyType), "merge-blocks") {
			return strings.HasPrefix(dep.CloseReason, "Merged in ")
		}
		return true
	default:
		return false
	}
}

// PriorityFilter is ListOptions.Priority: the one priority a List keeps, or
// PriorityAny — the zero value — to keep every priority (gt-zdd0h).
//
// The constants' values are bd's priority plus one, an implementation detail
// that keeps each of them clear of the zero value; read them by name.
type PriorityFilter int

const (
	// PriorityAny is the zero value: keep every priority.
	PriorityAny PriorityFilter = iota

	// PriorityP0 through PriorityP4 each keep a single priority.
	PriorityP0
	PriorityP1
	PriorityP2
	PriorityP3
	PriorityP4
)

// bd returns the priority number to filter on and whether to filter at all.
// PriorityAny, and the -1 callers dated before gt-zdd0h pass, mean no filter.
func (p PriorityFilter) bd() (int, bool) {
	if p <= PriorityAny {
		return 0, false
	}
	return int(p) - 1, true
}

// Matches reports whether an issue of priority p — bd's numbering, 0-4 — is
// one the filter keeps.
func (p PriorityFilter) Matches(priority int) bool {
	want, filter := p.bd()
	return !filter || want == priority
}

// String names the filter: "any" or "P0" through "P4".
func (p PriorityFilter) String() string {
	if p <= PriorityAny {
		return "any"
	}
	return "P" + strconv.Itoa(int(p)-1)
}

// ListOptions specifies filters for listing issues.
type ListOptions struct {
	Status string // "open", "closed", "all", or several joined by commas
	Type   string // Deprecated: use Label instead. Was "task", "bug", "feature", "epic"; converted to "gt:" prefix.
	Label  string // Label filter (e.g., "gt:agent", "gt:merge-request")
	// Labels keeps only issues carrying every one of them (bd list
	// --label, once per label). Label, when set too, is a further AND.
	Labels []string
	// LabelsAny keeps only issues carrying at least one of them (bd list
	// --label-any, once per label); it combines with Label and Labels as bd
	// list combines the flags. Not supported with Ephemeral.
	LabelsAny  []string
	Priority   PriorityFilter // see PriorityFilter: the zero value keeps every priority
	Parent     string         // filter by parent ID
	Assignee   string         // filter by assignee (e.g., "gastown/Toast")
	NoAssignee bool           // filter for issues with no assignee
	Limit      int            // Max results (0 = unlimited, overrides bd default of 50)
	Ephemeral  bool           // Search wisps table (ephemeral issues) instead of issues table
	Rig        string         // filter merge-request descriptions by rig before hydration
	IssueType  string         // filter by bd issue_type (e.g. "event"); Type is the deprecated label filter
	// IncludeInfra keeps bd's infrastructure types (agent, role, message),
	// which bd list leaves out by default.
	IncludeInfra bool
	// ClosedAfter, when set, keeps only issues closed at or after it; an
	// issue never closed is left out. Issues only, not wisps.
	ClosedAfter time.Time
	// CreatedAfter, when set, keeps only issues created at or after it.
	CreatedAfter time.Time
	// NotesContains, when set, keeps only issues whose notes contain it,
	// case-insensitively (bd list --notes-contains). Issues only, not wisps.
	NotesContains string
	// UpdatedAfter, when set, keeps only issues updated at or after it (bd
	// list --updated-after). Issues only, not wisps.
	UpdatedAfter time.Time
	// IDs, when set, keeps only the issues with these ids (bd list --id).
	// Issues only, not wisps.
	IDs []string
}

// CreateOptions specifies options for creating an issue.
type CreateOptions struct {
	// ID is the new issue's ID; "" lets bd mint one. An ID whose prefix bd
	// would not read as the database's (NeedsForceForID) is forced.
	ID          string
	Title       string
	Type        string   // Deprecated: use Labels instead. Was "task", "bug", "feature", "epic".
	Label       string   // Deprecated: use Labels instead. Backward-compatible single-label form.
	Labels      []string // Labels to set (e.g., "gt:task", "gt:merge-request")
	Priority    int      // 0-4
	Description string
	// Acceptance sets the criteria block on the new issue, the create-time
	// twin of UpdateOptions.Acceptance (gt-iowd4).
	Acceptance string
	Parent     string
	Assignee   string // Who the issue is assigned to from creation ("" is nobody)
	Actor      string // Who is creating this issue (populates created_by)
	Ephemeral  bool   // Create as ephemeral (wisp) - not synced to git
	Rig        string // Target rig database (e.g., "gantry"). When set, binds create to the rig's .beads directory.

	// EventKind makes the issue an event (bd's --type=event) of this
	// namespaced kind (e.g. "wisp.compaction"), carrying EventPayload: an
	// audit record, not work.
	EventKind    string
	EventPayload string
}

// UpdateOptions specifies options for updating an issue.
type UpdateOptions struct {
	Title        *string
	Status       *string
	Priority     *int
	Description  *string
	Assignee     *string
	AddLabels    []string // Labels to add
	RemoveLabels []string // Labels to remove
	SetLabels    []string // Labels to set (replaces all existing)

	// SetMetadata writes metadata keys as bd's own "key=value" pairs (bd
	// update --set-metadata). A pair bd cannot read is bd's to refuse, so a
	// caller hands over what it wants written rather than a parsed map.
	SetMetadata []string
	// UnsetMetadata removes metadata keys (bd update --unset-metadata). A key
	// the bead does not carry is not an error.
	UnsetMetadata []string

	// Acceptance replaces the acceptance criteria block, bd's own
	// --acceptance semantics: ticking one line means resending the block
	// with '- [x]' on it (gt-n623a).
	Acceptance *string
	// IfAcceptance guards the Acceptance write (bd update --if-acceptance): the
	// hex sha256 of the criteria block the caller read. bd writes nothing and
	// exits 13 (ErrGuardNotHeld) when the field no longer hashes to it. Empty
	// sends no guard, and a guard needs Acceptance set (gt-xmogc2).
	IfAcceptance string
	// IfStatus guards the Status write (bd update --if-status): bd exits 13
	// (ErrGuardNotHeld) and writes nothing when the status no longer matches.
	// Empty sends no guard; it needs no other field, as bd refuses that itself.
	IfStatus string
	// IfAssignee guards the write on the assignee (bd update --if-assignee): a
	// pointer to "" requires the bead unassigned, a pointer to a name requires
	// that assignee. A mismatch writes nothing and is ErrGuardNotHeld. Nil sends
	// no guard. bd refuses the guard with --claim, so this never sends both.
	IfAssignee *string
	// IfRevision guards the write on the issue's revision (bd --if-revision):
	// a stale revision is ErrGuardNotHeld with nothing written; nil sends no guard.
	IfRevision *int64

	// Notes replaces the whole notes field, bd's own --notes semantics. Nil
	// leaves the notes alone; a pointer to "" clears them (gt-28yqx4).
	Notes *string

	// AppendNotes is appended to the existing notes, bd's own --append-notes
	// semantics (a newline separates it from what is there). It rides in the
	// same bd update as the label and field changes, so a note and the state
	// change that goes with it are one Dolt commit instead of two. Empty
	// appends nothing.
	AppendNotes string

	// Force passes bd's --force, overriding the two fences a plain update
	// enforces: Assignee overwriting another actor's live in_progress claim,
	// and Status moving a bead to closed past open children or a live
	// blocker. A caller reaches for it only on a claim it has established is
	// abandoned — a crashed agent or an expired lease — because bd cannot see
	// the holder's session and a plain update is refused on the claim's
	// existence alone (gt-mabxx).
	Force bool

	// Persistent promotes an ephemeral issue (a wisp) to a regular one, bd's
	// --persistent.
	Persistent bool
}

// Beads wraps bd CLI operations for a working directory.
//
// Every read and write goes through the bd subprocess; gastown never links
// beads' in-process library (D1, gt-7iwy0.3).
type Beads struct {
	workDir    string
	beadsDir   string // Optional BEADS_DIR override for cross-database access
	isolated   bool   // If true, suppress inherited beads env vars (for test isolation)
	serverPort int    // If set, pass --server-port to bd init and GT_DOLT_PORT to env

	// exec runs every bd subprocess; nil means the real bd on PATH (see
	// runner). Tests of this package inject a recording runner.
	exec bdRunFunc
	// bin is the bd binary every call runs (WithBin); "" is the bd on PATH.
	bin string
	// baseEnv replaces the process environment calls start from (WithEnv);
	// nil is os.Environ().
	baseEnv []string
	// actor, when set, is the BD_ACTOR every bd call runs as (WithActor,
	// ActingAs), replacing the one the environment carries.
	actor string
	// callCtx, when set, is the parent of every bd call's deadline, so a
	// caller with its own budget bounds the call rather than waiting out the
	// subprocess budget (WithCallContext). nil is context.Background().
	callCtx context.Context
	// observe, when set, runs once before each bd subprocess the wrapper
	// starts, so a caller can count the bd calls its own work spends
	// (WithCallObserver). runner() runs it, so a call bd is asked twice for —
	// the --flat retry — is counted once per attempt; the --allow-stale
	// capability probe runs exec directly and is not counted. A nil observer
	// counts nothing.
	observe func()

	// plain marks a wrapper built by NewPlain: bd runs in workDir with
	// exactly plainEnv, and none of the routing policy below applies.
	plain    bool
	plainEnv []string
	// budget, when set, replaces subprocessTimeoutFor's deadline: a test
	// that drives a deadline kill through the runner seam waits
	// milliseconds, not the env-var minimum of 1s.
	budget time.Duration
	// bondRootOnly makes Bond pass --root-only to bd mol bond
	// (WithBondRootOnly).
	bondRootOnly bool

	// plainTimeout bounds each bd call of a plain wrapper; zero means none.
	plainTimeout time.Duration
	// plainGroup runs each bd call of a plain wrapper in its own process group, so
	// a timeout kills bd and anything it started; see WithProcessGroup.
	plainGroup bool
	// accessMode marks a wrapper built by NewPinned: each call is forced
	// read-only or into an auto-committed mutation by its argv, through
	// forceBDReadOnly or forceBDMutation, overriding whatever
	// BD_READONLY or BD_DOLT_AUTO_COMMIT the process inherited.
	accessMode bool

	// Lazy-cached town root for routing resolution.
	// Populated on first call to getTownRoot() to avoid filesystem walk on every operation.
	townRoot     string
	townRootOnce sync.Once

	// noRoute disables prefix-based routing for this Beads instance.
	// When set, Show() and forIssueID() skip ResolveRoutingTarget and
	// operate against beadsDir directly. Used for wrappers pinned to a
	// specific database (NewRigLocal, and the per-ID targets produced by
	// resolveAgentBead) where the target database is the point.
	noRoute bool

	// agentScope marks a wrapper returned by ForAgentBead. Per-ID operations
	// (Show, Update, and the agent-bead helpers) resolve each ID to its
	// canonical database only (see resolveAgentBead): rig-local for
	// rig-prefixed agents, town for hq- agents — no town fallback for
	// rig-prefixed IDs (gt-a6g completed the gt-8we migration).
	agentScope bool

	// mrCache is the opt-in snapshot for merge-request beads, warmed by
	// PreloadMergeRequests() (see mrCacheState in beads_mr.go). nil means "not
	// warmed" — findMRForBranch falls back to its normal per-call
	// ListMergeRequests scan unchanged.
	mrCache *mrCacheState

	// wispCache is an opt-in view of the wisps table, warmed by
	// PreloadBeads() and keyed by label. The wisp lookup inside
	// ListMergeRequests checks it first, so a caller that preloads a label
	// (gt polecat list, gt-92zx) pays one bd sql subprocess for it instead of
	// one more. nil, or a label missing from the map, means "not warmed for
	// this label" — the reader falls back to its own bd subprocess unchanged.
	// Same caveat as mrCache: never refreshes, so don't warm it
	// on a *Beads held across writes that could create/close wisps mid-run.
	wispCache map[string][]*Issue

	// wispDetails is the dependency arm of the same PreloadBeads() read: every
	// wisp that read returned, with the dependency rows it carried for them
	// (preloadDetails). ListMergeRequests' hydration answers from it for a wisp
	// merge request instead of paying a `bd show --json` (gt-7dctf). nil means
	// "not warmed", and hydration runs bd show as before.
	wispDetails *preloadDetails

	// issueSnapshot is the issues-table half of the PreloadBeads() read
	// (beads_issue_snapshot.go). listIssues and ListIssueStatuses answer from
	// it when it covers the question asked and otherwise run their own bd
	// subprocess unchanged. Same caveat as the other caches: it never refreshes.
	issueSnapshot *issueSnapshot

	// sqlRefusals is the bd sql refusal memory the reads share (WithSQLRefusalMemory).
	sqlRefusals *SQLRefusalMemory

	// trackerOpen opens the tracker store for a rig whose route is on the
	// tracker (WithTrackerOpener); nil uses the process default.
	trackerOpen TrackerOpener
}

// beadsFields holds every constructor-settable field of Beads. It exists so
// exactly one composite literal builds *Beads (newBeads, below) instead of
// each constructor hand-rolling its own — see TestNoBeadsLiteralsOutsideConstructor.
// That guard test is what makes a copy #N+1 of gt-9i6z (forIssueID
// hand-rolling pinnedToBeadsDir's workDir:filepath.Dir(...) pattern without
// its existence check) impossible rather than merely absent, mirroring the
// workstate/CleanupStatus precedent (gt-hsg).
type beadsFields struct {
	workDir    string
	beadsDir   string
	isolated   bool
	serverPort int
	townRoot   string
	noRoute    bool
	agentScope bool
	exec       bdRunFunc
	bin        string
	baseEnv    []string
	actor      string
	// callCtx parents every call's deadline; nil is context.Background().
	callCtx context.Context
	// observe, when set, runs before each bd subprocess the wrapper starts
	// (WithCallObserver); nil counts nothing.
	observe func()
	// budget replaces every call's subprocess deadline; tests only.
	budget time.Duration
	// bondRootOnly asks bd's mol bond for --root-only (WithBondRootOnly).
	bondRootOnly bool
	sqlRefusals  *SQLRefusalMemory
	trackerOpen  TrackerOpener
}

// Option configures a Beads at construction.
type Option func(*beadsFields)

// WithBin runs bd from path instead of the bd on PATH, for every subprocess
// the wrapper and the wrappers derived from it start, the --allow-stale probe
// included. The daemon resolves bd once at startup and holds the path, so a
// later PATH change cannot swap the binary under it.
func WithBin(path string) Option {
	return func(f *beadsFields) { f.bin = path }
}

// WithSQLRefusalMemory makes the wrapper's bd sql reads share m, so a refused
// read is sent once across them (gt-gen77o). A nil m sends every read.
func WithSQLRefusalMemory(m *SQLRefusalMemory) Option {
	return func(f *beadsFields) { f.sqlRefusals = m }
}

// Open returns New(workDir, opts...) sharing m, so one memory serves a store per rig.
func (m *SQLRefusalMemory) Open(workDir string, opts ...Option) *Beads {
	return New(workDir, append(append([]Option(nil), opts...), WithSQLRefusalMemory(m))...)
}

// WithEnv starts every call from env instead of the process environment;
// the pinning and access-mode variables are applied on top as usual. The
// daemon passes its routing environment this way. A nil env keeps the
// process environment.
func WithEnv(env []string) Option {
	return func(f *beadsFields) {
		if env != nil {
			f.baseEnv = append([]string{}, env...)
		}
	}
}

// WithActor runs every bd call as actor (BD_ACTOR), whatever the environment
// says, so bd records it as the author of comments and the creator of issues.
// An empty actor keeps the environment's.
func WithActor(actor string) Option {
	return func(f *beadsFields) { f.actor = actor }
}

// WithCallContext parents every bd call's deadline on ctx, so a caller with
// its own budget (the startup handshake, a doctor check) spends that budget
// instead of the seam's subprocess budget. A nil ctx keeps the subprocess
// budget alone. A call the budget kills is an ErrUnavailable failure that
// carries context.DeadlineExceeded, as a subprocess deadline kill is; only a
// read that consults the database classifies the kill as the store not
// answering (SchemaLevel, ErrStoreUnavailable).
func WithCallContext(ctx context.Context) Option {
	return func(f *beadsFields) { f.callCtx = ctx }
}

// WithCallObserver runs observe once before each bd subprocess the wrapper
// starts. It is how the spec dispatcher counts the bd calls a sling step
// spends on its trace: every store the step opens carries the same observer,
// and the observer adds one to the trace of the call in flight. The wrappers
// derived from b (ActingAs, ForAgentBead, and the per-ID stores) keep it, and
// so does a plain wrapper's WithTimeout or WithProcessGroup copy. A nil
// observe counts nothing, which is what every wrapper that is not counting
// passes. The --allow-stale capability probe is not counted: it asks what the
// bd binary accepts before a call is built, and a call it enables is.
func WithCallObserver(observe func()) Option {
	if observe == nil {
		return func(*beadsFields) {}
	}
	return func(f *beadsFields) { f.observe = observe }
}

// WithRunner runs every bd call through run instead of starting a bd process.
// args is the argv after "bd" and the runner answers with bd's stdout and
// stderr; an error that carries an exit status implements
// interface{ ExitCode() int }, as *exec.ExitError does. A nil run keeps the
// real bd. A caller outside this package injects one to drive the parsers and
// the failure classifiers against bd's answers without a bd.
func WithRunner(run func(ctx context.Context, args []string) (stdout, stderr []byte, err error)) Option {
	if run == nil {
		return func(*beadsFields) {}
	}
	return WithDirRunner(func(ctx context.Context, _ string, args []string) ([]byte, []byte, error) {
		return run(ctx, args)
	})
}

// WithDirRunner is WithRunner that also receives the directory bd would run in:
// the call's own working directory, the one bd's process would be started with.
// A test that asserts the scope of a bd call reads it here, not from the store
// factory's argument, which is only what the store was asked to open.
func WithDirRunner(run func(ctx context.Context, dir string, args []string) (stdout, stderr []byte, err error)) Option {
	return func(f *beadsFields) {
		if run == nil {
			return
		}
		f.exec = func(ctx context.Context, c bdCall) ([]byte, []byte, error) {
			return run(ctx, c.dir, c.args)
		}
	}
}

// WithEnvRunner is WithDirRunner that also receives the environment bd would be
// started with, after the pinning and Dolt endpoint variables are applied. A
// test that asserts which endpoint a bd call dials reads it here.
func WithEnvRunner(run func(ctx context.Context, dir string, env, args []string) (stdout, stderr []byte, err error)) Option {
	return func(f *beadsFields) {
		if run == nil {
			return
		}
		f.exec = func(ctx context.Context, c bdCall) ([]byte, []byte, error) {
			return run(ctx, c.dir, c.env, c.args)
		}
	}
}

// ActingAs returns a copy of b whose bd calls run as actor (WithActor),
// including the wrappers derived from it. An empty actor returns b.
func (b *Beads) ActingAs(actor string) *Beads {
	if actor == "" {
		return b
	}
	c := newBeads(beadsFields{
		workDir:      b.workDir,
		beadsDir:     b.beadsDir,
		isolated:     b.isolated,
		serverPort:   b.serverPort,
		townRoot:     b.getTownRoot(),
		noRoute:      b.noRoute,
		agentScope:   b.agentScope,
		exec:         b.exec,
		bin:          b.bin,
		baseEnv:      b.baseEnv,
		actor:        actor,
		observe:      b.observe,
		budget:       b.budget,
		bondRootOnly: b.bondRootOnly,
		sqlRefusals:  b.sqlRefusals,
		trackerOpen:  b.trackerOpen,
	})
	c.plain, c.plainEnv, c.plainTimeout, c.plainGroup = b.plain, b.plainEnv, b.plainTimeout, b.plainGroup
	c.accessMode = b.accessMode
	return c
}

// withActor sets BD_ACTOR in env to the wrapper's actor, when it has one.
func (b *Beads) withActor(env []string) []string {
	if b.actor == "" {
		return env
	}
	if env == nil {
		env = os.Environ()
	}
	return append(StripEnvKey(env, "BD_ACTOR"), "BD_ACTOR="+b.actor)
}

func applyOptions(f beadsFields, opts []Option) beadsFields {
	for _, o := range opts {
		o(&f)
	}
	return f
}

// newBeads is the single composite-literal construction point for *Beads.
func newBeads(f beadsFields) *Beads {
	refuseLiveTownPath("beads client workDir", f.workDir)
	refuseLiveTownPath("beads client beadsDir", f.beadsDir)
	return &Beads{
		workDir:      f.workDir,
		beadsDir:     f.beadsDir,
		isolated:     f.isolated,
		serverPort:   f.serverPort,
		townRoot:     f.townRoot,
		noRoute:      f.noRoute,
		agentScope:   f.agentScope,
		exec:         f.exec,
		bin:          f.bin,
		baseEnv:      f.baseEnv,
		actor:        f.actor,
		callCtx:      f.callCtx,
		observe:      f.observe,
		budget:       f.budget,
		bondRootOnly: f.bondRootOnly,
		sqlRefusals:  f.sqlRefusals,
		trackerOpen:  f.trackerOpen,
	}
}

// New creates a new Beads wrapper for the given directory.
func New(workDir string, opts ...Option) *Beads {
	return newBeads(applyOptions(beadsFields{workDir: workDir}, opts))
}

// NewIsolated creates a Beads wrapper for test isolation.
// This suppresses inherited beads env vars (BD_ACTOR, BEADS_DB) to prevent
// tests from accidentally routing to production databases.
func NewIsolated(workDir string) *Beads {
	return newBeads(beadsFields{workDir: workDir, isolated: true})
}

// NewIsolatedWithPort creates a Beads wrapper for test isolation that targets
// a specific Dolt server port. InitForTest passes --server-port to bd init,
// and all commands get GT_DOLT_PORT in their environment. This prevents tests
// from creating databases on the production Dolt server (port 3307).
func NewIsolatedWithPort(workDir string, serverPort int) *Beads {
	return newBeads(beadsFields{workDir: workDir, isolated: true, serverPort: serverPort})
}

// NewWithBeadsDir creates a Beads wrapper with an explicit BEADS_DIR.
// This is needed when running from a polecat worktree but accessing town-level beads.
// opts apply as in New; WithEnv sets the environment bd calls start from.
func NewWithBeadsDir(workDir, beadsDir string, opts ...Option) *Beads {
	return newBeads(applyOptions(beadsFields{workDir: workDir, beadsDir: beadsDir}, opts))
}

// NewRigLocal creates a Beads wrapper pinned to workDir's own database.
// Both prefix routing and agent-bead re-rooting/dual-scope resolution are
// disabled: creates, shows, and updates operate on this database even for
// IDs that would normally route elsewhere.
//
// Use this when the target database is the point of the operation — e.g.
// doctor fixes that must create rig-LOCAL agent beads in a specific database
// (gt-abj, gt-8po), regardless of what routing or dual-scope resolution
// would pick.
func NewRigLocal(workDir string) *Beads {
	return newBeads(beadsFields{workDir: workDir, noRoute: true})
}

// NewPinned is NewRigLocal for a resolved beads directory: bd runs from
// beadsDir's parent with BEADS_DIR=beadsDir, no ID routes elsewhere, and
// each call is read-only or an auto-committed mutation by its argv. Use it
// for callers that already hold the directory.
func NewPinned(beadsDir string, opts ...Option) *Beads {
	b := newBeads(applyOptions(beadsFields{workDir: filepath.Dir(beadsDir), beadsDir: beadsDir, noRoute: true}, opts))
	b.accessMode = true
	return b
}

// ForAgentBead returns a Beads wrapper suitable for operating on agent beads.
//
// Agent beads (labeled gt:agent) live RIG-LOCAL: rig-prefixed agent IDs
// (e.g. "gt-gastown-polecat-furiosa") belong in their rig's database and
// hq-prefixed global agents (deacon, dogs) in the town database.
//
// Per-ID operations (Show, Update, and the agent-bead helpers) resolve each
// ID to its canonical prefix-routed database and nowhere else: there is no
// town fallback for rig-prefixed IDs (gt-a6g completed the gt-8we migration).
// List-style operations run against the
// wrapper's own database, so a wrapper built from a rig lists that rig's
// agents and one built from the town root lists town agents.
//
// If the wrapper is already pinned or agent-scoped, returns it unchanged.
func (b *Beads) ForAgentBead() *Beads {
	if b.noRoute || b.agentScope {
		return b
	}
	return newBeads(beadsFields{
		workDir:      b.workDir,
		beadsDir:     b.beadsDir,
		isolated:     b.isolated,
		serverPort:   b.serverPort,
		townRoot:     b.getTownRoot(),
		agentScope:   true,
		exec:         b.exec,
		bin:          b.bin,
		baseEnv:      b.baseEnv,
		actor:        b.actor,
		observe:      b.observe,
		bondRootOnly: b.bondRootOnly,
		trackerOpen:  b.trackerOpen,
	})
}

// safeWorkDirForBeadsDir returns a subprocess cwd for beadsDir: its parent
// directory when that exists locally, otherwise the enclosing Gas Town root
// (which always exists).
//
// The subprocess cwd only needs to exist — BEADS_DIR is always passed
// explicitly to bd (see getResolvedBeadsDir), so the cwd never determines
// which database bd operates on. beadsDir's parent is a routed rig
// directory that need not exist (e.g. an aliased rig never checked out
// locally); chdir-ing into a missing directory fails the whole exec with an
// opaque "fork/exec: no such file or directory" (gt-3vh2).
//
// Every wrapper pinned to a routed beadsDir (pinnedToBeadsDir, forIssueID)
// must go through this shared helper rather than re-deriving workDir with
// its own filepath.Dir(beadsDir) — that hand-rolled-copy pattern is exactly
// how gt-3vh2's fix (in pinnedToBeadsDir) left forIssueID's identical bug
// unfixed as gt-9i6z.
func (b *Beads) safeWorkDirForBeadsDir(beadsDir string) string {
	workDir := filepath.Dir(beadsDir)
	if _, err := os.Stat(workDir); err != nil {
		if townRoot := b.getTownRoot(); townRoot != "" {
			workDir = townRoot
		}
	}
	return workDir
}

// pinnedToBeadsDir returns a copy of b pinned (noRoute) to the given beads
// directory, preserving isolation/port settings.
func (b *Beads) pinnedToBeadsDir(beadsDir string) *Beads {
	return newBeads(beadsFields{
		workDir:      b.safeWorkDirForBeadsDir(beadsDir),
		beadsDir:     beadsDir,
		isolated:     b.isolated,
		serverPort:   b.serverPort,
		townRoot:     b.getTownRoot(),
		noRoute:      true,
		exec:         b.exec,
		bin:          b.bin,
		baseEnv:      b.baseEnv,
		actor:        b.actor,
		observe:      b.observe,
		bondRootOnly: b.bondRootOnly,
		trackerOpen:  b.trackerOpen,
	})
}

// agentBeadCanonicalDir returns the beads directory where an agent bead with
// this ID canonically lives: the database its prefix routes to (rig-local
// for rig agents, town for hq- global agents). Empty when no town root.
func (b *Beads) agentBeadCanonicalDir(id string) string {
	townRoot := b.getTownRoot()
	if townRoot == "" {
		return ""
	}
	return ResolveBeadsDirForID(GetTownBeadsPath(townRoot), id)
}

// resolveAgentBead returns a wrapper pinned to the canonical database for
// this agent bead ID: the database its prefix routes to (rig-local for rig
// agents, town for hq- agents). No existence probe and no town fallback: a
// rig-prefixed ID whose rig row is missing is simply not found there.
// Pinned wrappers are returned unchanged, and so is b when no town root is
// found.
func (b *Beads) resolveAgentBead(id string) *Beads {
	if b.noRoute {
		return b
	}
	dir := b.agentBeadCanonicalDir(id)
	if dir == "" {
		return b
	}
	return b.pinnedToBeadsDir(dir)
}

// getActor returns the BD_ACTOR value for this context.
// Returns empty string when in isolated mode (tests) to prevent
// inherited actors from routing to production databases.
func (b *Beads) getActor() string {
	if b.isolated {
		return ""
	}
	if b.actor != "" {
		return b.actor
	}
	return os.Getenv("BD_ACTOR")
}

// storeAuthor is the name a comment on the tracker store is recorded under: the
// wrapper's actor, else BD_ACTOR in the environment its bd calls start from
// (buildRunEnv, so isolated mode names none), else "". The first BD_ACTOR
// entry wins, as the bd gateway reads it.
func (b *Beads) storeAuthor() string {
	if b.actor != "" {
		return b.actor
	}
	for _, kv := range b.buildRunEnv() {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "BD_ACTOR" {
			return v
		}
	}
	return ""
}

// getTownRoot returns the Gas Town root directory, using lazy caching.
// The town root is found by walking up from workDir looking for mayor/town.json.
// Returns empty string if not in a Gas Town project.
// Thread-safe: uses sync.Once to prevent races on concurrent access.
func (b *Beads) getTownRoot() string {
	b.townRootOnce.Do(func() {
		b.townRoot = FindTownRoot(b.workDir)
	})
	return b.townRoot
}

// refuseLiveTownPath refuses a path inside the live town the hermetic harness
// forbids, so an in-process test cannot open production beads — and the
// production Dolt server behind them — through the beads client (gt-dr664).
// Under a test binary this panics at the call site; a gt/bd subprocess keeps
// going, since refusing to crash is the only thing it can do with the error.
func refuseLiveTownPath(what, dir string) {
	if err := workspace.RefuseForbiddenRoot(what, dir); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
}

// getResolvedBeadsDir returns the beads directory this wrapper is operating on.
// This follows any redirects and returns the actual beads directory path.
func (b *Beads) getResolvedBeadsDir() string {
	if b.beadsDir != "" {
		dir := ResolveBeadsDir(b.beadsDir)
		refuseLiveTownPath("beads client beadsDir", dir)
		return dir
	}
	dir := ResolveBeadsDir(b.workDir)
	refuseLiveTownPath("beads client workDir", dir)
	return dir
}

// targetBeadsDirForCreate returns the database a create operation should use.
// Rig is authoritative for MR/conflict-task creates; otherwise parent-prefixed
// children should land beside their parent so bd can resolve the relationship.
func (b *Beads) targetBeadsDirForCreate(opts CreateOptions) (string, error) {
	fallback := b.getResolvedBeadsDir()
	townRoot := b.getTownRoot()

	if opts.Rig != "" {
		if targetDir, ok := ResolveRepoAliasBeadsDirForCreate(townRoot, opts.Rig); ok {
			if opts.Rig != "hq" && opts.Rig != "town" {
				// A workspace this town does not hold (a sandbox seat's
				// skeleton carries the seat's rig alone) is still the rig
				// route's address, and the create is pinned to the database
				// the registry names for it. Writing config.yaml into it
				// would create that workspace here, outside the target
				// database, so config is ensured only where it exists
				// (gt-dmtmv).
				if err := ensureCreateConfigYAML(targetDir, townRoot, opts.Rig); err != nil {
					return "", err
				}
			}
			return targetDir, nil
		}
		return "", fmt.Errorf("unknown repo/rig alias %q", opts.Rig)
	}

	if opts.Parent != "" {
		return ResolveRoutingTarget(townRoot, opts.Parent, fallback), nil
	}

	return fallback, nil
}

// ensureCreateConfigYAML makes sure the rig workspace bd is about to be pinned
// to carries a config.yaml, without creating the workspace. A directory that is
// absent is left absent: the create is addressed by the route and the registry's
// database name, and a directory written here would sit outside that database.
// Any other stat failure is returned, since a workspace that cannot be inspected
// is not one to write into.
func ensureCreateConfigYAML(targetDir, townRoot, rig string) error {
	info, err := os.Stat(targetDir)
	switch {
	case err == nil && info.IsDir():
		prefix := GetPrefixForRig(townRoot, rig)
		if err := EnsureConfigYAML(targetDir, prefix); err != nil {
			return fmt.Errorf("ensuring beads config for rig %q: %w", rig, err)
		}
		return nil
	case err == nil:
		return fmt.Errorf("beads workspace for rig %q is not a directory: %s", rig, targetDir)
	case os.IsNotExist(err):
		return nil
	default:
		return fmt.Errorf("inspecting beads workspace for rig %q: %w", rig, err)
	}
}

// forIssueID returns a Beads wrapper bound to the correct beads directory for
// the given issue ID. This is needed for cross-rig write operations that use an
// ID to determine the owning database.
//
// When noRoute is set, routing is skipped: the wrapper is returned unchanged.
// Agent-scoped wrappers (see ForAgentBead) resolve to the canonical
// prefix-routed database only — no town fallback.
func (b *Beads) forIssueID(id string) *Beads {
	if b.noRoute {
		return b
	}
	if b.agentScope {
		return b.resolveAgentBead(id)
	}
	resolved := ResolveBeadsDirForID(b.getResolvedBeadsDir(), id)
	if resolved == "" || resolved == b.getResolvedBeadsDir() {
		return b
	}
	return newBeads(beadsFields{
		workDir:      b.safeWorkDirForBeadsDir(resolved),
		beadsDir:     resolved,
		isolated:     b.isolated,
		serverPort:   b.serverPort,
		townRoot:     b.getTownRoot(),
		noRoute:      true,
		exec:         b.exec,
		bin:          b.bin,
		baseEnv:      b.baseEnv,
		actor:        b.actor,
		observe:      b.observe,
		bondRootOnly: b.bondRootOnly,
		trackerOpen:  b.trackerOpen,
	})
}

// InitForTest initializes a new beads database in b's working directory for a
// test harness. It is a free function rather than a *Beads method because no
// production code initializes a database this way: the town's own init paths go
// through InitDatabase, and the *Beads method set is the seam plus its engine
// verbs (beadsfake.TestBeadsMethodSetIsClientAdminAndEngine).
//
// This uses the same environment isolation as other commands.
// If ServerPort is set (via NewIsolatedWithPort), passes --server-port to bd init
// so the database is created on the test Dolt server.
//
// Test-isolation callers (serverPort > 0) share ONE Dolt container across many
// t.TempDir() projects (see testutil.RequireDoltContainer). Each project mints
// its own project_id on init; fork bd's identity guard refuses a project_id
// that doesn't match whatever was already recorded for the target database
// (gt-uq28). Without an explicit --database, bd derives the database name from
// --prefix, so every "gt"-prefixed test collided on the same database and only
// the first init on the shared container ever succeeded. Routing each isolated
// init to its own randomly named database sidesteps the guard entirely: every
// test gets a fresh database with no prior identity to conflict with, while
// still reusing the one shared container (see the testdb_/doctest_ naming
// convention orphan-cleanup already recognizes in jsonl_git_backup.go).
//
// A retried init gets a freshly minted name too, and the workspace the failed
// attempt wrote into cleared, because a half-written .beads answers as a legacy
// one (bdInitRetryReset, gt-o8i9f).
//
// Against the test container an init first takes one of this process's init
// slots (AcquireTestContainerInitSlot), so a package's parallel tests cannot
// all migrate a fresh database on the one shared server at once (gt-elvf4).
func InitForTest(b *Beads, prefix string) error {
	args := []string{"init"}
	if prefix != "" {
		args = append(args, "--prefix", prefix)
	}
	args = append(args, "--quiet")
	if b.serverPort > 0 {
		name, err := testDatabaseFor(b.serverPort, b.workDir)
		if err != nil {
			return err
		}
		args = append(args, "--database", name, "--server", "--server-port", fmt.Sprintf("%d", b.serverPort))
	}
	if b.targetsTestDoltContainer() {
		// One slot for the whole init, retries included: b.run reaches
		// runBdWithRetry, whose gt-o8i9f loop re-mints and re-runs inside
		// this one acquisition (gt-elvf4). InitForTest has no context, so the wait
		// is bounded by testContainerInitSlotWait.
		ctx, cancel := context.WithTimeout(context.Background(), testContainerInitSlotWait)
		release, err := AcquireTestContainerInitSlot(ctx)
		cancel()
		if err != nil {
			return err
		}
		defer release()
	}
	_, err := b.run(args...)
	return err
}

// testDatabasePrefix is the prefix on the throwaway database names an isolated
// test init (InitForTest) mints on the shared test Dolt container. Orphan
// cleanup already recognizes it as test-database cruft
// (internal/daemon/jsonl_git_backup.go, gt dolt cleanup), and the container
// retry reads it back off argv to scope the schema-era class to databases whose
// name cannot pre-exist (bdInitOnTestDatabase, gt-w4sxk).
const testDatabasePrefix = testdb.MintPrefix

// testDatabaseName generates a unique database name for an isolated test init.
func testDatabaseName() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand failure is effectively unreachable; fall back to a
		// timestamp so the init still gets a database name.
		return fmt.Sprintf("%s%x", testDatabasePrefix, time.Now().UnixNano())
	}
	return testDatabasePrefix + hex.EncodeToString(buf[:])
}

// testDatabaseSource, when set, hands isolated test inits a database that
// already exists on the shared test Dolt container (testutil's pool, created
// before any test runs). A CREATE DATABASE issued while other tests are
// running fails their information_schema reads and savepoints on the same
// server ("could not resolve initial root for database X/"), which is what
// broke concurrent bd inits there; taking pre-created databases leaves the
// catalog unchanged for the whole test run. ownerDir is the directory bd init
// runs in: the pool lends the database until that directory, a test's, is
// gone. It returns "" for a port that is not the pool's container.
var testDatabaseSource atomic.Pointer[func(port int, ownerDir string) (string, error)]

// SetTestDatabaseSource installs the source isolated test inits take their
// database from (see testDatabaseSource). Only a test binary may set it; nil
// removes it.
func SetTestDatabaseSource(fn func(port int, ownerDir string) (string, error)) {
	if !testing.Testing() {
		return
	}
	if fn == nil {
		testDatabaseSource.Store(nil)
		return
	}
	testDatabaseSource.Store(&fn)
}

// testDatabaseFor returns the database an isolated init in ownerDir against
// port uses: one from testDatabaseSource when it serves that port, else a
// freshly minted testdb_ name bd init will create.
func testDatabaseFor(port int, ownerDir string) (string, error) {
	if src := testDatabaseSource.Load(); src != nil {
		name, err := (*src)(port, ownerDir)
		if err != nil {
			return "", fmt.Errorf("test database for port %d: %w", port, err)
		}
		if name != "" {
			return name, nil
		}
	}
	return testDatabaseName(), nil
}

// bdSubprocessTimeout caps how long a single bd subprocess may run before
// being killed. Without this, bd can block indefinitely waiting on a slow
// Dolt server (e.g. paging from swap under memory pressure), and macOS
// Jetsam may SIGKILL the orphaned bd process before it ever returns.
// 60s is large enough to cover normal slow-path retries (Dolt MySQL client
// retries up to 30s) but short enough to fail fast and surface to callers.
// Override via operational.session.bd_subprocess_timeout (gt-y3pgh.2.6).
// Investigation: dc-1pq8 (forensic report 2026-05-02).
const bdSubprocessTimeout = 60 * time.Second

// bdInitSubprocessTimeout is the budget for `bd init`. Init mints a database
// and installs integrations before it returns, rather than serving one query,
// so the steady-state 60s left no headroom on a loaded host: an init killed
// against a contended shared Dolt container was reported as whatever warning
// bd had emitted first, never as a timeout (gt-824d). Measured against one
// container: 11s idle, 39s at eight concurrent inits. Five minutes is sized
// for the gate-load multiple, because a false red gate costs more than
// waiting out a wedged init.
const bdInitSubprocessTimeout = 5 * time.Minute

// sessionThresholdsCache memoizes LoadOperationalConfig per town root:
// subprocessTimeout runs on every bd call, so re-reading settings/config.json
// there would put a file read on the hot path. It is never invalidated — the
// town reads config once per process (gt-y3pgh: no hot reload, no watchers) —
// and keyed by root so a process that touches two towns (a fixture town in
// tests) resolves each correctly.
var (
	sessionThresholdsMu    sync.Mutex
	sessionThresholdsCache = map[string]*config.SessionThresholds{}
)

// sessionThresholdsFor returns the operational.session thresholds of townRoot,
// loaded at most once per town per process. nil when townRoot is empty — the
// caller is not in a town — so the compiled-in budgets apply.
func sessionThresholdsFor(townRoot string) *config.SessionThresholds {
	if townRoot == "" {
		return nil
	}
	sessionThresholdsMu.Lock()
	defer sessionThresholdsMu.Unlock()
	if s, ok := sessionThresholdsCache[townRoot]; ok {
		return s
	}
	s := config.LoadOperationalConfig(townRoot).GetSessionConfig()
	sessionThresholdsCache[townRoot] = s
	return s
}

// CommandTimeoutFor returns the budget for a bd command that a caller runs
// through its own exec wiring (gt tail's journal probe) rather than through
// this package's run paths, so that command shares the town's budget instead
// of inventing a second, drifting constant. It reads the town above dir: a
// blanket bd_subprocess_timeout when the operator set one, else
// bd_command_timeout (default constants.BdCommandTimeout, 30s). Not being in a
// town means the default.
func CommandTimeoutFor(dir string) time.Duration {
	session := sessionThresholdsFor(FindTownRoot(dir))
	if d := session.BdSubprocessTimeoutD(); d > 0 {
		return d
	}
	return session.BdCommandTimeoutD()
}

// subprocessTimeoutFor returns the subprocess budget for one bd command. args
// is the caller's argv before --allow-stale/--flat injection, so args[0] is
// the command word; session is the town's operational.session thresholds (nil
// outside a town); testContainer is whether the call targets testutil's
// ephemeral Dolt container (targetsTestDoltContainer). An explicit
// operational.session.bd_subprocess_timeout wins over every per-command budget
// — it replaced the retired env override of the same name (gt-y3pgh.2.6) — so an
// operator can shorten a slow command without waiting it out; after it, init
// keeps the init budget wherever it runs, other test-container calls get the
// container budget (gt-elvf4), and everything else gets the steady-state 60s.
func subprocessTimeoutFor(args []string, session *config.SessionThresholds, testContainer bool) time.Duration {
	if d := session.BdSubprocessTimeoutD(); d > 0 {
		return d
	}
	if len(args) > 0 && args[0] == "init" {
		return bdInitSubprocessTimeout
	}
	if testContainer {
		return bdContainerSubprocessTimeout
	}
	return bdSubprocessTimeout
}

// subprocessTimeout is subprocessTimeoutFor for this wrapper's target.
func (b *Beads) subprocessTimeout(args []string) time.Duration {
	if b.budget > 0 {
		return b.budget
	}
	return subprocessTimeoutFor(args, sessionThresholdsFor(b.getTownRoot()), b.targetsTestDoltContainer())
}

// SubprocessFailureError names the cause of a bd failure that the exec error
// hides. A subprocess killed at its deadline reports "signal: killed", which
// reads as a crash, and wrapError prefers bd's stderr over it — together those
// turned a 60s timeout into an unexplained bd warning (gt-824d). Callers that
// run bd through their own exec wiring, rather than through this package's run
// paths, wrap their error with it so a timeout names itself.
//
// A process that exited with a status answered, whatever the caller's deadline
// did meanwhile: its error is kept, so bd's own answer (a schema-ahead exit,
// say) reaches the classifier instead of being restamped as a deadline kill
// because the deadline had passed by the time the answer was read (gt-p0ha3).
// Only a call the deadline ended — killed by it, or never started — carries
// the timeout, which is the "signal: killed" gt-824d is about. When the killed
// process left its CPU times, the timeout names them to tell busy from waiting (gt-fjx7fm).
func SubprocessFailureError(ctx context.Context, timeout time.Duration, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && exitCodeOf(err) < 0 {
		if cpu, ok := killedCPU(err); ok {
			return fmt.Errorf("timed out after %s (bd used %s of CPU): %w", timeout, cpu.Round(10*time.Millisecond), context.DeadlineExceeded)
		}
		return fmt.Errorf("timed out after %s: %w", timeout, context.DeadlineExceeded)
	}
	return err
}

// killedCPU adds the UserTime and SystemTime an error exposes (*exec.ExitError through its ProcessState).
// A nil ProcessState answers false first: UserTime and SystemTime would panic on it.
func killedCPU(err error) (time.Duration, bool) {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ProcessState == nil {
		return 0, false
	}
	var cpu interface {
		UserTime() time.Duration
		SystemTime() time.Duration
	}
	if !errors.As(err, &cpu) {
		return 0, false
	}
	return cpu.UserTime() + cpu.SystemTime(), true
}

// newBDCmd builds a bd subprocess with the wiring every run path shares: bd on
// PATH, a detached process group, the caller's working directory and
// environment, and captured stdout/stderr. stdinData, when
// non-nil, is piped to bd's stdin.
//
// Building the command in one place keeps the pinned (run/runWithStdin) and
// routed (runWithRouting) paths from drifting — notably so both get --flat
// handling, since bd v0.59+ ignores --json on "list" without it.
func newBDCmd(ctx context.Context, bin, workDir string, env []string, stdinData []byte, args []string, stdout, stderr *bytes.Buffer) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bdBinary(bin), args...) //nolint:gosec // G204: bd is a trusted internal tool
	util.SetDetachedProcessGroup(cmd)
	cmd.Dir = workDir
	cmd.Env = append([]string{}, env...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if stdinData != nil {
		cmd.Stdin = bytes.NewReader(stdinData)
	}
	return cmd
}

// run executes a bd command and returns stdout.
func (b *Beads) run(args ...string) ([]byte, error) {
	return b.runWithStdin(nil, args...)
}

// runWithStdin executes a bd command, optionally piping stdinData to bd's stdin.
// When stdinData is nil, behaves identically to run. Use this for flags like
// --body-file=- that read multi-line content from stdin (avoids embedding
// newlines in --description, which bd 1.0.3+ rejects).
func (b *Beads) runWithStdin(stdinData []byte, args ...string) ([]byte, error) {
	return b.runWithStdinCtx(nil, stdinData, args...)
}

// runWithStdinCtx is runWithStdin with a per-call context: a non-nil ctx
// bounds the subprocess deadline alongside the wrapper's (WithCallContext)
// budget, and the earlier of the two ends the call.
func (b *Beads) runWithStdinCtx(ctx context.Context, stdinData []byte, args ...string) ([]byte, error) {
	args, runEnv := b.pinnedArgsAndEnv(args)

	out, err := b.runBdWithRetry(ctx, stdinData, runEnv, args)
	if err != nil {
		return out, err
	}
	// buildRunEnv carries BD_MACHINE=1, so bd answered in the envelope; every
	// caller of run parses the payload it printed before machine mode. A
	// machine-exempt verb (bd sql) answers in the plain wrapper instead, which
	// LegacyPayload reads too.
	return LegacyPayload(args, out), nil
}

// runOnceCtx is runWithStdinCtx for a call that must not be retried: outside
// the retry loop, a transient failure is the answer. Only a non-idempotent
// write belongs here — a retry after a connection lost mid-command can apply
// the write a second time, so an ambiguous failure is reported instead,
// leaving the caller to decide whether to write again. Every caller appends a
// sample row and parses no output, so the call returns the error alone.
func (b *Beads) runOnceCtx(ctx context.Context, stdinData []byte, args ...string) error {
	args, runEnv := b.pinnedArgsAndEnv(args)

	var err error
	if b.plain {
		_, err = b.runPlain(ctx, stdinData, args)
	} else {
		_, err = b.runBdOnce(ctx, stdinData, runEnv, args)
	}
	if err != nil {
		return b.explainPause(err)
	}
	return nil
}

// pinnedArgsAndEnv returns args with the injections every pinned call gets and
// the environment it runs under, one place so the retried, once-only and
// per-call-context paths cannot drift.
func (b *Beads) pinnedArgsAndEnv(args []string) ([]string, []string) {
	// bd v0.59+ requires --flat for --json to produce JSON output on "list" commands.
	// Without --flat, bd list --json silently returns human-readable tree format,
	// causing all JSON parsing to fail. Inject --flat before --allow-stale prepend
	// (which changes args[0] from "list" to "--allow-stale").
	args = InjectFlatForListJSON(args)

	// Always explicitly set BEADS_DIR to prevent inherited env vars from
	// causing prefix mismatches. Use explicit beadsDir if set, otherwise
	// resolve from working directory.
	beadsDir := b.getResolvedBeadsDir()
	runEnv := append(b.buildRunEnv(), "BEADS_DIR="+beadsDir)
	if machineExempt(args) {
		runEnv = WithoutMachineEnv(runEnv)
	}
	runEnv = b.applyAccessMode(runEnv, args)
	runEnv = applyNewDatabaseOptIn(runEnv, args)
	return args, runEnv
}

// applyAccessMode forces the Dolt auto-commit and read-only env a pinned
// wrapper's contract promises for args: read-only verbs run with
// BD_READONLY=true, every other verb with BD_DOLT_AUTO_COMMIT=on, whatever
// the process env says. A wrapper without accessMode keeps env as given.
func (b *Beads) applyAccessMode(env []string, args []string) []string {
	if !b.accessMode {
		return env
	}
	if ArgsAreReadOnly(args) {
		return forceBDReadOnly(env)
	}
	return forceBDMutation(env)
}

// allowNewDatabaseEnv is the opt-in bd requires before it creates a database
// on a server that already carries databases (be-d4v). gt sends the
// environment form rather than --allow-new-database so a bd from before the
// flag keeps working.
const allowNewDatabaseEnv = "BD_ALLOW_NEW_DATABASE"

// applyNewDatabaseOptIn adds the new-database opt-in to the environment of a
// bd init call, the only verb that creates a database. gt initializes
// databases on purpose — gt install, gt rig add, a workspace bd never finished
// — and one that refuses the create breaks all three (be-d4v). args is argv
// before the --allow-stale/--flat injection, so args[0] is the command word.
// An inherited value is stripped the way withDatabaseTarget strips an inherited
// database selector: two entries for one key leave bd reading whichever its
// getenv reaches first, so the opt-in gt sent is not reliably the one bd sees.
func applyNewDatabaseOptIn(env []string, args []string) []string {
	if len(args) == 0 || args[0] != "init" {
		return env
	}
	return append(StripEnvKey(env, allowNewDatabaseEnv), allowNewDatabaseEnv+"=1")
}

// runMachine runs one bd call in machine mode (BD_MACHINE=1): a failure exits
// with bd's typed status and leaves the error envelope on stdout, which
// machineErrorOf reads. Only callers that ignore stdout on success, or parse
// the envelope, may use it: machine mode wraps every payload.
func (b *Beads) runMachine(args ...string) ([]byte, error) {
	beadsDir := b.getResolvedBeadsDir()
	runEnv := append(b.buildRunEnv(), "BEADS_DIR="+beadsDir, "BD_MACHINE=1")
	runEnv = b.applyAccessMode(runEnv, args)
	return b.runBdWithRetry(nil, nil, runEnv, args)
}

// runReadyCLI executes a bd ready --json invocation with BD_JSON_ENVELOPE=1
// set, so bd's paginated-ready branch (cmd/bd/output.go
// outputJSONWithPagination) answers with the schema_version/data/pagination
// envelope parseReadyOutput expects instead of a bare array. Scoped to
// Ready/ReadyDispatchable, the only callers that parse that envelope: the
// other ~14 json.Unmarshal call sites sharing buildRunEnv (List, Show,
// Blocked, Comments, Create, Update, Close, ...) expect a bare array/object,
// and bd is only documented to wrap the ready endpoint, so setting the env
// var on every invocation gambled on an unverified hypothesis about an
// external binary (gt-m7pq).
func (b *Beads) runReadyCLI(args ...string) ([]byte, error) {
	args = InjectFlatForListJSON(args)
	beadsDir := b.getResolvedBeadsDir()
	runEnv := append(b.buildRunEnv(), "BEADS_DIR="+beadsDir, "BD_JSON_ENVELOPE=1")
	// A pinned wrapper's ready read is read-only: force BD_READONLY so it
	// cannot ride another process's auto-commit mode, the way every other
	// pinned call does (applyAccessMode).
	runEnv = b.applyAccessMode(runEnv, args)
	return b.runBdWithRetry(nil, nil, runEnv, args)
}

// callParent returns the context that bounds one bd call when a per-call ctx
// (the ctx a method took) and the wrapper's own budget (WithCallContext) are
// both set. The call ends when either does: the deadline is the earlier of the
// two, so the timeout an error names is the budget that really ran out, and a
// cancellation on the later one still cancels the call.
//
// One nil argument is the other budget as it is, and both nil is
// context.Background(). The returned stop must be called when the call ends.
func callParent(callCtx, wrapperCtx context.Context) (context.Context, context.CancelFunc) {
	switch {
	case callCtx == nil && wrapperCtx == nil:
		return context.Background(), func() {}
	case callCtx == nil:
		return wrapperCtx, func() {}
	case wrapperCtx == nil:
		return callCtx, func() {}
	}
	parent, other := callCtx, wrapperCtx
	parentDeadline, parentBounded := parent.Deadline()
	if otherDeadline, otherBounded := other.Deadline(); otherBounded && (!parentBounded || otherDeadline.Before(parentDeadline)) {
		parent, other = other, parent
	}
	ctx, cancel := context.WithCancel(parent)
	// An ended budget ends the call before bd starts. AfterFunc alone cancels
	// from its own goroutine, which can land after the subprocess was launched.
	if other.Err() != nil {
		cancel()
	}
	stopOther := context.AfterFunc(other, cancel)
	return ctx, func() {
		stopOther()
		cancel()
	}
}

// callNow is the clock runBdOnce reads around each bd subprocess. It is a
// variable so a test can set one call's duration instead of measuring it
// (gt-aibxst).
var callNow = time.Now

// bdSubprocessStarted reports whether the call got as far as launching bd: a
// binary the OS could not find, or could not fork, ran no process.
func bdSubprocessStarted(err error) bool {
	var lookupErr *exec.Error
	if errors.As(err, &lookupErr) {
		return false
	}
	var startErr *os.PathError
	return !(errors.As(err, &startErr) && startErr.Op == "fork/exec")
}

// runBdOnce executes exactly one bd subprocess and is where every pinned and
// routed call ends up. runBdWithRetry owns the attempt loop; keeping a single
// attempt here keeps the --flat handling per invocation.
func (b *Beads) runBdOnce(callCtx context.Context, stdinData []byte, runEnv []string, args []string) ([]byte, error) {
	var stdout, stderr bytes.Buffer

	// Conditionally use --allow-stale to prevent failures when db is temporarily stale
	// (e.g., after daemon is killed during shutdown). Only if bd supports it.
	fullArgs := b.allowStaleArgs(runEnv, args)

	// Bound the subprocess runtime so a slow Dolt response doesn't leave bd
	// blocking forever (under memory pressure that invites Jetsam SIGKILL).
	// The context covers both the initial attempt and the --flat retry. Both
	// budgets a caller can set — the ctx a method takes and the wrapper's
	// WithCallContext — end the call, so neither replaces the other.
	parent, stopParent := callParent(callCtx, b.callCtx)
	defer stopParent()
	timeout := b.subprocessTimeout(args)
	// Name the budget that actually ends the call: a caller's deadline closer
	// than the subprocess budget is the one a killed bd ran out of.
	if deadline, ok := parent.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < timeout {
			timeout = remaining
		}
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	run := func(argv []string) error {
		stdout.Reset()
		stderr.Reset()
		// Every routed call passes here, so counting here counts each started
		// subprocess once and a --flat retry as the second one it is (gt-y3bzk).
		censusRow := censusRecord(argv)
		// The reading brackets the subprocess alone, so the call-time total is
		// what bd cost and not the census or the buffers around it (gt-aibxst).
		started := callNow()
		out, errOut, err := b.runner()(ctx, bdCall{bin: b.bin, dir: b.workDir, env: b.withActor(runEnv), stdin: stdinData, args: argv})
		elapsed := callNow().Sub(started)
		CallTimeRecord(elapsed)
		// A call the OS never launched spent no time in bd; the count above
		// still records that bd was asked for.
		if bdSubprocessStarted(err) {
			censusRecordEnd(censusRow, elapsed)
		}
		stdout.Write(out)
		stderr.Write(errOut)
		return err
	}
	err := run(fullArgs)

	// If bd doesn't support --flat, retry without it. The retry is done here
	// (not in callers like List) so that InjectFlatForListJSON doesn't re-add
	// --flat on the retry path.
	if err != nil && bdRejectedFlat(stderr.String()) {
		err = run(stripFlatFlag(fullArgs))
	}

	if err != nil {
		return nil, b.wrapError(SubprocessFailureError(ctx, timeout, err), stdout.Bytes(), stderr.String(), args)
	}

	// Handle bd exit code 0 bug: when issue not found,
	// bd may exit 0 but write error to stderr with empty stdout.
	// Detect this case and treat as error to avoid JSON parse failures.
	if stdout.Len() == 0 && stderr.Len() > 0 && bdEmptyOutputIsError(stderr.String()) {
		return nil, b.wrapError(fmt.Errorf("command produced no output"), nil, stderr.String(), args)
	}

	return stripStdoutWarnings(stdout.Bytes()), nil
}

// runWithRouting executes a bd command under bd's prefix routing rather than
// pinned to one database: buildRoutingEnv names the town's .beads, whose
// routes.jsonl sends a bead of a listed prefix to the rig database that holds
// it. `gt escalate list` reads this way because escalations live in the
// database of the rig that filed them (gt-wbxb).
func (b *Beads) runWithRouting(args ...string) ([]byte, error) {
	// Same --flat handling as run/runWithStdin: routed call sites are "list ...
	// --json" queries too, and bd v0.59+ emits tree text for those without
	// --flat, so omitting the injection here fails json.Unmarshal outright.
	// Inject before the --allow-stale prepend, which changes args[0].
	args = InjectFlatForListJSON(args)

	env := b.buildRoutingEnv()
	if machineExempt(args) {
		env = WithoutMachineEnv(env)
	}
	out, err := b.runBdWithRetry(nil, nil, env, args)
	if err != nil {
		return out, err
	}
	return LegacyPayload(args, out), nil
}

// Run executes a bd command and returns stdout.
// This is a public wrapper around the internal run method for cases where
// callers need to run arbitrary bd commands.
//
// Note: This pins BEADS_DIR, so it only queries the current database. Callers
// that need bd's cross-rig prefix routing should reach for a typed method built
// on runWithRouting (e.g. ListEscalationsAcrossRigs) rather than passing raw
// argv, so the --flat handling on that path stays in one place.
func (b *Beads) Run(args ...string) ([]byte, error) {
	return b.run(args...)
}

// PurgeClosedEphemeral deletes closed ephemeral beads (wisps) closed longer
// ago than olderThan (a duration such as "48h") and returns bd's output, the
// count purged. The grace period keeps a just-closed MR bead, and the verdict
// in its close reason, from being deleted outright (gt-1q46).
func (b *Beads) PurgeClosedEphemeral(olderThan string) (string, error) {
	out, err := b.run("purge", "--force", "--quiet", "--older-than", olderThan)
	return strings.TrimSpace(string(out)), err
}

// GateCheck evaluates the open gates of each of types and returns the line bd
// reported for the caller's log, empty when nothing was resolved. A plain
// wrapper reads stdout first, then stderr; a machine-mode notice is on stderr.
// On a tracker-backed rig the tracker store evaluates them.
func (b *Beads) GateCheck(types ...string) (string, error) {
	store, err := b.trackerStore()
	if err != nil {
		return "", err
	}
	if store != nil {
		return store.GateCheck(types...)
	}
	args := []string{"gate", "check"}
	for _, t := range types {
		args = append(args, "--type="+t)
	}
	stdout, stderr, err := b.gateCheckStreams(args)
	if err != nil {
		return "", err
	}
	// The report is on stdout for a plain call that resolved something, and
	// on stderr for a machine-mode notice; a stderr warning (bd's permissions
	// notice, say) must not hide a report on stdout, so stdout is read first.
	if line := gateCheckLine(string(LegacyPayload(args, stdout))); line != "" {
		return line, nil
	}
	return gateCheckLine(string(stderr)), nil
}

// gateCheckLine is the last line of one stream of gate check output, with the
// stray JSON null bd prints before a notice stripped; the no-gates notice is
// nothing to report.
func gateCheckLine(text string) string {
	line := strings.TrimPrefix(lastLineOfText(text), "null")
	if strings.HasPrefix(line, "No open gates") {
		return ""
	}
	return line
}

// gateCheckStreams runs the gate check for either kind of wrapper: a plain
// wrapper keeps both of bd's streams, while the routed path answers stdout
// only, its stderr dropped inside run.
func (b *Beads) gateCheckStreams(args []string) (stdout, stderr []byte, err error) {
	if b.plain {
		return b.runPlainOut(nil, nil, args)
	}
	out, err := b.run(args...)
	return out, nil, err
}

// lastLineOfText is the last line of s, without surrounding whitespace.
func lastLineOfText(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

// KVList returns the rig database's key-value store, values rendered as text.
func (b *Beads) KVList() (map[string]string, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.KVList()
	}
	out, err := b.run("kv", "list", "--json")
	if err != nil {
		return nil, err
	}
	return ParseKVListJSON(out)
}

// KVGet returns the value stored at key, or an error wrapping ErrNotFound when
// the store has no such key. A key bd would read as a flag is refused before
// it reaches argv.
func (b *Beads) KVGet(key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "-") {
		return "", fmt.Errorf("kv get: invalid key %q", key)
	}
	store, err := b.trackerStore()
	if err != nil {
		return "", err
	}
	if store != nil {
		return store.KVGet(key)
	}
	out, err := b.run("kv", "get", key, "--json")
	if err != nil {
		// bd prints {"found":false,...} and then exits 1 for an unset key, so
		// the answer is on the failed call's stdout. Only an explicit
		// found=false makes an absence; no payload, an unreadable one, an
		// object with no found key and found=true all stay the run error.
		var failed *unavailableError
		if errors.As(err, &failed) && kvStdoutSaysAbsent(failed.stdout) {
			return "", fmt.Errorf("bd kv get %s: %w", key, ErrNotFound)
		}
		return "", err
	}
	return ParseKVGetJSON(out)
}

// KVSet stores value at key, replacing what the store held there. A key bd
// would read as a flag is refused before it reaches argv, and a value bd would
// read as one is passed after "--" so it reaches the store as text. A failure
// names bd's own reason (see withKVSetReason); a tracker's is returned as is.
func (b *Beads) KVSet(key, value string) error {
	if key == "" || strings.HasPrefix(key, "-") {
		return fmt.Errorf("kv set: invalid key %q", key)
	}
	store, err := b.trackerStore()
	if err != nil {
		return err
	}
	if store != nil {
		return store.KVSet(key, value)
	}
	args := []string{"kv", "set", key}
	if strings.HasPrefix(value, "-") {
		// bd reads a bare argument that starts with a dash as flags, so the
		// separator keeps a value like "-x" positional (gt-m0fvn).
		args = append(args, "--")
	}
	_, err = b.run(append(args, value)...)
	if err != nil {
		return withKVSetReason(err)
	}
	return nil
}

// withKVSetReason adds bd's own explanation to a failed kv set. bd runs in
// machine mode, where it reports a failure's reason in the stdout error
// envelope and writes nothing to stderr, so the run error alone reads as a
// bare exit status (gt-gjuvg). withBDMessage decodes that envelope, and its
// message is appended here so the error keeps the command bd ran. A reason
// the error already carries is not repeated.
func withKVSetReason(err error) error {
	var named *bdMessageError
	if !errors.As(withBDMessage(err), &named) {
		return err
	}
	if strings.Contains(err.Error(), named.msg) {
		return err
	}
	return fmt.Errorf("%w: %s", err, named.msg)
}

// The key prefixes that name a memory: gt.* and the legacy memory.*. The
// memory index (internal/cmd) reads the same prefixes.
const (
	kvMemoryKeyPrefix       = "gt."
	kvMemoryLegacyKeyPrefix = "memory."
)

// IsMemoryKey reports whether a kv key holds a memory.
func IsMemoryKey(key string) bool {
	return strings.HasPrefix(key, kvMemoryKeyPrefix) || strings.HasPrefix(key, kvMemoryLegacyKeyPrefix)
}

// ParseKVListJSON reads bd kv list's payload, machine envelope or the bare
// --json object an older bd prints. A string value is kept as itself. A
// non-string value is kept as its compact JSON text only under a memory key,
// so bd's metadata keys do not leak into the store's view, and null is no
// entry. An envelope whose data is null is an empty store, and an object
// claiming bd's envelope contract without the data key is refused (gt-ij4fl).
func ParseKVListJSON(out []byte) (map[string]string, error) {
	payload, err := kvPayload(out)
	if err != nil {
		return nil, fmt.Errorf("parsing kv list: %w", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("parsing kv list: %w", err)
	}
	kvs := make(map[string]string, len(raw))
	for k, v := range raw {
		var s *string
		if err := json.Unmarshal(v, &s); err == nil {
			if s != nil {
				kvs[k] = *s
			}
			continue
		}
		if !IsMemoryKey(k) {
			continue
		}
		if text, ok := kvValueText(v); ok {
			kvs[k] = text
		}
	}
	return kvs, nil
}

// ParseKVGetJSON reads bd kv get's payload, machine envelope or the bare
// --json object, and answers ErrNotFound when bd reported found=false.
func ParseKVGetJSON(out []byte) (string, error) {
	var kv struct {
		Found bool            `json:"found"`
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	payload, err := kvPayload(out)
	if err != nil {
		return "", fmt.Errorf("parsing kv get: %w", err)
	}
	if err := json.Unmarshal(payload, &kv); err != nil {
		return "", fmt.Errorf("parsing kv get: %w", err)
	}
	if !kv.Found {
		return "", fmt.Errorf("bd kv get %s: %w", kv.Key, ErrNotFound)
	}
	s, _ := kvValueText(kv.Value)
	return s, nil
}

// kvStdoutSaysAbsent reports whether a failed kv get printed an explicit
// found=false. ParseKVGetJSON reads a missing found key as false, which is right
// for a clean exit and wrong here: a failing exit with {}, {"error":...} or a
// null payload is a failure and must not be read as an unset key. In machine
// mode bd prints the found=false answer and an error object for the failed exit
// in one envelope, so the envelope's data is read even when it carries an error
// (gt-kxny5).
func kvStdoutSaysAbsent(out []byte) bool {
	env, isEnvelope, err := readMachineEnvelope(out, "bd")
	if err != nil {
		return false
	}
	payload := out
	if isEnvelope {
		payload = env.Data
	}
	var kv struct {
		Found *bool `json:"found"`
	}
	if json.Unmarshal(payload, &kv) != nil {
		return false
	}
	return kv.Found != nil && !*kv.Found
}

// kvPayload is the data of bd's machine envelope, or out when out is the bare
// payload bd printed before machine mode. run unwraps the envelope already;
// the parsers repeat it so a caller may hand them either form. bd writes the
// data key in every envelope, null when it has no payload, so an envelope
// whose data is null is an empty store and never the envelope itself: parsed
// as a map, its own fields would read as entries (gt-ij4fl).
func kvPayload(out []byte) ([]byte, error) {
	env, ok, err := decodeMachineEnvelope(out, "bd")
	if err != nil {
		return nil, err
	}
	if !ok {
		return out, nil
	}
	return env.Data, nil
}

// kvValueText renders one kv value as text: a string as itself, any other
// non-null JSON value as its compact JSON text, and null as not an entry.
func kvValueText(raw json.RawMessage) (string, bool) {
	var s *string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == nil {
			return "", false
		}
		return *s, true
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "", false
	}
	return compact.String(), true
}

// wrapError wraps bd errors with context.
// ZFC: Avoid parsing stderr to make decisions. Transport errors to agents instead.
// Exceptions: ErrNotInstalled (exec.ErrNotFound), ErrGuardNotHeld (bd's
// guard exit) and ErrNotFound, which only bd's own answer can produce
// (bdSaidNotFound). Every other failure is ErrUnavailable: the answer is
// unknown, never "the bead is gone" (G3-01).
func (b *Beads) wrapError(err error, stdout []byte, stderr string, args []string) error {
	stderr = strings.TrimSpace(stderr)

	// An --if-assignee/--if-status precondition that no longer held: bd
	// wrote nothing. Checked first, so a guard message never reads as a
	// "not found" or a generic failure.
	exitCode := exitCodeOf(err)
	if exitCode == bdGuardNotHeldExit {
		return fmt.Errorf("bd %s: %s: %w", strings.Join(args, " "), stderr, ErrGuardNotHeld)
	}

	// Check for bd not installed
	if execErr, ok := err.(*exec.Error); ok && errors.Is(execErr.Err, exec.ErrNotFound) {
		return ErrNotInstalled
	}

	if bdSaidNotFound(exitCode, stdout) {
		return ErrNotFound
	}

	if stderr != "" {
		// bd's last words never explain a deadline kill, so report the cause
		// beside them. Every other message stays byte-identical, keeping log
		// and caller expectations stable (gt-824d).
		if errors.Is(err, context.DeadlineExceeded) {
			return &unavailableError{msg: fmt.Sprintf("bd %s: %s: %v", strings.Join(args, " "), stderr, err), cause: err, stdout: stdout, stderr: []byte(stderr)}
		}
		return &unavailableError{msg: fmt.Sprintf("bd %s: %s", strings.Join(args, " "), stderr), cause: err, stdout: stdout, stderr: []byte(stderr)}
	}
	return &unavailableError{msg: fmt.Sprintf("bd %s: %v", strings.Join(args, " "), err), cause: err, stdout: stdout}
}

// isSubprocessCrash returns true if the error indicates the subprocess crashed
// (e.g., Dolt nil pointer dereference causing SIGSEGV). This is used to detect
// recoverable failures where a fallback strategy should be attempted (GH#1769).
func isSubprocessCrash(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	// Detect signals from crashed subprocesses (bd panic → SIGSEGV)
	return strings.Contains(errStr, "signal:") ||
		strings.Contains(errStr, "segmentation") ||
		strings.Contains(errStr, "nil pointer") ||
		strings.Contains(errStr, "panic:")
}

// buildRunEnv builds the environment for run() calls.
// In isolated mode: strips all beads-related env vars for test isolation.
// Otherwise: strips inherited BEADS_DIR so the caller can append the correct value.
// Without this, getenv() returns the first occurrence, so an inherited BEADS_DIR
// (e.g., from a parent process or shell context) would shadow the explicit value
// appended by run(). This was the root cause of gt-uygpe / GH #803.
func (b *Beads) buildRunEnv() []string {
	if b.isolated {
		// filterBeadsEnv keeps BD_* variables, and an inherited
		// BD_ALLOW_REMOTE_MIGRATE=1 would open bd's migrate gate wherever
		// this client lands; only a registered test container gets it.
		env := stripEnvPrefixes(filterBeadsEnv(os.Environ()), allowRemoteMigrateEnv+"=")
		if b.serverPort > 0 {
			env = stripEnvPrefixes(env, "GT_DOLT_PORT=", "BEADS_DOLT_SERVER_PORT=", "BEADS_DOLT_PORT=", "BEADS_DOLT_AUTO_START=", "BEADS_TEST_SERVER=", allowRemoteMigrateEnv+"=")
			env = append(env, fmt.Sprintf("GT_DOLT_PORT=%d", b.serverPort))
			env = append(env, fmt.Sprintf("BEADS_DOLT_SERVER_PORT=%d", b.serverPort))
			env = append(env, fmt.Sprintf("BEADS_DOLT_PORT=%d", b.serverPort))
			env = append(env, "BEADS_DOLT_AUTO_START=0")
			// Declare a dedicated test server only for a container testutil
			// registered: bd then connects the testdb_* databases InitForTest
			// mints (gt-uq28). Any other port, 3307 above all, keeps bd's
			// test-database firewall on (gt-fcxe9.9, deep review B2-03).
			// Resume, don't refuse, a testdb_ an interrupted init left
			// half-migrated (gt-elvf4; testContainerEnv). Same gate: on an
			// unregistered port it would let bd migrate a real database.
			if isTestServerPort(b.serverPort) {
				env = append(env, "BEADS_TEST_SERVER=1")
				env = append(env, testContainerEnv()...)
			}
		}
		return SuppressBDSideEffects(env)
	}
	// runWithStdin appends BEADS_DIR after probing bd --allow-stale support, so
	// keep buildRunEnv focused on Dolt target isolation and avoid duplicate
	// first-match-sensitive BEADS_DIR entries.
	env := BuildPinnedBDEnv(b.processEnv(), b.getResolvedBeadsDir())
	env = StripEnvKey(env, "BEADS_DIR")
	return env
}

// buildRoutingEnv builds the environment for runWithRouting() calls: bd's
// prefix routing, told which workspace it runs in.
// Non-isolated: strips every inherited target selector, then names the town's
// own .beads, whose routes.jsonl routes each prefix to its rig's database. The
// bd gateway forwarder refuses a call that sets no BEADS_DIR, since it cannot
// tell which rig it runs in (gt-judxkm); a Beads with no town above its workDir
// names its own resolved .beads through BuildRoutingBDEnv's fallback (gt-dl9ug0).
// In isolated mode: strips BEADS_DIR with the rest (BD_ACTOR, BEADS_*, GT_ROOT,
// HOME), because a test must never be handed a workspace to write.
func (b *Beads) buildRoutingEnv() []string {
	if b.isolated {
		// filterBeadsEnv keeps BD_* variables, and an inherited
		// BD_ALLOW_REMOTE_MIGRATE=1 would open bd's migrate gate wherever
		// this client lands; only a registered test container gets it.
		env := stripEnvPrefixes(filterBeadsEnv(os.Environ()), allowRemoteMigrateEnv+"=")
		if b.serverPort > 0 {
			env = stripEnvPrefixes(env, "GT_DOLT_PORT=", "BEADS_DOLT_SERVER_PORT=", "BEADS_DOLT_PORT=", "BEADS_DOLT_AUTO_START=", "BEADS_TEST_SERVER=", allowRemoteMigrateEnv+"=")
			env = append(env, fmt.Sprintf("GT_DOLT_PORT=%d", b.serverPort))
			env = append(env, fmt.Sprintf("BEADS_DOLT_SERVER_PORT=%d", b.serverPort))
			env = append(env, fmt.Sprintf("BEADS_DOLT_PORT=%d", b.serverPort))
			env = append(env, "BEADS_DOLT_AUTO_START=0")
			// Declare a dedicated test server only for a container testutil
			// registered: bd then connects the testdb_* databases InitForTest
			// mints (gt-uq28). Any other port, 3307 above all, keeps bd's
			// test-database firewall on (gt-fcxe9.9, deep review B2-03).
			// Resume, don't refuse, a testdb_ an interrupted init left
			// half-migrated (gt-elvf4; testContainerEnv). Same gate: on an
			// unregistered port it would let bd migrate a real database.
			if isTestServerPort(b.serverPort) {
				env = append(env, "BEADS_TEST_SERVER=1")
				env = append(env, testContainerEnv()...)
			}
		}
		return SuppressBDSideEffects(env)
	}
	env := BuildRoutingBDEnv(b.processEnv(), b.getResolvedBeadsDir())
	if townRoot := b.getTownRoot(); townRoot != "" {
		env = append(env, "BEADS_DIR="+GetTownBeadsPath(townRoot))
	}
	return env
}

// processEnv is the environment a non-isolated call starts from.
func (b *Beads) processEnv() []string {
	if b.baseEnv != nil {
		return append([]string{}, b.baseEnv...)
	}
	return os.Environ()
}

// filterBeadsEnv removes beads-related environment variables from the given
// environment slice. This ensures test isolation by preventing inherited
// BD_ACTOR, BEADS_DB, GT_ROOT, HOME etc. from routing commands to production databases.
//
// Preserves GT_DOLT host/port and Beads Dolt endpoint aliases so isolated-mode
// tests can reach a test Dolt server on a non-default port/host.
func filterBeadsEnv(environ []string) []string {
	filtered := make([]string, 0, len(environ))
	for _, env := range environ {
		keyName, _, ok := strings.Cut(env, "=")
		if !ok {
			filtered = append(filtered, env)
			continue
		}
		// Preserve Dolt connection env vars needed to reach test/remote Dolt servers.
		// These must be checked before the broad BEADS_ prefix strip below.
		if envKeyMatches(keyName, "GT_DOLT_HOST") ||
			envKeyMatches(keyName, "GT_DOLT_PORT") ||
			envKeyMatches(keyName, "BEADS_DOLT_PORT") ||
			envKeyMatches(keyName, "BEADS_DOLT_SERVER_PORT") ||
			envKeyMatches(keyName, "BEADS_DOLT_SERVER_HOST") ||
			envKeyMatches(keyName, "BEADS_DOLT_AUTO_START") {
			filtered = append(filtered, env)
			continue
		}
		// Skip beads-related env vars that could interfere with test isolation
		// BD_ACTOR, BEADS_* - direct beads config
		// GT_ROOT - causes bd to find global routes file
		// HOME - causes bd to find ~/.beads-planning routing
		if envKeyMatches(keyName, "BD_ACTOR") ||
			envKeyHasPrefix(keyName, "BEADS_") ||
			envKeyMatches(keyName, "GT_DOLT_DATA") ||
			envKeyMatches(keyName, "GT_ROOT") ||
			envKeyMatches(keyName, "HOME") {
			continue
		}
		filtered = append(filtered, env)
	}
	return filtered
}

// stripEnvPrefixes removes entries matching any of the given prefixes from an
// environment variable slice. Used by runWithRouting to strip BEADS_DIR.
func stripEnvPrefixes(environ []string, prefixes ...string) []string {
	filtered := make([]string, 0, len(environ))
	for _, env := range environ {
		keyName, _, ok := strings.Cut(env, "=")
		skip := false
		if ok {
			for _, prefix := range prefixes {
				if strings.HasSuffix(prefix, "=") {
					if envKeyMatches(keyName, strings.TrimSuffix(prefix, "=")) {
						skip = true
						break
					}
					continue
				}
				if envKeyHasPrefix(keyName, prefix) {
					skip = true
					break
				}
			}
		} else {
			for _, prefix := range prefixes {
				if strings.HasPrefix(env, prefix) {
					skip = true
					break
				}
			}
		}
		if !skip {
			filtered = append(filtered, env)
		}
	}
	return filtered
}

// List returns issues matching the given options.
// When Ephemeral is true, uses "bd query" with ephemeral=true to search the
// wisps table (where ephemeral issues live in beads v0.59+). Without this,
// "bd list" only searches the issues table and misses wisps entirely.
func (b *Beads) List(opts ListOptions) ([]*Issue, error) {
	if opts.Ephemeral && len(opts.LabelsAny) > 0 {
		return nil, errors.New("beads: LabelsAny is not supported with Ephemeral")
	}
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.List(opts)
	}
	if opts.Ephemeral {
		return b.listEphemeral(opts)
	}
	return b.listIssues(opts)
}

func (b *Beads) listIssues(opts ListOptions) ([]*Issue, error) {
	if issues, ok := b.issueSnapshot.list(opts); ok {
		return issues, nil
	}

	args := []string{"list", "--json"}

	if opts.Status != "" {
		args = append(args, "--status="+opts.Status)
	}
	// Prefer Label over Type (Type is deprecated)
	if opts.Label != "" {
		args = append(args, "--label="+opts.Label)
	} else if opts.Type != "" {
		// Deprecated: convert type to label for backward compatibility
		args = append(args, "--label=gt:"+opts.Type)
	}
	// bd list ANDs repeated --label flags, so one per label.
	for _, label := range opts.Labels {
		if label == "" {
			continue
		}
		args = append(args, "--label="+label)
	}
	// --label-any ORs its labels, and is a further AND with --label.
	for _, label := range opts.LabelsAny {
		if label == "" {
			continue
		}
		args = append(args, "--label-any="+label)
	}
	if opts.IssueType != "" {
		args = append(args, "--type="+opts.IssueType)
	}
	if priority, filter := opts.Priority.bd(); filter {
		args = append(args, fmt.Sprintf("--priority=%d", priority))
	}
	if opts.Parent != "" {
		args = append(args, "--parent="+opts.Parent)
	}
	if opts.Assignee != "" {
		args = append(args, "--assignee="+opts.Assignee)
	}
	if opts.NoAssignee {
		args = append(args, "--no-assignee")
	}
	if opts.IncludeInfra {
		args = append(args, "--include-infra")
	}
	if !opts.ClosedAfter.IsZero() {
		args = append(args, "--closed-after="+opts.ClosedAfter.UTC().Format(time.RFC3339))
	}
	if !opts.CreatedAfter.IsZero() {
		args = append(args, "--created-after="+opts.CreatedAfter.UTC().Format(time.RFC3339))
	}
	if opts.NotesContains != "" {
		args = append(args, "--notes-contains="+opts.NotesContains)
	}
	if !opts.UpdatedAfter.IsZero() {
		args = append(args, "--updated-after="+opts.UpdatedAfter.UTC().Format(time.RFC3339))
	}
	if len(opts.IDs) > 0 {
		args = append(args, "--id="+strings.Join(opts.IDs, ","))
	}
	if opts.Limit > 0 {
		args = append(args, fmt.Sprintf("--limit=%d", opts.Limit))
	} else {
		// Override bd's default limit of 50 to avoid silent truncation
		args = append(args, "--limit=0")
	}

	out, err := b.run(args...)
	if err != nil {
		return nil, err
	}

	if err := RequireJSON(out, "bd list"); err != nil {
		return nil, err
	}

	var issues []*Issue
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd list output: %w", err)
	}

	return issues, nil
}

// uniqueStatuses drops empty and repeated statuses, preserving first-seen
// order so callers can express precedence through the argument order.
func uniqueStatuses(statuses []IssueStatus) []IssueStatus {
	unique := make([]IssueStatus, 0, len(statuses))
	seen := make(map[IssueStatus]bool, len(statuses))
	for _, status := range statuses {
		if status == "" || seen[status] {
			continue
		}
		seen[status] = true
		unique = append(unique, status)
	}
	return unique
}

// ListIssueStatuses returns durable issues matching any of the supplied
// statuses with one bd query. Summary paths use this to avoid multiplying bd
// subprocesses by status and polecat count.
func (b *Beads) ListIssueStatuses(statuses ...IssueStatus) ([]*Issue, error) {
	unique := uniqueStatuses(statuses)
	if len(unique) == 0 {
		return nil, nil
	}
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ListIssueStatuses(unique...)
	}

	if issues, ok := b.issueSnapshot.byStatus(unique); ok {
		return issues, nil
	}

	statusClauses := make([]string, 0, len(unique))
	for _, status := range unique {
		statusClauses = append(statusClauses, "status="+quoteBDQueryValue(string(status)))
	}
	expr := "ephemeral=false AND (" + strings.Join(statusClauses, " OR ") + ")"
	out, err := b.run("query", "--json", expr, "--all", "--limit=0")
	if err != nil {
		return nil, err
	}
	if err := RequireJSON(out, "bd query"); err != nil {
		return nil, err
	}

	var issues []*Issue
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd query output: %w", err)
	}
	return issues, nil
}

// ListAssignedIssueStatuses returns the issues assigned to assignee whose
// status is any of statuses, from both the durable issues table and the
// ephemeral wisps table, in one bd query (gt-t8tu).
//
// The single query is the contract, not an implementation detail: the callers
// are hook lookups, which run once per agent per probe, so a query per status
// per table is multiplied by the fleet size.
//
// "ephemeral" is deliberately absent from the expression: bd's filter treats
// the absent predicate as "either table", and pinning it either way drops
// half the union.
//
// A failed union query returns an error and no assignments. bd builds the union
// by searching both tables, and that search can fail while the issues table
// still answers (gt-osaep). Reading the issues table alone would return a
// partial answer, with the wisps unread and no way for the caller to tell, so
// the failure is reported instead, naming the query step.
func (b *Beads) ListAssignedIssueStatuses(assignee string, statuses ...IssueStatus) ([]*Issue, error) {
	if assignee == "" {
		return nil, nil
	}
	unique := uniqueStatuses(statuses)
	if len(unique) == 0 {
		return nil, nil
	}
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ListAssignedIssueStatuses(assignee, unique...)
	}

	issues, err := b.queryAssignedAcrossTables(assignee, unique)
	if err != nil {
		return nil, fmt.Errorf("assigned-work query over issues and wisps failed, so no assignment for %s is established and an empty hook is not reported: %w", assignee, err)
	}
	return issues, nil
}

// queryAssignedAcrossTables is the single union query over both tables.
func (b *Beads) queryAssignedAcrossTables(assignee string, unique []IssueStatus) ([]*Issue, error) {
	statusClauses := make([]string, 0, len(unique))
	for _, status := range unique {
		statusClauses = append(statusClauses, "status="+quoteBDQueryValue(string(status)))
	}
	expr := "assignee=" + quoteBDQueryValue(assignee) +
		" AND (" + strings.Join(statusClauses, " OR ") + ")"
	out, err := b.run("query", "--json", expr, "--all", "--limit=0")
	if err != nil {
		return nil, err
	}
	if err := RequireJSON(out, "bd query"); err != nil {
		return nil, err
	}

	var issues []*Issue
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd query output: %w", err)
	}
	return issues, nil
}

// listEphemeral searches the wisps table using "bd query" with ephemeral=true.
// This is necessary because "bd list" only searches the issues table and does
// not support an --ephemeral flag. Wisps (ephemeral issues like merge-request
// beads) live in a separate table since beads v0.59.
func (b *Beads) listEphemeral(opts ListOptions) ([]*Issue, error) {
	// Build query expression: ephemeral=true AND <filters>
	clauses := []string{"ephemeral=true"}

	if opts.Label != "" {
		clauses = append(clauses, "label="+quoteBDQueryValue(opts.Label))
	} else if opts.Type != "" {
		clauses = append(clauses, "label="+quoteBDQueryValue("gt:"+opts.Type))
	}
	// The query language ANDs repeated label conditions, as bd list does.
	for _, label := range opts.Labels {
		if label == "" {
			continue
		}
		clauses = append(clauses, "label="+quoteBDQueryValue(label))
	}
	if !opts.CreatedAfter.IsZero() {
		clauses = append(clauses, "created>="+quoteBDQueryValue(opts.CreatedAfter.UTC().Format(time.RFC3339)))
	}
	if opts.Status != "" && opts.Status != "all" {
		if clause := statusQueryClause(opts.Status); clause != "" {
			clauses = append(clauses, clause)
		}
	}
	if priority, filter := opts.Priority.bd(); filter {
		clauses = append(clauses, fmt.Sprintf("priority=%d", priority))
	}
	if opts.Parent != "" {
		clauses = append(clauses, "parent="+quoteBDQueryValue(opts.Parent))
	}
	if opts.Assignee != "" {
		clauses = append(clauses, "assignee="+quoteBDQueryValue(opts.Assignee))
	}

	queryExpr := strings.Join(clauses, " AND ")
	args := []string{"query", "--json", queryExpr}

	if opts.Status == "all" {
		args = append(args, "--all")
	}
	if opts.Limit > 0 {
		args = append(args, fmt.Sprintf("--limit=%d", opts.Limit))
	} else {
		// Match List's no-truncation default; bd query otherwise silently caps at 50.
		args = append(args, "--limit=0")
	}

	out, err := b.run(args...)
	if err != nil {
		return nil, err
	}

	if err := RequireJSON(out, "bd query"); err != nil {
		return nil, err
	}

	var issues []*Issue
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd query output: %w", err)
	}

	return issues, nil
}

// statusQueryClause renders ListOptions.Status as a bd query condition. One
// status is a plain status= condition. Several — the comma-joined form
// ListOptions documents and bd list accepts — become one OR group, because bd
// query rejects the comma spelling outright ("invalid status: open,hooked",
// gt-p85pw.16).
func statusQueryClause(status string) string {
	parts := make([]string, 0, 2)
	for _, part := range strings.Split(status, ",") {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, "status="+quoteBDQueryValue(part))
		}
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	default:
		return "(" + strings.Join(parts, " OR ") + ")"
	}
}

func quoteBDQueryValue(value string) string {
	return strconv.Quote(value)
}

// bdFirstRunMetricsNoticeStart and bdFirstRunMetricsNoticeEnd bound bd's
// one-time anonymous-metrics consent banner, which bd prints to stderr
// whenever it cannot find a persisted record that the notice was already
// shown. In isolated mode, filterBeadsEnv strips HOME so bd has nowhere to
// persist that record, and reprints this banner on every single invocation
// (gt-iksp) — even under --quiet, and even when the command succeeds.
const (
	bdFirstRunMetricsNoticeStart = "Thanks for using bd!"
	bdFirstRunMetricsNoticeEnd   = "no restart needed)"
)

// stripFirstRunMetricsNotice removes bd's one-time metrics consent banner
// (see bdFirstRunMetricsNoticeStart) from stderr text, if present.
func stripFirstRunMetricsNotice(stderr string) string {
	start := strings.Index(stderr, bdFirstRunMetricsNoticeStart)
	if start == -1 {
		return stderr
	}
	end := strings.Index(stderr[start:], bdFirstRunMetricsNoticeEnd)
	if end == -1 {
		return stderr
	}
	end = start + end + len(bdFirstRunMetricsNoticeEnd)
	return stderr[:start] + stderr[end:]
}

// bdDoltAutoStartNotice* are the three lines bd writes to stderr when
// auto-start brings the Dolt server up on a port other than the one it had
// recorded (beads internal/storage/dolt/store.go). bd reaches that path only
// when the recorded port was its own bookkeeping or none was configured, so
// retargeting refreshes .beads/dolt-server.port instead of writing to another
// project's database — informational, not a failure (gt-5pjp).
//
// Both ports in the first line vary, so only its opening fragment and its
// " (auto-start)" suffix are stable; the arrow between them is U+2192.
const (
	bdDoltAutoStartNoticePrefix = "Warning: Dolt server endpoint changed: port "
	bdDoltAutoStartNoticeStale  = "  Previous port was unreachable. If other tools expect port "
	bdDoltAutoStartNoticePin    = "  To pin a port: set dolt.port in .beads/config.yaml"
)

// stripDoltAutoStartNotice removes bd's Dolt auto-start port-reassignment
// notice from stderr, if present. Matching each line on its own rather than the
// block as a unit means a notice truncated mid-write still strips cleanly.
func stripDoltAutoStartNotice(stderr string) string {
	if !strings.Contains(stderr, bdDoltAutoStartNoticePrefix) {
		return stderr
	}
	lines := strings.Split(stderr, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if isDoltAutoStartNoticeLine(line) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// isDoltAutoStartNoticeLine reports whether a single stderr line is one of the
// Dolt auto-start notice's three lines.
func isDoltAutoStartNoticeLine(line string) bool {
	switch {
	case strings.HasPrefix(line, bdDoltAutoStartNoticePrefix):
		// Bound the variable-width first line so a future bd warning that
		// merely opens the same way is not swallowed with it.
		return strings.HasSuffix(strings.TrimSpace(line), "(auto-start)")
	case strings.HasPrefix(line, bdDoltAutoStartNoticeStale):
		return true
	case strings.TrimSpace(line) == strings.TrimSpace(bdDoltAutoStartNoticePin):
		return true
	}
	return false
}

// bdEmptyOutputIsError reports whether an exit-0 bd invocation with empty
// stdout and non-empty stderr should be treated as an error. This heuristic
// exists to catch a genuine bd bug where a lookup that finds nothing exits 0
// with an error message on stderr and nothing on stdout. It must not fire on
// bd's benign stderr notices — the first-run metrics-consent banner (see
// stripFirstRunMetricsNotice) and the Dolt auto-start port reassignment notice
// (see stripDoltAutoStartNotice) — because a --quiet command like `bd init`
// legitimately produces empty stdout on success, so notices alone can fill
// stderr with no real error present.
//
// The test is fail-closed: anything left on stderr after the notices are
// stripped is still treated as an error, so an unrecognized bd message keeps
// the pre-existing behavior rather than being silently accepted.
func bdEmptyOutputIsError(stderr string) bool {
	return strings.TrimSpace(stripBDStderrNotices(stderr)) != ""
}

// stripBDStderrNotices removes every benign bd stderr notice from stderr,
// leaving only text that may carry a real failure.
func stripBDStderrNotices(stderr string) string {
	return stripDoltAutoStartNotice(stripFirstRunMetricsNotice(stderr))
}

// stripStdoutWarnings removes warning/diagnostic lines that bd may emit to stdout.
// bd sometimes prints "warning: ..." lines to stdout instead of stderr, which
// corrupts JSON output. This strips those lines so downstream JSON parsing works.
func stripStdoutWarnings(data []byte) []byte {
	if !bytes.Contains(data, []byte("warning:")) {
		return data
	}

	lines := bytes.Split(data, []byte("\n"))
	var cleaned [][]byte
	stripped := false
	for _, line := range lines {
		if bytes.HasPrefix(bytes.TrimSpace(line), []byte("warning:")) {
			stripped = true
			continue
		}
		cleaned = append(cleaned, line)
	}

	if !stripped {
		return data
	}
	return bytes.Join(cleaned, []byte("\n"))
}

// RequireJSON returns an error naming the first line of out unless out is
// JSON. A --json call that printed prose or nothing did not answer: the
// fork's --json path always emits JSON, "[]" for no results, and its only
// "No issues found." is the pretty renderer, reached when --json was lost.
// Reading that as zero results turns a failure into "no work" (B5-05).
func RequireJSON(out []byte, what string) error {
	if isJSONBytes(out) {
		return nil
	}
	first := strings.TrimSpace(string(out))
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = strings.TrimSpace(first[:i])
	}
	if first == "" {
		return fmt.Errorf("%s: printed nothing where JSON was expected", what)
	}
	return fmt.Errorf("%s: printed non-JSON output where JSON was expected: %q", what, first)
}

// isJSONBytes returns true if the byte slice starts with [ or { (after whitespace).
func isJSONBytes(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		case '[', '{':
			return true
		default:
			return false
		}
	}
	return false
}

// ListMergeRequests returns merge-request beads from both the issues table
// and the wisps table. MRs are created as ephemeral (wisps) by gt mq submit,
// but bd list only queries the issues table. This method queries the wisps
// table via bd sql --json, then hydrates each MR with bd show detail so
// dependency readiness fields are consistent for display and selection. An
// unreadable wisps table is an error wrapping ErrUnavailable, never a shorter
// list.
func (b *Beads) ListMergeRequests(opts ListOptions) ([]*Issue, error) {
	// 1. Query issues table (bd list) — don't use Ephemeral since bd query
	// can't parse colons in label values like "gt:merge-request".
	opts.Ephemeral = false
	issueResults, err := b.List(opts)
	if err != nil {
		return nil, err
	}

	// 2. Query the wisps table for merge-request wisps with full data. A
	// PreloadBeads cache covering this label (gt-92zx) answers from memory;
	// otherwise this runs the label's own wisps query here. The status filter
	// that used to live in the SQL WHERE clause is applied below instead, since the cache
	// is fetched unfiltered by status.
	label := opts.Label
	if label == "" {
		label = "gt:merge-request"
	}
	wisps, cached := b.wispCache[label]
	if !cached {
		var wispErr error
		wisps, wispErr = b.listWispsByLabels([]string{label})
		if wispErr != nil {
			// A read token's bd sql is refused by the gateway, which would
			// strand the dashboard's MR column; bd mol wisp list is a read the
			// token may run, so that refusal alone falls back to it
			// (gt-0iam89). An MR *is* the wisp carrying the label, so any
			// other failed wisps read is an unreadable merge queue, not an
			// empty one: degrading to the issues table would drop every live
			// MR and read as no open merge request (gt-i9wzx).
			if !gatewaySQLRefused(wispErr) {
				return nil, markUnavailable(wispErr)
			}
			wisps, wispErr = b.mergeRequestWispsByLabel(label)
			if wispErr != nil {
				return nil, markUnavailable(wispErr)
			}
		}
	}
	return finishMergeRequests(b, issueResults, wisps, opts)
}

// mrWispStatusMatches replicates the wisps-table status filter
// ListMergeRequests used to build inline in SQL (w.status = '<status>', or
// 1=1 for "all"), now applied client-side so the underlying read can be shared
// through PreloadBeads.
func mrWispStatusMatches(status, filter string) bool {
	if filter == "" {
		filter = "open"
	}
	if strings.EqualFold(filter, "all") {
		return true
	}
	return strings.EqualFold(status, filter)
}

// listWispsByLabels queries the wisps table for every wisp carrying any of
// the given labels, via one bd sql round trip. ListMergeRequests uses this —
// an MR *is* the wisp carrying gt:merge-request, so the label filter is the
// definition, not a narrowing of it. On a tracker rig the tracker store lists
// each label instead, and bd does not run; a store or opener error is returned.
func (b *Beads) listWispsByLabels(labels []string) ([]*Issue, error) {
	if len(labels) == 0 {
		return nil, nil
	}
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return listTrackerWisps(store, labels)
	}
	return b.queryWisps(beadsql.WispsWithLabels(labels))
}

// listTrackerWisps lists each label's wisps through the tracker store as
// Ephemeral reads of every status, with infra and no limit. A wisp carrying
// more than one label is returned once, in the order the labels first list it.
func listTrackerWisps(store TrackerStore, labels []string) ([]*Issue, error) {
	seen := make(map[string]bool)
	var wisps []*Issue
	for _, label := range labels {
		listed, err := store.List(ListOptions{Label: label, Status: "all", Ephemeral: true, IncludeInfra: true})
		if err != nil {
			return nil, fmt.Errorf("listing %s wisps on the tracker store: %w", label, err)
		}
		for _, w := range listed {
			if seen[w.ID] {
				continue
			}
			seen[w.ID] = true
			w.Ephemeral = true
			wisps = append(wisps, w)
		}
	}
	return wisps, nil
}

// mergeRequestWispsByLabel is ListMergeRequests' fallback for a read token the
// gateway refuses bd sql to (gt-0iam89): it keeps the wisps carrying label,
// the set listWispsByLabels' join returns, and --all leaves the status filter
// to finishMergeRequests, as over the sql and cached reads.
func (b *Beads) mergeRequestWispsByLabel(label string) ([]*Issue, error) {
	out, err := b.run("mol", "wisp", "list", "--json", "--all")
	if err != nil {
		return nil, err
	}
	all, err := parseMolWispList(out)
	if err != nil {
		return nil, err
	}
	labeled := make([]*Issue, 0, len(all))
	for _, wisp := range all {
		if HasLabel(wisp, label) {
			labeled = append(labeled, wisp)
		}
	}
	return labeled, nil
}

// queryWisps runs one wisps-table SELECT and scans its rows. It is the single
// place the bd sql invocation, the JSON-vs-empty guard, and the row-to-Issue
// mapping live, so every wisps reader agrees on what a row means.
func (b *Beads) queryWisps(query beadsql.Query) ([]*Issue, error) {
	rows, err := b.queryIssueRows(query)
	if err != nil {
		return nil, err
	}
	return wispRowsToIssues(rows), nil
}

// wispRowsToIssues maps a wisps read's rows to Issues, in the order the read
// returned them. A row carries its table's ephemerality for free: this is the
// wisps table.
func wispRowsToIssues(rows []bdSQLIssueRow) []*Issue {
	result := make([]*Issue, 0, len(rows))
	for _, row := range rows {
		result = append(result, row.toIssue(true))
	}
	return result
}

// queryIssueRows runs one bd sql SELECT over the wisps or issues table and
// decodes its rows, guarding against bd printing something that is not JSON.
// The answer may be a bare array (older bd), the plain {schema_version, data}
// wrapper (installed bd, outside machine mode) or the contract document machine
// mode prints; run hands it to LegacyPayload, which yields the rows in each case.
func (b *Beads) queryIssueRows(query beadsql.Query) ([]bdSQLIssueRow, error) {
	args, err := query.BdArgs("--json")
	if err != nil {
		return nil, err
	}
	sqlOut, sqlErr := b.sqlRefusals.Run(func() ([]byte, error) { return b.run(args...) })
	if sqlErr != nil {
		return nil, sqlErr
	}
	if err := RequireJSON(sqlOut, "bd sql"); err != nil {
		return nil, err
	}

	var rows []bdSQLIssueRow
	if jsonErr := json.Unmarshal(sqlOut, &rows); jsonErr != nil {
		return nil, fmt.Errorf("parsing bd sql output: %w", jsonErr)
	}
	return rows, nil
}

// bdSQLIssueRow is one row of the wisps and issues reads this package runs
// (beadsql.AllWisps, WispsWithLabels, PreloadedBeads): the columns they share,
// plus the preload's src tag and dependency columns. A column a query did not
// select decodes to its zero value.
type bdSQLIssueRow struct {
	ID          string `json:"id"`
	Src         string `json:"src"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Priority    int    `json:"priority"`
	IssueType   string `json:"issue_type"`
	Assignee    string `json:"assignee"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	CreatedBy   string `json:"created_by"`
	Ephemeral   int    `json:"ephemeral"`
	CloseReason string `json:"close_reason"`
	LabelsCSV   string `json:"labels_csv"`

	// DepRow and the dep_* columns are a preload read's dependency arm: a
	// dependency row carries DepRow 1 and names the row it belongs to in
	// DepIssueID, with the target's own columns under dep_*. A row-arm row
	// carries DepRow 0 and "" in every other dep_* column, so the two arms of
	// one read are told apart by DepRow alone.
	DepRow         int    `json:"dep_row"`
	DepIssueID     string `json:"dep_issue_id"`
	DepType        string `json:"dep_type"`
	DepID          string `json:"dep_id"`
	DepStatus      string `json:"dep_status"`
	DepCloseReason string `json:"dep_close_reason"`
	DepTitle       string `json:"dep_title"`
	DepPriority    int    `json:"dep_priority"`
	DepIssueType   string `json:"dep_issue_type"`
}

// toIssueDep maps a dependency row to the IssueDep `bd show` reports for the
// same dependency.
func (r bdSQLIssueRow) toIssueDep() IssueDep {
	return IssueDep{
		ID:             r.DepID,
		Title:          r.DepTitle,
		Status:         r.DepStatus,
		Priority:       r.DepPriority,
		Type:           r.DepIssueType,
		DependencyType: r.DepType,
		CloseReason:    r.DepCloseReason,
	}
}

// toIssue maps the row to an Issue. ephemeral is true for a wisps-table row,
// whose table already says so; an issues-table row carries its own flag.
func (r bdSQLIssueRow) toIssue(ephemeral bool) *Issue {
	issue := &Issue{
		ID:          r.ID,
		Title:       r.Title,
		Description: r.Description,
		Status:      r.Status,
		Priority:    r.Priority,
		Type:        r.IssueType,
		Assignee:    r.Assignee,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
		CreatedBy:   r.CreatedBy,
		CloseReason: r.CloseReason,
		Ephemeral:   ephemeral || r.Ephemeral != 0,
	}
	if r.LabelsCSV != "" {
		issue.Labels = strings.Split(r.LabelsCSV, ",")
	}
	return issue
}

func filterMergeRequestsByRig(issues []*Issue, rigName string) []*Issue {
	if rigName == "" || len(issues) == 0 {
		return issues
	}
	filtered := make([]*Issue, 0, len(issues))
	for _, issue := range issues {
		fields := ParseMRFields(issue)
		if fields != nil && fields.Rig != "" && !strings.EqualFold(fields.Rig, rigName) {
			continue
		}
		filtered = append(filtered, issue)
	}
	return filtered
}

// hydrateMergeRequestDetails takes the listed merge requests to the detailed
// form carrying their dependencies and blocker counts. A *Beads answers from
// its preloaded snapshots when they cover every issue — the dependency rows
// came down with the rows themselves (preloadDetails, gt-7dctf) — and falls
// back to one `bd show --json <ids>` for the whole set otherwise.
func hydrateMergeRequestDetails(c Client, issues []*Issue) ([]*Issue, error) {
	if len(issues) == 0 {
		return issues, nil
	}
	if b, ok := c.(*Beads); ok {
		if hydrated, ok := b.hydrateFromPreload(issues); ok {
			return hydrated, nil
		}
	}

	ids := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue != nil && issue.ID != "" {
			ids = append(ids, issue.ID)
		}
	}
	if len(ids) == 0 {
		return issues, nil
	}

	details, err := c.ShowMultiple(ids)
	if err != nil {
		return nil, fmt.Errorf("hydrating merge-request dependencies: %w", err)
	}

	hydrated := make([]*Issue, 0, len(issues))
	for _, issue := range issues {
		if issue == nil || issue.ID == "" {
			hydrated = append(hydrated, issue)
			continue
		}

		detail, ok := details[issue.ID]
		if !ok || detail == nil {
			return nil, fmt.Errorf("hydrating merge-request dependencies: %s: %w", issue.ID, ErrNotFound)
		}

		mergeListIssueFields(detail, issue)
		normalizeUnresolvedBlockers(detail)
		hydrated = append(hydrated, detail)
	}

	return hydrated, nil
}

func mergeListIssueFields(detail, listed *Issue) {
	detail.Ephemeral = detail.Ephemeral || listed.Ephemeral
	if detail.Title == "" {
		detail.Title = listed.Title
	}
	if detail.Description == "" {
		detail.Description = listed.Description
	}
	if detail.Status == "" {
		detail.Status = listed.Status
	}
	if detail.Assignee == "" {
		detail.Assignee = listed.Assignee
	}
	if detail.CreatedAt == "" {
		detail.CreatedAt = listed.CreatedAt
	}
	if detail.UpdatedAt == "" {
		detail.UpdatedAt = listed.UpdatedAt
	}
	if detail.CreatedBy == "" {
		detail.CreatedBy = listed.CreatedBy
	}
	if len(detail.Labels) == 0 {
		detail.Labels = listed.Labels
	}
}

func normalizeUnresolvedBlockers(issue *Issue) {
	ids, count := unresolvedBlockingDependencyIDs(issue)
	issue.BlockedBy = ids
	issue.BlockedByCount = count
}

// ListByAssignee returns all issues assigned to a specific assignee.
// The assignee is typically in the format "rig/polecats/polecatName" (e.g., "gastown/polecats/Toast").
func (b *Beads) ListByAssignee(assignee string) ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ListByAssignee(assignee)
	}
	return b.List(ListOptions{
		Status:   "all", // Include both open and closed for state derivation
		Assignee: assignee,
		Priority: -1, // No priority filter
	})
}

// GetAssignedIssue returns the first issue assigned to the given assignee,
// preferring open over in_progress over hooked (hooked = work on agent's
// hook) when more than one active-status issue is assigned.
//
// This used to issue one "bd list" subprocess per status (3 serial bd calls,
// each paying its own process-startup + Dolt round-trip cost). check-recovery
// calls this multiple times per invocation (mgr.Get's loadFromBeads fallback,
// then again in recoveryHookBead's last-resort check), so the redundant
// subprocesses compounded into a measurable share of check-recovery's ~20s
// latency (gt-ct3). A single "status=all" query plus client-side precedence
// filtering returns the same result with 1 bd call instead of 3.
func (b *Beads) GetAssignedIssue(assignee string) (*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.GetAssignedIssue(assignee)
	}
	issues, err := b.List(ListOptions{
		Status:   "all",
		Assignee: assignee,
		Priority: -1,
	})
	if err != nil {
		return nil, err
	}
	for _, status := range []string{"open", "in_progress", StatusHooked} {
		for _, issue := range issues {
			if issue.Status == status {
				return issue, nil
			}
		}
	}

	return nil, nil
}

// readyEnvelope is the shape bd --json takes under BD_JSON_ENVELOPE=1
// (cmd/bd/output.go outputJSONWithPagination). The ready page is always the
// "data" array; "pagination" carries the truncation verdict bd ready's
// own one-shot count computed, present only when the page came back capped.
// bd builds old enough to predate the envelope emit a bare array, which the
// plain-array branch of decodeReadyBoard covers, and the spec dispatcher's
// board reader has also accepted an "issues" key, so that alias is read when
// "data" is absent (gt-m7pq, gt-p85pw.7).
type readyEnvelope struct {
	SchemaVersion int             `json:"schema_version"`
	Data          json.RawMessage `json:"data"`
	Issues        json.RawMessage `json:"issues"`
	Pagination    struct {
		Returned  int  `json:"returned"`
		Total     int  `json:"total"`
		Truncated bool `json:"truncated"`
	} `json:"pagination"`
}

// bdReadyDefaultLimit is bd's own page size for `ready --json` when the
// caller passes no -n/--limit, verified against bd 1.2.2: a request with no
// -n returns exactly 100 rows and pagination.truncated=true against a larger
// board. readyCliArgs and readyBaseArgs never pass -n, so this constant is
// the actual cap bounding every parseReadyOutput call. The envelope itself
// carries no limit field — only returned/total/truncated — so Cap must come
// from this known default rather than Pagination.Returned, which happens to
// equal it only because bd stops exactly at the limit when truncated; that
// coincidence is not an invariant this package enforces (gt-m7pq).
const bdReadyDefaultLimit = 100

// parseReadyOutput unmarshals bd ready --json stdout into issues, returning
// ErrReadyTruncated when the envelope says the page was capped. bd <1.2.2
// (or any build that ignores BD_JSON_ENVELOPE) answers with a bare array
// and no pagination block; that degrades to a plain result with no sentinel,
// the status quo this method exists to improve on but not to break. Empty
// output stays an error here, not decodeReadyBoard's empty board: Ready
// reports a board, and a bd that printed nothing did not answer.
func parseReadyOutput(out []byte) ([]*Issue, error) {
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, errors.New("parsing bd ready output: empty answer")
	}
	return parseReadyBoard(out, bdReadyDefaultLimit)
}

// DecodeReadyBoard reads one buffered bd ready --json answer into its issues
// and, when bd reported the page cut, the *ErrReadyTruncated that says so.
// Empty output is an empty board: a tick with no ready work is a quiet board,
// not a failure. It is the reader behind Ready and ReadyFiltered, exported so
// a captured board fixture in another package runs through the same reader a
// live tick uses.
func DecodeReadyBoard(out []byte) ([]*Issue, *ErrReadyTruncated, error) {
	return decodeReadyBoardPage(out, bdReadyDefaultLimit)
}

// parseReadyBoard is decodeReadyBoardPage in the error-returning shape Ready
// and ReadyFiltered use: the issues found, plus the sentinel when the page was
// cut.
func parseReadyBoard(out []byte, cap int) ([]*Issue, error) {
	issues, capped, err := decodeReadyBoardPage(out, cap)
	if err != nil || capped == nil {
		return issues, err
	}
	return issues, capped
}

// decodeReadyBoardPage reads one buffered bd ready --json answer: the
// BD_JSON_ENVELOPE=1 envelope runReadyCLI asks for, or the bare array a bd
// that predates it prints. cap is the limit that bounded the query — the
// envelope carries what came back, never the cap — and rides on the sentinel
// when bd reports the page cut.
func decodeReadyBoardPage(out []byte, cap int) ([]*Issue, *ErrReadyTruncated, error) {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil, nil
	}
	if trimmed[0] != '{' {
		var issues []*Issue
		if err := json.Unmarshal(trimmed, &issues); err != nil {
			return nil, nil, fmt.Errorf("parsing bd ready output: %w", err)
		}
		return issues, nil, nil
	}

	var env readyEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, nil, fmt.Errorf("parsing bd ready envelope: %w", err)
	}
	data := env.Data
	if !hasReadyRows(data) {
		data = env.Issues
	}
	var issues []*Issue
	if err := json.Unmarshal(data, &issues); err != nil {
		return nil, nil, fmt.Errorf("parsing bd ready envelope data: %w", err)
	}
	if !env.Pagination.Truncated {
		return issues, nil, nil
	}
	return issues, &ErrReadyTruncated{
		Found:     env.Pagination.Returned,
		Cap:       cap,
		TrueCount: env.Pagination.Total,
	}, nil
}

// hasReadyRows reports whether a raw envelope key holds rows: present, and not
// the JSON literal null. A null data key answers nothing, so a populated
// issues key beside it still answers instead of the null hiding it.
func hasReadyRows(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

// Ready returns issues that are ready to work (not blocked). Bookkeeping
// families (mail, escalations, identity, merge queue, event records) are
// excluded server-side by the same --exclude flags ReadyDispatchable sends,
// so the ready query answers the same question on every path (gt-0q80).
//
// When the ready page came back capped at bd's default limit of 100, Ready
// returns the page AND an ErrReadyTruncated sentinel so a caller that needs
// the whole board can tell a full page from a whole board — a board whose
// size is silently 100 mis-sizes every count built on it (gt-m7pq).
//
// On a tracker-backed rig the tracker store answers and bd does not run.
func (b *Beads) Ready() ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.Ready()
	}
	out, err := b.runReadyCLI(readyCliArgs()...)
	if err != nil {
		return nil, err
	}

	return parseReadyOutput(out)
}

// ReadyAll returns every ready issue Ready would, uncapped, and errors on a
// page bd reports as truncated (gt-59o9). On a tracker-backed rig the tracker
// store answers and bd does not run.
func (b *Beads) ReadyAll() ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ReadyAll()
	}
	// One machine-mode bd ready --limit 0: bd's default page of 100 does not
	// apply, and the envelope's pagination says whether bd cut it anyway.
	args := append(readyCliArgs(), "--limit", "0")
	out, err := b.runMachine(args...)
	if err != nil {
		return nil, err
	}
	env, isEnvelope, err := decodeMachineEnvelope(out, "bd ready")
	if err != nil {
		return nil, err
	}
	data := bytes.TrimSpace(out)
	if isEnvelope {
		if env.Pagination != nil && env.Pagination.Truncated {
			return nil, fmt.Errorf("bd ready --limit 0 returned a truncated page (%d issues); refusing to read it as the whole board", env.Pagination.Returned)
		}
		data = env.Data
	}
	var issues []*Issue
	if err := json.Unmarshal(data, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd ready output: %w", err)
	}
	return issues, nil
}

// ReadyFiltered runs one ready query with opts' filters applied server-side
// (gt-p85pw.7), on the same BD_JSON_ENVELOPE=1 path Ready uses: the pagination
// verdict that makes a cut page a loud answer only arrives with the envelope,
// and machine mode wraps the payload in a different shape (runMachine).
//
// A page bd reports as cut comes back as the issues it did return AND an
// *ErrReadyTruncated sentinel, Ready's contract. Limit 0 asks for the whole
// board, so a caller that needs every row must not drop the sentinel; a
// positive Limit is one page, and the sentinel says more rows remain.
//
// On a *Beads built by NewPinned the query runs the pinned read-only policy
// every other pinned call does: BEADS_DIR resolves from the wrapper instead of
// an inherited one, and --allow-stale rides along when the installed bd takes
// it. TestReadyFilteredCarriesThePinnedReadOnlyPolicy pins both. On a
// tracker-backed rig the tracker store answers with the same filters and bd
// does not run.
func (b *Beads) ReadyFiltered(opts ReadyOptions) ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ReadyFiltered(opts)
	}
	out, err := b.runReadyCLI(ReadyArgs(opts)...)
	if err != nil {
		return nil, err
	}
	return parseReadyBoard(out, readyQueryCap(opts.Limit))
}

// readyQueryCap is the limit that bounded a ReadyFiltered query: a positive
// Limit is that page; zero is bd's whole-board request, which bd bounds at its
// default page if it cuts the answer anyway.
func readyQueryCap(limit int) int {
	if limit > 0 {
		return limit
	}
	return bdReadyDefaultLimit
}

// ReadyArgs is the bd argv ReadyFiltered runs for opts: the flags in one fixed
// order — --unassigned, one comma-joined --exclude-label, one comma-joined
// --exclude-type, --limit. That order is the spec dispatcher's board query
// (internal/cmd/spec.go), and exporting it lets that dispatcher's test pin the
// filters it asks for against the argv the seam builds. bd's flags take a
// single comma-joined list, so a label or type containing a comma cannot be
// expressed by any caller of this method.
func ReadyArgs(o ReadyOptions) []string {
	args := []string{"ready", "--json"}
	if o.Unassigned {
		args = append(args, "--unassigned")
	}
	if len(o.ExcludeLabels) > 0 {
		args = append(args, "--exclude-label", strings.Join(o.ExcludeLabels, ","))
	}
	if len(o.ExcludeTypes) > 0 {
		args = append(args, "--exclude-type", strings.Join(o.ExcludeTypes, ","))
	}
	return append(args, "--limit", strconv.Itoa(o.Limit))
}

// readyDispatchable is the *Beads path behind the exported free function
// ReadyDispatchable (ready_helpers.go): ready issues with the town's
// bookkeeping families (mail, escalations, identity, merge queue, event
// records) excluded server-side by the same filter Ready sends (gt-0q80): the
// --exclude-label/--exclude-type flags to bd. The exclusion travels with the
// query, so it holds no matter which table a bead's labels live in at scan
// time and whether they were hydrated into the response — a filterless fetch
// followed by a client-side IsNonDispatchableBead pass did not hold (gt-b9wq).
//
// On a tracker-backed rig the tracker store answers and bd does not run.
// On a bd build old enough to reject the exclude flags, this falls back to
// the unfiltered ready query; the caller's own IsNonDispatchableBead pass
// remains the backstop in that case.
func (b *Beads) readyDispatchable() ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ReadyFiltered(ReadyOptions{ExcludeLabels: constants.NonDispatchableBeadLabels, ExcludeTypes: readyDispatchableTypes})
	}
	out, err := b.runReadyCLI(readyCliArgs()...)
	if err != nil {
		if strings.Contains(err.Error(), "unknown flag") {
			out, err = b.runReadyCLI(readyBaseArgs()...)
		}
		if err != nil {
			return nil, err
		}
	}

	return parseReadyOutput(out)
}

// readyCliArgs is the bd invocation that carries the same exclusion:
// "ready --json" plus the exclude flags. The epic is excluded server-side too,
// as IsNonDispatchableBead excludes it client-side, so the two cannot disagree.
func readyCliArgs() []string {
	return []string{
		"ready", "--json",
		"--exclude-label", strings.Join(constants.NonDispatchableBeadLabels, ","),
		"--exclude-type", strings.Join(readyDispatchableTypes, ","),
	}
}

// readyDispatchableTypes is the excluded-type list shared by the tracker and bd ready queries.
var readyDispatchableTypes = append([]string{constants.EpicBeadType}, constants.NonDispatchableBeadTypes...)

// readyBaseArgs is the unfiltered "ready --json" invocation, the fallback for
// a bd build old enough to reject the exclude flags.
func readyBaseArgs() []string {
	return []string{"ready", "--json"}
}

// readyMolEnvelope is the shape bd ready --mol --json prints: one molecule's
// ready steps, each step object wrapping its issue beside the parallel-group
// metadata callers ignore (gt-e2d9d). Steps stays raw so a steps key that is
// absent (some other object shape) is distinguishable from one that is empty
// (a molecule with nothing ready).
type readyMolEnvelope struct {
	Steps json.RawMessage `json:"steps"`
}

// readyMolStep is one entry of that steps array.
type readyMolStep struct {
	Issue *Issue `json:"issue"`
}

// parseReadyMolOutput unmarshals bd ready --mol --json stdout into the ready
// step issues. A bd that predates the envelope answered with the bare issue
// array and still does; the first byte routes between the two. Every shape
// this parser does not understand — no steps key, a step with no issue — is
// an error, never a short or empty list: a molecule whose steps silently
// vanish stalls the checklist walk with no trace of why.
func parseReadyMolOutput(out []byte) ([]*Issue, error) {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		var issues []*Issue
		if err := json.Unmarshal(out, &issues); err != nil {
			return nil, fmt.Errorf("parsing bd ready --mol output: %w", err)
		}
		return issues, nil
	}

	var env readyMolEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, fmt.Errorf("parsing bd ready --mol envelope: %w", err)
	}
	if env.Steps == nil {
		return nil, fmt.Errorf("parsing bd ready --mol envelope: no steps array")
	}
	var steps []readyMolStep
	if err := json.Unmarshal(env.Steps, &steps); err != nil {
		return nil, fmt.Errorf("parsing bd ready --mol envelope steps: %w", err)
	}
	issues := make([]*Issue, 0, len(steps))
	for i, step := range steps {
		if step.Issue == nil {
			return nil, fmt.Errorf("parsing bd ready --mol envelope: step %d carries no issue", i+1)
		}
		issues = append(issues, step.Issue)
	}
	return issues, nil
}

// readyForMol is the *Beads path behind the exported free function
// ReadyForMol (ready_helpers.go): ready steps within a specific molecule.
// The molecule's own issue is never one of them. It delegates to bd ready
// --mol, which uses beads' canonical blocking semantics
// (blocked_issues_cache), handling all blocking types, transitive
// propagation, and conditional-blocks resolution.
func (b *Beads) readyForMol(moleculeID string) ([]*Issue, error) {
	out, err := b.run("ready", "--mol", moleculeID, "--json", "-n", "100")
	if err != nil {
		return nil, err
	}

	issues, err := parseReadyMolOutput(out)
	if err != nil {
		return nil, err
	}
	return withoutMoleculeRoot(issues, moleculeID), nil
}

// withoutMoleculeRoot drops the molecule's own issue from a ready-step list.
// bd ready --mol counts the root wisp among its own ready steps, and a walker
// that keeps it reads the root as a second ready step and continues to it
// instead of the next one, so the molecule never advances (gt-mejma).
func withoutMoleculeRoot(steps []*Issue, moleculeID string) []*Issue {
	kept := make([]*Issue, 0, len(steps))
	for _, step := range steps {
		if step.ID == moleculeID {
			continue
		}
		kept = append(kept, step)
	}
	return kept
}

// errFlagShapedID refuses an issue id that begins with a dash. bd reads a
// positional id that starts with "-" as a flag, so an id read from a log line
// or a bead field would choose bd's behavior instead of naming a bead
// (gt-ecfaa). The id itself is left out of the message: it comes from the same
// untrusted source.
var errFlagShapedID = errors.New("beads: issue id begins with a dash")

// refuseFlagShapedID reports an id bd would read as a flag. Every real bead id
// starts with a letter or a digit, so a caller that passes one is never
// refused (gt-ecfaa).
func refuseFlagShapedID(id string) error {
	if strings.HasPrefix(id, "-") {
		return errFlagShapedID
	}
	return nil
}

// Show returns detailed information about an issue.
func (b *Beads) Show(id string) (*Issue, error) {
	if err := refuseFlagShapedID(id); err != nil {
		return nil, err
	}
	if !b.noRoute {
		if target := b.forIssueID(id); target != b {
			return target.Show(id)
		}
	}
	store, err := b.trackerStore(id)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.Show(id)
	}

	out, err := b.run("show", id, "--json")
	if err != nil {
		return nil, err
	}

	// bd show --json returns an array with one element
	issues, err := parseShowIssues(out)
	if err != nil {
		return nil, err
	}

	if len(issues) == 0 {
		return nil, ErrNotFound
	}

	return issues[0], nil
}

// parseShowIssues reads the issue array bd show --json prints and fails on any
// other answer: unmarshalling a bare null into a slice leaves it empty with no
// error, so a show that never answered read as a bead the store does not hold
// (gt-avfip). bd's error envelope fails the array check too, so absence here
// never rests on bd's exit status (gt-d7b60).
func parseShowIssues(out []byte) ([]*Issue, error) {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("parsing bd show output: answer is not an issue array")
	}
	var issues []*Issue
	if err := json.Unmarshal(trimmed, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd show output: %w", err)
	}
	for i, issue := range issues {
		if issue == nil {
			return nil, fmt.Errorf("parsing bd show output: element %d is null, not an issue", i)
		}
		if issue.DependenciesUnread {
			// bd could not read the whole list, so the entries it did print
			// are not the set: one blocking entry marks the read failed, and
			// HasUnresolvedBlockers refuses the issue (gt-rxlpuq).
			issue.Dependencies = append(issue.Dependencies, IssueDep{
				ID:             UnreadDependencyID,
				Status:         "unread",
				DependencyType: "blocks",
			})
		}
	}
	return issues, nil
}

// ShowText returns bd show's text for one issue, with args passed through
// unchanged; id chooses the database, unless the wrapper is unrouted (NewPlain).
// On a tracker-backed rig the tracker store answers and bd does not run.
func (b *Beads) ShowText(id string, args []string) (string, error) {
	target := b
	if !b.noRoute {
		target = b.forIssueID(id)
	}
	store, err := target.trackerStore(id)
	if err != nil {
		return "", err
	}
	if store != nil {
		return store.ShowText(id, args)
	}
	// bd reads the Dolt port file from its working directory, not BEADS_DIR, so
	// the call runs in the database's own directory: forIssueID sets that
	// directory, and a polecat worktree's .beads holds only a redirect
	// (gt-p85pw.10).
	target = target.pinnedToBeadsDir(target.getResolvedBeadsDir())
	out, err := target.runText(append([]string{"show"}, args...)...)
	return string(out), err
}

// runText runs one read-only bd call whose stdout is bd's own prose, printed
// for a person: no machine envelope to unwrap, and no write mode to inherit.
func (b *Beads) runText(args ...string) ([]byte, error) {
	beadsDir := b.getResolvedBeadsDir()
	runEnv := append(b.buildRunEnv(), "BEADS_DIR="+beadsDir)
	runEnv = forceBDReadOnly(WithoutMachineEnv(runEnv))
	return b.runBdWithRetry(nil, nil, runEnv, args)
}

// ListByIDs reads the issues with the given ids from c in one `bd list --id`
// query, whatever their status, and returns them by id. An id the
// store does not hold is left out, and so is a wisp: the query reads the issues
// table, and does not follow an id's prefix to another store the way Show does.
//
// It is a query, not a per-id read, so it costs a fraction of ShowMultiple on a
// long list (bd show builds each issue's comments and dependencies one at a
// time; bd list does not). The issues it returns carry the fields bd list
// prints, which leave out the dependency and comment bodies bd show adds.
func ListByIDs(c Client, ids []string) (map[string]*Issue, error) {
	if len(ids) == 0 {
		return map[string]*Issue{}, nil
	}
	issues, err := c.List(ListOptions{Status: "all", IDs: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*Issue, len(issues))
	for _, issue := range issues {
		byID[issue.ID] = issue
	}
	return byID, nil
}

// Children returns the direct children of parentID: issues (or wisps) linked
// to it by a parent-child dependency.
//
// Deliberately does NOT use List(ListOptions{Parent: parentID}) (nor `bd
// list --parent` / `bd children`, which List shells out to): that path only
// queries the persistent "dependencies" table and misses ephemeral wisp
// children, whose parent-child edges live in a separate "wisp_dependencies"
// table that it never checks. `bd show --children` correctly unions both
// tables. Discovered via gt-43t7 (mol-polecat-work
// step wisps leaking without bound because closeDescendantsImpl couldn't
// find them to close).
//
// On a tracker-backed rig the tracker store answers and bd does not run.
func (b *Beads) Children(parentID string) ([]*Issue, error) {
	if !b.noRoute {
		if target := b.forIssueID(parentID); target != b {
			return target.Children(parentID)
		}
	}
	store, err := b.trackerStore(parentID)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.Children(parentID)
	}

	out, err := b.run("show", parentID, "--children", "--json")
	if err != nil {
		return nil, err
	}
	return parseChildrenJSON(out)
}

// ChildrenOf is Children for several parents in one `bd show --children`,
// keyed by parent. A molecule's steps share its prefix, so the call is
// routed by the first parent.
func (b *Beads) ChildrenOf(parentIDs ...string) (map[string][]*Issue, error) {
	if len(parentIDs) == 0 {
		return map[string][]*Issue{}, nil
	}
	if !b.noRoute {
		if target := b.forIssueID(parentIDs[0]); target != b {
			return target.ChildrenOf(parentIDs...)
		}
	}
	store, err := b.trackerStore(parentIDs...)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ChildrenOf(parentIDs...)
	}

	args := append([]string{"show"}, parentIDs...)
	out, err := b.run(append(args, "--children", "--json")...)
	if err != nil {
		return nil, err
	}
	return parseChildrenMapJSON(out)
}

// childrenGroups splits the top-level object of a `bd show --children --json`
// payload into child lists keyed by the parent ID bd reported. schema_version
// is the only metadata member bd writes; every other member must be a JSON
// array of issues, and one that is not — a number, an object, null — is an
// error naming that member.
//
// A null or otherwise non-array member is an error rather than "no children":
// callers read an empty list as a finished wisp, and bd emits [] for a childless
// parent (measured on bd 1.2.2: show_children.go initializes every parent to
// []). Keys are visited in sorted order, so neither the answer nor the error
// depends on map iteration order.
func childrenGroups(raw []byte) (map[string][]*Issue, error) {
	groups := make(map[string][]*Issue)
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return groups, nil
	}
	var wrapped map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, fmt.Errorf("parsing bd show --children output: %w", err)
	}
	keys := make([]string, 0, len(wrapped))
	for key := range wrapped {
		if key != "schema_version" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := bytes.TrimSpace(wrapped[key])
		if len(group) == 0 || group[0] != '[' {
			return nil, fmt.Errorf("parsing bd show --children output: %s is not a child list", key)
		}
		var children []*Issue
		if err := json.Unmarshal(group, &children); err != nil {
			return nil, fmt.Errorf("parsing bd show --children output: %s: %w", key, err)
		}
		groups[key] = children
	}
	return groups, nil
}

// parseChildrenJSON parses `bd show <id> --children --json` output. bd
// returns a map keyed by (resolved) parent ID plus a schema_version, e.g.
// {"gt-wisp-abc": [{...}, ...], "schema_version": 1}. Since Children always
// queries a single parent, take the sole child list rather than requiring its
// key to match the ID passed in (bd may resolve a partial or routed ID
// differently than what was given).
func parseChildrenJSON(raw []byte) ([]*Issue, error) {
	groups, err := childrenGroups(raw)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	switch len(keys) {
	case 0:
		return nil, nil
	case 1:
		return groups[keys[0]], nil
	default:
		return nil, fmt.Errorf("parsing bd show --children output: %d child lists (%s), want one", len(keys), strings.Join(keys, ", "))
	}
}

// parseChildrenMapJSON parses `bd show <ids...> --children --json`: one array
// per resolved parent ID, with childless parents dropped. A null member is an
// error (see childrenGroups).
func parseChildrenMapJSON(raw []byte) (map[string][]*Issue, error) {
	groups, err := childrenGroups(raw)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]*Issue, len(groups))
	for key, children := range groups {
		if len(children) > 0 {
			out[key] = children
		}
	}
	return out, nil
}

// ShowMultiple fetches multiple issues by ID, grouped by routed database.
// Returns a map of ID to Issue. Missing IDs are not included in the map.
// If one routed group fails, successful groups are returned with the error.
func (b *Beads) ShowMultiple(ids []string) (map[string]*Issue, error) {
	if len(ids) == 0 {
		return make(map[string]*Issue), nil
	}

	// Before routing: a malformed id must not reach a store, whichever store
	// it would have routed to (gt-ecfaa).
	for _, id := range ids {
		if err := refuseFlagShapedID(id); err != nil {
			return nil, err
		}
	}

	if !b.noRoute {
		fallbackDir := b.getResolvedBeadsDir()
		groups := make(map[string][]string)
		for _, id := range ids {
			targetDir := ResolveRoutingTarget(b.getTownRoot(), id, fallbackDir)
			groups[targetDir] = append(groups[targetDir], id)
		}

		if len(groups) > 1 || groups[fallbackDir] == nil {
			result := make(map[string]*Issue, len(ids))
			var firstErr error
			for targetDir, groupIDs := range groups {
				target := b
				if targetDir != fallbackDir {
					// pinnedToBeadsDir supplies the missing-parent workDir
					// fallback and carries isolation, the server port and the
					// town root; hand-rolling the wrapper dropped all three, so
					// a group whose rig was never checked out failed the whole
					// hydration on a chdir into a directory that does not exist
					// (gt-m0fvn).
					target = b.pinnedToBeadsDir(targetDir)
				}
				issues, err := target.showMultipleLocal(groupIDs)
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				for id, issue := range issues {
					result[id] = issue
				}
			}
			return result, firstErr
		}
	}

	return b.showMultipleLocal(ids)
}

func (b *Beads) showMultipleLocal(ids []string) (map[string]*Issue, error) {
	if len(ids) == 0 {
		return make(map[string]*Issue), nil
	}

	// This is the builder that turns ids into positional arguments, and not
	// every path to it goes through ShowMultiple: verifyBatchClosed re-reads a
	// closed batch here, so the refusal belongs at the builder rather than only
	// at the public wrapper (gt-ecfaa, gt-lw0mh). ShowMultiple keeps its own
	// check before routing so a malformed id refuses the whole call before any
	// store is reached.
	for _, id := range ids {
		if err := refuseFlagShapedID(id); err != nil {
			return nil, err
		}
	}

	// Each routed group reaches this builder through its own target, so the
	// store that answers is the one that group's database resolves to.
	store, err := b.trackerStore(ids...)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.ShowMultiple(ids)
	}

	// bd show supports multiple IDs
	args := append([]string{"show", "--json"}, ids...)
	out, err := b.run(args...)
	if err != nil {
		found, ok := partialShowFound(err)
		if !ok {
			return nil, fmt.Errorf("bd show: %w", err)
		}
		out = found
	}

	issues, err := parseShowIssues(out)
	if err != nil {
		return nil, err
	}

	result := make(map[string]*Issue, len(issues))
	for _, issue := range issues {
		result[issue.ID] = issue
	}

	return result, nil
}

// partialShowFound returns the issues a multi-id bd show found when the only
// ids it failed on are ones it says do not exist (machine mode: partial, exit
// 22, every failed id not_found). ShowMultiple leaves missing ids out, so that
// is an answer, not a failure; any other failed id leaves it unknown.
func partialShowFound(err error) ([]byte, bool) {
	kind, failed, ok := machineErrorOf(err)
	if !ok || kind != "partial" || len(failed) == 0 {
		return nil, false
	}
	for _, f := range failed {
		if f.Kind != "not_found" {
			return nil, false
		}
	}
	var ue *unavailableError
	if !errors.As(err, &ue) {
		return nil, false
	}
	env, isEnv, _ := decodeMachineEnvelope(ue.stdout, "bd show")
	if !isEnv || len(env.Data) == 0 {
		return nil, false
	}
	return env.Data, true
}

// Blocked returns issues that are blocked by dependencies. On a tracker-backed
// rig the tracker store answers and bd does not run.
func (b *Beads) Blocked() ([]*Issue, error) {
	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.Blocked()
	}
	out, err := b.run("blocked", "--json")
	if err != nil {
		return nil, err
	}

	var issues []*Issue
	if err := json.Unmarshal(out, &issues); err != nil {
		return nil, fmt.Errorf("parsing bd blocked output: %w", err)
	}

	return issues, nil
}

// Create creates a new issue and returns it.
// If opts.Actor is empty, it defaults to the BD_ACTOR environment variable.
// This ensures created_by is populated for issue provenance tracking.
func (b *Beads) Create(opts CreateOptions) (*Issue, error) {
	// Guard against flag-like titles (gt-e0kx5: --help garbage beads)
	if IsFlagLikeTitle(opts.Title) {
		return nil, fmt.Errorf("refusing to create bead: %w (got %q)", ErrFlagTitle, opts.Title)
	}

	targetDir, err := b.targetBeadsDirForCreate(opts)
	if err != nil {
		return nil, err
	}
	if targetDir != "" && targetDir != b.getResolvedBeadsDir() {
		bdForCreate := newBeads(beadsFields{
			workDir:    b.workDir,
			beadsDir:   targetDir,
			serverPort: b.serverPort,
			isolated:   b.isolated,
			exec:       b.exec,
			bin:        b.bin,
			baseEnv:    b.baseEnv,
			actor:      b.actor,
			observe:    b.observe,
		})
		bdForCreate.trackerOpen = b.trackerOpen
		return bdForCreate.Create(opts)
	}

	store, err := b.trackerStore()
	if err != nil {
		return nil, err
	}
	if store != nil {
		// The tracker refuses a named actor; daemon patrols name one.
		opts.Actor = ""
		return store.Create(opts)
	}

	args := []string{"create", "--json"}

	if opts.ID != "" {
		args = append(args, "--id="+opts.ID)
		if NeedsForceForID(opts.ID) {
			args = append(args, "--force")
		}
	}
	if opts.Title != "" {
		args = append(args, "--title="+opts.Title)
	}
	if opts.EventKind != "" {
		args = append(args, "--type=event", "--event-category="+opts.EventKind)
		if opts.EventPayload != "" {
			args = append(args, "--event-payload="+opts.EventPayload)
		}
	}
	// Labels takes precedence; fall back to deprecated single-label/Type fields.
	if len(opts.Labels) > 0 {
		args = append(args, "--labels="+strings.Join(opts.Labels, ","))
	} else if opts.Label != "" {
		args = append(args, "--labels="+opts.Label)
	} else if opts.Type != "" {
		args = append(args, "--labels=gt:"+opts.Type)
	}
	if opts.Priority >= 0 {
		args = append(args, fmt.Sprintf("--priority=%d", opts.Priority))
	}
	if opts.Description != "" {
		args = append(args, "--description="+opts.Description)
	}
	if opts.Acceptance != "" {
		args = append(args, "--acceptance="+opts.Acceptance)
	}
	if opts.Parent != "" {
		args = append(args, "--parent="+opts.Parent)
	}
	if opts.Assignee != "" {
		args = append(args, "--assignee="+opts.Assignee)
	}
	if opts.Ephemeral {
		args = append(args, "--ephemeral")
	}
	// Default Actor from BD_ACTOR env var if not specified
	// Uses getActor() to respect isolated mode (tests)
	actor := opts.Actor
	if actor == "" {
		actor = b.getActor()
	}
	if actor != "" {
		args = append(args, "--actor="+actor)
	}

	out, err := b.run(args...)
	if err != nil {
		return nil, err
	}

	var issue Issue
	if err := json.Unmarshal(out, &issue); err != nil {
		return nil, fmt.Errorf("parsing bd create output: %w", err)
	}

	return &issue, nil
}

// createWithID creates an issue with a specific ID, the create path the
// agent-bead store uses. It is useful for agent beads, role beads, and other
// beads that need deterministic IDs rather than auto-generated ones.
func (b *Beads) createWithID(id string, opts CreateOptions) (*Issue, error) {
	// Guard against flag-like titles (gt-e0kx5: --help garbage beads)
	if IsFlagLikeTitle(opts.Title) {
		return nil, fmt.Errorf("refusing to create bead: %w (got %q)", ErrFlagTitle, opts.Title)
	}

	targetDir, err := b.targetBeadsDirForCreate(opts)
	if err != nil {
		return nil, err
	}
	if targetDir != "" && targetDir != b.getResolvedBeadsDir() {
		bdForCreate := newBeads(beadsFields{
			workDir:    b.workDir,
			beadsDir:   targetDir,
			serverPort: b.serverPort,
			isolated:   b.isolated,
			exec:       b.exec,
			bin:        b.bin,
			baseEnv:    b.baseEnv,
			actor:      b.actor,
			observe:    b.observe,
		})
		bdForCreate.trackerOpen = b.trackerOpen
		return bdForCreate.createWithID(id, opts)
	}

	args := []string{"create", "--json", "--id=" + id}
	if NeedsForceForID(id) {
		args = append(args, "--force")
	}

	if opts.Title != "" {
		args = append(args, "--title="+opts.Title)
	}
	// Labels takes precedence; fall back to deprecated single-label/Type fields.
	if len(opts.Labels) > 0 {
		args = append(args, "--labels="+strings.Join(opts.Labels, ","))
	} else if opts.Label != "" {
		args = append(args, "--labels="+opts.Label)
	} else if opts.Type != "" {
		args = append(args, "--labels=gt:"+opts.Type)
	}
	if opts.Priority >= 0 {
		args = append(args, fmt.Sprintf("--priority=%d", opts.Priority))
	}
	if opts.Description != "" {
		args = append(args, "--description="+opts.Description)
	}
	if opts.Acceptance != "" {
		args = append(args, "--acceptance="+opts.Acceptance)
	}
	if opts.Parent != "" {
		args = append(args, "--parent="+opts.Parent)
	}
	// Default Actor from BD_ACTOR env var if not specified
	// Uses getActor() to respect isolated mode (tests)
	actor := opts.Actor
	if actor == "" {
		actor = b.getActor()
	}
	if actor != "" {
		args = append(args, "--actor="+actor)
	}

	out, err := b.run(args...)
	if err != nil {
		return nil, err
	}

	var issue Issue
	if err := json.Unmarshal(out, &issue); err != nil {
		return nil, fmt.Errorf("parsing bd create output: %w", err)
	}

	return &issue, nil
}

// Update updates an existing issue.
func (b *Beads) Update(id string, opts UpdateOptions) error {
	if !b.noRoute {
		if target := b.forIssueID(id); target != b {
			return target.Update(id, opts)
		}
	}
	store, err := b.trackerStore(id)
	if err != nil {
		return err
	}
	if store != nil {
		return store.Update(id, opts)
	}

	args := []string{"update", id}
	var stdinData []byte

	if opts.Force {
		args = append(args, "--force")
	}
	if opts.Persistent {
		args = append(args, "--persistent")
	}

	if opts.Title != nil {
		args = append(args, "--title="+*opts.Title)
	}
	if opts.Status != nil {
		args = append(args, "--status="+*opts.Status)
	}
	if opts.IfStatus != "" {
		args = append(args, "--if-status="+opts.IfStatus)
	}
	if opts.IfAssignee != nil {
		args = append(args, "--if-assignee="+*opts.IfAssignee)
	}
	if opts.IfRevision != nil {
		args = append(args, fmt.Sprintf("--if-revision=%d", *opts.IfRevision))
	}
	if opts.Priority != nil {
		args = append(args, fmt.Sprintf("--priority=%d", *opts.Priority))
	}
	if opts.Description != nil {
		args = append(args, "--body-file=-")
		stdinData = []byte(*opts.Description)
		if *opts.Description == "" {
			args = append(args, "--allow-empty-description")
			stdinData = []byte{}
		}
	}
	if opts.Assignee != nil {
		args = append(args, "--assignee="+*opts.Assignee)
	}
	if opts.IfAcceptance != "" {
		// The guard is for the criteria write. Without one there is nothing to
		// guard, so refuse here rather than hand bd a guard it has no write for.
		if opts.Acceptance == nil {
			return fmt.Errorf("update %s: IfAcceptance needs Acceptance set: a guard with no criteria write", id)
		}
		args = append(args, "--if-acceptance="+opts.IfAcceptance)
	}
	if opts.Acceptance != nil {
		args = append(args, "--acceptance="+*opts.Acceptance)
	}
	if opts.Notes != nil {
		// The joined form takes a dash-leading note as the value.
		args = append(args, "--notes="+*opts.Notes)
	}
	if opts.AppendNotes != "" {
		// The joined form takes a dash-leading note as the value (gt-1q9nl).
		args = append(args, "--append-notes="+opts.AppendNotes)
	}
	for _, pair := range opts.SetMetadata {
		args = append(args, "--set-metadata="+pair)
	}
	for _, key := range opts.UnsetMetadata {
		args = append(args, "--unset-metadata="+key)
	}
	// Label operations: set-labels replaces all, otherwise use add/remove
	if len(opts.SetLabels) > 0 {
		for _, label := range opts.SetLabels {
			args = append(args, "--set-labels="+label)
		}
	} else {
		for _, label := range opts.AddLabels {
			args = append(args, "--add-label="+label)
		}
		for _, label := range opts.RemoveLabels {
			args = append(args, "--remove-label="+label)
		}
	}

	_, err = b.runWithStdin(stdinData, args...)
	return err
}

// AddComment appends a comment to an issue, routing by issue ID when needed.
// On a tracker-backed rig the comment goes to the tracker store as the writer's
// name (storeAuthor), or as the store's own actor when no name is set.
func (b *Beads) AddComment(id, comment string) error {
	if !b.noRoute {
		if target := b.forIssueID(id); target != b {
			return target.AddComment(id, comment)
		}
	}
	store, err := b.trackerStore(id)
	if err != nil {
		return err
	}
	if store != nil {
		if author := b.storeAuthor(); author != "" {
			return store.AddCommentAs(id, author, comment)
		}
		return store.AddComment(id, comment)
	}

	args := []string{"comments", "add", id}
	if strings.HasPrefix(comment, "-") {
		// bd reads a bare argument that starts with a dash as flags, so
		// "- [ ] x" failed the call with "unknown shorthand flag: ' '".
		// The separator ends flag parsing; everything after it is positional,
		// so bd takes the text as the comment (gt-m0fvn).
		args = append(args, "--")
	}
	_, err = b.run(append(args, comment)...)
	return err
}

// AddCommentAs appends a comment recorded as written by author. On a
// tracker-backed rig the tracker store records it.
func (b *Beads) AddCommentAs(id, author, comment string) error {
	if !b.noRoute {
		if target := b.forIssueID(id); target != b {
			return target.AddCommentAs(id, author, comment)
		}
	}
	store, err := b.trackerStore(id)
	if err != nil {
		return err
	}
	if store != nil {
		return store.AddCommentAs(id, author, comment)
	}

	// --author leads the comment because the separator below needs the text
	// last: everything after "--" is positional, so --author would be read as
	// another argument.
	args := []string{"comments", "add", id, "--author", author}
	if strings.HasPrefix(comment, "-") {
		// A bare argument starting with a dash is read as flags, which failed
		// the call with "unknown shorthand flag: ' '". "--" ends flag parsing
		// and leaves the comment positional (gt-1q9nl).
		args = append(args, "--")
	}
	_, err = b.run(append(args, comment)...)
	return err
}

// Comments returns comments for an issue, routing by issue ID when needed.
func (b *Beads) Comments(id string) ([]Comment, error) {
	if !b.noRoute {
		if target := b.forIssueID(id); target != b {
			return target.Comments(id)
		}
	}
	store, err := b.trackerStore(id)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.Comments(id)
	}

	out, err := b.run("comments", id, "--json")
	if err != nil {
		return nil, err
	}
	var comments []Comment
	if err := json.Unmarshal(out, &comments); err != nil {
		return nil, fmt.Errorf("parsing comments: %w", err)
	}
	return comments, nil
}

func (b *Beads) deleteBead(id string) error {
	_, err := b.run("delete", id, "--force")
	return err
}

type closeOptions struct {
	reason     string
	withReason bool
	force      bool
}

// Close closes one or more issues. On a Dolt rig, a runtime session ID set in
// the environment is passed to bd close for work attribution tracking (see
// decision 009-session-events-architecture.md). On a tracker rig the close goes
// to the tracker store, which has no session field, so no session ID is sent;
// that is accepted. A batch that closes some of its issues returns a
// *PartialCloseError naming the closed and not-closed ids.
func (b *Beads) Close(ids ...string) error {
	return b.closeWithOptions(closeOptions{}, ids...)
}

// CloseWithReason closes one or more issues with a reason. Session attribution
// and partial-close reporting are as for Close.
func (b *Beads) CloseWithReason(reason string, ids ...string) error {
	return b.closeWithOptions(closeOptions{reason: reason, withReason: true}, ids...)
}

// ForceCloseWithReason closes one or more issues with --force, bypassing
// dependency checks. Used by gt done where the polecat is about to be nuked
// and open molecule wisps should not block issue closure. Session attribution
// and partial-close reporting are as for Close.
func (b *Beads) ForceCloseWithReason(reason string, ids ...string) error {
	return b.closeWithOptions(closeOptions{reason: reason, withReason: true, force: true}, ids...)
}

func (b *Beads) closeWithOptions(opts closeOptions, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}

	if !b.noRoute {
		groups := make(map[string][]string)
		targets := make(map[string]*Beads)
		var dirOrder []string
		currentDir := b.getResolvedBeadsDir()
		for _, id := range ids {
			target := b.forIssueID(id)
			targetDir := target.getResolvedBeadsDir()
			if groups[targetDir] == nil {
				dirOrder = append(dirOrder, targetDir)
			}
			groups[targetDir] = append(groups[targetDir], id)
			targets[targetDir] = target
		}
		if len(groups) > 1 || groups[currentDir] == nil {
			// Each database closes its own group. A refused issue in one
			// group does not stop the others; the partial results merge
			// into one *PartialCloseError.
			partial := &PartialCloseError{}
			var failures []error
			for _, targetDir := range dirOrder {
				groupIDs := groups[targetDir]
				err := targets[targetDir].closeInCurrentDB(opts, groupIDs...)
				var pe *PartialCloseError
				switch {
				case err == nil:
					partial.Closed = append(partial.Closed, groupIDs...)
				case errors.As(err, &pe):
					partial.Closed = append(partial.Closed, pe.Closed...)
					partial.NotClosed = append(partial.NotClosed, pe.NotClosed...)
				default:
					// A plain failure says nothing about which of its
					// group's issues closed, so they all count as not
					// closed; the other groups still run.
					failures = append(failures, err)
				}
			}
			if len(failures) > 0 {
				err := errors.Join(failures...)
				if len(partial.NotClosed) > 0 {
					err = errors.Join(ErrCloseRefused, err)
				}
				return notClosedExcept(ids, partial.Closed, err)
			}
			if len(partial.NotClosed) == 0 {
				return nil
			}
			return partial
		}
	}

	return b.closeInCurrentDB(opts, ids...)
}

func (b *Beads) closeInCurrentDB(opts closeOptions, ids ...string) error {
	store, err := b.trackerStore(ids...)
	if err != nil {
		return err
	}
	if store != nil {
		return closeInStore(store, opts, ids...)
	}

	args := append([]string{"close"}, ids...)
	if opts.withReason {
		args = append(args, "--reason="+opts.reason)
	}
	if opts.force {
		args = append(args, "--force")
	}

	// Pass session ID for work attribution if available
	if sessionID := runtime.SessionIDFromEnv(); sessionID != "" {
		args = append(args, "--session="+sessionID)
	}

	// Machine mode: bd's exit status and envelope say which ids of a batch
	// failed. Only the exit status is read on success, so the envelope's
	// wrapping of stdout changes nothing here.
	if _, err := b.runMachine(args...); err != nil {
		if len(ids) < 2 {
			return err
		}
		// A batch splits its own failures, forced ones included: --force
		// bypasses bd's policy refusals, not its resolution of each id, so
		// a forced batch naming an id bd cannot resolve still closes the
		// rest and says so (be-sut).
		return b.batchCloseFailure(ids, err)
	}
	if opts.force || len(ids) < 2 {
		// bd fails a single refused issue, and --force refuses none.
		return nil
	}
	// A bd from before the machine surface skips a refused issue in a batch
	// and still exits 0.
	return b.verifyBatchClosed(ids)
}

// closeInStore closes ids through a tracker store with the close variant opts
// names. The store takes no session id, so bd's --session attribution is not
// sent on this path. The store's error is returned as it is: a batch the store
// closes in part comes back as the *PartialCloseError it built, unchanged.
func closeInStore(store TrackerStore, opts closeOptions, ids ...string) error {
	switch {
	case opts.force:
		return store.ForceCloseWithReason(opts.reason, ids...)
	case opts.withReason:
		return store.CloseWithReason(opts.reason, ids...)
	}
	return store.Close(ids...)
}

// batchCloseFailure turns a failed multi-issue close into the
// *PartialCloseError callers split on. bd with the machine surface names the
// failed ids (partial, exit 22) or refuses the whole batch (refused, exit
// 21); a bd without it exits 1 with prose, so the batch is re-read. Only a
// re-read that fails returns bd's error as is.
func (b *Beads) batchCloseFailure(ids []string, err error) error {
	switch kind, failed, ok := machineErrorOf(err); {
	case ok && kind == "partial":
		notClosed := make(map[string]bool, len(failed))
		allRefused := len(failed) > 0
		allMissing := len(failed) > 0
		for _, f := range failed {
			notClosed[f.ID] = true
			if f.Kind != "refused" {
				allRefused = false
			}
			if f.Kind != "not_found" {
				allMissing = false
			}
		}
		pe := &PartialCloseError{Err: err}
		switch {
		case allRefused:
			pe.Err = errors.Join(ErrCloseRefused, err)
		case allMissing:
			// bd closes every id a batch can resolve and reports the ids it
			// cannot as not_found beside them (be-sut), so a batch naming a
			// gone id closes the rest and still answers not-found for it.
			pe.Err = errors.Join(ErrNotFound, err)
		}
		for _, id := range ids {
			if notClosed[id] {
				pe.NotClosed = append(pe.NotClosed, id)
			} else {
				pe.Closed = append(pe.Closed, id)
			}
		}
		return pe
	case ok && kind == "refused":
		return &PartialCloseError{NotClosed: append([]string(nil), ids...), Err: errors.Join(ErrCloseRefused, err)}
	case ok:
		// Another typed failure (not_found, store_unavailable, ...) is not a
		// partial close: bd says nothing about individual ids.
		return err
	}
	got := b.verifyBatchClosed(ids)
	var pe *PartialCloseError
	switch {
	case got == nil:
		// Every issue is closed despite bd's failure: the batch landed.
		return nil
	case errors.As(got, &pe):
		pe.Err = err
		return pe
	default:
		return err
	}
}

// notClosedExcept is the *PartialCloseError for a batch of ids of which
// only closed closed, the rest for cause.
func notClosedExcept(ids, closed []string, cause error) *PartialCloseError {
	done := make(map[string]bool, len(closed))
	for _, id := range closed {
		done[id] = true
	}
	pe := &PartialCloseError{Closed: closed, Err: cause}
	for _, id := range ids {
		if !done[id] {
			pe.NotClosed = append(pe.NotClosed, id)
		}
	}
	return pe
}

// verifyBatchClosed re-reads the issues of a multi-issue close. bd builds
// from before the machine surface skip a refused issue in a batch and still
// exit 0, and exit 1 with prose on other partial failures, so the issues
// still open are the ones that did not close. bd with the machine surface
// names them itself (batchCloseFailure).
func (b *Beads) verifyBatchClosed(ids []string) error {
	got, err := b.showMultipleLocal(ids)
	if err != nil {
		return fmt.Errorf("re-reading %d closed issue(s): %w", len(ids), err)
	}
	pe := &PartialCloseError{}
	for _, id := range ids {
		if is, ok := got[id]; ok && is.Status == string(StatusClosed) {
			pe.Closed = append(pe.Closed, id)
		} else {
			pe.NotClosed = append(pe.NotClosed, id)
		}
	}
	if len(pe.NotClosed) == 0 {
		return nil
	}
	return pe
}

// Release moves an in_progress issue back to open status and clears its
// assignee. It does not force: bd refuses a release of an issue another actor
// still holds in_progress (gt-v8ujv), so recovering a dead worker's claim is
// ReleaseIfAssignee or TransferIfAssignee, not this.
func (b *Beads) Release(id string) error {
	store, err := b.idTrackerStore(id)
	if err != nil {
		return err
	}
	if store != nil {
		return store.Release(id)
	}
	_, err = b.run("update", id, "--status=open", "--assignee=")
	return err
}

// AddDependency adds a dependency: issue depends on dependsOn.
func (b *Beads) AddDependency(issue, dependsOn string) error {
	store, err := b.idTrackerStore(issue, dependsOn)
	if err != nil {
		return err
	}
	if store != nil {
		return store.AddDependency(issue, dependsOn)
	}
	_, err = b.run("dep", "add", issue, dependsOn)
	return err
}

// AddTypedDependency records that issue depends on dependsOn with relation
// depType, through bd dep add --type. It is one of the writes moved off the
// library (gt-7iwy0.2). On a tracker-backed rig the tracker store records it.
func (b *Beads) AddTypedDependency(issue, dependsOn, depType string) error {
	store, err := b.idTrackerStore(issue, dependsOn)
	if err != nil {
		return err
	}
	if store != nil {
		return store.AddTypedDependency(issue, dependsOn, depType)
	}
	_, err = b.run("dep", "add", issue, dependsOn, "--type="+depType)
	return err
}

// DepList returns the issues id depends on in this database (bd dep list
// --direction=down), each with its relation in DependencyType; depType ""
// keeps every relation. Targets in other databases are left out, since bd
// joins the edges with its own issues table.
func (b *Beads) DepList(id, depType string) ([]IssueDep, error) {
	store, err := b.idTrackerStore(id)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.DepList(id, depType)
	}
	return b.depList(id, "down", depType)
}

// DepListUp returns the issues that depend on id in this database (bd dep
// list --direction=up), each with its relation in DependencyType; depType ""
// keeps every relation. A wisp dependent is included: measured on bd 1.2.2,
// dep list up of a bead carrying a molecule bond listed the bonded wisp beside
// the durable dependents, so the wisp-aware read needs no second call.
// Cited run (2026-10-31, bd 1.2.2, read-only against the gastown rig database):
// `bd dep list gt-r8n8z --direction=up --json` returned one dependent,
// gt-wisp-1uf21r (issue_type molecule, ephemeral true, dependency_type blocks).
// The fixture in dep_list_up_test.go records that answer shape.
func (b *Beads) DepListUp(id, depType string) ([]IssueDep, error) {
	store, err := b.idTrackerStore(id)
	if err != nil {
		return nil, err
	}
	if store != nil {
		return store.DepListUp(id, depType)
	}
	return b.depList(id, "up", depType)
}

// depList reads one direction of id's dependency edges.
func (b *Beads) depList(id, direction, depType string) ([]IssueDep, error) {
	args := []string{"dep", "list", id, "--direction=" + direction, "--json"}
	if depType != "" {
		args = append(args, "--type="+depType)
	}
	out, err := b.run(args...)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var deps []IssueDep
	if err := json.Unmarshal(out, &deps); err != nil {
		return nil, fmt.Errorf("parsing bd dep list output: %w", err)
	}
	return deps, nil
}

// RemoveDependency removes a dependency.
//
// bd's dep remove maintains is_blocked, the journal and row_lock itself
// (gt-fcxe9.11).
func (b *Beads) RemoveDependency(issue, dependsOn string) error {
	store, err := b.idTrackerStore(issue, dependsOn)
	if err != nil {
		return err
	}
	if store != nil {
		return store.RemoveDependency(issue, dependsOn)
	}
	_, err = b.run("dep", "remove", issue, dependsOn)
	return err
}

// IsBeadsRepo checks if the working directory is a beads repository.
// ZFC: Check file existence directly instead of parsing bd errors.
func (b *Beads) IsBeadsRepo() bool {
	beadsDir := ResolveBeadsDir(b.workDir)
	info, err := os.Stat(beadsDir)
	return err == nil && info.IsDir()
}

// primeContent is the Gas Town PRIME.md content that provides essential context
// for crew and polecat workers. This is the fallback if the SessionStart hook
// fails, so it carries the same text as the rig's tracked .beads/PRIME.md:
// TestPrimeContentMatchesTrackedPRIME pins the two together, and a re-sync that
// edits one without the other fails the gate instead of drifting (gt-lq5kw).
const primeContent = `# Gas Town Worker Context

> **Context Recovery**: Run ` + "`gt prime`" + ` for full context after compaction or new session.

## The Propulsion Principle (GUPP)

**If you find work on your hook, YOU RUN IT.**

No confirmation. No waiting. No announcements. The hook having work IS the assignment.
This is physics, not politeness. Gas Town is a steam engine - you are a piston.

**Failure mode we're preventing:**
- Agent starts with work on hook
- Agent announces itself and waits for human to say "ok go"
- Human is AFK / trusting the engine to run
- Work sits idle. The whole system stalls.

## Startup Protocol

1. Check your hook: ` + "`gt mol status`" + `
2. If work is hooked → EXECUTE (no announcement, no waiting)
3. If hook empty → Check mail: ` + "`gt mail inbox`" + `
4. Still nothing? Wait for user instructions

## Key Commands

- ` + "`gt prime`" + ` - Get full role context (run after compaction)
- ` + "`gt mol status`" + ` - Check your hooked work
- ` + "`gt mail inbox`" + ` - Check for messages
- ` + "`gt bead ready`" + ` - Find available work (no blockers)

## Filing a work bead (shape it first)

Before writing a work bead, read the Writing a bead guide
(` + "`docs/guides/writing-a-bead.md`" + `): the sections the shape lint requires,
including the ` + "`## Gate`" + ` line that names what the landing gate runs, and the
change budget. After ` + "`bd create`" + `, run ` + "`gt spec lint <id> --estimate`" + ` before
you walk away; the lint names the first field to fix. A bead you will land
yourself needs no shape.

## Session Close Protocol

Before signaling completion:
1. git status (check what changed)
2. git add <files> (stage code changes)
3. git commit -m "..." (commit code)
4. git push (push to remote)
5. ` + "`gt done`" + ` (submit for landing and exit)

**Polecats MUST call ` + "`gt done`" + ` - this submits work and exits the session.**
`

// ProvisionPrimeMD writes the Gas Town PRIME.md file to the specified beads directory.
// This provides essential Gas Town context (GUPP, startup protocol) as a fallback
// if the SessionStart hook fails. The PRIME.md is read by bd prime.
//
// The beadsDir should be the actual beads directory (after following any redirect).
// Returns nil if PRIME.md already exists (idempotent).
func ProvisionPrimeMD(beadsDir string) error {
	primePath := filepath.Join(beadsDir, "PRIME.md")

	// Check if already exists - don't overwrite customizations
	if _, err := os.Stat(primePath); err == nil {
		return nil // Already exists, don't overwrite
	}

	// Create .beads directory if it doesn't exist
	if err := os.MkdirAll(beadsDir, 0755); err != nil {
		return fmt.Errorf("creating beads dir: %w", err)
	}

	// Write PRIME.md
	if err := os.WriteFile(primePath, []byte(primeContent), 0644); err != nil {
		return fmt.Errorf("writing PRIME.md: %w", err)
	}

	return nil
}

// ProvisionPrimeMDForWorktree provisions PRIME.md for a worktree by following its redirect.
// This is the main entry point for crew/polecat provisioning.
func ProvisionPrimeMDForWorktree(worktreePath string) error {
	// Resolve the beads directory (follows redirect chain)
	beadsDir := ResolveBeadsDir(worktreePath)

	// Provision PRIME.md in the target directory
	return ProvisionPrimeMD(beadsDir)
}
