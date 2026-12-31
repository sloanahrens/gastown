package landworker

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/presubmit"
)

// LabelPostLandIntegrationRed marks a bead a red post-land integration run
// files for one finding; never LabelRedMain, which RedMain.Green closes.
const LabelPostLandIntegrationRed = "post-land-integration-red"

// IntegrationRed files one bead per finding of a red post-land integration
// run, and closes the beads of the tests its log showed pass: both Red
// and Green close through closePassed.
type IntegrationRed struct {
	Rig   string
	Beads RedMainBeads
	Log   func(ctx context.Context, pl PostLand) (string, error)
	Logf  func(format string, args ...any)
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
// its package and test, so "(no test named)" is never closed.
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
			if err := r.Beads.CloseWithReason(fmt.Sprintf("passed on main at %s (%s)", pl.Commit, pl.by()), id); err != nil {
				r.logf("closing passed: closing %s: %v", id, err)
			}
		}
	}
}

// logf logs one line while Logf is set.
func (r *IntegrationRed) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf("landing_worker: "+r.Rig+": post-land integration: "+format, args...)
	}
}

// File files one P1 bead per finding, or comments on the open bead with the
// same title, naming the landing it came from; it returns the joined errors of
// every failed write, logging each.
func (r *IntegrationRed) File(pl PostLand, findings []IntegrationFinding) error {
	open, err := openBeadsByTitle(r.Beads, LabelPostLandIntegrationRed, "")
	if err != nil && r.Logf != nil {
		// A failed list files duplicates rather than leave one unreported.
		r.Logf("landing_worker: %s: post-land integration: listing open beads: %v", r.Rig, err)
	}
	var errs []error
	for _, f := range findings {
		if _, err := fileOrComment(r.Beads, open[f.Title], "still red: "+f.Detail+" ("+pl.by()+")", beads.CreateOptions{
			Title: f.Title, Labels: []string{LabelPostLandIntegrationRed}, Priority: 1,
			Description: f.Detail + "\n\n" + pl.by(),
		}); err != nil {
			if r.Logf != nil {
				r.Logf("landing_worker: %s: post-land integration: %s: %v", r.Rig, f.Title, err)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
