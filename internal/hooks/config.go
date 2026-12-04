// Package hooks provides centralized Claude Code hook management for Gas Town.
//
// It manages a base hook configuration and per-role/per-rig overrides,
// generating .claude/settings.json files for all agents in the workspace.
package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/steveyegge/gastown/internal/atomicfile"
)

// HookEntry represents a single hook matcher with its associated hooks.
type HookEntry struct {
	Matcher string `json:"matcher"`
	Hooks   []Hook `json:"hooks"`
}

// shellExecutingToolMatcher is the bare-tool-name PreToolUse matcher for
// every Claude Code tool whose tool_input carries a "command" field a
// self-filtering guard can read (extractCommand's tool_input.command path,
// tap_guard_dangerous.go). Bash is the original synchronous tool; Monitor
// runs the same command shape as a background/streaming watch and was
// invisible to every guard below until it was added here — a polecat could
// run 'rm -rf', a force push, or an unwrapped test suite through Monitor and
// skip pr-workflow, dangerous-command, container-suite and bd-close-invariant
// entirely, since Claude Code's hooks[].matcher only ever matches the tool
// name (gt-5ihs) and none of these matchers named "Monitor" (gt-vx2mm).
//
// Add a tool here whenever Claude Code ships another one whose tool_input
// carries a "command" field for a shell invocation (e.g. a future
// BashOutput-style variant that re-executes rather than only reading
// output). A guard that instead switches on tool_name (polecat-paths,
// permission-request) needs its own case added alongside this matcher —
// widening the matcher alone does not teach those guards a new tool shape.
const shellExecutingToolMatcher = "Bash|Monitor"

// Hook represents an individual hook command.
type Hook struct {
	Type    string `json:"type"` // "command"
	Command string `json:"command"`
	// If holds a permission-rule-style condition (e.g. "Bash(gh pr create*)")
	// that Claude Code evaluates against the tool call in addition to the
	// entry's Matcher. Matcher only ever matches the TOOL NAME (exact or
	// regex, e.g. "Bash"); command-pattern conditions belong here, not in
	// Matcher — a pattern written into Matcher never fires (gt-5ihs).
	//
	// No BUILT-IN guard sets this field (gt-3mp1): Claude Code's "if"
	// evaluator resolves commands it cannot statically analyze (a brace
	// group containing a quoted string, an argument-position $(...)
	// substitution) as matching ANY pattern, so a deny hook gated by a
	// leading-* glob fires on unrelated commands. Each built-in guard reads
	// tool_input.command off stdin and self-filters instead. The field
	// remains for operator-supplied overrides, which may carry their own
	// conditions. TestBuiltinHooksNeverUseIf asserts the invariant.
	If string `json:"if,omitempty"`
}

// HooksConfig represents the hooks section of a Claude Code settings.json.
type HooksConfig struct {
	PreToolUse        []HookEntry `json:"PreToolUse,omitempty"`
	PostToolUse       []HookEntry `json:"PostToolUse,omitempty"`
	PermissionRequest []HookEntry `json:"PermissionRequest,omitempty"`
	SessionStart      []HookEntry `json:"SessionStart,omitempty"`
	Stop              []HookEntry `json:"Stop,omitempty"`
	PreCompact        []HookEntry `json:"PreCompact,omitempty"`
	UserPromptSubmit  []HookEntry `json:"UserPromptSubmit,omitempty"`
	WorktreeCreate    []HookEntry `json:"WorktreeCreate,omitempty"`
	WorktreeRemove    []HookEntry `json:"WorktreeRemove,omitempty"`
}

// SettingsJSON represents the full Claude Code settings.json structure.
// Unknown fields are preserved during sync via the Extra map.
type SettingsJSON struct {
	EditorMode     string          `json:"-"`
	EnabledPlugins map[string]bool `json:"-"`
	Hooks          HooksConfig     `json:"-"`
	// Extra holds all raw fields for roundtrip preservation.
	Extra map[string]json.RawMessage `json:"-"`
}

// SettingsIntegrityError indicates a malformed settings.json that should be
// treated as a fail-closed integrity violation by callers.
type SettingsIntegrityError struct {
	Path string
	Err  error
}

func (e *SettingsIntegrityError) Error() string {
	return fmt.Sprintf("settings integrity violation at %s: %v", e.Path, e.Err)
}

func (e *SettingsIntegrityError) Unwrap() error {
	return e.Err
}

// IsSettingsIntegrityError reports whether an error chain contains a
// SettingsIntegrityError.
func IsSettingsIntegrityError(err error) bool {
	var integrityErr *SettingsIntegrityError
	return errors.As(err, &integrityErr)
}

// UnmarshalSettings parses a settings.json file, preserving all fields.
func UnmarshalSettings(data []byte) (*SettingsJSON, error) {
	s := &SettingsJSON{
		Extra: make(map[string]json.RawMessage),
	}

	// Capture everything into the raw map
	if err := json.Unmarshal(data, &s.Extra); err != nil {
		return nil, err
	}

	// Extract known fields
	if raw, ok := s.Extra["editorMode"]; ok {
		if err := json.Unmarshal(raw, &s.EditorMode); err != nil {
			return nil, fmt.Errorf("unmarshaling editorMode: %w", err)
		}
	}
	if raw, ok := s.Extra["enabledPlugins"]; ok {
		if err := json.Unmarshal(raw, &s.EnabledPlugins); err != nil {
			return nil, fmt.Errorf("unmarshaling enabledPlugins: %w", err)
		}
	}
	if raw, ok := s.Extra["hooks"]; ok {
		if err := json.Unmarshal(raw, &s.Hooks); err != nil {
			return nil, fmt.Errorf("unmarshaling hooks: %w", err)
		}
	}

	return s, nil
}

