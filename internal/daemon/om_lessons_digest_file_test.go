package daemon

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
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

func TestOmLessonsDigestBeadCreatesOneBead(t *testing.T) {
	t.Parallel()
	store := beadsfake.New()
	d := &Daemon{openNoticeBeads: func() notifyBeadWriter { return store }}
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	id, err := d.createOmLessonsDigestBead(omLessonsDigestTestWindow, proposals)
	if err != nil {
		t.Fatalf("createOmLessonsDigestBead: %v", err)
	}
	issues, err := store.List(beads.ListOptions{Status: "all", Priority: -1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("filed %d beads, want exactly one", len(issues))
	}
	opts, err := omLessonsDigestOptions(omLessonsDigestTestWindow, proposals)
	if err != nil {
		t.Fatalf("omLessonsDigestOptions: %v", err)
	}
	if issues[0].ID != id || issues[0].Title != opts.Title || issues[0].Description != opts.Description {
		t.Errorf("filed one bead, want id %q with the digest's title and body", id)
	}
}

func TestOmLessonsDigestBeadCreateFailureNamesTheTitle(t *testing.T) {
	t.Parallel()
	refused := errors.New("the beads client refused the create")
	d := &Daemon{openNoticeBeads: func() notifyBeadWriter { return omLessonsRefusingWriter{err: refused} }}
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	if _, err := d.createOmLessonsDigestBead(omLessonsDigestTestWindow, proposals); !errors.Is(err, refused) {
		t.Fatalf("a refused create returned %v, want the writer's error", err)
	} else if !strings.Contains(err.Error(), "om lessons digest: "+omLessonsDigestTestWindow) {
		t.Errorf("the refused create's error %q does not name the title", err)
	}
}

func TestOmLessonsDigestBeadBuildFailureCreatesNothing(t *testing.T) {
	t.Parallel()
	refused := errors.New("the beads client refused the create")
	d := &Daemon{openNoticeBeads: func() notifyBeadWriter { return omLessonsRefusingWriter{err: refused} }}
	id, err := d.createOmLessonsDigestBead("", nil)
	if want := "om_lessons: building the digest: om lessons digest: empty window"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q, so no create was attempted", err, want)
	}
	if id != "" {
		t.Errorf("a digest that cannot be built returned id %q, want none", id)
	}
}
