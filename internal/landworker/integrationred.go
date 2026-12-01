package landworker

import (
	"context"
	"errors"

	"github.com/steveyegge/gastown/internal/beads"
)

// LabelPostLandIntegrationRed marks a bead a red post-land integration run
// files for one finding (gt-0y9cd6); never LabelRedMain, which RedMain.Green closes.
const LabelPostLandIntegrationRed = "post-land-integration-red"

// IntegrationRed files one bead per finding of a red post-land integration
// run; Red (gt-g2w2fs) reads the log through Log.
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