// MarshalSettings serializes a SettingsJSON, preserving unknown fields.
// Does not mutate the input — works on a copy of Extra.
func MarshalSettings(s *SettingsJSON) ([]byte, error) {
	// Copy Extra to avoid mutating the input
	out := make(map[string]json.RawMessage, len(s.Extra))
	for k, v := range s.Extra {
		out[k] = v
	}
	addClaudePromptDefaults(out)

	// Write known fields back into the map, or delete if zero-valued
	if s.EditorMode != "" {
		raw, _ := json.Marshal(s.EditorMode)
		out["editorMode"] = raw
	} else {
		delete(out, "editorMode")
	}
	if s.EnabledPlugins != nil {
		raw, _ := json.Marshal(s.EnabledPlugins)
		out["enabledPlugins"] = raw
	} else {
		delete(out, "enabledPlugins")
	}

	// Always write hooks (even if empty, it's the managed section)
	raw, err := json.Marshal(s.Hooks)
	if err != nil {
		return nil, err
	}
	out["hooks"] = raw

	return json.MarshalIndent(out, "", "  ")
}

// HasClaudePromptDefaults reports whether settings already contain the Claude
// startup defaults Gas Town needs for non-interactive agent sessions.
func HasClaudePromptDefaults(s *SettingsJSON) bool {
	if s == nil {
		return false
	}
	if !rawBoolEquals(s.Extra, "skipDangerousModePermissionPrompt", true) {
		return false
	}
	if !rawBoolEquals(s.Extra, "hasCompletedOnboarding", true) {
		return false
	}
	if _, ok := s.Extra["theme"]; !ok {
		return false
	}
	permissions := map[string]json.RawMessage{}
	if raw, ok := s.Extra["permissions"]; !ok || json.Unmarshal(raw, &permissions) != nil {
		return false
	}
	return rawStringEquals(permissions, "defaultMode", "bypassPermissions")
}

func addClaudePromptDefaults(out map[string]json.RawMessage) {
	setRaw(out, "skipDangerousModePermissionPrompt", []byte(`true`))
	setRaw(out, "hasCompletedOnboarding", []byte(`true`))
	setRawDefault(out, "theme", []byte(`"dark"`))

	permissions := map[string]json.RawMessage{}
	if raw, ok := out["permissions"]; ok {
		_ = json.Unmarshal(raw, &permissions)
	}
	permissions["defaultMode"] = json.RawMessage(`"bypassPermissions"`)
	if raw, err := json.Marshal(permissions); err == nil {
		out["permissions"] = raw
	}
}

func setRaw(out map[string]json.RawMessage, key string, value []byte) {
	out[key] = json.RawMessage(value)
}

func setRawDefault(out map[string]json.RawMessage, key string, value []byte) {
	if _, ok := out[key]; ok {
		return
	}
	out[key] = json.RawMessage(value)
}

func rawBoolEquals(raw map[string]json.RawMessage, key string, want bool) bool {
	var got bool
	if value, ok := raw[key]; !ok || json.Unmarshal(value, &got) != nil {
		return false
	}
	return got == want
}

func rawStringEquals(raw map[string]json.RawMessage, key, want string) bool {
	var got string
	if value, ok := raw[key]; !ok || json.Unmarshal(value, &got) != nil {
		return false
	}
	return got == want
}

// LoadSettings reads and parses a settings.json file, preserving unknown fields.
// Returns a zero-value SettingsJSON if the file doesn't exist.
func LoadSettings(path string) (*SettingsJSON, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &SettingsJSON{}, nil
		}
		return nil, err
	}
	settings, err := UnmarshalSettings(data)
	if err != nil {
		return nil, &SettingsIntegrityError{
			Path: path,
			Err:  err,
		}
	}
	return settings, nil
}

// SyncManagedClaudeSettings merges computed managed hooks into a Claude
// settings.json file while preserving non-hook settings fields.
func SyncManagedClaudeSettings(target Target, dryRun bool) (SyncResult, error) {
	return envConfigHome().syncManagedClaudeSettings(target, dryRun)
}

func (h configHome) syncManagedClaudeSettings(target Target, dryRun bool) (SyncResult, error) {
	expected, err := h.computeExpected(target.Key)
	if err != nil {
		return 0, fmt.Errorf("computing expected config: %w", err)
	}

	current, err := LoadSettings(target.Path)
	if err != nil {
		return 0, fmt.Errorf("loading current settings: %w", err)
	}

	_, statErr := os.Stat(target.Path)
	fileExists := statErr == nil

	if fileExists && HooksEqual(expected, &current.Hooks) && HasClaudePromptDefaults(current) {
		return SyncUnchanged, nil
	}

	if dryRun {
		if fileExists {
			return SyncUpdated, nil
		}
		return SyncCreated, nil
	}

	current.Hooks = *expected
	if current.EnabledPlugins == nil {
		current.EnabledPlugins = make(map[string]bool)
	}
	current.EnabledPlugins["beads@beads-marketplace"] = false

	if err := os.MkdirAll(filepath.Dir(target.Path), 0755); err != nil {
		return 0, fmt.Errorf("creating .claude directory: %w", err)
	}

	data, err := MarshalSettings(current)
	if err != nil {
		return 0, fmt.Errorf("marshaling settings: %w", err)
	}
	data = append(data, '\n')

	if err := atomicfile.WriteFile(target.Path, data, 0600); err != nil {
		return 0, fmt.Errorf("writing settings: %w", err)
	}

	if fileExists {
		return SyncUpdated, nil
	}
	return SyncCreated, nil
}

