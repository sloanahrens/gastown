package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/patrolscan"
	"github.com/steveyegge/gastown/internal/polecat"
)

const (
	molWorkBead = "gt-aaa11"
	molRoot     = "gt-wisp-root"
)

var molSteps = []string{"gt-wisp-s1", "gt-wisp-s2", "gt-wisp-s3"}

// molStore is beadsfake behind overrunHandBackStore, with childrenErr, showFails,
// appendErr and closeRefused failing those calls on demand, to stand for the
// molecule and bead reads, the notes write and the closed issue bd can refuse.
type molStore struct {
	*beadsfake.Fake
	childrenErr  error
	showFails    int
	closeRefused map[string]bool
	appendErr    error
}

// AppendNotes fails on demand, to stand for a notes write bd refuses.
func (s *molStore) AppendNotes(id, note string) error {
	if s.appendErr != nil {
		return s.appendErr
	}
	return s.Fake.AppendNotes(id, note)
}

func (s *molStore) Show(id string) (*beads.Issue, error) {
	if id == molWorkBead && s.showFails > 0 {
		s.showFails--
		return nil, errors.New("dolt timeout")
	}
	return s.Fake.Show(id)
}

// ForceCloseWithReason closes the ids it is not told to refuse and reports the
// rest as a *beads.PartialCloseError, as Close does when bd exits 0 and skips
// an issue.
func (s *molStore) ForceCloseWithReason(reason string, ids ...string) error {
	if len(s.closeRefused) == 0 {
		return s.Fake.ForceCloseWithReason(reason, ids...)
	}
	var closed, refused []string
	for _, id := range ids {
		if s.closeRefused[id] {
			refused = append(refused, id)
		} else {
			closed = append(closed, id)
		}
	}
	if err := s.Fake.ForceCloseWithReason(reason, closed...); err != nil {
		return err
	}
	return &beads.PartialCloseError{Closed: closed, NotClosed: refused}
}

func (s *molStore) Children(parentID string) ([]*beads.Issue, error) {
	if s.childrenErr != nil {
		return nil, s.childrenErr
	}
	return s.Fake.Children(parentID)
}

// newMolStore seeds the work bead the stop acts on: hooked to the stopped
// seat, carrying a molecule of three chained step wisps, the first claimed by
// the seat as a running polecat has it.
func newMolStore(t *testing.T) *molStore {
	t.Helper()
	bd := beadsfake.New(beadsfake.WithPrefix("gt"))
	bd.Seed(beads.Issue{ID: molWorkBead, Title: "the work", Status: "hooked", Type: "task",
		Assignee:    stopSeat.Rig + "/polecats/" + stopSeat.Polecat,
		Description: "attached_molecule: " + molRoot + "\nattached_formula: mol-polecat-work\n"})
	for i, id := range molSteps {
		status := "open"
		if i == 0 {
			status = "in_progress"
		}
		bd.Seed(beads.Issue{ID: id, Title: fmt.Sprintf("step %d", i+1), Status: status, Type: "task",
			Assignee: stopSeat.Rig + "/polecats/" + stopSeat.Polecat})
	}
	bd.Seed(beads.Issue{ID: molRoot, Title: "mol-polecat-work", Status: "open", Type: "molecule"})
	for i, id := range molSteps {
		if err := bd.AddTypedDependency(id, molRoot, "parent-child"); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if err := bd.AddDependency(id, molSteps[i-1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := bd.AddDependency(molRoot, molWorkBead); err != nil {
		t.Fatal(err)
	}
	return &molStore{Fake: bd}
}

func (s *molStore) status(t *testing.T, id string) string {
	t.Helper()
	is, err := s.Show(id)
	if err != nil {
		t.Fatal(err)
	}
	return is.Status
}

// handBack runs the production hand-back over s and returns its log.
func (s *molStore) handBack(t *testing.T) (string, error) {
	t.Helper()
	return s.handBackAs(t, stopSeat)
}

// handBackAs runs the production hand-back of seat over s and returns its log.
func (s *molStore) handBackAs(t *testing.T, seat overrunSeat) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	logf := func(format string, args ...any) { fmt.Fprintf(&buf, format+"\n", args...) }
	err := handBackEndingMolecule(context.Background(), s, logf, seat, 20*time.Minute, "")
	return buf.String(), err
}

func commentTexts(t *testing.T, s *molStore, id string) []string {
	t.Helper()
	cs, err := s.Comments(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.Text)
	}
	return out
}

func TestHandBackEndingMolecule_EndsTheMoleculeAndHandsTheBeadBack(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)

	log, err := s.handBack(t)
	if err != nil {
		t.Fatalf("hand-back: %v", err)
	}

	for _, id := range append([]string{molRoot}, molSteps...) {
		if got := s.status(t, id); got != "closed" {
			t.Errorf("%s status = %q, want closed", id, got)
		}
	}
	work, err := s.Show(molWorkBead)
	if err != nil {
		t.Fatal(err)
	}
	if work.Status != "open" || work.Assignee != "" {
		t.Errorf("bead = status %q assignee %q, want open and unassigned", work.Status, work.Assignee)
	}
	if !beads.HasLabel(work, polecat.NeedsSplitLabel) {
		t.Errorf("bead labels %v lack %s", work.Labels, polecat.NeedsSplitLabel)
	}
	if !strings.Contains(log, "ended molecule "+molRoot) {
		t.Errorf("log does not record the ended molecule:\n%s", log)
	}
}

