package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/callercwd"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/done"
	"github.com/steveyegge/gastown/internal/events"
	"github.com/steveyegge/gastown/internal/git"
	"github.com/steveyegge/gastown/internal/mail"
	"github.com/steveyegge/gastown/internal/notify"
	"github.com/steveyegge/gastown/internal/outbox"
	"github.com/steveyegge/gastown/internal/style"
	"github.com/steveyegge/gastown/internal/taskfile"
	"github.com/steveyegge/gastown/internal/workspace"
)

func runEscalate(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return cmd.Help()
	}
	return escalateRunFromFlags().escalate(args)
}

// escalateRun is one gt escalate invocation: its flags, where it reads and
// writes, and the collaborators that find the town, name the sender and file
// or clear the escalation. escalateRunFromFlags wires the real ones.
type escalateRun struct {
	severity, reason, source, relatedBead, fingerprint string
	stdin, dryRun, json                                bool
	clearKeys                                          []string
	clearReason                                        string

	// rig and polecat are GT_RIG and GT_POLECAT; polecat is "" outside a
	// polecat session.
	rig, polecat string

	in       io.Reader
	out      io.Writer
	errOut   io.Writer
	townRoot func() (string, error)
	sender   func() string
	// gtDir is the seat's .gt directory (gtDataDir): the one holding the task
	// files in file mode and the outbox a request is written to.
	gtDir func() string
	// files is the filesystem the outbox is read and written through; a zero
	// value means the OS, and a test names the few calls it wants to fail.
	files seatFiles
	// hookedBead names the bead hooked to the polecat seat, "" when none is.
	hookedBead func(townRoot, seat string) string
	raise      func(notify.EscalationRequest, *config.EscalationConfig) (*notify.RaiseResult, error)
	clear      func(townRoot string, keys []string, closedBy, reason string) ([]string, error)
	// beadsClient opens the town's beads, where the cleared escalations'
	// delivery beads live.
	beadsClient func(townRoot string) beads.Client
	// pushBranch pushes a file-mode seat's branch before its request is written,
	// and answers the line the request carries when the push failed, "" when it
	// did not (gt-acdlvm). A nil pushBranch pushes nothing.
	pushBranch func() string
}

func escalateRunFromFlags() escalateRun {
	return escalateRun{
		severity:    escalateSeverity,
		reason:      escalateReason,
		source:      escalateSource,
		relatedBead: escalateRelatedBead,
		fingerprint: escalateFingerprint,
		stdin:       escalateStdin,
		dryRun:      escalateDryRun,
		json:        escalateJSON,
		clearKeys:   escalateClearKeys,
		clearReason: escalateClearReason,
		rig:         os.Getenv("GT_RIG"),
		polecat:     os.Getenv("GT_POLECAT"),
		in:          os.Stdin,
		out:         os.Stdout,
		errOut:      os.Stderr,
		townRoot:    workspace.FindFromCwdOrError,
		sender:      detectSender,
		gtDir:       gtDataDir,
		hookedBead:  findPolecatHookedBead,
		raise:       notify.Raise,
		clear:       notify.Clear,
		beadsClient: func(townRoot string) beads.Client { return beads.New(beads.ResolveBeadsDir(townRoot)) },
		pushBranch:  pushSeatBranch,
	}
}

// pushSeatBranch pushes the branch the caller's working directory is on, for a
// file-mode escalation (gt-acdlvm). The caller's directory is required rather
// than fallen back on: gt may run where the seat's worktree is not, and pushing
// from this process's directory would push the wrong branch. A directory that
// cannot be resolved answers the unread line instead of pushing.
func pushSeatBranch() string {
	cwd, err := callercwd.Require()
	if err != nil {
		return escalatePushUnread
	}
	return pushEscalatedBranch(git.NewGit(cwd))
}

// escalate files the escalation described by args.
func (r escalateRun) escalate(args []string) error {
	// Handle --stdin: read reason from stdin (avoids shell quoting issues)
	if r.stdin {
		if r.reason != "" {
			return fmt.Errorf("cannot use --stdin with --reason/-r")
		}
		data, err := io.ReadAll(r.in)
		if err != nil {
			return fmt.Errorf("reading stdin: %w", err)
		}
		r.reason = strings.TrimRight(string(data), "\n")
	}

	description := strings.Join(args, " ")

	// Validate severity
	severity := strings.ToLower(r.severity)
	if !config.IsValidSeverity(severity) {
		return fmt.Errorf("invalid severity '%s': must be critical, high, medium, or low", r.severity)
	}

	// A seat with no bead access reports its escalation through its outbox
	// instead of filing a bead; the host raises it from there (plan row F4,
	// gt-9jrzm7). A marker that is there but unreadable is refused here: such a
	// seat cannot tell whether it has a bead route, so the dolt path below is a
	// door it may not have (gt-w1mzol).
	fileMode, err := r.inFileMode()
	if err != nil {
		return fmt.Errorf("gt escalate: %w", err)
	}
	if fileMode {
		return r.escalateToOutbox(description, severity)
	}

	// Find workspace
	townRoot, err := r.townRoot()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Load escalation config
	escalationConfig, err := config.LoadOrCreateEscalationConfig(config.EscalationConfigPath(townRoot))
	if err != nil {
		return fmt.Errorf("loading escalation config: %w", err)
	}

	// Detect agent identity
	agentID := r.sender()
	if agentID == "" {
		agentID = "unknown"
	}

	r.relatedBead = r.relatedOrHooked(townRoot)

	// Dry run mode
	if r.dryRun {
		actions := escalationConfig.GetRouteForSeverity(severity)
		targets := notify.MailTargets(actions)
		fmt.Fprintf(r.out, "Would create escalation:\n")
		fmt.Fprintf(r.out, "  Severity: %s\n", severity)
		fmt.Fprintf(r.out, "  Description: %s\n", description)
		fmt.Fprintf(r.out, "  Reason: %s\n", reasonDisplay(r.reason))
		if r.source != "" {
			fmt.Fprintf(r.out, "  Source: %s\n", r.source)
		}
		if r.fingerprint != "" {
			fmt.Fprintf(r.out, "  Fingerprint: %s\n", notify.FingerprintLabel(r.fingerprint))
		}
		if r.relatedBead != "" {
			fmt.Fprintf(r.out, "  Related: %s\n", r.relatedBead)
		}
		fmt.Fprintf(r.out, "  Actions: %s\n", strings.Join(actions, ", "))
		fmt.Fprintf(r.out, "  Mail targets: %s\n", strings.Join(targets, ", "))
		owner := attention.EscalationOwner(agentID)
		fmt.Fprintf(r.out, "  Owner: %s\n", owner)
		fmt.Fprintf(r.out, "  Pushing to the human: %s\n", strings.Join(notify.PushActions(actions, owner), ", "))
		return nil
	}

	res, err := r.raise(notify.EscalationRequest{
		TownRoot:    townRoot,
		Severity:    severity,
		Description: description,
		Reason:      r.reason,
		Source:      r.source,
		Fingerprint: r.fingerprint,
		RelatedBead: r.relatedBead,
		EscalatedBy: agentID,
		Prefixes:    townRegistry(),
	}, escalationConfig)
	if err != nil {
		return err
	}

	if res.Duplicate {
		r.printRepeatEscalation(res)
		return nil
	}
	r.printCreatedEscalation(res, severity)
	return nil
}