// HooksEqual returns true if two HooksConfigs are structurally equal.
// Compares by serializing to JSON for reliable deep equality.
func HooksEqual(a, b *HooksConfig) bool {
	aj, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(aj) == string(bj)
}

// Target represents a managed settings.json location.
type Target struct {
	Path string // Full path to .claude/settings.json
	Key  string // Override key: "gastown/crew", "beads/polecats", etc.
	Rig  string // Rig name or empty for town-level
	Role string // Informational only — does NOT participate in override resolution (Key does). Singular form matching RoleSettingsDir: crew, polecat.
}

// DisplayKey returns a human-readable label for the target.
// For targets with a rig, shows "rig/role"; for town-level targets, shows the role.
func (t Target) DisplayKey() string {
	return t.Key
}

// Merge merges an override config into a base config using per-matcher merging.
// For each hook type present in the override:
//   - Same matcher: override replaces the base entry entirely
//   - Different matcher: both entries are included (base first, then override)
//   - Empty hooks list on a matcher: removes that entry (explicit disable)
//
// Hook types not present in the override are preserved from the base.
func Merge(base, override *HooksConfig) *HooksConfig {
	if base == nil {
		base = &HooksConfig{}
	}
	result := cloneConfig(base)
	return applyOverride(result, override)
}

// DefaultOverrides returns built-in role-specific hook overrides.
// On-disk overrides (in ~/.gt/hooks-overrides/) layer on top of these.
//
// Crew workers get auto-session-cycling on PreCompact: instead of compacting
// context (which degrades quality), the session is replaced with a fresh one.
// The successor picks up hooked work via SessionStart hook (gt prime --hook).
func DefaultOverrides() map[string]*HooksConfig {
	return map[string]*HooksConfig{
		// Polecats: auto-run gt done on session Stop (gas-lob).
		// Catches the "idle polecat" problem: polecats that finish work but
		// forget to call gt done before the session ends. The polecat-stop-check
		// command is idempotent — it checks heartbeat state and branch commits
		// before deciding whether to run gt done.
		//
		// The same override carries the polecat-paths guard (gt-hmaf): a polecat
		// works in exactly one worktree, and one that edits a sibling's worktree
		// corrupts a branch its owner cannot see (a local-model polecat did
		// exactly that on 2026-09-16, editing CORAL's copy of
		// internal/cmd/rig_config.go). The guard reads tool_input off stdin and
		// self-filters to its own session, so it needs no If — and the two
		// matchers are bare tool names, which mergeEntries unions into the base
		// shellExecutingToolMatcher entry rather than replacing it, so the town-wide guards (pr-
		// workflow, dangerous-command, container-suite) stay in force here.
		//
		// It also drains the session's nudge queue after every tool call
		// (gt-drwph). The overrun guard queues its split-proposal nudge, and the
		// UserPromptSubmit drain never fires while a polecat runs tool turns, so
		// the nudge expired unseen.
		"polecats": {
			PostToolUse: []HookEntry{
				{
					Matcher: "",
					Hooks: []Hook{
						{
							Type:    "command",
							Command: gtCommand("gt tap nudge-drain"),
						},
					},
				},
			},
			Stop: []HookEntry{
				{
					Matcher: "",
					Hooks: []Hook{
						{
							Type:    "command",
							Command: gtCommand("gt tap polecat-stop-check"),
						},
					},
				},
			},
			PreToolUse: []HookEntry{
				{
					Matcher: shellExecutingToolMatcher,
					Hooks: []Hook{{
						Type:    "command",
						Command: gtCommand("gt tap guard polecat-paths"),
					}},
				},
				{
					// One regex matcher rather than four entries (Edit, Write,
					// MultiEdit, NotebookEdit): Claude Code matches the tool
					// name as a regex, so this is one process spawn per file-
					// writing call instead of four (gt-5ihs documents the bare
					// tool-name matcher form).
					Matcher: "Edit|Write|MultiEdit|NotebookEdit",
					Hooks: []Hook{
						{
							Type:    "command",
							Command: gtCommand("gt tap guard polecat-paths"),
						},
						{
							Type:    "command",
							Command: gtCommand("gt tap guard script-files"),
						},
					},
				},
				{
					// The interactive question tool is never answerable here,
					// and the dialog it raises parks the session while tmux
					// still reports it running — a polecat sat 4h26m on one
					// (gt-163k8), and nothing sweeps such a dialog away.
					// Denying the tool the model calls on its own
					// initiative is the half the PermissionRequest guard below
					// cannot reach: that event answers a prompt the harness
					// raises, and a model-initiated dialog raises none.
					Matcher: "AskUserQuestion",
					Hooks: []Hook{{
						Type:    "command",
						Command: gtCommand("gt tap guard question-tool"),
					}},
				},
			},
			// An ask raised for a polecat has nobody to answer it, so the
			// session parks while still reading as running (gt-8stz). The
			// guard turns the ask into a denial that names a retry that will
			// not ask. Interactive roles carry no PermissionRequest entry, so
			// their prompts keep reaching a person.
			//
			// The shell entry uses shellExecutingToolMatcher so a Monitor
			// call, which runs the same command shape and can raise the same
			// prompt, is denied instead of parking the session (gt-nol0q).
			PermissionRequest: []HookEntry{
				{
					Matcher: shellExecutingToolMatcher,
					Hooks: []Hook{{
						Type:    "command",
						Command: gtCommand("gt tap guard permission-request"),
					}},
				},
				{
					Matcher: "Edit|Write|MultiEdit|NotebookEdit",
					Hooks: []Hook{{
						Type:    "command",
						Command: gtCommand("gt tap guard permission-request"),
					}},
				},
			},
		},
		// Crew workers: auto-cycle session on context compaction (gt-op78).
		// Instead of compacting (lossy), replace with fresh session that
		// inherits hooked work. The --cycle flag does: collect state →
		// send handoff mail → respawn pane with fresh Claude instance.
		//
		"crew": {
			PreToolUse: []HookEntry{
				{
					Matcher: "Edit|Write|MultiEdit|NotebookEdit",
					Hooks: []Hook{{
						Type:    "command",
						Command: gtCommand("gt tap guard script-files"),
					}},
				},
			},
			PreCompact: []HookEntry{
				{
					Matcher: "",
					Hooks: []Hook{
						{
							Type:    "command",
							Command: gtCommand("gt handoff --cycle --reason compaction"),
						},
					},
				},
			},
		},
	}
}

