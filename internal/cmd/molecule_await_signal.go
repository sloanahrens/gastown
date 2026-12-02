package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/nudge"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/workspace"
)

var (
	awaitSignalTimeout     string
	awaitSignalBackoffBase string
	awaitSignalBackoffMult int
	awaitSignalBackoffMax  string
	awaitSignalQuiet       bool
	awaitSignalRig         string
)

// awaitSignalRigAny is the --rig value that disables rig scoping, restoring the
// town-wide subscription await-signal had before gt-qwfp. Town-level agents use
// it: deacon/ is not a rig, so no rig context resolves for it.
const awaitSignalRigAny = "town"

var moleculeAwaitSignalCmd = &cobra.Command{
	Use:   "await-signal",
	Short: "Wait for activity feed signal with timeout",
	Long: `Wait for activity relevant to this rig on the events feed, with optional backoff.

This command is the primary wake mechanism for patrol agents. It tails
~/gt/.events.jsonl and returns when an event relevant to YOUR rig is appended
(slings, nudges, mail, spawns, and completions inside the rig).

RIG SCOPING (gt-qwfp):
The subscription is scoped to one rig. An event counts as a signal when its
actor is that rig or an agent inside it ("om", "om/witness"), or when the event
addresses the rig — mail/nudge "to"/"target" of "om/witness", a sling targeting
"om/polecats/jasper", a spawn with "rig":"om". Everything else is another rig's
business and is skipped, so an idle rig is not woken by another rig's activity.
Town-wide events that must wake a specific agent should be sent as a nudge or
mail to that agent, which is already matched.

The scope comes from --rig, then GT_RIG, then the registered rig containing the
current directory. With no rig context the subscription stays town-wide. Pass
--rig town to ask for that explicitly.

If no relevant activity occurs within the timeout, the command returns with exit
code 0 but sets the AWAIT_SIGNAL_REASON environment variable to "timeout".

The timeout can be specified directly or via a backoff base interval, capped by
--backoff-max.

BACKOFF MODE:
--backoff-base sets the wait interval, capped by --backoff-max. await-signal
keeps no state on an agent bead, so there is no idle cycle to grow the
interval from: every wait uses the base interval.

A single backoff wait never exceeds 9m, whatever --backoff-max says, so it fits
inside a 10-minute agent tool call.

EXIT CODES:
  0 - Signal received or timeout (check output for which)
  1 - Error opening events file

EXAMPLES:
  # Simple wait with 60s timeout (canonical form)
  gt mol step await-signal --timeout 60s

  # Short form (alias)
  gt mol await-signal --timeout 60s

  # Backoff mode using the base interval
  gt mol await-signal --backoff-base 30s --backoff-max 5m

  # Explicit rig scope (default: GT_RIG, else the rig containing cwd)
  gt mol await-signal --rig om --backoff-base 30s

  # Town-wide subscription (no rig scoping) for a town-level agent
  gt mol await-signal --rig town --backoff-base 30s

  # Quiet mode (no output, for scripting)
  gt mol await-signal --timeout 30s --quiet`,
	RunE: runMoleculeAwaitSignal,
}

// moleculeAwaitSignalShortcutCmd is a separate command instance that allows
// "gt mol await-signal" in addition to the canonical "gt mol step await-signal".
// A separate instance is required because cobra does not support a single
// command having two parents (AddCommand overwrites the parent pointer).
var moleculeAwaitSignalShortcutCmd = &cobra.Command{
	Use:   "await-signal",
	Short: "Wait for activity feed signal with timeout (alias: gt mol step await-signal)",
	Long:  moleculeAwaitSignalCmd.Long,
	RunE:  runMoleculeAwaitSignal,
}

// AwaitSignalResult is the result of an await-signal operation.
type AwaitSignalResult struct {
	Reason      string        `json:"reason"`                // "signal" or "timeout"
	Elapsed     time.Duration `json:"elapsed"`               // how long we waited
	Signal      string        `json:"signal,omitempty"`      // the line that woke us (if signal)
	IdleCycles  int           `json:"idle_cycles,omitempty"` // retired: always 0 now that no idle state persists
	EffortLevel string        `json:"effort_level"`          // always "full": no idle count reaches "abbreviated"
	// Nudges holds any nudges queued for this session and drained while
	// awaiting the signal. await-signal runs every patrol cycle regardless of
	// how long the previous gate took, so it is a step boundary a long-running
	// patrol turn actually passes through — unlike the UserPromptSubmit hook,
	// which never fires mid-turn (gt-saz7a).
	Nudges []nudge.QueuedNudge `json:"nudges,omitempty"`
}