// A seat with no bead access reads its task from files and reports through them
// (gt-1m0kb): the sandbox's runtime archive stages .gt/task/MODE beside
// TASK.md, and the seat writes its result to .gt/outbox (internal/session's
// runtimeTaskDir and sandboxOutboxDir). Both sit under the sandbox's .gt,
// which is the seat's HOME/.gt, so gtDataDir names the same directory here.
const (
	seatTaskDirName   = "task"
	seatOutboxDirName = "outbox"
	seatTaskFile      = "TASK.md"
	seatOutboxResult  = "result.json"
	seatOutboxNotes   = "notes.md"
)

// dataDir is the seat's .gt directory.
func (r escalateRun) dataDir() string {
	if r.gtDir != nil {
		return r.gtDir()
	}
	return gtDataDir()
}

// inFileMode reports whether this seat reads its task from files rather than
// from its bead: the MODE marker the runtime archive stages beside TASK.md says
// so (taskfile.ReadFileMode). A seat without the marker reads dolt mode; a
// marker that is there but cannot be read is an error, because such a seat
// cannot tell whether it has a bead route (gt-w1mzol).
func (r escalateRun) inFileMode() (bool, error) {
	return taskfile.ReadFileMode(filepath.Join(r.dataDir(), seatTaskDirName))
}

// escalateToOutbox writes the escalation request into the seat's outbox,
// result.json's escalation field, and raises no bead: the host turns the
// request into the escalation bead from there, at seat end or on its outbox
// poll (gt-1m0kb, gt-5rmlks). severity has already been validated by escalate.
//
// The seat's branch is pushed once before the request is built (pushBranch,
// not on a dry run). A push that failed is named on its own line in the request;
// the push never refuses the request (gt-acdlvm).
//
// The request is raised on the seat's own bead, the one result.json names, so
// --related does not apply, and nothing carries --source or --fingerprint: the
// outbox holds the escalation as one text, and the severity and the reason
// travel in it.
//
// Nothing is written unless the whole outbox validates. The result.json that
// replaces an earlier one is decoded by outbox.Validate first, with the seat's
// notes.md, and the bytes about to be written are validated the same way, so a
// request the host would refuse is reported here instead of being written for
// it to drop. The bytes come from outbox.Encode, the one encoder of the shape
// Validate decodes, so the fields an earlier seat write recorded — a title or
// an acceptance block from `gt bead update` among them — survive the request.
func (r escalateRun) escalateToOutbox(description, severity string) error {
	dir := r.dataDir()
	outboxDir := filepath.Join(dir, seatOutboxDirName)
	resultPath := filepath.Join(outboxDir, seatOutboxResult)

	beadID, err := taskFileBeadID(filepath.Join(dir, seatTaskDirName, seatTaskFile))
	if err != nil {
		return err
	}
	notes, err := r.readSeatFile(filepath.Join(outboxDir, seatOutboxNotes))
	if err != nil {
		return err
	}
	raw, err := r.readSeatFile(resultPath)
	if err != nil {
		return err
	}
	// A seat that has not ended has written no result.json: the request starts
	// one, deferred, since a seat that escalates has not finished. A result the
	// seat already wrote keeps its status, its ticks and its findings.
	existing := outbox.Result{Status: outbox.StatusDeferred}
	if len(raw) > 0 {
		decoded, err := outbox.Validate(raw, notes, beadID)
		if err != nil {
			return fmt.Errorf("gt escalate: the outbox %s does not validate, so no request is written: %w", resultPath, err)
		}
		existing = decoded
	}

	// The branch is pushed before the request is built, so a push that failed
	// is named in the request: the host then knows the sandbox holds the only
	// copy of the seat's commits (gt-acdlvm). A push never refuses the request.
	requestText := escalationRequestText(description, severity, r.reason)
	if !r.dryRun && r.pushBranch != nil {
		if line := r.pushBranch(); line != "" {
			requestText += "\n" + line
		}
	}

	// A request the outbox already carries — the first, or one appended after
	// furtherRequestMarker — is a repeat: nothing is written and the success
	// lines still print. A different request is appended after the marker, so
	// the changed bytes are a new content hash the host raises once (gt-0a77cl).
	write := true
	if existing.Escalation != nil {
		write = !slices.Contains(strings.Split(existing.Escalation.Text, furtherRequestMarker), requestText)
		if write {
			requestText = existing.Escalation.Text + furtherRequestMarker + requestText
		}
	}

	existing.Escalation = &outbox.Escalation{Text: requestText}
	next := outbox.Encode(beadID, existing)
	if _, err := outbox.Validate(next, notes, beadID); err != nil {
		return fmt.Errorf("gt escalate: the request does not validate, so it is not written: %w", err)
	}

	if r.dryRun {
		if !write {
			fmt.Fprintf(r.out, "Would write no request: %s already carries it\n", resultPath)
			return nil
		}
		fmt.Fprintf(r.out, "Would write the escalation request to %s:\n", resultPath)
		fmt.Fprintf(r.out, "  Severity: %s\n", severity)
		fmt.Fprintf(r.out, "  Description: %s\n", description)
		fmt.Fprintf(r.out, "  Reason: %s\n", reasonDisplay(r.reason))
		return nil
	}
	if write {
		if err := r.writeSeatResult(outboxDir, resultPath, next); err != nil {
			return err
		}
	}
	fmt.Fprintf(r.out, "📢 Escalation request written to the outbox: %s\n", resultPath)
	fmt.Fprintf(r.out, "  Severity: %s\n", severity)
	fmt.Fprintf(r.out, "  Reason: %s\n", reasonDisplay(r.reason))
	fmt.Fprintf(r.out, "  The host raises it from the outbox; gt escalate wrote no bead.\n")
	return nil
}

