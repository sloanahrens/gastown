package land

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/constants"
)

// TestFeedClosesStaleUnvettedFollowups: the feed closes an open, unassigned, LabelUnvetted follow-up older than 72 hours and leaves vetted, younger, assigned, undated and unclosable ones alone (gt-3wjmmr).
func TestFeedClosesStaleUnvettedFollowups(t *testing.T) {
	t.Parallel()
	older := followupDay.Add(-73 * time.Hour)
	bundle := openBundleFor(followupDay, "internal/land/note.go", "open")
	bundle.CreatedAt = older
	bead := func(created time.Time, assignee string, extra ...string) ExistingFollowup {
		return ExistingFollowup{ID: "gt-stale", Title: "an older finding", Status: "open", Assignee: assignee, Labels: append([]string{FollowUpLabel}, extra...), CreatedAt: created}
	}
	tests := []struct {
		name       string
		bead       ExistingFollowup
		closeErr   error
		wantClosed bool
		wantLine   string
	}{
		{"older and unheld", bead(older, ""), nil, false, ""},
		{"older and held", bundle, nil, true, ""},
		{"younger and held", bead(followupDay.Add(-71*time.Hour), "", constants.LabelUnvetted), nil, false, ""},
		{"assigned and held", bead(older, "somepolecat", constants.LabelUnvetted), nil, false, ""},
		{"zero stamp", bead(time.Time{}, "", constants.LabelUnvetted), nil, false, "no created stamp"},
		{"refused close", bead(older, "", constants.LabelUnvetted), errors.New("close refused"), false, "close refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowupFixture(t, 0.8, []Finding{minorAt("internal/land/note.go", 230, "swap the nil check")})
			f.fake.existing = []ExistingFollowup{tt.bead}
			f.fake.closeErrs = map[string]error{tt.bead.ID: tt.closeErr}
			if tt.wantClosed {
				f.lander.FollowupBackpressure = 1
			}
			log := f.run()
			if got := len(f.fake.closed) == 1; got != tt.wantClosed {
				t.Fatalf("closed = %+v, want %v:\n%s", f.fake.closed, tt.wantClosed, log)
			} else if got && (f.fake.closed[0].ID != tt.bead.ID || f.fake.closed[0].Reason != "no-changes: not vetted within 3 days; the finding stays in om's record") {
				t.Errorf("closed = %+v, want %s with the stated reason", f.fake.closed[0], tt.bead.ID)
			}
			if (tt.wantLine == "" && strings.Contains(log, tt.bead.ID)) || (tt.wantLine != "" && strings.Count(log, tt.wantLine) != 1) {
				t.Errorf("log for %q = %q, want the bead named once only when expected", tt.wantLine, log)
			}
			if len(f.fake.created) != 1 || len(f.fake.appended) != 0 {
				t.Errorf("created %d appended %d, want the feed to file one new bead and append none:\n%s", len(f.fake.created), len(f.fake.appended), log)
			}
		})
	}
}