// The branch, the label and the comment are the hand-back's own: a bead with a
// molecule comes out of it exactly as one without.
func TestHandBackEndingMolecule_HandBackIsUnchanged(t *testing.T) {
	t.Parallel()
	with := newMolStore(t)
	if _, err := with.handBack(t); err != nil {
		t.Fatalf("hand-back with a molecule: %v", err)
	}

	bare := newMolStore(t)
	if err := bare.Update(molWorkBead, beads.UpdateOptions{Description: strPtr("no workflow here")}); err != nil {
		t.Fatal(err)
	}
	if _, err := bare.handBack(t); err != nil {
		t.Fatalf("hand-back without a molecule: %v", err)
	}

	got, want := commentTexts(t, with, molWorkBead), commentTexts(t, bare, molWorkBead)
	if len(got) != 1 || len(want) != 1 || got[0] != want[0] {
		t.Fatalf("comments = %q, want exactly %q", got, want)
	}
	for _, frag := range []string{"polecat stopped after 20m0s", "work kept on branch " + stopSeat.Branch, "remove the needs-split label"} {
		if !strings.Contains(got[0], frag) {
			t.Errorf("comment %q lacks %q", got[0], frag)
		}
	}
	if st := bare.status(t, molRoot); st != "open" {
		t.Errorf("a bead naming no molecule still had %s ended: status %q", molRoot, st)
	}
}

func TestHandBackEndingMolecule_UnreadableMoleculeIsLoggedAndTheBeadStillHandedBack(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)
	s.childrenErr = errors.New("dolt unavailable")

	log, err := s.handBack(t)
	if err != nil {
		t.Fatalf("hand-back failed because the molecule was unreadable: %v", err)
	}

	work, err := s.Show(molWorkBead)
	if err != nil {
		t.Fatal(err)
	}
	if work.Status != "open" || !beads.HasLabel(work, polecat.NeedsSplitLabel) {
		t.Errorf("bead = status %q labels %v, want open with needs-split", work.Status, work.Labels)
	}
	if got := commentTexts(t, s, molWorkBead); len(got) != 1 {
		t.Errorf("comments = %q, want the one hand-back comment", got)
	}
	if got := s.status(t, molRoot); got != "open" {
		t.Errorf("molecule root status = %q, want it left open", got)
	}
	if !strings.Contains(log, "left open") || !strings.Contains(log, "dolt unavailable") {
		t.Errorf("log does not name the unreadable molecule:\n%s", log)
	}
}

