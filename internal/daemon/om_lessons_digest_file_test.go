package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/omlessons"
	"github.com/steveyegge/gastown/internal/testutil"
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

func TestOmLessonsDigestWeekNoTownRoot(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		d    *Daemon
		want string
	}{
		{"no config", &Daemon{}, "om_lessons: the daemon names no town, so the proposals have no directory to name"},
		{"empty town root", &Daemon{config: &Config{TownRoot: "  "}}, "om_lessons: the daemon names no town root, so the filed classes have no record to live in"},
	}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			townRoot, week, filed, already, err := c.d.omLessonsDigestWeek(at)
			if err == nil || err.Error() != c.want {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
			if townRoot != "" || week != "" || filed != nil || already {
				t.Errorf("a daemon with no town root returned (%q, %q, %v, %v), want the zero results", townRoot, week, filed, already)
			}
		})
	}
}

func TestOmLessonsDigestWeekReportsTheKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		filed map[string]bool
		want  bool
	}{
		{"the digest key is filed", map[string]bool{omLessonsDigestKey: true}, true},
		{"another class is filed", map[string]bool{"om-a": true}, false},
		{"the record is empty", map[string]bool{}, false},
	}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			town := testutil.PrivateTempDir(t)
			if err := saveOmLessonsFiled(town, omLessonsISOWeek(at), c.filed); err != nil {
				t.Fatalf("write the filed record: %v", err)
			}
			townRoot, week, _, already, err := (&Daemon{config: &Config{TownRoot: town}}).omLessonsDigestWeek(at)
			if err != nil {
				t.Fatalf("omLessonsDigestWeek: %v", err)
			}
			if townRoot != town || week != omLessonsISOWeek(at) || already != c.want {
				t.Errorf("omLessonsDigestWeek = (%q, %q, already %v), want (%q, %q, already %v)",
					townRoot, week, already, town, omLessonsISOWeek(at), c.want)
			}
		})
	}
}

func TestOmLessonsDigestWeekLoadFailure(t *testing.T) {
	t.Parallel()
	town := testutil.PrivateTempDir(t)
	path := omLessonsFiledPath(town)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("make the daemon directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write a corrupt filed record: %v", err)
	}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	if _, _, _, _, err := (&Daemon{config: &Config{TownRoot: town}}).omLessonsDigestWeek(at); err == nil || !strings.HasPrefix(err.Error(), "om_lessons: reading the classes filed in "+omLessonsISOWeek(at)+": ") {
		t.Fatalf("error = %v, want it wrapped with the week it could not read", err)
	}
}