// escalationRequestText is the text the host raises the seat's escalation
// with: the description, then the severity and, when one was given, the
// reason. The outbox carries the escalation as one text (outbox.Escalation),
// so the two travel inside it rather than being lost.
func escalationRequestText(description, severity, reason string) string {
	text := description + "\n\nSeverity: " + severity
	if reason != "" {
		text += "\nReason: " + reason
	}
	return text
}

// furtherRequestMarker separates the seat's first escalation request from each
// later one appended to it. A request equal to any segment the marker splits the
// carried text into is a repeat and writes nothing (gt-0a77cl).
const furtherRequestMarker = "\n\nFurther request:\n"

// taskFileBeadID is the bead id the seat's task file names in its heading,
// "# TASK <id>: <title>" (taskfile.heading writes the title only when it has
// one). The outbox's bead_id must be that id: the host validates the seat's
// result against the bead it gave the seat.
func taskFileBeadID(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("gt escalate: reading the task file %s: %w", path, err)
	}
	heading, _, _ := strings.Cut(string(data), "\n")
	rest, ok := strings.CutPrefix(heading, "# TASK")
	if !ok {
		return "", fmt.Errorf("gt escalate: the task file %s does not start with a \"# TASK <bead id>\" heading, so the seat's bead is unknown and no request is written", path)
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(rest, " "), ":")
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, " \t") {
		return "", fmt.Errorf("gt escalate: the task file %s names no bead id in its heading, so no request is written", path)
	}
	return id, nil
}

// seatFiles is the little of the filesystem the outbox is read and written
// through. The production value is the OS; a test names the calls it wants to
// fail, so every refusal is driven without a disk that breaks on cue.
type seatFiles struct {
	readFile  func(name string) ([]byte, error)
	writeFile func(name string, data []byte, perm fs.FileMode) error
	mkdirAll  func(path string, perm fs.FileMode) error
}

// osSeatFiles is the OS filesystem.
var osSeatFiles = seatFiles{readFile: os.ReadFile, writeFile: os.WriteFile, mkdirAll: os.MkdirAll}

// filesystem is the filesystem this run reads and writes through: the OS, with
// whichever calls the caller named in place of it.
func (r escalateRun) filesystem() seatFiles {
	files := osSeatFiles
	if r.files.readFile != nil {
		files.readFile = r.files.readFile
	}
	if r.files.writeFile != nil {
		files.writeFile = r.files.writeFile
	}
	if r.files.mkdirAll != nil {
		files.mkdirAll = r.files.mkdirAll
	}
	return files
}

// readSeatFile reads the seat's file at path, returning nothing when it is not
// there. Any other failure is returned: an unreadable outbox is not an empty
// one, and a request must not be written over it.
func (r escalateRun) readSeatFile(path string) ([]byte, error) {
	data, err := r.filesystem().readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gt escalate: reading %s: %w", path, err)
	}
	return data, nil
}

// writeSeatResult writes data as the seat's result.json, creating dir. One
// write replaces the file, and a failed or short write is reported, so a
// partial result never stands as the seat's.
func (r escalateRun) writeSeatResult(dir, resultPath string, data []byte) error {
	files := r.filesystem()
	if err := files.mkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("gt escalate: creating the outbox %s: %w", dir, err)
	}
	if err := files.writeFile(resultPath, data, 0o644); err != nil {
		return fmt.Errorf("gt escalate: writing the outbox %s: %w", resultPath, err)
	}
	return nil
}

// relatedOrHooked is the bead the escalation is filed against: --related when
// given, else, inside a polecat session, the bead hooked to that polecat. The
// supervisor holds an ESCALATED seat until an escalation that names the seat's
// bead is closed, and polecats raise escalations with free-text titles, so
// without this tie the seat is never released. A failed lookup never fails the
// escalation: it goes out unnamed with a warning.
func (r escalateRun) relatedOrHooked(townRoot string) string {
	if r.relatedBead != "" || r.polecat == "" {
		return r.relatedBead
	}
	var hooked string
	if r.rig != "" && r.hookedBead != nil {
		hooked = r.hookedBead(townRoot, r.rig+"/polecats/"+r.polecat)
	}
	if hooked == "" {
		w := r.errOut
		if w == nil {
			w = os.Stderr
		}
		fmt.Fprintf(w, "Warning: could not find the bead hooked to polecat %q; escalation raised without a related bead\n", r.polecat)
	}
	return hooked
}