// A work bead that cannot be read names no molecule: the hand-back goes ahead
// and ends nothing, and says why.
func TestHandBackEndingMolecule_UnreadableWorkBeadIsLoggedAndStillHandedBack(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)
	s.showFails = 1

	log, err := s.handBack(t)
	if err != nil {
		t.Fatalf("hand-back failed because the work bead was unreadable once: %v", err)
	}

	work, err := s.Show(molWorkBead)
	if err != nil {
		t.Fatal(err)
	}
	if work.Status != "open" || work.Assignee != "" || !beads.HasLabel(work, polecat.NeedsSplitLabel) {
		t.Errorf("bead = status %q assignee %q labels %v, want open, unassigned, needs-split", work.Status, work.Assignee, work.Labels)
	}
	for _, id := range append([]string{molRoot}, molSteps...) {
		if got := s.status(t, id); got == "closed" {
			t.Errorf("%s closed although the work bead named no molecule", id)
		}
	}
	if !strings.Contains(log, "cannot read "+molWorkBead) || !strings.Contains(log, "dolt timeout") {
		t.Errorf("log does not name the unreadable work bead:\n%s", log)
	}
}

// bd skips an issue it refuses and exits 0: the steps it closed stay closed,
// the root stays open and the log names what was left. The hand-back stands.
func TestHandBackEndingMolecule_PartialCloseIsLoggedAndTheBeadStillHandedBack(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)
	s.closeRefused = map[string]bool{molRoot: true, molSteps[1]: true}

	log, err := s.handBack(t)
	if err != nil {
		t.Fatalf("hand-back failed because the molecule closed only in part: %v", err)
	}

	work, err := s.Show(molWorkBead)
	if err != nil {
		t.Fatal(err)
	}
	if work.Status != "open" || !beads.HasLabel(work, polecat.NeedsSplitLabel) {
		t.Errorf("bead = status %q labels %v, want open with needs-split", work.Status, work.Labels)
	}
	for id, want := range map[string]string{molSteps[0]: "closed", molSteps[1]: "open", molSteps[2]: "closed", molRoot: "open"} {
		if got := s.status(t, id); got != want {
			t.Errorf("%s status = %q, want %q", id, got, want)
		}
	}
	if !strings.Contains(log, "left open") || !strings.Contains(log, "closed 2 of 4") || strings.Contains(log, "ended molecule") {
		t.Errorf("log does not name the half-ended molecule:\n%s", log)
	}
}

// What a refused close left is finished by a repeated hand-back, the repeat the
// stop makes when it cannot save its progress; the stop does not repeat one on
// account of the molecule alone.
func TestHandBackEndingMolecule_RepeatFinishesAMoleculeLeftOpen(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)
	s.closeRefused = map[string]bool{molRoot: true}
	if _, err := s.handBack(t); err != nil {
		t.Fatal(err)
	}
	if got := s.status(t, molRoot); got != "open" {
		t.Fatalf("molecule root status = %q after the refused close, want open", got)
	}

	s.closeRefused = nil
	log, err := s.handBack(t)
	if err != nil {
		t.Fatalf("repeat hand-back: %v", err)
	}
	for _, id := range append([]string{molRoot}, molSteps...) {
		if got := s.status(t, id); got != "closed" {
			t.Errorf("%s status = %q after the repeat, want closed", id, got)
		}
	}
	if !strings.Contains(log, "ended molecule "+molRoot+" of "+molWorkBead+" (1 bead(s) closed)") {
		t.Errorf("log does not record the repeat ending the molecule:\n%s", log)
	}
}

// A hand-back that is skipped (the bead is closed or another polecat's) ends
// no molecule: it belongs to whoever holds the bead now.
func TestHandBackEndingMolecule_SkippedHandBackLeavesTheMolecule(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)
	other := "gastown/polecats/someone-else"
	if err := s.Update(molWorkBead, beads.UpdateOptions{Assignee: &other}); err != nil {
		t.Fatal(err)
	}

	_, err := s.handBack(t)
	if !errors.Is(err, polecat.ErrHandBackSkipped) {
		t.Fatalf("hand-back error = %v, want ErrHandBackSkipped", err)
	}
	for _, id := range append([]string{molRoot}, molSteps...) {
		if got := s.status(t, id); got == "closed" {
			t.Errorf("%s closed although the hand-back was skipped", id)
		}
	}
}

// The stop repeats a hand-back it could not finish; the second pass finds the
// molecule ended and closes nothing.
func TestHandBackEndingMolecule_RepeatedHandBackIsQuiet(t *testing.T) {
	t.Parallel()
	s := newMolStore(t)
	if _, err := s.handBack(t); err != nil {
		t.Fatal(err)
	}
	log, err := s.handBack(t)
	if err != nil {
		t.Fatalf("repeat hand-back: %v", err)
	}
	if strings.Contains(log, "ended molecule") || strings.Contains(log, "left open") {
		t.Errorf("repeat hand-back touched the ended molecule:\n%s", log)
	}
}

