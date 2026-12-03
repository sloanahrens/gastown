package daemon

import (
	"reflect"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/omlessons"
)

func TestOmLessonsDigestOptionsCarryTheDigest(t *testing.T) {
	t.Parallel()
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	opts, err := omLessonsDigestOptions(omLessonsDigestTestWindow, proposals)
	if err != nil {
		t.Fatalf("omLessonsDigestOptions: %v", err)
	}
	title, body, err := omLessonsDigest(proposals, omLessonsDigestTestWindow)
	if err != nil {
		t.Fatalf("omLessonsDigest: %v", err)
	}
	want := beads.CreateOptions{
		Title:       title,
		Description: body,
		Labels:      []string{dispatch.OverseerOnlyLabel, omLessonsDecisionHoldLabel},
		Priority:    2,
		Actor:       daemonActor,
	}
	if !reflect.DeepEqual(opts, want) {
		t.Errorf("options = %+v, want %+v", opts, want)
	}
}

func TestOmLessonsDigestOptionsBuildFailure(t *testing.T) {
	t.Parallel()
	opts, err := omLessonsDigestOptions("", nil)
	if want := "om_lessons: building the digest: om lessons digest: empty window"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	if !reflect.DeepEqual(opts, beads.CreateOptions{}) {
		t.Errorf("options = %+v, want the zero CreateOptions", opts)
	}
}
