package daemon

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/daemonimage"
	"github.com/steveyegge/gastown/internal/forgejo"
)

// inputGapNameOK is the set inputGapNote writes a gap directory and its importer
// from: it refuses a name outside it, so a note holding one did not come from the
// guard and the note is unreadable, never a silent clean.
var inputGapNameOK = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)

// inputGapHeld is the input-list-gap item the rig held on the last pass.
func inputGapHeld(prev []attention.Item, rig string) []attention.Item {
	for _, it := range prev {
		if it.Kind == attention.KindDeployPairInputListGap && it.Rig == rig {
			return []attention.Item{it}
		}
	}
	return nil
}

// inputGapDirs reads the directories named by the guard's input-list-gap note in
// log: the text after the marker's ": " up to the first ";" split on ", ", each
// piece cut at " (imported by ". inputGapNote writes exactly that, refusing a
// directory or importer outside inputGapNameOK and writing no note for an empty
// gap list, so a list that does not read back, or names anything outside that
// set, is a note the check cannot trust, never a clean one. It is called only
// for a log the caller found the marker in.
func inputGapDirs(log string) ([]string, bool) {
	_, rest, _ := strings.Cut(log, daemonimage.InputListGapNoteMarker)
	rest, ok := strings.CutPrefix(rest, ": ")
	if !ok {
		return nil, false
	}
	list, _, ok := strings.Cut(rest, ";")
	if !ok {
		return nil, false
	}
	var dirs []string
	for _, piece := range strings.Split(list, ", ") {
		dir, importer, ok := strings.Cut(piece, " (imported by ")
		if !ok || !strings.HasSuffix(importer, ")") {
			return nil, false
		}
		if !inputGapNameOK.MatchString(dir) || !inputGapNameOK.MatchString(strings.TrimSuffix(importer, ")")) {
			return nil, false
		}
		dirs = append(dirs, dir)
	}
	return dirs, true
}

// newestImagesBuildLog reads the newest successful images build's run and log.
// what ends each message. empty reports a listing that answered no run at all:
// it returns the no-build error with the flag, so a caller keeps a held item and
// raises none for a rig that never built.
func newestImagesBuildLog(ctx context.Context, r pairReadyRig, what string) (run *forgejo.ActionRun, log string, empty bool, err error) {
	list, err := r.API.ListRuns(ctx, r.Owner, r.Repo, forgejo.RunFilter{
		WorkflowID: pairReadyImagesWorkflow, Status: []string{deployRunSucceeded}, Limit: 1,
	})
	if err != nil {
		return nil, "", false, fmt.Errorf("listing %s's images builds %s: %w", r.Rig, what, err)
	}
	if list == nil {
		return nil, "", false, fmt.Errorf("listing %s's images builds %s: no answer", r.Rig, what)
	}
	// The filter asks for a successful images run and the run's own status and
	// workflow are checked too: a server that ignores the filter must not have a
	// failed or another workflow's run read as the newest clean build.
	for i := range list.Runs {
		if list.Runs[i].Status == deployRunSucceeded && list.Runs[i].WorkflowID == pairReadyImagesWorkflow {
			run = &list.Runs[i]
			break
		}
	}
	if run == nil {
		return nil, "", len(list.Runs) == 0, fmt.Errorf("listing %s's images builds %s: the answer holds no successful images build", r.Rig, what)
	}
	jobs, err := r.API.ListRunJobs(ctx, r.Owner, r.Repo, run.ID)
	if err != nil {
		return run, "", false, fmt.Errorf("reading %s's images build jobs %s: %w", r.Rig, what, err)
	}
	if len(jobs) == 0 {
		return run, "", false, fmt.Errorf("reading %s's images build jobs %s: the run lists none", r.Rig, what)
	}
	log, err = r.API.JobLogs(ctx, r.Owner, r.Repo, jobs[0].ID)
	if err != nil {
		return run, "", false, fmt.Errorf("reading %s's images build log %s: %w", r.Rig, what, err)
	}
	// A built run always prints output, so an empty log carries no evidence
	// either way: it is an unread log, never a clean build (gt-mm7otm).
	if strings.TrimSpace(log) == "" {
		return run, log, false, fmt.Errorf("reading %s's images build log %s: the log is empty", r.Rig, what)
	}
	return run, log, false, nil
}

// inputGapItems is the rig's input-list-gap item: raised when the newest
// successful images build's log holds the pin-drift guard's note, naming every
// directory the devops input list lacks and the file to update, and gone only
// when that log was read and lacks the note, since only a log actually read can
// tell a clean build from an unread one. A listing that holds no run at all
// cannot be told from a failed read, an ignored filter or a swallowed server
// error, so it never clears: with a held item it keeps it and adds the check's
// unreadable item, and a rig that has never built holds nothing to raise. A
// listing, a job list, a log or an empty log that cannot be read, a listing that
// holds runs but none of them the build, and a note whose directory list does
// not read back, keep the held item and add the check's unreadable item, so an
// unread rig never looks clean. It is modeled on goListDegradedItems and has no
// caller until the collector's bead, gt-6yzk6r, lands.
func inputGapItems(ctx context.Context, r pairReadyRig, prev []attention.Item) []attention.Item {
	unread := func(err error) []attention.Item {
		return append(inputGapHeld(prev, r.Rig), pairReadyUnreadableItem(r.Rig, err))
	}
	run, log, empty, err := newestImagesBuildLog(ctx, r, "for the input list gap")
	if err != nil {
		// An empty answer is indistinguishable from a failed read, an ignored
		// filter or a swallowed server error, so it never clears a held item; a
		// rig that has never built holds nothing, so there is nothing to raise.
		if empty {
			if held := inputGapHeld(prev, r.Rig); len(held) > 0 {
				return append(held, pairReadyUnreadableItem(r.Rig, err))
			}
			return nil
		}
		// An answer that holds runs none of which is the build may have had the
		// build truncated out by an ignored filter, so it is unread, never clean.
		return unread(err)
	}
	if !strings.Contains(log, daemonimage.InputListGapNoteMarker) {
		return nil
	}
	dirs, ok := inputGapDirs(log)
	if !ok {
		return unread(fmt.Errorf("reading %s's input list gap note: the directory list does not read back", r.Rig))
	}
	return []attention.Item{{
		Key: "deploy-pair-input-list-gap:" + r.Rig, Kind: attention.KindDeployPairInputListGap, Severity: attention.SeverityLow, Rig: r.Rig, SHA: run.CommitSHA,
		Summary: fmt.Sprintf("the devops input list lacks directories the build imports: %s; add them to devopsInputPaths in internal/daemonimage/pin_inputs.go", strings.Join(dirs, ", ")),
	}}
}