// A rework hand-back records its kept branch in the bead's notes before the
// bead is opened, where the dispatcher reads it, and a failed read or append
// returns before the hand-back: a repeat and the other kinds write no line.
func TestHandBackEndingMoleculeRecordsResumeBranch(t *testing.T) {
	t.Parallel()
	rework := stopSeat
	rework.ReworkSHA = "7c9c188f"
	noWork := stopSeat
	noWork.NoWork = true
	other := "gastown/polecats/someone-else"

	tests := []struct {
		name         string
		seat         overrunSeat
		setup        func(t *testing.T, s *molStore)
		repeat       bool
		wantErr      string
		wantStatus   string
		wantAssignee string
		wantBranch   string
	}{
		{"a rework hand-back records the branch", rework, nil, false, "", "open", "", stopSeat.Branch},
		// The failed append leaves the bead hooked and assigned: the note ran before the open.
		{"a failed append returns before the hand-back", rework, func(t *testing.T, s *molStore) { s.appendErr = errors.New("notes write refused") }, false, "notes write refused", "hooked", overrunSeatAssignee(rework), ""},
		{"an unreadable bead returns before the hand-back", rework, func(t *testing.T, s *molStore) { s.showFails = 1 }, false, "read bead", "hooked", overrunSeatAssignee(rework), ""},
		{"a repeat writes no second line", rework, nil, true, "", "open", "", stopSeat.Branch},
		{"a no-work hand-back writes no line", noWork, nil, false, "", "open", "", ""},
		{"another polecat's bead writes no line", rework, func(t *testing.T, s *molStore) {
			if err := s.Update(molWorkBead, beads.UpdateOptions{Assignee: &other}); err != nil {
				t.Fatal(err)
			}
		}, false, "skipped", "hooked", other, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newMolStore(t)
			if tc.setup != nil {
				tc.setup(t, s)
			}
			_, err := s.handBackAs(t, tc.seat)
			if tc.repeat && err == nil {
				_, err = s.handBackAs(t, tc.seat)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("hand-back error = %v, want one naming %q", err, tc.wantErr)
			}
			if tc.wantErr == "" && err != nil {
				t.Fatalf("hand-back: %v", err)
			}

			work := s.work(t)
			if work.Status != tc.wantStatus || work.Assignee != tc.wantAssignee {
				t.Errorf("bead = status %q assignee %q, want %q and %q", work.Status, work.Assignee, tc.wantStatus, tc.wantAssignee)
			}
			if got := patrolscan.ResumeBranchFromNotes(work.Notes); got != tc.wantBranch {
				t.Errorf("resume branch = %q, want %q", got, tc.wantBranch)
			}
			if n := strings.Count(work.Notes, patrolscan.ResumeBranchKey); n > 1 {
				t.Errorf("%d resume_branch lines, want at most one", n)
			}
		})
	}
}

