package landworker

import (
	"context"
	"errors"
	"fmt"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/presubmit"
)

// LabelPostLandIntegrationRed marks a bead a red post-land integration run
// files for one finding (gt-0y9cd6); never LabelRedMain, which RedMain.Green closes.
const LabelPostLandIntegrationRed = "post-land-integration-red"

// IntegrationRed files one bead per finding of a red post-land integration
// run, and closes the beads of the tests a green one showed pass; Red
// (gt-g2w2fs) and Green (gt-nz8doy) each read the log through Log.
type IntegrationRed struct {
	Rig   string
	Beads RedMainBeads
	Log   func(ctx context.Context, pl PostLand) (string, error)
	Logf  func(format string, args ...any)
}

// Red is the OnRed handler for a red post-land integration run (gt-g2w2fs): it
// reads the landing's log through Log and files what IntegrationFindings makes
// of it. It reverts nothing and writes no main state. A nil Log is a read
// error, so the run still files the one bead naming no test.
func (r *IntegrationRed) Red(ctx context.Context, _ string, pl PostLand, _ PostLandResult) {
	var log string
	var err error
	if r.Log == nil {
		err = errors.New("no log reader is configured")
	} else {
		log, err = r.Log(ctx, pl)
	}
	r.File(pl, IntegrationFindings(r.Rig, pl.Commit, log, err))
}

// Green is the OnGreen handler for a green post-land integration run
// (gt-nz8doy): it closes the open bead for each package and test the log
// reports PASS, the reason naming the commit. A read, parse or list failure,
// and a failed close, close nothing they could not prove and are logged. A
// bead's key is its package and test, so "(no test named)" is never closed.
func (r *IntegrationRed) Green(ctx context.Context, _ string, pl PostLand, _ PostLandResult) {
	if r.Log == nil {
		r.logf("green: reading the log: no log reader is configured; closing nothing")
		return
	}
	log, err := r.Log(ctx, pl)
	if err != nil {
		r.logf("green: reading the log: %v; closing nothing", err)
		return
	}
	outcomes, err := presubmit.ParseLandedOutcomes(log)
	if err != nil {
		r.logf("green: parsing the log: %v; closing nothing", err)
		return
	}
	open, err := openBeadsByTitle(r.Beads, LabelPostLandIntegrationRed, "post-land integration red: "+r.Rig+" ")
	if err != nil {
		r.logf("green: listing open beads: %v; closing nothing", err)
		return
	}
	for _, o := range outcomes {
		if id, ok := open[o.Package+" "+o.Test]; ok && o.Result == "PASS" {
			delete(open, o.Package+" "+o.Test)
			if err := r.Beads.CloseWithReason(fmt.Sprintf("green on main at %s (%s)", pl.Commit, pl.by()), id); err != nil {
				r.logf("green: closing %s: %v", id, err)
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
// same title, naming the landing it came from.
func (r *IntegrationRed) File(pl PostLand, findings []IntegrationFinding) {
	open, err := openBeadsByTitle(r.Beads, LabelPostLandIntegrationRed, "")
	if err != nil && r.Logf != nil {
		// A failed list files duplicates rather than leave one unreported.
		r.Logf("landing_worker: %s: post-land integration: listing open beads: %v", r.Rig, err)
	}
	for _, f := range findings {
		if _, err := fileOrComment(r.Beads, open[f.Title], "still red: "+f.Detail+" ("+pl.by()+")", beads.CreateOptions{
			Title: f.Title, Labels: []string{LabelPostLandIntegrationRed}, Priority: 1,
			Description: f.Detail + "\n\n" + pl.by(),
		}); err != nil && r.Logf != nil {
			r.Logf("landing_worker: %s: post-land integration: %s: %v", r.Rig, f.Title, err)
		}
	}
}
