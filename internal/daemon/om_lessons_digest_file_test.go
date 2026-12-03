package daemon

import (
	"errors"
	"io"
	"io/fs"
	"log"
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

// omLessonsDigestFileDaemon is a daemon over town whose notice beads are writer.
func omLessonsDigestFileDaemon(town string, writer notifyBeadWriter) *Daemon {
	return &Daemon{
		config:          &Config{TownRoot: town},
		logger:          log.New(io.Discard, "", 0),
		openNoticeBeads: func() notifyBeadWriter { return writer },
	}
}

func omLessonsDigestBeadCount(t *testing.T, store *beadsfake.Fake) int {
	t.Helper()
	issues, err := store.List(beads.ListOptions{Status: "all", Priority: -1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return len(issues)
}

func TestOmLessonsDigestFileOncePerWeek(t *testing.T) {
	t.Parallel()
	store := beadsfake.New()
	d := omLessonsDigestFileDaemon(testutil.PrivateTempDir(t), store)
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	calls := []struct {
		at   time.Time
		want int
	}{{at, 1}, {at, 1}, {at.AddDate(0, 0, 7), 2}, {at.AddDate(0, 0, 7), 2}}
	for _, c := range calls {
		if err := d.fileOmLessonsDigest(c.at, omLessonsDigestTestWindow, proposals); err != nil {
			t.Fatalf("fileOmLessonsDigest(%s): %v", c.at.Format("2006-01-02"), err)
		}
		if got := omLessonsDigestBeadCount(t, store); got != c.want {
			t.Errorf("after a call at %s the store holds %d beads, want %d", c.at.Format("2006-01-02"), got, c.want)
		}
	}
}

func TestOmLessonsDigestFileCreateFailureRecordsNothing(t *testing.T) {
	t.Parallel()
	town := testutil.PrivateTempDir(t)
	refused := errors.New("the beads client refused the create")
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	failing := omLessonsDigestFileDaemon(town, omLessonsRefusingWriter{err: refused})
	if err := failing.fileOmLessonsDigest(at, omLessonsDigestTestWindow, proposals); !errors.Is(err, refused) {
		t.Fatalf("a refused create returned %v, want the writer's error", err)
	}
	if _, err := os.Stat(omLessonsFiledPath(town)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused create left the filed record (stat error %v), want none", err)
	}
	store := beadsfake.New()
	if err := omLessonsDigestFileDaemon(town, store).fileOmLessonsDigest(at, omLessonsDigestTestWindow, proposals); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := omLessonsDigestBeadCount(t, store); got != 1 {
		t.Errorf("the retry filed %d beads, want one", got)
	}
}

func TestOmLessonsDigestFileSaveFailureNamesBead(t *testing.T) {
	t.Parallel()
	town := testutil.PrivateTempDir(t)
	// A dangling link where the daemon directory belongs reads as a missing
	// record, so the load passes; the save cannot make that directory, so it
	// fails after the digest bead is filed.
	if err := os.Symlink(filepath.Join(town, "nowhere"), filepath.Join(town, "daemon")); err != nil {
		t.Fatalf("make the daemon directory a dangling link: %v", err)
	}
	store := beadsfake.New()
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	err := omLessonsDigestFileDaemon(town, store).fileOmLessonsDigest(at, omLessonsDigestTestWindow, proposals)
	issues, listErr := store.List(beads.ListOptions{Status: "all", Priority: -1})
	if listErr != nil {
		t.Fatalf("List: %v", listErr)
	}
	if len(issues) != 1 {
		t.Fatalf("filed %d beads, want the digest filed before the save failed", len(issues))
	}
	if err == nil || !strings.Contains(err.Error(), issues[0].ID) {
		t.Errorf("error = %v, want it to name the filed bead %q", err, issues[0].ID)
	}
}

func TestOmLessonsDigestFileReadFailureFilesNothing(t *testing.T) {
	t.Parallel()
	town := testutil.PrivateTempDir(t)
	if err := os.MkdirAll(filepath.Dir(omLessonsFiledPath(town)), 0o755); err != nil {
		t.Fatalf("make the daemon directory: %v", err)
	}
	if err := os.WriteFile(omLessonsFiledPath(town), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write a corrupt filed record: %v", err)
	}
	store := beadsfake.New()
	proposals := []omlessons.Proposal{digestProposal("om-a", "alpha", 7, 0)}
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	err := omLessonsDigestFileDaemon(town, store).fileOmLessonsDigest(at, omLessonsDigestTestWindow, proposals)
	if err == nil || !strings.HasPrefix(err.Error(), "om_lessons: reading the classes filed in "+omLessonsISOWeek(at)+": ") {
		t.Fatalf("error = %v, want it wrapped with the week it could not read", err)
	}
	if got := omLessonsDigestBeadCount(t, store); got != 0 {
		t.Errorf("an unreadable record filed %d beads, want none", got)
	}
}