// findPolecatHookedBead is the bead assigned to seat ("rig/polecats/name") in
// the rig's store, the lookup gt done uses, or "" when there is none or the
// store cannot be read.
func findPolecatHookedBead(townRoot, seat string) string {
	rig, _, _ := strings.Cut(seat, "/")
	return done.FindHookedBeadForAgent(beads.NewWithBeadsDir(filepath.Join(townRoot, rig), ""), seat)
}

// printRepeatEscalation reports a firing that was recorded on the open
// escalation with the same alert key.
func (r escalateRun) printRepeatEscalation(res *notify.RaiseResult) {
	if r.json {
		result := map[string]interface{}{
			"id":          res.ID,
			"status":      "duplicate_recorded",
			"fingerprint": res.FingerprintLabel,
			"occurrences": res.Occurrences,
			"renotified":  res.Renotified,
		}
		if res.Renotified {
			result["delivery"] = res.Delivery
		}
		out, _ := json.MarshalIndent(result, "", "  ")
		fmt.Fprintln(r.out, string(out))
		return
	}
	fmt.Fprintf(r.out, "%s Repeat escalation recorded on %s (occurrence %d)\n", style.Bold.Render("✓"), res.ID, res.Occurrences)
	fmt.Fprintf(r.out, "  Fingerprint: %s\n", res.FingerprintLabel)
	if res.Renotified {
		fmt.Fprintf(r.out, "  Re-notified (renotify window elapsed)\n")
		for _, status := range res.Delivery {
			if status.Error != "" {
				fmt.Fprintf(r.out, "  Delivery issue [%s:%s]: %s\n", status.Channel, status.Target, status.Error)
			}
		}
	} else {
		fmt.Fprintf(r.out, "  Not re-notified (within renotify window)\n")
	}
	fmt.Fprintf(r.out, "  Clear when resolved with: gt escalate clear --fingerprint %q\n", res.AlertKey)
}

// printCreatedEscalation reports a newly created escalation.
func (r escalateRun) printCreatedEscalation(res *notify.RaiseResult, severity string) {
	if r.json {
		hasFailure := false
		for _, status := range res.Delivery {
			if status.Error != "" {
				hasFailure = true
				break
			}
		}
		result := map[string]interface{}{
			"id":       res.ID,
			"severity": severity,
			"reason":   r.reason,
			"actions":  res.Actions,
			"targets":  res.Targets,
			"delivery": res.Delivery,
			"status":   map[bool]string{true: "partial_failure", false: "ok"}[hasFailure],
		}
		if r.source != "" {
			result["source"] = r.source
		}
		if res.FingerprintLabel != "" {
			result["fingerprint"] = res.FingerprintLabel
		}
		out, _ := json.MarshalIndent(result, "", "  ")
		fmt.Fprintln(r.out, string(out))
		return
	}
	emoji := severityEmoji(severity)
	fmt.Fprintf(r.out, "%s Escalation created: %s\n", emoji, res.ID)
	fmt.Fprintf(r.out, "  Severity: %s\n", severity)
	fmt.Fprintf(r.out, "  Reason: %s\n", reasonDisplay(r.reason))
	if r.source != "" {
		fmt.Fprintf(r.out, "  Source: %s\n", r.source)
	}
	if res.FingerprintLabel != "" {
		fmt.Fprintf(r.out, "  Fingerprint: %s\n", res.FingerprintLabel)
	}
	// Every route action, not only the mail targets: a route of a bead and
	// email:human has no mail target and must not print a blank line.
	routed := "none"
	if len(res.Actions) > 0 {
		routed = strings.Join(res.Actions, ", ")
	}
	fmt.Fprintf(r.out, "  Routed to: %s\n", routed)
	for _, status := range res.Delivery {
		if status.Error != "" {
			fmt.Fprintf(r.out, "  Delivery issue [%s:%s]: %s\n", status.Channel, status.Target, status.Error)
		}
	}
}

// runEscalateClear closes open escalations that share an alert key, because the
// condition that raised them no longer holds (gt-vwry).
//
// Keys are taken from repeated --fingerprint flags verbatim, and/or derived
// from --source plus the positional description the same way runEscalate
// derives them — so a producer that raised an alert with
// `gt escalate -s HIGH --source X "Y"` can clear it with
// `gt escalate clear --source X "Y"` and no bookkeeping. A producer that owns
// several keys (the daemon's patrol readers) clears them all in one call, which
// costs one listing rather than one per key.
//
// Clearing a key that matches nothing is the healthy-path case, not a failure:
// a producer re-checks every cycle, and on the cycle where the condition is
// gone the first clear wins while every later one is a no-op that must not
// turn a patrol into an error. Exit status is therefore 0 either way.
func runEscalateClear(cmd *cobra.Command, args []string) error {
	return escalateRunFromFlags().clearAlerts(args)
}