// A seat that made no commit goes back through HandBackNoWork: open, unassigned,
// held with needs-overseer for the overseer, with the no-work comment, and its
// molecule ended. A seat without NoWork keeps the needs-split hand-back.
func TestHandBackEndingMoleculeNoWork(t *testing.T) {
	t.Parallel()
	noWork := stopSeat
	noWork.NoWork, noWork.EmptyBranchTarget = true, "main"

	t.Run("no-work seat goes back held for the overseer and ends its molecule", func(t *testing.T) {
		t.Parallel()
		s := newMolStore(t)
		if _, err := s.handBackAs(t, noWork); err != nil {
			t.Fatalf("hand-back: %v", err)
		}
		if work := s.work(t); work.Status != "open" || work.Assignee != "" || !beads.HasLabel(work, polecat.NeedsOverseerLabel) || beads.HasLabel(work, polecat.NeedsSplitLabel) {
			t.Errorf("bead = status %q assignee %q labels %v, want open, unassigned, %s and not %s", work.Status, work.Assignee, work.Labels, polecat.NeedsOverseerLabel, polecat.NeedsSplitLabel)
		}
		if got := commentTexts(t, s, molWorkBead); len(got) != 1 || !strings.Contains(got[0], "Held for the overseer") {
			t.Errorf("comments = %q, want the no-work comment", got)
		}
		for _, id := range append([]string{molRoot}, molSteps...) {
			if st := s.status(t, id); st != "closed" {
				t.Errorf("%s status = %q, want closed", id, st)
			}
		}
	})

	t.Run("a seat without NoWork keeps needs-split", func(t *testing.T) {
		t.Parallel()
		s := newMolStore(t)
		if _, err := s.handBack(t); err != nil {
			t.Fatalf("hand-back: %v", err)
		}
		if work := s.work(t); !beads.HasLabel(work, polecat.NeedsSplitLabel) {
			t.Errorf("bead labels = %v, want %s", work.Labels, polecat.NeedsSplitLabel)
		}
	})

	t.Run("a skipped no-work hand-back ends nothing", func(t *testing.T) {
		t.Parallel()
		s := newMolStore(t)
		other := "gastown/polecats/someone-else"
		if err := s.Update(molWorkBead, beads.UpdateOptions{Assignee: &other}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.handBackAs(t, noWork); !errors.Is(err, polecat.ErrHandBackSkipped) {
			t.Fatalf("hand-back error = %v, want ErrHandBackSkipped", err)
		}
		if st := s.status(t, molRoot); st != "open" {
			t.Errorf("molecule root status = %q, want open", st)
		}
	})

	// The first read of the bead is the molecule's; the second is the hand-back's
	// own state read, which fails: the error is returned and nothing is ended.
	t.Run("an unreadable bead returns its error and ends nothing", func(t *testing.T) {
		t.Parallel()
		s := newMolStore(t)
		s.showFails = 2
		if _, err := s.handBackAs(t, noWork); err == nil || !strings.Contains(err.Error(), "read bead") {
			t.Fatalf("hand-back error = %v, want the bead read error", err)
		}
		if st := s.status(t, molRoot); st != "open" {
			t.Errorf("molecule root status = %q, want open", st)
		}
	})
}

// A seat resumed on a rejected head it added no commit to goes back through
// HandBackUnchanged: needs-overseer, not needs-split, with its resume branch noted.
func TestHandBackEndingMoleculeUnchanged(t *testing.T) {
	t.Parallel()
	unchanged := stopSeat
	unchanged.UnchangedSHA = "7c9c188f"

	tests := []struct {
		name    string
		setup   func(s *molStore)
		wantErr string
	}{
		{"released as needs-overseer with its branch noted", nil, ""},
		{"a failed append returns before the hand-back", func(s *molStore) { s.appendErr = errors.New("notes write refused") }, "notes write refused"},
		{"an unreadable bead returns before the hand-back", func(s *molStore) { s.showFails = 1 }, "read bead"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newMolStore(t)
			if tc.setup != nil {
				tc.setup(s)
			}
			_, err := s.handBackAs(t, unchanged)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("hand-back error = %v, want one naming %q", err, tc.wantErr)
			}
			work := s.work(t)
			if tc.wantErr != "" {
				if work.Status != "hooked" {
					t.Errorf("bead status = %q, want hooked: a refused record releases nothing", work.Status)
				}
				return
			}
			if work.Status != "open" || work.Assignee != "" {
				t.Errorf("bead = status %q assignee %q, want open and unassigned", work.Status, work.Assignee)
			}
			if !beads.HasLabel(work, polecat.NeedsOverseerLabel) || beads.HasLabel(work, polecat.NeedsSplitLabel) {
				t.Errorf("bead labels %v, want %s and not %s", work.Labels, polecat.NeedsOverseerLabel, polecat.NeedsSplitLabel)
			}
			if got := patrolscan.ResumeBranchFromNotes(work.Notes); got != stopSeat.Branch {
				t.Errorf("resume branch = %q, want %q", got, stopSeat.Branch)
			}
		})
	}
}

// work reads the work bead, failing the test on a read error.
func (s *molStore) work(t *testing.T) *beads.Issue {
	t.Helper()
	is, err := s.Show(molWorkBead)
	if err != nil {
		t.Fatal(err)
	}
	return is
}

func strPtr(s string) *string { return &s }
