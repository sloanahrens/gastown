package landworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/presubmit"
)

// LabelPostLandIntegrationRed marks a bead a red post-land integration run
// files for one finding; never LabelRedMain, which RedMain.Green closes.
const LabelPostLandIntegrationRed = "post-land-integration-red"

// redCommitKey is the metadata key holding the newest commit a bead was red at.
const redCommitKey = "red_commit"

// IntegrationRed files one bead per finding of a red post-land integration
// run, and closes the beads of the tests its log showed pass: both Red
// and Green close through closePassed.
type IntegrationRed struct {
	Rig   string
	Beads RedMainBeads
	Log   func(ctx context.Context, pl PostLand) (string, error)
	Logf  func(format string, args ...any)
	// IsAncestor orders a bead's red commit against a passing commit: a pass
	// closes the bead only when its red commit is an ancestor of the passing
	// commit. Nil means no ordering check.
	IsAncestor func(ancestor, descendant string) (bool, error)
}

// Red is the OnRed handler for a red post-land integration run: it
// reads the landing's log through Log, files what IntegrationFindings makes of
// it, then closes the open bead of every test the same log reports PASS.
// It reverts nothing and writes no main state. A nil Log is a
// read error, so the run still files the one bead naming no test.
func (r *IntegrationRed) Red(ctx context.Context, _ string, pl PostLand, _ PostLandResult) {
	log, err := r.readLog(ctx, pl)
	_ = r.File(pl, IntegrationFindings(r.Rig, pl.Commit, log, err))
	r.closePassed(pl, log, err)
}

// Green is the OnGreen handler for a green post-land integration run:
// it closes the open bead for each package and test the log
// reports PASS, through closePassed.
func (r *IntegrationRed) Green(ctx context.Context, _ string, pl PostLand, _ PostLandResult) {
	log, err := r.readLog(ctx, pl)
	r.closePassed(pl, log, err)
}

// readLog reads the landing's log through Log; a nil Log is a read error.
func (r *IntegrationRed) readLog(ctx context.Context, pl PostLand) (string, error) {
	if r.Log == nil {
		return "", errors.New("no log reader is configured")
	}
	return r.Log(ctx, pl)
}

// closePassed closes the open bead for each package and test log reports PASS,
// the reason naming the commit. A read, parse or list failure, and a failed
// close, close nothing they could not prove and are logged. A bead's key is
// its package and test, so "(no test named)" is never closed. A bead whose
// red commit pl.Commit does not contain stays open (passCoversRed).
func (r *IntegrationRed) closePassed(pl PostLand, log string, readErr error) {
	if readErr != nil {
		r.logf("closing passed: reading the log: %v; closing nothing", readErr)
		return
	}
	outcomes, err := presubmit.ParseLandedOutcomes(log)
	if err != nil {
		r.logf("closing passed: parsing the log: %v; closing nothing", err)
		return
	}
	if len(outcomes) == 0 {
		r.logf("closing passed: the run reported no test outcome at commit %s, so it passed nothing; closing none", pl.Commit)
		return
	}
	open, err := openBeadsByTitle(r.Beads, LabelPostLandIntegrationRed, "post-land integration red: "+r.Rig+" ")
	if err != nil {
		r.logf("closing passed: listing open beads: %v; closing nothing", err)
		return
	}
	for _, o := range outcomes {
		if id, ok := open[o.Package+" "+o.Test]; ok && o.Result == "PASS" {
			delete(open, o.Package+" "+o.Test)
			if !r.passCoversRed(id, pl) {
				continue
			}
			if err := r.Beads.CloseWithReason(fmt.Sprintf("passed on main at %s (%s)", pl.Commit, pl.by()), id); err != nil {
				r.logf("closing passed: closing %s: %v", id, err)
			}
		}
	}
}