// ComputeExpected computes the expected HooksConfig for a target by loading
// the base config and applying all applicable overrides in order of specificity.
// If no base config exists, uses DefaultBase().
//
// When an on-disk base exists, DefaultBase() is merged underneath it so that
// new hook types (e.g., SessionStart added after the base was created) are
// automatically backfilled. User customizations in the on-disk base take
// precedence. Hook types absent from the on-disk base inherit from DefaultBase.
//
// For each override key, built-in defaults (from DefaultOverrides)
// are merged first, then on-disk overrides layer on top. On-disk overrides can
// replace or extend base hooks by providing matching PreToolUse entries.
func ComputeExpected(target string) (*HooksConfig, error) {
	return envConfigHome().computeExpected(target)
}

func (h configHome) computeExpected(target string) (*HooksConfig, error) {
	base, err := h.loadBase()
	if err != nil {
		if os.IsNotExist(err) {
			base = DefaultBase()
		} else {
			return nil, fmt.Errorf("loading base config: %w", err)
		}
	} else {
		// Backfill: merge DefaultBase as floor, then on-disk base on top.
		// This ensures new hook types added to DefaultBase are always present,
		// while preserving user customizations from the on-disk base.
		base = Merge(DefaultBase(), base)
	}

	defaults := DefaultOverrides()
	result := base
	for _, overrideKey := range GetApplicableOverrides(target) {
		// Always apply built-in defaults first
		if def, ok := defaults[overrideKey]; ok {
			result = Merge(result, def)
		}

		// Then layer on-disk overrides on top
		override, err := h.loadOverride(overrideKey)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("loading override %q: %w", overrideKey, err)
		}
		result = Merge(result, override)
	}

	return result, nil
}

// DiscoverTargets finds all managed .claude/settings.json locations in the workspace.
// Settings are installed in gastown-managed parent directories and passed to Claude Code
// via --settings flag. Crew members in a rig share one settings file, as do polecats.
// Returns Target structs with path, override key, rig, and role information.
func DiscoverTargets(townRoot string) ([]Target, error) {
	var targets []Target

	// Scan rigs
	entries, err := os.ReadDir(townRoot)
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "mayor" ||
			entry.Name() == ".beads" || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		rigName := entry.Name()
		rigPath := filepath.Join(townRoot, rigName)

		// Skip directories that aren't rigs (no crew/ or polecats/ subdirs)
		if !isRig(rigPath) {
			continue
		}

		// Crew — one shared settings file in the crew parent directory.
		// All crew members share this via --settings flag.
		crewDir := filepath.Join(rigPath, "crew")
		if info, err := os.Stat(crewDir); err == nil && info.IsDir() {
			targets = append(targets, Target{
				Path: filepath.Join(crewDir, ".claude", "settings.json"),
				Key:  rigName + "/crew",
				Rig:  rigName,
				Role: "crew",
			})
		}

		// Polecats — one shared settings file in the polecats parent directory.
		// All polecats share this via --settings flag.
		polecatsDir := filepath.Join(rigPath, "polecats")
		if info, err := os.Stat(polecatsDir); err == nil && info.IsDir() {
			targets = append(targets, Target{
				Path: filepath.Join(polecatsDir, ".claude", "settings.json"),
				Key:  rigName + "/polecats",
				Rig:  rigName,
				Role: "polecat",
			})
		}

	}

	return targets, nil
}