func init() {
	moleculeAwaitSignalCmd.Flags().StringVar(&awaitSignalTimeout, "timeout", "60s",
		"Maximum time to wait for signal (e.g., 30s, 5m)")
	moleculeAwaitSignalCmd.Flags().StringVar(&awaitSignalBackoffBase, "backoff-base", "",
		"Base interval for exponential backoff (e.g., 30s)")
	moleculeAwaitSignalCmd.Flags().IntVar(&awaitSignalBackoffMult, "backoff-mult", 2,
		"Ignored: a wait no longer grows with idle cycles (retained for old callers)")
	moleculeAwaitSignalCmd.Flags().StringVar(&awaitSignalBackoffMax, "backoff-max", "",
		"Maximum interval cap for backoff (e.g., 5m; never above 9m)")
	moleculeAwaitSignalCmd.Flags().StringVar(&awaitSignalRig, "rig", "",
		"Rig scope for signals (default: GT_RIG or rig containing cwd; 'town' accepts any rig)")
	moleculeAwaitSignalCmd.Flags().BoolVar(&awaitSignalQuiet, "quiet", false,
		"Suppress output (for scripting)")
	moleculeAwaitSignalCmd.Flags().BoolVar(&moleculeJSON, "json", false,
		"Output as JSON")

	moleculeStepCmd.AddCommand(moleculeAwaitSignalCmd)

	// Register shortcut flags on the shortcut command (shares the same global vars)
	moleculeAwaitSignalShortcutCmd.Flags().StringVar(&awaitSignalTimeout, "timeout", "60s",
		"Maximum time to wait for signal (e.g., 30s, 5m)")
	moleculeAwaitSignalShortcutCmd.Flags().StringVar(&awaitSignalBackoffBase, "backoff-base", "",
		"Base interval for exponential backoff (e.g., 30s)")
	moleculeAwaitSignalShortcutCmd.Flags().IntVar(&awaitSignalBackoffMult, "backoff-mult", 2,
		"Ignored: a wait no longer grows with idle cycles (retained for old callers)")
	moleculeAwaitSignalShortcutCmd.Flags().StringVar(&awaitSignalBackoffMax, "backoff-max", "",
		"Maximum interval cap for backoff (e.g., 5m; never above 9m)")
	moleculeAwaitSignalShortcutCmd.Flags().StringVar(&awaitSignalRig, "rig", "",
		"Rig scope for signals (default: GT_RIG or rig containing cwd; 'town' accepts any rig)")
	moleculeAwaitSignalShortcutCmd.Flags().BoolVar(&awaitSignalQuiet, "quiet", false,
		"Suppress output (for scripting)")
	moleculeAwaitSignalShortcutCmd.Flags().BoolVar(&moleculeJSON, "json", false,
		"Output as JSON")

	// alias: gt mol await-signal (in addition to gt mol step await-signal)
	moleculeCmd.AddCommand(moleculeAwaitSignalShortcutCmd)
}

func runMoleculeAwaitSignal(cmd *cobra.Command, args []string) error {
	// Find town root for events file (events are always at <townRoot>/.events.jsonl)
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}
	return awaitSignalFromFlags(os.Getenv("GT_ROLE")).run(townRoot)
}

// awaitSignalRun is one gt mol await-signal: its flags, where it writes, and
// the lookups it makes. awaitSignalFromFlags builds the command's own; tests
// build one with an in-process wait, so they need no stub on PATH, no chdir and
// no flag globals.
type awaitSignalRun struct {
	backoff     awaitSignalBackoff
	rig         string
	quiet, json bool
	role        string // GT_ROLE: a patrol role that cycles its session records its outcome
	// db is the seam a test uses to prove the wait reaches no agent-bead
	// client: run() never reads it.
	db          func(beadsDir string) beads.Client
	out         io.Writer
	eventRig    func(townRoot, explicit string) string
	drainNudges func(townRoot string) []nudge.QueuedNudge
	// wait blocks until town activity relevant to rig or ctx's deadline;
	// nil tails the town events file (waitForActivitySignal).
	wait func(ctx context.Context, townRoot, rig string) (*AwaitSignalResult, error)
}