// clearAlerts closes the open escalations under the keys --fingerprint and
// --source plus args name.
func (r escalateRun) clearAlerts(args []string) error {
	// Keys come from repeated --fingerprint flags and/or one derived from
	// --source plus the positional description.
	keys := make([]string, 0, len(r.clearKeys)+1)
	keys = append(keys, r.clearKeys...)
	if derived := notify.AlertKey("", r.source, strings.Join(args, " ")); strings.TrimSpace(derived) != "" {
		keys = append(keys, derived)
	}
	hasLabel := false
	for _, key := range keys {
		if notify.FingerprintLabel(key) != "" {
			hasLabel = true
			break
		}
	}
	if !hasLabel {
		return fmt.Errorf("clear requires --fingerprint or a description (see gt escalate clear --help)")
	}

	closedBy := r.sender()
	if closedBy == "" {
		closedBy = "unknown"
	}

	// Find workspace
	townRoot, err := r.townRoot()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	closed, err := r.clear(townRoot, keys, closedBy, r.clearReason)
	if err != nil {
		return err
	}

	// Like gt escalate close, clearing leaves the escalation's routed mail
	// beads open unless they are closed here; open, they pile up as phantom
	// P1/P2s in `bd ready`. Best-effort: the escalations are already closed,
	// so a run built without a beads client skips this rather than panics.
	if len(closed) > 0 && r.beadsClient != nil {
		bd := r.beadsClient(townRoot)
		for _, id := range closed {
			if _, err := closeEscalationDeliveryBeads(bd, id, closedBy); err != nil {
				style.FprintWarning(r.errOut, "failed to close delivery bead(s) of %s: %v", id, err)
			}
		}
	}

	if r.json {
		result := map[string]interface{}{
			"keys":   keys,
			"closed": closed,
			"count":  len(closed),
		}
		out, _ := json.MarshalIndent(result, "", "  ")
		fmt.Fprintln(r.out, string(out))
		return nil
	}

	if len(closed) == 0 {
		fmt.Fprintf(r.out, "%s Nothing to clear for %s\n", style.Bold.Render("✓"), strings.Join(keys, ", "))
		return nil
	}
	fmt.Fprintf(r.out, "%s Cleared %d escalation(s) for %s: %s\n", style.Bold.Render("✓"), len(closed), strings.Join(keys, ", "), strings.Join(closed, ", "))
	return nil
}

// reasonDisplay renders an escalation's reason field for human-readable
// output, making an absent reason explicit rather than printing nothing.
// gt-umx6: a silently omitted reason line was mistaken for lost escalation
// data by two operators independently, since an escalation created with
// only a description (no --reason) genuinely stores an empty reason.
func reasonDisplay(reason string) string {
	if reason == "" {
		return "(none provided)"
	}
	return reason
}

func runEscalateList(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	bd := beads.New(beads.ResolveBeadsDir(townRoot))
	return listEscalations(os.Stdout, os.Stderr, bd, escalateListAll, escalateListJSON)
}

// listEscalations writes the escalations across every rig's database to w:
// the open ones, or every one with all.
func listEscalations(w, errOut io.Writer, bd beads.Client, all, asJSON bool) error {
	var err error
	// Both branches query across rigs: escalations live in the database of the
	// rig that filed them, so a single-database list reports "No escalations
	// found" while other rigs' escalations sit open (gt-wbxb).
	var issues []*beads.Issue
	if all {
		// List all (open and closed)
		issues, err = beads.ListAllEscalationsAcrossRigs(bd)
		if err != nil {
			return fmt.Errorf("listing escalations: %w", err)
		}
	} else {
		issues, err = beads.ListEscalationsAcrossRigs(bd)
		if err != nil {
			return fmt.Errorf("listing escalations: %w", err)
		}
	}

	// Cross-check each entry against live Dolt to filter out phantom escalations.
	// When a rig's Dolt server dies and is restarted fresh, the label-based list
	// query may still return stale IDs (e.g. from a cached or cross-rig query)
	// that no longer exist in the live database. We skip any entries that cannot
	// be fetched individually, since they cannot be acked or closed anyway.
	// Non-nil even when empty: `--json` must print [] rather than null.
	live := make([]*beads.Issue, 0, len(issues))
	var phantomCount int
	for _, issue := range issues {
		if _, err := bd.Show(issue.ID); err != nil {
			if errors.Is(err, beads.ErrNotFound) {
				phantomCount++
				fmt.Fprintf(errOut, "warning: skipping unresolvable escalation %s (not found in live Dolt)\n", issue.ID)
				continue
			}
			// For other errors (e.g. Dolt temporarily unreachable), include
			// the entry so the user can see it — just warn.
			fmt.Fprintf(errOut, "warning: could not verify escalation %s: %v\n", issue.ID, err)
		}
		live = append(live, issue)
	}
	issues = live

	if asJSON {
		out, _ := json.MarshalIndent(issues, "", "  ")
		fmt.Fprintln(w, string(out))
		return nil
	}

	if len(issues) == 0 {
		if phantomCount > 0 {
			fmt.Fprintf(w, "No escalations found (%d phantom entr%s skipped — bead IDs no longer exist in live Dolt)\n",
				phantomCount, map[bool]string{true: "y", false: "ies"}[phantomCount == 1])
		} else {
			fmt.Fprintln(w, "No escalations found")
		}
		return nil
	}

	fmt.Fprintf(w, "Escalations (%d):\n\n", len(issues))
	for _, issue := range issues {
		fields := beads.ParseEscalationFields(issue.Description)
		emoji := severityEmoji(fields.Severity)

		status := issue.Status
		if beads.HasLabel(issue, "acked") {
			status = "acked"
		}

		fmt.Fprintf(w, "  %s %s [%s] %s\n", emoji, issue.ID, status, issue.Title)
		fmt.Fprintf(w, "     Severity: %s | From: %s | %s\n",
			fields.Severity, fields.EscalatedBy, formatRelativeTime(issue.CreatedAt))
		if fields.AckedBy != "" {
			fmt.Fprintf(w, "     Acked by: %s\n", fields.AckedBy)
		}
		fmt.Fprintln(w)
	}

	return nil
}

func runEscalateAck(cmd *cobra.Command, args []string) error {
	escalationID := args[0]

	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Detect who is acknowledging
	ackedBy := detectSender()
	if ackedBy == "" {
		ackedBy = "unknown"
	}

	bd := beads.New(beads.ResolveBeadsDir(townRoot))
	if err := beads.AckEscalation(bd, escalationID, ackedBy); err != nil {
		return fmt.Errorf("acknowledging escalation: %w", err)
	}

	// Log to activity feed
	_ = events.LogFeed(events.TypeEscalationAcked, ackedBy, map[string]interface{}{
		"escalation_id": escalationID,
		"acked_by":      ackedBy,
	})

	fmt.Printf("%s Escalation acknowledged: %s\n", style.Bold.Render("✓"), escalationID)
	return nil
}