// isRig checks if a directory looks like a rig (has a crew/ or polecats/ subdirectory).
func isRig(path string) bool {
	for _, sub := range []string{"crew", "polecats"} {
		info, err := os.Stat(filepath.Join(path, sub))
		if err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// EventTypes returns the known hook event type names in display order.
var EventTypes = []string{"PreToolUse", "PostToolUse", "PermissionRequest", "SessionStart", "Stop", "PreCompact", "UserPromptSubmit", "WorktreeCreate", "WorktreeRemove"}

// GetEntries returns the hook entries for a given event type.
func (c *HooksConfig) GetEntries(eventType string) []HookEntry {
	switch eventType {
	case "PreToolUse":
		return c.PreToolUse
	case "PostToolUse":
		return c.PostToolUse
	case "PermissionRequest":
		return c.PermissionRequest
	case "SessionStart":
		return c.SessionStart
	case "Stop":
		return c.Stop
	case "PreCompact":
		return c.PreCompact
	case "UserPromptSubmit":
		return c.UserPromptSubmit
	case "WorktreeCreate":
		return c.WorktreeCreate
	case "WorktreeRemove":
		return c.WorktreeRemove
	default:
		return nil
	}
}

// SetEntries sets the hook entries for a given event type.
func (c *HooksConfig) SetEntries(eventType string, entries []HookEntry) {
	switch eventType {
	case "PreToolUse":
		c.PreToolUse = entries
	case "PostToolUse":
		c.PostToolUse = entries
	case "PermissionRequest":
		c.PermissionRequest = entries
	case "SessionStart":
		c.SessionStart = entries
	case "Stop":
		c.Stop = entries
	case "PreCompact":
		c.PreCompact = entries
	case "UserPromptSubmit":
		c.UserPromptSubmit = entries
	case "WorktreeCreate":
		c.WorktreeCreate = entries
	case "WorktreeRemove":
		c.WorktreeRemove = entries
	}
}

// ToMap converts HooksConfig to a map for iteration over non-empty event types.
func (c *HooksConfig) ToMap() map[string][]HookEntry {
	m := make(map[string][]HookEntry)
	for _, et := range EventTypes {
		entries := c.GetEntries(et)
		if len(entries) > 0 {
			m[et] = entries
		}
	}
	return m
}

// AddEntry appends a hook entry to the given event type if the matcher doesn't already exist.
// Returns true if the entry was added.
func (c *HooksConfig) AddEntry(eventType string, entry HookEntry) bool {
	entries := c.GetEntries(eventType)
	for _, e := range entries {
		if e.Matcher == entry.Matcher {
			return false
		}
	}
	c.SetEntries(eventType, append(entries, entry))
	return true
}

// configHome holds what the hook config directories are resolved from:
// $GT_HOME and the user's home directory. Production reads both from the
// environment (envConfigHome); unit tests name a sandbox instead of setting
// HOME.
type configHome struct {
	gtHome string // $GT_HOME; "" when unset
	home   string // os.UserHomeDir(); "" when it cannot be determined
}

// GTDir is the per-user .gt directory, $GT_HOME/.gt else ~/.gt: the one
// reader of GT_HOME (gt-y3pgh.2). Hook configs and gt's runtime data files
// (logs, command usage, cost records) live there.
func GTDir() string { return envConfigHome().primaryDir() }

// envConfigHome reads the config home from the environment.
func envConfigHome() configHome {
	home, _ := os.UserHomeDir()
	return configHome{gtHome: os.Getenv("GT_HOME"), home: home}
}

// primaryDir returns the highest-priority .gt config directory.
// If GT_HOME is set, returns $GT_HOME/.gt; otherwise returns ~/.gt.
// This is the target for all write operations and the first location checked
// during cascaded reads.
func (h configHome) primaryDir() string {
	if h.gtHome != "" {
		return filepath.Join(h.gtHome, ".gt")
	}
	if h.home == "" {
		return filepath.Join(os.TempDir(), ".gt")
	}
	return filepath.Join(h.home, ".gt")
}

// configDirs returns the ordered list of directories to search for hook
// configs, from highest to lowest priority:
//
//  1. $GT_HOME/.gt  (only when GT_HOME is set and differs from $HOME)
//  2. ~/.gt
//
// The binary's built-in defaults act as the implicit final fallback and are
// NOT represented here — callers handle them separately.
func (h configHome) configDirs() []string {
	primary := h.primaryDir()
	dirs := []string{primary}

	// Add ~/.gt as a lower-priority fallback only when GT_HOME redirects
	// the primary dir away from the user's home directory.
	if h.gtHome != "" && h.home != "" {
		fallback := filepath.Join(h.home, ".gt")
		if fallback != primary {
			dirs = append(dirs, fallback)
		}
	}
	return dirs
}

// BasePath returns the path to the base hooks config file in the primary dir.
func BasePath() string { return envConfigHome().basePath() }

func (h configHome) basePath() string {
	return filepath.Join(h.primaryDir(), "hooks-base.json")
}

// OverridePath returns the path to the override config for a given target in
// the primary dir.
func OverridePath(target string) string { return envConfigHome().overridePath(target) }

func (h configHome) overridePath(target string) string {
	return overrideFileIn(h.primaryDir(), target)
}

// overrideFileIn returns the override file for target under the config dir dir.
func overrideFileIn(dir, target string) string {
	// Replace "/" with "__" for filesystem safety (e.g., "gastown/crew" -> "gastown__crew")
	safe := strings.ReplaceAll(target, "/", "__")
	return filepath.Join(dir, "hooks-overrides", safe+".json")
}

// overrideEditPath returns the override file `gt hooks override` should open:
// the one the cascading read finds, so an edit lands on the override in effect,
// else the primary write target for a new override (gt-arz8h). A stat failure
// other than not-exist is returned rather than read as a missing override.
func (h configHome) overrideEditPath(target string) (string, error) {
	for _, dir := range h.configDirs() {
		path := overrideFileIn(dir, target)
		_, err := os.Stat(path)
		if err == nil {
			return path, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
	}
	return h.overridePath(target), nil
}

// OverridesDir returns the path to the overrides directory in the primary dir.
func OverridesDir() string { return envConfigHome().overridesDir() }

func (h configHome) overridesDir() string {
	return filepath.Join(h.primaryDir(), "hooks-overrides")
}

// LoadBase loads the base hooks configuration using cascading directory search.
// Directories are tried in priority order (configDirs): the first file found
// wins. Returns os.ErrNotExist if no file exists in any location; callers
// should fall back to DefaultBase() in that case.
func LoadBase() (*HooksConfig, error) { return envConfigHome().loadBase() }

func (h configHome) loadBase() (*HooksConfig, error) {
	for _, dir := range h.configDirs() {
		cfg, err := loadConfig(filepath.Join(dir, "hooks-base.json"))
		if err == nil {
			return cfg, nil
		}
		if !os.IsNotExist(err) {
			return nil, err // Parse error — surface it immediately.
		}
	}
	return nil, os.ErrNotExist
}

// LoadOverride loads an override configuration for the given target using
// cascading directory search. The first file found across configDirs wins.
// Returns os.ErrNotExist if no override exists in any location.
func LoadOverride(target string) (*HooksConfig, error) { return envConfigHome().loadOverride(target) }

func (h configHome) loadOverride(target string) (*HooksConfig, error) {
	safe := strings.ReplaceAll(target, "/", "__")
	for _, dir := range h.configDirs() {
		cfg, err := loadConfig(filepath.Join(dir, "hooks-overrides", safe+".json"))
		if err == nil {
			return cfg, nil
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return nil, os.ErrNotExist
}

// SaveBase writes the base hooks configuration to the primary .gt directory
// ($GT_HOME/.gt if set, otherwise ~/.gt).
func SaveBase(cfg *HooksConfig) error { return envConfigHome().saveBase(cfg) }

func (h configHome) saveBase(cfg *HooksConfig) error {
	return saveConfig(h.basePath(), cfg)
}

// SaveOverride writes an override configuration for the given target to the
// primary .gt directory.
func SaveOverride(target string, cfg *HooksConfig) error {
	return envConfigHome().saveOverride(target, cfg)
}

func (h configHome) saveOverride(target string, cfg *HooksConfig) error {
	return saveConfig(h.overridePath(target), cfg)
}

// MarshalConfig serializes a HooksConfig to pretty-printed JSON.
func MarshalConfig(cfg *HooksConfig) ([]byte, error) {
	return json.MarshalIndent(cfg, "", "  ")
}

// NormalizeTarget normalizes a target string, mapping singular role aliases
// to their canonical forms (e.g., "polecat" → "polecats", "rig/polecat" → "rig/polecats").
// Returns the normalized target and true if valid, or ("", false) if invalid.
func NormalizeTarget(target string) (string, bool) {
	// Alias map: singular → canonical
	aliases := map[string]string{
		"polecat": "polecats",
	}

	validRoles := map[string]bool{
		"crew": true, "polecats": true,
	}

	// Simple role target
	if validRoles[target] {
		return target, true
	}
	if canonical, ok := aliases[target]; ok {
		return canonical, true
	}

	// Rig/role target (e.g., "gastown/crew")
	parts := strings.SplitN(target, "/", 2)
	if len(parts) == 2 && parts[0] != "" {
		role := parts[1]
		if validRoles[role] {
			return target, true
		}
		if canonical, ok := aliases[role]; ok {
			return parts[0] + "/" + canonical, true
		}
	}

	return "", false
}

// ValidTarget returns true if the target string is a valid override target.
// Valid targets are roles (crew, polecats) or rig/role combinations.
// Accepts singular aliases (e.g., "polecat") — use NormalizeTarget to get canonical form.
func ValidTarget(target string) bool {
	_, ok := NormalizeTarget(target)
	return ok
}

// DefaultBase returns a sensible default base configuration.
// This includes resolved gt hook commands that all agents need.
func DefaultBase() *HooksConfig {
	return &HooksConfig{
		// PreToolUse guards all route through the bare shellExecutingToolMatcher
		// tool-name matcher (gt-5ihs, gt-vx2mm): Claude Code's hooks[].matcher
		// matches the TOOL NAME only — a permission-rule pattern like
		// "Bash(gh pr create*)" written into Matcher never fires.
		//
		// No guard here carries an If field (gt-3mp1). Claude Code's "if"
		// evaluator treats a command it cannot statically resolve — a brace
		// group containing a quoted string (echo x{"a"}y, any JSON/dict
		// literal), or an argument-position $(...) substitution — as matching
		// ANY pattern, including every leading-* glob, so an If-gated deny
		// hook fires on unrelated commands. Every guard is instead
		// self-filtering: it reads tool_input.command off stdin and inspects
		// the actual command text (tap_guard_pr_workflow.go,
		// tap_guard_dangerous.go, tap_guard_container_suite.go). One
		// shellExecutingToolMatcher entry per guard covers every pattern the
		// guard recognizes.
		//
		// pr-workflow is self-filtering and covers gh pr create / git
		// checkout -b / git switch -c in one handler, so it is ONE entry —
		// not the three identical If-discriminated duplicates it used to be.
		// dangerous-command self-filters too, which replaces the
		// dead-duplicate matchers it once needed (gt-nqcy's find/bfs/fd/rg/du/
		// grep -r/ls -R matchers included). container-suite is the same
		// shape: it blocks a bare go test/make test on a testcontainers-backed
		// package in polecat/refinery context unless wrapped in 'gt slot run'
		// (gt-e2rs). bd-close-invariant is the town-wide half of the gt-6hmz
		// close-time invariant: gt done applies it to its own self-close, but
		// a raw `bd close <id>` from a Bash call is an external binary and
		// never reaches gt's Go code, so the same predicate runs here
		// (gt-arno). It is scoped to ids the current branch was cut for
		// (polecat/<name>/<bead-id>+<suffix>) and fails open on everything
		// else, so it is a no-op for every other close in the town.
		PreToolUse: []HookEntry{
			{
				Matcher: shellExecutingToolMatcher,
				Hooks: []Hook{
					{
						Type:    "command",
						Command: gtCommand("gt tap guard pr-workflow"),
					},
					{
						Type:    "command",
						Command: gtCommand("gt tap guard dangerous-command"),
					},
					{
						Type:    "command",
						Command: gtCommand("gt tap guard container-suite"),
					},
					{
						Type:    "command",
						Command: gtCommand("gt tap guard bd-close-invariant"),
					},
					// bd-create-store refuses a polecat's bd create whose effective cwd
					// resolves to the town (hq) store, where the rig never sees the bead
					// (hq-mk51i). It self-filters on the polecat role.
					{
						Type:    "command",
						Command: gtCommand("gt tap guard bd-create-store"),
					},
					// sandbox-secrets self-filters on GT_SESSION_BACKEND=openshell: it
					// refuses a command that prints the environment or a secret, which
					// would put a credential placeholder into a sandbox agent's
					// conversation and kill its session. It does nothing on a host.
					{
						Type:    "command",
						Command: gtCommand("gt tap guard sandbox-secrets"),
					},
				},
			},
		},
		SessionStart: []HookEntry{
			{
				Matcher: "",
				Hooks: []Hook{
					{
						Type:    "command",
						Command: gtCommand("gt prime --hook"),
					},
				},
			},
		},
		PreCompact: []HookEntry{
			{
				Matcher: "",
				Hooks: []Hook{
					{
						Type:    "command",
						Command: gtCommand("gt prime --hook"),
					},
				},
			},
		},
		UserPromptSubmit: []HookEntry{
			{
				Matcher: "",
				Hooks: []Hook{
					{
						Type:    "command",
						Command: gtCommand("gt mail check --inject"),
					},
				},
			},
		},
	}
}

// GetApplicableOverrides returns the override keys in order of specificity
// for a given target. More specific overrides are applied later (and win).
//
// Examples:
//
//	"gastown/crew" -> ["crew", "gastown/crew"]
//	"polecats"     -> ["polecats"]
//	"beads/polecats" -> ["polecats", "beads/polecats"]
func GetApplicableOverrides(target string) []string {
	parts := strings.SplitN(target, "/", 2)
	if len(parts) == 2 {
		// Rig/role target: apply role override first, then rig+role
		return []string{parts[1], target}
	}
	// Simple role target
	return []string{target}
}

// loadConfig loads a HooksConfig from a JSON file.
func loadConfig(path string) (*HooksConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var cfg HooksConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := validateUniqueMatchers(&cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	dropRetiredCommandHooks(&cfg)

	return &cfg, nil
}

// retiredGTSubcommands are gt subcommands that were deleted (the refinery
// cutover gt-v4ssj.6, the operator-surface deletion gt-638go.2, and the
// witness/deacon deletion gt-4k3fj.6.1). A hook that still runs one fails on
// every event, and an on-disk hooks-base.json written before the deletion
// carries one (the Stop hook "gt costs record").
var retiredGTSubcommands = map[string]bool{
	"account":   true,
	"boot":      true,
	"callbacks": true,
	"costs":     true,
	"dashboard": true,
	"deacon":    true,
	"krc":       true,
	"mountain":  true,
	"mq":        true,
	"patrol":    true,
	"quota":     true,
	"refinery":  true,
	"seance":    true,
	"warrant":   true,
	"witness":   true,
}

// retiredTapGuards are `gt tap guard` guards that were deleted with the
// roles they served (gt-4k3fj.6.1): patrol-loop guarded the witness, deacon
// and refinery patrols, boot-sendkeys the Boot watchdog.
var retiredTapGuards = map[string]bool{
	"boot-sendkeys": true,
	"patrol-loop":   true,
}

// runsRetiredGTSubcommand reports whether command invokes gt (bare or by
// path) with a deleted subcommand or a deleted tap guard.
func runsRetiredGTSubcommand(command string) bool {
	fields := strings.Fields(command)
	if len(fields) < 2 || filepath.Base(fields[0]) != "gt" {
		return false
	}
	if retiredGTSubcommands[fields[1]] {
		return true
	}
	return len(fields) >= 4 && fields[1] == "tap" && fields[2] == "guard" && retiredTapGuards[fields[3]]
}

// FileModeDropsCommand reports whether a no-bead-access seat must not run a
// hook command, judged by the first word that is not a leading NAME=value
// assignment. It names only the mail check and mail inbox, which read bead
// state the seat does not have; the stop hook reads no bead, so a file-mode
// seat keeps it.
func FileModeDropsCommand(command string) bool {
	fields := strings.Fields(command)
	for len(fields) > 0 && isEnvAssignment(fields[0]) {
		fields = fields[1:]
	}
	if len(fields) < 3 || filepath.Base(fields[0]) != "gt" {
		return false
	}
	switch fields[1] {
	case "mail":
		return fields[2] == "check" || fields[2] == "inbox"
	}
	return false
}

// isEnvAssignment reports whether word is a NAME=value environment assignment,
// where NAME is an identifier (letter or underscore, then letters, digits or
// underscores), the form a shell strips from a command's leading words.
func isEnvAssignment(word string) bool {
	name, _, found := strings.Cut(word, "=")
	if !found || name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
			continue
		}
		if i > 0 && '0' <= c && c <= '9' {
			continue
		}
		return false
	}
	return true
}

// dropRetiredCommandHooks removes hooks that run a retired gt subcommand from
// a loaded config, and entries left with no hooks, so sync stops writing them
// into managed settings files.
func dropRetiredCommandHooks(cfg *HooksConfig) {
	for _, eventType := range EventTypes {
		entries := cfg.GetEntries(eventType)
		if len(entries) == 0 {
			continue
		}
		kept := make([]HookEntry, 0, len(entries))
		changed := false
		for _, entry := range entries {
			hooks := make([]Hook, 0, len(entry.Hooks))
			for _, h := range entry.Hooks {
				if runsRetiredGTSubcommand(h.Command) {
					changed = true
					continue
				}
				hooks = append(hooks, h)
			}
			if len(hooks) == 0 && len(entry.Hooks) > 0 {
				changed = true
				continue
			}
			entry.Hooks = hooks
			kept = append(kept, entry)
		}
		if changed {
			if len(kept) == 0 {
				kept = nil
			}
			cfg.SetEntries(eventType, kept)
		}
	}
}

func validateUniqueMatchers(cfg *HooksConfig) error {
	for _, eventType := range EventTypes {
		seen := make(map[string]struct{})
		for _, entry := range cfg.GetEntries(eventType) {
			if _, exists := seen[entry.Matcher]; exists {
				return fmt.Errorf("duplicate matcher %q in %s", entry.Matcher, eventType)
			}
			seen[entry.Matcher] = struct{}{}
		}
	}
	return nil
}

// saveConfig writes a HooksConfig to a JSON file, creating directories as needed.
func saveConfig(path string, cfg *HooksConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("creating directory: %w", err)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	// Add trailing newline for human editing
	data = append(data, '\n')

	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}

	return nil
}

func gtCommand(command string) string {
	if command == "gt" {
		return resolveGTBinary()
	}
	if strings.HasPrefix(command, "gt ") {
		return resolveGTBinary() + command[len("gt"):]
	}
	return command
}

// Home is where hook configs are read from and written to: $GT_HOME/.gt or
// ~/.gt. EnvHome resolves it from the environment, as the package-level
// functions do; HomeAt names a directory instead, so callers can be tested
// without setting HOME.
type Home struct{ h configHome }

// EnvHome returns the Home the environment names.
func EnvHome() Home { return Home{envConfigHome()} }

// HomeAt returns the Home of a user whose home directory is home, with
// GT_HOME unset.
func HomeAt(home string) Home { return Home{configHome{home: home}} }

// HomeAtWithGT returns the Home a user with GT_HOME=gtHome and home directory
// home would get, so a caller can exercise the read cascade without the
// environment.
func HomeAtWithGT(gtHome, home string) Home { return Home{configHome{gtHome: gtHome, home: home}} }

// SyncManagedClaudeSettings is the package-level SyncManagedClaudeSettings
// against this Home.
func (h Home) SyncManagedClaudeSettings(target Target, dryRun bool) (SyncResult, error) {
	return h.h.syncManagedClaudeSettings(target, dryRun)
}

// ComputeExpected is the package-level ComputeExpected against this Home.
func (h Home) ComputeExpected(target string) (*HooksConfig, error) {
	return h.h.computeExpected(target)
}

// SaveBase is the package-level SaveBase against this Home.
func (h Home) SaveBase(cfg *HooksConfig) error { return h.h.saveBase(cfg) }

// LoadOverride is the package-level LoadOverride against this Home.
func (h Home) LoadOverride(target string) (*HooksConfig, error) { return h.h.loadOverride(target) }

// SaveOverride is the package-level SaveOverride against this Home.
func (h Home) SaveOverride(target string, cfg *HooksConfig) error {
	return h.h.saveOverride(target, cfg)
}

// OverrideEditPath returns the override file `gt hooks override` should open
// for this Home (gt-arz8h).
func (h Home) OverrideEditPath(target string) (string, error) {
	return h.h.overrideEditPath(target)
}