func awaitSignalFromFlags(role string) awaitSignalRun {
	return awaitSignalRun{
		backoff:     awaitSignalBackoffFromFlags(),
		rig:         awaitSignalRig,
		quiet:       awaitSignalQuiet,
		json:        moleculeJSON,
		role:        role,
		out:         os.Stdout,
		eventRig:    resolveEventRig,
		drainNudges: drainSessionNudges,
	}
}

// run waits for activity in townRoot. It keeps no state on an agent bead:
// there is no idle cycle to resume, so a wait always starts at idle 0 and uses
// the base interval.
func (r awaitSignalRun) run(townRoot string) error {
	timeout, err := r.backoff.effectiveTimeout(0)
	if err != nil {
		return fmt.Errorf("invalid timeout configuration: %w", err)
	}

	// Scope the subscription to this rig (gt-qwfp). Without it the town-wide
	// feed wakes an idle rig's witness on every other rig's activity, so
	// full patrols run back-to-back.
	rigScope := r.eventRig(townRoot, r.rig)
	if rigScope == awaitSignalRigAny {
		rigScope = ""
	}

	if !r.quiet && !r.json {
		scope := "town-wide"
		if rigScope != "" {
			scope = "rig " + rigScope
		}
		fmt.Fprintf(r.out, "%s Awaiting signal (timeout: %v, %s)...\n",
			style.Dim.Render("⏳"), timeout, scope)
	}

	startTime := time.Now()

	// Tail events file for new activity
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	wait := r.wait
	if wait == nil {
		wait = waitForActivitySignal
	}
	result, err := wait(ctx, townRoot, rigScope)
	if err != nil {
		return fmt.Errorf("feed subscription failed: %w", err)
	}

	result.Elapsed = time.Since(startTime)

	// Idle cycles no longer persist, so every wait reports full effort: the
	// abbreviated patrol tier needed a growing idle count to reach.
	result.EffortLevel = "full"

	// Drain nudges queued for this session (gt-saz7a). Included in the JSON
	// result so a --json caller doesn't lose them; printed as a
	// system-reminder block below for the normal (human-readable) path.
	result.Nudges = r.drainNudges(townRoot)

	// Output result
	if r.json {
		enc := json.NewEncoder(r.out)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}

	if !r.quiet {
		switch result.Reason {
		case "signal":
			fmt.Fprintf(r.out, "%s Signal received after %v\n",
				style.Bold.Render("✓"), result.Elapsed.Round(time.Millisecond))
			if result.Signal != "" {
				// Truncate long signals
				sig := result.Signal
				if len(sig) > 80 {
					sig = sig[:77] + "..."
				}
				fmt.Fprintf(r.out, "  %s\n", style.Dim.Render(sig))
			}
		case "timeout":
			fmt.Fprintf(r.out, "%s Timeout after %v (no activity)\n",
				style.Dim.Render("⏱"), result.Elapsed.Round(time.Millisecond))
		}

		// Output effort recommendation for the next patrol cycle.
		fmt.Fprintf(r.out, "\n%s Run full patrol.\n",
			style.Bold.Render("EFFORT: full"))
	}

	// Surface drained nudges unconditionally — even under --quiet — so a
	// long-running patrol turn sees them as soon as it reaches this step
	// boundary rather than losing them to a suppressed progress message.
	if len(result.Nudges) > 0 {
		_, _ = fmt.Fprint(r.out, nudge.FormatForInjection(result.Nudges))
	}

	return nil
}

// awaitSignalMaxWait caps a single backoff-mode wait, whatever --backoff-max
// says. Patrol agents run await-signal as one Bash tool call, and Claude Code
// caps a tool call at 10 minutes: a longer wait is moved to the background and
// the agent falls back to sleep-polling it. The deacon formula's 15m cap did
// exactly that on every idle cycle (claude-9jq). Nine minutes leaves a minute
// of headroom inside the tool call.
const awaitSignalMaxWait = 9 * time.Minute