func runEscalateClose(cmd *cobra.Command, args []string) error {
	escalationID := args[0]

	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Detect who is closing
	closedBy := detectSender()
	if closedBy == "" {
		closedBy = "unknown"
	}

	bd := beads.New(beads.ResolveBeadsDir(townRoot))
	return closeEscalation(bd, os.Stdout, escalationID, closedBy)
}

// closeEscalation closes escalationID and prints its close lines and
// unresolved-dependency warning to out. The warning is built before the close;
// a read that cannot answer it gives no warning and is never a close error.
func closeEscalation(bd beads.Client, out io.Writer, escalationID, closedBy string) error {
	warning := ""
	if escalation, err := bd.Show(escalationID); err == nil && escalation != nil {
		warning = escalationCloseWarning(escalation, bd.Show)
	}

	if err := beads.CloseEscalation(bd, escalationID, closedBy, escalateCloseReason); err != nil {
		return fmt.Errorf("closing escalation: %w", err)
	}

	// The escalation's routed mail notification(s) share its thread but are
	// separate beads (see mail.Router.buildLabels) — closing the escalation
	// wisp doesn't close them. Left open, they accumulate as phantom P1/P2s
	// and pollute `bd ready`. Close them too, best-effort.
	closedDeliveries, err := closeEscalationDeliveryBeads(bd, escalationID, closedBy)
	if err != nil {
		style.PrintWarning("failed to close escalation delivery bead(s): %v", err)
	}

	// Log to activity feed
	_ = events.LogFeed(events.TypeEscalationClosed, closedBy, map[string]interface{}{
		"escalation_id": escalationID,
		"closed_by":     closedBy,
		"reason":        escalateCloseReason,
	})

	fmt.Fprintf(out, "%s Escalation closed: %s\n", style.Bold.Render("✓"), escalationID)
	fmt.Fprintf(out, "  Reason: %s\n", escalateCloseReason)
	if closedDeliveries > 0 {
		fmt.Fprintf(out, "  Delivery beads closed: %d\n", closedDeliveries)
	}
	if warning != "" {
		// escalationCloseWarning answers the whole plain line; the styled
		// printer supplies the warning prefix, so drop the plain one.
		style.FprintWarning(out, "%s", strings.TrimPrefix(warning, "warning: "))
	}
	return nil
}

// escalationCloseWarning answers the one line `gt escalate close` prints when
// the escalation's related bead still has an unresolved blocking dependency,
// and "" when there is no such bead, no such blocker, or the bead cannot be read.
func escalationCloseWarning(escalation *beads.Issue, show func(id string) (*beads.Issue, error)) string {
	related := beads.ParseEscalationFields(escalation.Description).RelatedBead
	if related == "" {
		return ""
	}
	bead, err := show(related)
	if err != nil || bead == nil {
		return ""
	}
	blockers := beads.UnresolvedBlockerIDs(bead.Dependencies)
	if len(blockers) == 0 {
		return ""
	}
	blocker := slices.Min(blockers)
	status := "status unread"
	for _, dep := range bead.Dependencies {
		if beads.ExtractIssueID(dep.ID) == blocker && strings.TrimSpace(dep.Status) != "" {
			status = strings.TrimSpace(dep.Status)
			break
		}
	}
	return fmt.Sprintf("warning: %s still depends on unresolved %s (%s): the patrol will defer %s and release the seat; close this escalation after %s lands",
		related, blocker, status, related, blocker)
}

// closeEscalationDeliveryBeads closes the open mail-delivery beads routed for
// an escalation (identified by thread:<escalationID>), so they don't linger
// as phantom open escalations in `bd ready`. Returns the number closed.
func closeEscalationDeliveryBeads(bd beads.Client, escalationID, closedBy string) (int, error) {
	// --limit=0: bd list returns 50 rows by default, and an escalation
	// broadcast to more recipients than that left the rest open.
	all, err := bd.List(beads.ListOptions{Label: "gt:message", Status: string(beads.StatusOpen), Priority: -1, IncludeInfra: true, Limit: 0})
	if err != nil {
		return 0, fmt.Errorf("listing delivery beads: %w", err)
	}
	var issues []*beads.Issue
	for _, issue := range all {
		if beads.HasLabel(issue, "thread:"+escalationID) {
			issues = append(issues, issue)
		}
	}
	if len(issues) == 0 {
		return 0, nil
	}

	ids := make([]string, 0, len(issues))
	for _, issue := range issues {
		ids = append(ids, issue.ID)
	}
	return closeDeliveryBeads(bd, ids, escalationID, closedBy)
}

// closeDeliveryBeads closes an escalation's delivery beads ids and returns
// how many closed, forcing past the recipients' assignee fence. The count is
// only the beads that closed.
func closeDeliveryBeads(bd beads.Client, ids []string, escalationID, closedBy string) (int, error) {
	reason := fmt.Sprintf("escalation %s closed by %s", escalationID, closedBy)
	// Forced: each delivery bead is assigned to its recipient, and bd
	// refuses an unforced close of another actor's issue. These beads are
	// gastown's delivery bookkeeping, not work.
	err := bd.ForceCloseWithReason(reason, ids...)
	closed := len(beads.ClosedIDs(ids, err))
	if err != nil {
		return closed, fmt.Errorf("closing %d delivery bead(s): %w", len(ids), err)
	}
	return closed, nil
}

