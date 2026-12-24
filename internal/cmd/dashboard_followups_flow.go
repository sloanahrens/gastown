package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/dashboard"
	"github.com/steveyegge/gastown/internal/land"
)

// followupWeek is the window of "filed in the last seven days" (Q37).
const followupWeek = 7 * 24 * time.Hour

// dashFollowupReader builds the follow-up flow of the Landings pane from the
// om-followup beads of every store. list is injectable so the counts are
// testable without a database; since reads the landings from a start time;
// feeding counts the rigs with the feed on.
type dashFollowupReader struct {
	list    func() ([]*beads.Issue, error)
	since   func(t time.Time) ([]land.LandingRecord, error)
	feeding func() (int, error)
}

func newDashFollowupReader(townRoot string) *dashFollowupReader {
	return &dashFollowupReader{
		list:    func() ([]*beads.Issue, error) { return dashFollowupIssues(townRoot) },
		since:   func(t time.Time) ([]land.LandingRecord, error) { return dashFollowupLandings(townRoot, t) },
		feeding: func() (int, error) { return dashFeedingRigs(townRoot) },
	}
}

// dashFeedingRigs counts the rigs of dashFollowupStores (the first store is the
// town's own) with landing.followups on.
func dashFeedingRigs(townRoot string) (int, error) {
	stores, err := dashFollowupStores(townRoot)
	if err != nil {
		return 0, err
	}
	return countFeedingRigs(townRoot, stores[1:])
}

// countFeedingRigs counts the rigs whose settings have landing.followups on. A
// missing file is off; one that does not load fails the count, so a live feed
// never reads as off.
func countFeedingRigs(townRoot string, rigs []string) (int, error) {
	n := 0
	for _, rig := range rigs {
		settings, err := config.LoadRigSettings(config.RigSettingsPath(filepath.Join(townRoot, rig)))
		if errors.Is(err, config.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("reading landing.followups of rig %s: %w", rig, err)
		}
		if settings.Landing != nil && settings.Landing.Followups {
			n++
		}
	}
	return n, nil
}

// dashFollowupClosed reports whether a follow-up bead's status is finished.
func dashFollowupClosed(status string) bool { return status == "closed" }

// read counts the open follow-ups, the ones filed within followupWeek of now,
// the landings of that week, the filed share of them in whole percent (zero
// landings give a share of zero) and the rigs feeding the flow. A failed list,
// landings or feeding read, or a created_at that does not parse, is nil: a
// partial flow would draw as a real, smaller one.
func (r *dashFollowupReader) read(now time.Time) *dashboard.FollowupFlow {
	issues, err := r.list()
	if err != nil {
		return nil
	}
	flow := &dashboard.FollowupFlow{}
	for _, issue := range issues {
		created, err := time.Parse(time.RFC3339Nano, issue.CreatedAt)
		if err != nil {
			return nil
		}
		if !dashFollowupClosed(issue.Status) {
			flow.Open++
		}
		if now.Sub(created) <= followupWeek {
			flow.FiledWeek++
		}
	}
	landings, err := r.since(now.Add(-followupWeek))
	if err != nil {
		return nil
	}
	feeding, err := r.feeding()
	if err != nil {
		return nil
	}
	flow.FeedingRigs = feeding
	flow.LandedWeek = len(landings)
	if flow.LandedWeek > 0 {
		flow.SharePct = flow.FiledWeek * 100 / flow.LandedWeek
	}
	return flow
}