// calculateEffectiveTimeout determines the timeout based on flags.
// If backoff parameters are provided, uses exponential backoff formula:
//
//	min(base * multiplier^idleCycles, max, awaitSignalMaxWait)
//
// Otherwise uses the simple --timeout value, which is not clamped: an explicit
// timeout is the caller's choice.
func calculateEffectiveTimeout(idleCycles int) (time.Duration, error) {
	return awaitSignalBackoffFromFlags().effectiveTimeout(idleCycles)
}

// awaitSignalBackoff is the wait-length flags: --timeout, and the
// --backoff-base/-mult/-max exponential backoff.
type awaitSignalBackoff struct {
	timeout, base, max string
	mult               int
}

func awaitSignalBackoffFromFlags() awaitSignalBackoff {
	return awaitSignalBackoff{timeout: awaitSignalTimeout, base: awaitSignalBackoffBase, max: awaitSignalBackoffMax, mult: awaitSignalBackoffMult}
}

// effectiveTimeout is calculateEffectiveTimeout for these flags.
func (bo awaitSignalBackoff) effectiveTimeout(idleCycles int) (time.Duration, error) {
	timeout, err := bo.backoffTimeout(idleCycles)
	if err != nil || bo.base == "" {
		return timeout, err
	}
	if timeout > awaitSignalMaxWait {
		return awaitSignalMaxWait, nil
	}
	return timeout, nil
}

// backoffTimeout is calculateEffectiveTimeout before the single-wait clamp.
func (bo awaitSignalBackoff) backoffTimeout(idleCycles int) (time.Duration, error) {
	// If backoff base is set, use backoff mode
	if bo.base != "" {
		base, err := time.ParseDuration(bo.base)
		if err != nil {
			return 0, fmt.Errorf("invalid backoff-base: %w", err)
		}

		// Apply exponential backoff: base * multiplier^idleCycles, capped at max.
		// Parse max first so we can cap early inside the loop and prevent
		// int64 overflow — time.Duration wraps negative around idle ~62+.
		var maxDur time.Duration
		if bo.max != "" {
			maxDur, err = time.ParseDuration(bo.max)
			if err != nil {
				return 0, fmt.Errorf("invalid backoff-max: %w", err)
			}
		}

		// Without --backoff-max the running timeout still stops at
		// awaitSignalMaxWait: effectiveTimeout clamps to it anyway, and
		// multiplying past it wraps negative near idle 29 and to 0 from idle 54.
		limit := awaitSignalMaxWait
		if maxDur > 0 {
			limit = maxDur
		}

		timeout := base
		for i := 0; i < idleCycles; i++ {
			// Cap early to prevent int64 overflow at high idle counts.
			if timeout >= limit {
				return limit, nil
			}
			// A huge --backoff-max can sit above what one more multiply fits.
			if bo.mult > 1 && timeout > math.MaxInt64/time.Duration(bo.mult) {
				return limit, nil
			}
			timeout *= time.Duration(bo.mult)
		}
		if maxDur > 0 && timeout > maxDur {
			return maxDur, nil
		}

		return timeout, nil
	}

	// Simple timeout mode
	return time.ParseDuration(bo.timeout)
}

// awaitSignalBackoffCap returns the --backoff-max cap in backoff mode, or 0
// when the wait has no cap (simple --timeout mode or no --backoff-max).
// calculateEffectiveTimeout has already rejected an unparseable value.
func awaitSignalBackoffCap() time.Duration {
	return awaitSignalBackoffFromFlags().cap()
}

// cap is the backoff cap these flags set; 0 without backoff.
func (bo awaitSignalBackoff) cap() time.Duration {
	if bo.base == "" || bo.max == "" {
		return 0
	}
	d, err := time.ParseDuration(bo.max)
	if err != nil {
		return 0
	}
	return d
}

// waitForActivitySignal tails the events file for new activity relevant to rig.
// townRoot is the Gas Town workspace root; the events file is at
// <townRoot>/.events.jsonl. An empty rig accepts events from any rig. Returns
// immediately when a relevant event line is appended, or when context is
// canceled.
func waitForActivitySignal(ctx context.Context, townRoot, rig string) (*AwaitSignalResult, error) {
	return waitForEventsFile(ctx, filepath.Join(townRoot, events.EventsFile), rig)
}