// passCoversRed reports whether a pass at pl.Commit may close the bead at id: the
// bead holds no red_commit, or its red_commit is an ancestor of pl.Commit. A bead
// it cannot read, or an ancestry it cannot check, stays open. Each refusal is one
// log line naming the bead and the commits.
func (r *IntegrationRed) passCoversRed(id string, pl PostLand) bool {
	is, err := r.Beads.Show(id)
	var red string
	if err == nil {
		red, err = redCommit(is)
	}
	if err != nil {
		r.logf("closing passed: reading %s: %v; keeping it open at %s", id, err, pl.Commit)
		return false
	}
	if red == "" || r.IsAncestor == nil {
		return true
	}
	ok, err := r.IsAncestor(red, pl.Commit)
	switch {
	case err != nil:
		r.logf("closing passed: %s was red at %s, and checking that %s contains it: %v; keeping it open", id, red, pl.Commit, err)
	case !ok:
		r.logf("closing passed: %s was red at %s, which %s does not contain; keeping it open", id, red, pl.Commit)
	}
	return err == nil && ok
}

// redCommit returns the red_commit metadata of is, "" when it holds none. Metadata
// that does not read as a JSON object of string values is an error, never absent.
func redCommit(is *beads.Issue) (string, error) {
	if len(is.Metadata) == 0 {
		return "", nil
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(is.Metadata, &meta); err != nil {
		return "", fmt.Errorf("reading the metadata of %s: %w", is.ID, err)
	}
	raw, ok := meta[redCommitKey]
	if !ok {
		return "", nil
	}
	var commit string
	if err := json.Unmarshal(raw, &commit); err != nil {
		return "", fmt.Errorf("reading %s of %s: %w", redCommitKey, is.ID, err)
	}
	return commit, nil
}

// markRed records pl.Commit as the newest commit the bead at id is red at. A
// stored red commit that pl.Commit descends from stays, so a late red of an older
// commit does not move the mark back. An ancestry error writes: the newest commit
// known is the one red, and the log names the error.
func (r *IntegrationRed) markRed(id string, pl PostLand) error {
	is, err := r.Beads.Show(id)
	if err != nil {
		return fmt.Errorf("reading %s to record its red commit: %w", id, err)
	}
	stored, err := redCommit(is)
	if err != nil {
		return err
	}
	if stored != "" && r.IsAncestor != nil {
		ok, err := r.IsAncestor(pl.Commit, stored)
		if err != nil {
			r.logf("filing %s: checking %s against its red commit %s: %v; recording %s", id, pl.Commit, stored, err, pl.Commit)
		} else if ok {
			return nil
		}
	}
	if err := r.Beads.Update(id, beads.UpdateOptions{SetMetadata: []string{redCommitKey + "=" + pl.Commit}}); err != nil {
		return fmt.Errorf("recording the red commit of %s: %w", id, err)
	}
	return nil
}

// logf logs one line while Logf is set.
func (r *IntegrationRed) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf("landing_worker: "+r.Rig+": post-land integration: "+format, args...)
	}
}

// File files one P1 bead per finding, or comments on the open bead with the
// same title, naming the landing it came from, and records pl.Commit as each
// bead's red commit (markRed); it returns the joined errors of every failed
// write, logging each.
func (r *IntegrationRed) File(pl PostLand, findings []IntegrationFinding) error {
	open, err := openBeadsByTitle(r.Beads, LabelPostLandIntegrationRed, "")
	if err != nil && r.Logf != nil {
		// A failed list files duplicates rather than leave one unreported.
		r.Logf("landing_worker: %s: post-land integration: listing open beads: %v", r.Rig, err)
	}
	var errs []error
	for _, f := range findings {
		id, err := fileOrComment(r.Beads, open[f.Title], "still red: "+f.Detail+" ("+pl.by()+")", beads.CreateOptions{
			Title: f.Title, Labels: []string{LabelPostLandIntegrationRed}, Priority: 1,
			Description: f.Detail + "\n\n" + pl.by(),
		})
		if err == nil {
			err = r.markRed(id, pl)
		}
		if err != nil {
			if r.Logf != nil {
				r.Logf("landing_worker: %s: post-land integration: %s: %v", r.Rig, f.Title, err)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