// planReescalation computes what ReescalateEscalation would do for issue,
// without writing anything. Critical wins over the count limit, so the reason
// matches the message the dry run prints for an escalation that is both.
func planReescalation(issue *beads.Issue, maxReescalations int) *beads.ReescalationResult {
	fields := beads.ParseEscalationFields(issue.Description)
	plan := &beads.ReescalationResult{
		ID:          issue.ID,
		Title:       issue.Title,
		OldSeverity: fields.Severity,
	}
	switch {
	case fields.Severity == "critical":
		plan.Skipped = true
		plan.SkipReason = "already at critical severity"
		plan.NewSeverity = "critical"
	case maxReescalations > 0 && fields.ReescalationCount >= maxReescalations:
		plan.Skipped = true
		plan.SkipReason = fmt.Sprintf("already at max reescalations (%d)", maxReescalations)
	default:
		plan.NewSeverity = getNextSeverity(fields.Severity)
		plan.ReescalationNum = fields.ReescalationCount + 1
	}
	return plan
}

// writeEscalateStaleDryRun writes what `gt escalate stale --dry-run` would do.
// asJSON prints the planned ReescalationResult entries, the same shape the real
// run returns, so a script reads the plan in either mode.
func writeEscalateStaleDryRun(w io.Writer, stale []*beads.Issue, threshold string, maxReescalations int, asJSON bool) error {
	plans := make([]*beads.ReescalationResult, 0, len(stale))
	for _, issue := range stale {
		plans = append(plans, planReescalation(issue, maxReescalations))
	}
	if asJSON {
		out, err := json.MarshalIndent(plans, "", "  ")
		if err != nil {
			return fmt.Errorf("encoding dry run: %w", err)
		}
		fmt.Fprintln(w, string(out))
		return nil
	}

	fmt.Fprintf(w, "Would re-escalate %d stale escalations (threshold: %s):\n\n", len(plans), threshold)
	for _, plan := range plans {
		emoji := severityEmoji(plan.OldSeverity)
		if plan.Skipped {
			fmt.Fprintf(w, "  %s %s [SKIP] %s\n", emoji, plan.ID, plan.Title)
			if plan.OldSeverity == "critical" {
				fmt.Fprintf(w, "     Already at critical severity\n")
			} else {
				fmt.Fprintf(w, "     Already at max reescalations (%d)\n", maxReescalations)
			}
		} else {
			fmt.Fprintf(w, "  %s %s %s\n", emoji, plan.ID, plan.Title)
			fmt.Fprintf(w, "     %s → %s (reescalation %d/%d)\n",
				plan.OldSeverity, plan.NewSeverity, plan.ReescalationNum, maxReescalations)
		}
		fmt.Fprintln(w)
	}
	return nil
}

func runEscalateStale(cmd *cobra.Command, args []string) error {
	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	// Load escalation config for threshold and max reescalations
	escalationConfig, err := config.LoadOrCreateEscalationConfig(config.EscalationConfigPath(townRoot))
	if err != nil {
		return fmt.Errorf("loading escalation config: %w", err)
	}

	threshold := escalationConfig.GetStaleThreshold()
	maxReescalations := escalationConfig.GetMaxReescalations()

	bd := beads.New(beads.ResolveBeadsDir(townRoot))
	stale, err := beads.ListStaleEscalations(bd, threshold)
	if err != nil {
		return fmt.Errorf("listing stale escalations: %w", err)
	}

	if len(stale) == 0 {
		if !escalateStaleJSON {
			fmt.Printf("No stale escalations (threshold: %s)\n", threshold)
		} else {
			fmt.Println("[]")
		}
		return nil
	}

	// Detect who is reescalating
	reescalatedBy := detectSender()
	if reescalatedBy == "" {
		reescalatedBy = "system"
	}

	// Dry run mode - just show what would happen
	if escalateDryRun {
		return writeEscalateStaleDryRun(os.Stdout, stale, threshold.String(), maxReescalations, escalateStaleJSON)
	}

	// Perform re-escalation
	var results []*beads.ReescalationResult
	router := mail.NewRouter(townRoot, townRegistry())
	defer router.WaitPendingNotifications()

	for _, issue := range stale {
		result, err := beads.ReescalateEscalation(bd, issue.ID, reescalatedBy, maxReescalations)
		if err != nil {
			style.PrintWarning("failed to reescalate %s: %v", issue.ID, err)
			continue
		}
		results = append(results, result)

		// If not skipped, re-route to new severity targets
		if !result.Skipped {
			actions := escalationConfig.GetRouteForSeverity(result.NewSeverity)
			targets := notify.MailTargets(actions)

			// Send mail to each target about the reescalation
			for _, target := range targets {
				msg := reescalationMail(result, reescalatedBy, target)
				if err := router.Send(msg); err != nil {
					style.PrintWarning("failed to send reescalation to %s: %v", target, err)
				}
			}

			// Log to activity feed
			_ = events.LogFeed(events.TypeEscalationSent, reescalatedBy, map[string]interface{}{
				"escalation_id":    result.ID,
				"reescalated":      true,
				"old_severity":     result.OldSeverity,
				"new_severity":     result.NewSeverity,
				"reescalation_num": result.ReescalationNum,
				"targets":          strings.Join(targets, ","),
			})
		}
	}

	// Output results
	if escalateStaleJSON {
		out, _ := json.MarshalIndent(results, "", "  ")
		fmt.Println(string(out))
		return nil
	}

	reescalated := 0
	skipped := 0
	for _, r := range results {
		if r.Skipped {
			skipped++
		} else {
			reescalated++
		}
	}

	if reescalated == 0 && skipped > 0 {
		fmt.Printf("No escalations re-escalated (%d at max level)\n", skipped)
		return nil
	}

	fmt.Printf("🔄 Re-escalated %d stale escalations:\n\n", reescalated)
	for _, result := range results {
		if result.Skipped {
			continue
		}
		emoji := severityEmoji(result.NewSeverity)
		fmt.Printf("  %s %s: %s → %s (reescalation %d)\n",
			emoji, result.ID, result.OldSeverity, result.NewSeverity, result.ReescalationNum)
	}

	if skipped > 0 {
		fmt.Printf("\n  (%d skipped - at max level)\n", skipped)
	}

	return nil
}