// waitForEventsFile tails the events file for new lines relevant to rig.
// Lines belonging to other rigs are consumed and discarded so the wait
// continues; only a relevant line ends it. This replaces the former
// bd activity --follow subprocess approach.
//
// The tail follows the path, not the descriptor: a rotation that replaces the
// file (tmp + rename) leaves a waiter still reading the old inode, so it used
// to sleep through every event to its timeout (claude-9jq). events.Tail
// reopens the new file and resumes after the last line already seen, so
// retained history is not replayed.
func waitForEventsFile(ctx context.Context, eventsPath, rig string) (*AwaitSignalResult, error) {
	tail, err := events.OpenTail(eventsPath)
	if err != nil {
		return nil, fmt.Errorf("opening events file %s: %w", eventsPath, err)
	}
	defer func() { _ = tail.Close() }()

	ticker := time.NewTicker(eventsPollInterval)
	defer ticker.Stop()
	return waitOnTail(ctx, tail, rig, ticker.C)
}

// eventsPollInterval is how often the events file is polled, by
// waitForEventsFile and by gt log's follow mode.
const eventsPollInterval = 200 * time.Millisecond

// waitOnTail polls tail once per value received from ticks until a line
// relevant to rig arrives or ctx is done.
func waitOnTail(ctx context.Context, tail *events.Tail, rig string, ticks <-chan time.Time) (*AwaitSignalResult, error) {
	for {
		select {
		case <-ctx.Done():
			return &AwaitSignalResult{
				Reason: "timeout",
			}, nil
		case <-ticks:
			if res, err := pollTailForRig(tail, rig); res != nil || err != nil {
				return res, err
			}
		}
	}
}

// pollTailForRig reads every complete line appended to tail since the last
// poll and returns a "signal" result for the first one relevant to rig, or nil
// when there is none. Partial lines are held until their newline arrives.
// Draining everything matters: reading one line per tick would let a busy
// town outrun the reader, delaying a signal for this rig indefinitely, since
// cross-rig lines are skipped.
func pollTailForRig(tail *events.Tail, rig string) (*AwaitSignalResult, error) {
	lines, err := tail.Poll()
	for _, line := range lines {
		if eventRelevantToRig(line, rig) {
			return &AwaitSignalResult{
				Reason: "signal",
				Signal: line,
			}, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("reading events file: %w", err)
	}
	return nil, nil
}

// eventRelevantToRig reports whether a raw .events.jsonl line should wake a
// waiter scoped to rig. An empty rig accepts every line (town-wide scope).
//
// Relevance is deliberately two-sided: a rig's activity looks like events its
// own agents emit (actor "om/witness") AND events other agents aim at it (mail
// to "om/witness", a sling targeting "om/polecats/jasper", a spawn with
// "rig":"om"). Cross-rig events matching neither are what kept idle rigs at
// full effort, so they are skipped (gt-qwfp).
func eventRelevantToRig(line, rig string) bool {
	if rig == "" {
		return true
	}

	var ev events.Event
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		// Nothing to attribute to a rig. Skipping keeps a truncated or
		// non-JSON line from spending a full patrol.
		return false
	}

	if addressInRig(ev.Actor, rig) {
		return true
	}
	// Payload keys that name a destination: "target"/"to" for slings, nudges,
	// mail and escalations, "rig" for spawns and boots.
	for _, key := range []string{"target", "to", "rig"} {
		if addr, ok := ev.Payload[key].(string); ok && addressInRig(addr, rig) {
			return true
		}
	}
	return false
}

// addressInRig reports whether an actor or recipient address names rig or an
// agent inside it: "om" and "om/crew/jack" belong to rig om, while an address
// carrying no rig prefix does not. A trailing slash is tolerated because some
// emitters log it.
func addressInRig(addr, rig string) bool {
	if addr == "" || rig == "" {
		return false
	}
	addr = strings.TrimSuffix(addr, "/")
	return addr == rig || strings.HasPrefix(addr, rig+"/")
}