func getNextSeverity(severity string) string {
	switch severity {
	case "low":
		return "medium"
	case "medium":
		return "high"
	case "high":
		return "critical"
	default:
		return "critical"
	}
}

// reescalationMail builds the mail announcing result to one target. ThreadID
// is the escalation id, as the original escalation's mail sets it
// (internal/notify/escalate.go), so the delivery bead carries
// thread:<escalation id> and `gt escalate close` closes it with the rest.
func reescalationMail(result *beads.ReescalationResult, from, target string) *mail.Message {
	msg := &mail.Message{
		From:     from,
		To:       target,
		Subject:  fmt.Sprintf("[%s→%s] Re-escalated: %s", strings.ToUpper(result.OldSeverity), strings.ToUpper(result.NewSeverity), result.Title),
		Body:     formatReescalationMailBody(result, from),
		Type:     mail.TypeTask,
		ThreadID: result.ID,
	}
	switch result.NewSeverity {
	case config.SeverityCritical:
		msg.Priority = mail.PriorityUrgent
	case config.SeverityHigh:
		msg.Priority = mail.PriorityHigh
	case config.SeverityMedium:
		msg.Priority = mail.PriorityNormal
	default:
		msg.Priority = mail.PriorityLow
	}
	return msg
}

func formatReescalationMailBody(result *beads.ReescalationResult, reescalatedBy string) string {
	var lines []string
	lines = append(lines, fmt.Sprintf("Escalation ID: %s", result.ID))
	lines = append(lines, fmt.Sprintf("Severity bumped: %s → %s", result.OldSeverity, result.NewSeverity))
	lines = append(lines, fmt.Sprintf("Reescalation #%d", result.ReescalationNum))
	lines = append(lines, fmt.Sprintf("Reescalated by: %s", reescalatedBy))
	lines = append(lines, "")
	lines = append(lines, "This escalation was not acknowledged within the stale threshold and has been automatically re-escalated to a higher severity.")
	lines = append(lines, "")
	lines = append(lines, "---")
	lines = append(lines, "To acknowledge: gt escalate ack "+result.ID)
	lines = append(lines, "To close: gt escalate close "+result.ID+" --reason \"resolution\"")
	return strings.Join(lines, "\n")
}

func runEscalateShow(cmd *cobra.Command, args []string) error {
	escalationID := args[0]

	townRoot, err := workspace.FindFromCwdOrError()
	if err != nil {
		return fmt.Errorf("not in a Gas Town workspace: %w", err)
	}

	bd := beads.New(beads.ResolveBeadsDir(townRoot))
	issue, fields, err := beads.GetEscalationBead(bd, escalationID)
	if err != nil {
		return fmt.Errorf("getting escalation: %w", err)
	}
	if issue == nil {
		return fmt.Errorf("escalation not found: %s", escalationID)
	}

	if escalateJSON {
		data := map[string]interface{}{
			"id":           issue.ID,
			"title":        issue.Title,
			"status":       issue.Status,
			"created_at":   issue.CreatedAt,
			"severity":     fields.Severity,
			"reason":       fields.Reason,
			"escalatedBy":  fields.EscalatedBy,
			"escalatedAt":  fields.EscalatedAt,
			"ackedBy":      fields.AckedBy,
			"ackedAt":      fields.AckedAt,
			"closedBy":     fields.ClosedBy,
			"closedReason": fields.ClosedReason,
			"relatedBead":  fields.RelatedBead,
		}
		out, _ := json.MarshalIndent(data, "", "  ")
		fmt.Println(string(out))
		return nil
	}

	emoji := severityEmoji(fields.Severity)
	fmt.Printf("%s Escalation: %s\n", emoji, issue.ID)
	fmt.Printf("  Title: %s\n", issue.Title)
	fmt.Printf("  Status: %s\n", issue.Status)
	fmt.Printf("  Severity: %s\n", fields.Severity)
	fmt.Printf("  Created: %s\n", formatRelativeTime(issue.CreatedAt))
	fmt.Printf("  Escalated by: %s\n", fields.EscalatedBy)
	fmt.Printf("  Reason: %s\n", reasonDisplay(fields.Reason))
	if fields.AckedBy != "" {
		fmt.Printf("  Acknowledged by: %s at %s\n", fields.AckedBy, fields.AckedAt)
	}
	if fields.ClosedBy != "" {
		fmt.Printf("  Closed by: %s\n", fields.ClosedBy)
		fmt.Printf("  Resolution: %s\n", fields.ClosedReason)
	}
	if fields.RelatedBead != "" {
		fmt.Printf("  Related: %s\n", fields.RelatedBead)
	}

	return nil
}

// Helper functions

func severityEmoji(severity string) string {
	switch severity {
	case config.SeverityCritical:
		return "🚨"
	case config.SeverityHigh:
		return "⚠️"
	case config.SeverityMedium:
		return "📢"
	case config.SeverityLow:
		return "ℹ️"
	default:
		return "📋"
	}
}

func formatRelativeTime(timestamp string) string {
	t, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return timestamp
	}

	duration := time.Since(t)
	if duration < time.Minute {
		return "just now"
	}
	if duration < time.Hour {
		mins := int(duration.Minutes())
		if mins == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", mins)
	}
	if duration < 24*time.Hour {
		hours := int(duration.Hours())
		if hours == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", hours)
	}
	days := int(duration.Hours() / 24)
	if days == 1 {
		return "1 day ago"
	}
	return fmt.Sprintf("%d days ago", days)
}
