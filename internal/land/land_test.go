package land

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/beads/beadsfake"
	"github.com/steveyegge/gastown/internal/checkpoint"
	"github.com/steveyegge/gastown/internal/dispatch"
	"github.com/steveyegge/gastown/internal/forgejo"
	"github.com/steveyegge/gastown/internal/git/gitfake"
)

// crewOwner is the crew address the bird-claim fixtures configure and the
// presentation assertions expect to see, so a rename cannot split the two.
const crewOwner = "gastown/crew/operator"

// landFixture is an origin with main and one pushed work branch, a clone
// the Lander adds worktrees from, and a work bead marked ready. The
// repositories live in a gitfake world; newRealLandFixture builds the same
// shape with real git for the integration tier (git is nil there).
type landFixture struct {
	t        *testing.T
	git      *gitfake.Fake
	origin   string
	repo     string // the lander's clone
	workRoot string
	town     string
	base     string // origin/main before landing
	work     Work
	bd       *beadsfake.Fake
	gate     *fakeGate
	review   *fakeReviewer
	merger   *localMerger

	realPushMain   func(name, body string) string
	realOriginMain func() string
	realParents    func(commit string) []string
	realSetMain    func(commit string)
	realRef        func(dir, ref string) string
}

const fixtureBranch = "polecat/opal/gt-abc+x1"

func newLandFixtureAt(t *testing.T) *landFixture {
	t.Helper()
	root := t.TempDir()
	return &landFixture{t: t, origin: filepath.Join(root, "origin.git"), repo: filepath.Join(root, "lander"),
		workRoot: filepath.Join(root, "work"), town: filepath.Join(root, "town")}
}

// newLandFixture builds origin with a.txt on main and a branch that adds
// b.txt, in a gitfake world.
func newLandFixture(t *testing.T) *landFixture {
	t.Helper()
	f := newLandFixtureAt(t)
	f.git = gitfake.New()
	f.git.InitBare(t, f.origin)
	f.base = f.git.Commit(t, f.origin, "main", "main: seed", map[string]string{"a.txt": "one\ntwo\nthree\n"})
	f.git.SetRef(t, f.origin, "refs/heads/"+fixtureBranch, f.base)
	head := f.git.Commit(t, f.origin, fixtureBranch, "feat: add b", map[string]string{"b.txt": "work\n"})
	f.git.Clone(t, f.origin, f.repo)
	f.ready(head)
	return f
}

// ready declares the work at head and seeds its bead, gate and reviewer.
func (f *landFixture) ready(head string) {
	f.work = Work{BeadID: "gt-abc", Rig: "gastown", Branch: fixtureBranch, Head: head, Target: "main", Worker: "opal"}
	f.bd = beadsfake.New(beadsfake.WithPrefix("gt"))
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "hooked", Type: "task", Assignee: "gastown/polecats/opal",
		Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	f.gate = &fakeGate{fn: func(string) GateResult { return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}} }}
	f.review = &fakeReviewer{fn: func(string) (Verdict, error) { return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil }}
}

// pushMain commits body to name on origin/main.
func (f *landFixture) pushMain(name, body string) string {
	f.t.Helper()
	if f.git == nil {
		return f.realPushMain(name, body)
	}
	return f.git.Commit(f.t, f.origin, "main", "main: "+name, map[string]string{name: body})
}

// setMain points origin/main at commit: the write the fixture's merger makes
// where the real one asks Forgejo to fast-forward the target.
func (f *landFixture) setMain(commit string) {
	f.t.Helper()
	if f.git == nil {
		f.realSetMain(commit)
		return
	}
	f.git.SetRef(f.t, f.origin, "refs/heads/main", commit)
}

// setBranch points the work branch on origin at a new commit on base with
// message, carrying the branch's change, and declares it the head.
func (f *landFixture) setBranch(message string) {
	f.t.Helper()
	f.git.SetRef(f.t, f.origin, "refs/heads/"+fixtureBranch, f.base)
	head := f.git.Commit(f.t, f.origin, fixtureBranch, message, map[string]string{"b.txt": "work\n"})
	f.work.Head = head
}

func (f *landFixture) lander() *Lander {
	lf, err := RigLandingsFile(f.town, "gastown")
	if err != nil {
		f.t.Fatal(err)
	}
	if f.merger == nil {
		f.merger = &localMerger{f: f}
	}
	l := &Lander{Repo: f.repo, WorkRoot: f.workRoot, Candidate: &gateCandidate{f: f}, Merger: f.merger,
		Reviewer: f.review, Beads: f.bd, Landings: lf,
		Now: func() time.Time { return time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC) }}
	if f.git != nil {
		l.openRepo = func(dir string) Repo { return f.git.Open(dir) }
		// gitfake records no commit authors, so the fake landing's head reads as
		// the seat that did the work.
		l.authorOf = func(Work) (Identity, error) {
			return Identity{Name: "Seat Opal", Email: "opal@gastown.local"}, nil
		}
	}
	return l
}

// gateCandidate is the fixture's stand-in for the Forgejo gate: it runs the
// fixture's fakeGate on the worktree the candidate was cut in and renders its
// verdict the way a CI run would — passed, failed, or nothing reported.
type gateCandidate struct {
	f *landFixture
}

func (c *gateCandidate) Run(ctx context.Context, _ Repo, dir string, w Work, head string) CandidateResult {
	res := c.f.gate.Run(ctx, dir)
	out := CandidateResult{State: CandidatePassed, Context: "ci / gate (push)", SHA: head, Branch: w.Candidate(), Pushed: true}
	if res.Err != nil {
		out.State, out.Err = CandidateFailed, res.Err
		return out
	}
	if !res.Passed {
		out.State, out.Tail = CandidateFailed, res.FailureTail()
	}
	return out
}

func (c *gateCandidate) Discard(_ context.Context, _ Work, _ CandidateResult) {}

// localMerger is the fixture's stand-in for the Forgejo PR merge: it performs
// the fast-forward the real merger asks Forgejo for — the target's tip becomes
// the candidate — and reports the race a target that moved under the candidate
// produces. A test replaces fn to drive a refusal or a read-back failure.
type localMerger struct {
	f     *landFixture
	fn    func(MergeRequest) error
	calls []MergeRequest
}

func (m *localMerger) Merge(_ context.Context, req MergeRequest) error {
	m.calls = append(m.calls, req)
	if m.fn != nil {
		return m.fn(req)
	}
	// The candidate was merged onto the target's tip, so a target that is no
	// longer that tip moved under the candidate: the 409 the API reports for
	// a stale candidate.
	if got := m.f.originMain(); got != m.f.base {
		return &RaceError{Target: req.Work.Target, Expected: m.f.base, Actual: got}
	}
	m.f.setMain(req.Head)
	return nil
}

func (f *landFixture) parents(commit string) []string {
	if f.git == nil {
		return f.realParents(commit)
	}
	return f.git.Parents(commit)
}

func (f *landFixture) originMain() string {
	if f.git == nil {
		return f.realOriginMain()
	}
	return f.git.Ref(f.origin, "refs/heads/main")
}

// refAt is what ref points at in the repository at dir, "" when it is unset.
func (f *landFixture) refAt(dir, ref string) string {
	f.t.Helper()
	if f.git == nil {
		if f.realRef == nil {
			f.t.Fatal("refAt: the fixture has no gitfake and no realRef")
		}
		return f.realRef(dir, ref)
	}
	return f.git.Ref(dir, ref)
}

func (f *landFixture) bead() *beads.Issue {
	f.t.Helper()
	is, err := f.bd.Show("gt-abc")
	if err != nil {
		f.t.Fatal(err)
	}
	return is
}

func (f *landFixture) landingLines() []string {
	data, err := os.ReadFile(filepath.Join(f.town, ".runtime", "landings", "gastown.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

type fakeGate struct {
	mu   sync.Mutex
	fn   func(dir string) GateResult
	dirs []string
	ids  []string // LandingID(ctx) per run
}

func (g *fakeGate) Run(ctx context.Context, dir string) GateResult {
	g.mu.Lock()
	g.dirs = append(g.dirs, dir)
	g.ids = append(g.ids, LandingID(ctx))
	g.mu.Unlock()
	return g.fn(dir)
}

type fakeReviewer struct {
	mu    sync.Mutex
	fn    func(dir string) (Verdict, error)
	calls [][3]string
}

func (r *fakeReviewer) Review(_ context.Context, dir, base, head string) (Verdict, error) {
	r.mu.Lock()
	r.calls = append(r.calls, [3]string{dir, base, head})
	r.mu.Unlock()
	return r.fn(dir)
}

// assertUntouched: nothing landed and the bead still waits to land.
func (f *landFixture) assertUntouched(t *testing.T) {
	t.Helper()
	if got := f.landingLines(); len(got) != 0 {
		t.Errorf("landings file written: %q", got)
	}
	b := f.bead()
	if b.Status == "closed" || !beads.HasLabel(b, LabelReadyToLand) || strings.Contains(b.Notes, MergeRejectionNoteMarker) {
		t.Errorf("bead changed: status=%s labels=%v notes=%q", b.Status, b.Labels, b.Notes)
	}
}

// assertRejected: origin/main did not move, and the bead carries one
// rejection of kind, is open, unassigned and labeled label.
func (f *landFixture) assertRejected(t *testing.T, err error, kind RejectionKind, label string) *Rejection {
	t.Helper()
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != kind {
		t.Fatalf("Land error = %T %v, want *Rejection of kind %s", err, err, kind)
	}
	if rej.RecordErr != nil {
		t.Fatalf("rejection not recorded: %v", rej.RecordErr)
	}
	if got := f.originMain(); got != f.base {
		t.Errorf("origin/main moved to %s on a rejection", got)
	}
	if got := f.landingLines(); len(got) != 0 {
		t.Errorf("landings file written on a rejection: %q", got)
	}
	b := f.bead()
	if b.Status != "open" || b.Assignee != "" || beads.HasLabel(b, LabelReadyToLand) || !beads.HasLabel(b, label) {
		t.Errorf("bead after rejection: status=%s assignee=%q labels=%v", b.Status, b.Assignee, b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 || !strings.Contains(b.Notes, "MERGE REJECTION (attempt 1): "+string(kind)+" - ") ||
		!strings.Contains(b.Notes, "\nHead: "+f.work.Head) || !strings.Contains(b.Notes, "\nBranch: "+f.work.Branch) {
		t.Errorf("rejection note:\n%s", b.Notes)
	}
	return rej
}

// TestRejectKeepsTheHolderOfAHumanOnlyBead: the branch of a human-only bead
// comes from a person, so the crew that asked for it is the only holder that
// can act on the refusal. Clearing the assignee instead is what put one back on
// the dispatcher's board, and from there onto a polecat seat that cannot land
// it. Everything else about the rejection is unchanged. The label is
// typed by hand, and the dispatch hold folds its case, so a Human-Only bead is
// held the same way.
func TestRejectKeepsTheHolderOfAHumanOnlyBead(t *testing.T) {
	t.Parallel()
	for _, label := range []string{dispatch.HumanOnlyLabel, "Human-Only", " HUMAN-ONLY "} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			const crew = "fractals/crew/ops"
			f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "land the release workflows", Status: "hooked", Type: "task",
				Assignee: crew, Labels: []string{LabelReadyToLand, label}, Notes: FormatReadyNote(f.work)})
			f.gate.fn = func(string) GateResult {
				return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
			}

			_, err := f.lander().Land(context.Background(), f.work)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
				t.Fatalf("Land = %T %v, want a recorded gate rejection", err, err)
			}
			b := f.bead()
			if b.Status != "open" || b.Assignee != crew || beads.HasLabel(b, LabelReadyToLand) || !beads.HasLabel(b, LabelRework) {
				t.Errorf("bead after rejection: status=%s assignee=%q labels=%v", b.Status, b.Assignee, b.Labels)
			}
			if RejectionBlocks(b.Notes) != 1 {
				t.Errorf("rejection not recorded once:\n%s", b.Notes)
			}
		})
	}
}

// TestRejectKeepsTheHolderOfAnOverseerOrOperatorOnlyBead: an overseer-only or
// operator-only bead is held the way a human-only one is, so a refusal leaves
// its assignee for the holder that reads it, and the bead is not slung onto a
// seat.
func TestRejectKeepsTheHolderOfAnOverseerOrOperatorOnlyBead(t *testing.T) {
	t.Parallel()
	for _, label := range []string{dispatch.OverseerOnlyLabel, dispatch.OperatorOnlyLabel} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			const crew = "fractals/crew/ops"
			f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "land the release workflows", Status: "hooked", Type: "task",
				Assignee: crew, Labels: []string{LabelReadyToLand, label}, Notes: FormatReadyNote(f.work)})
			f.gate.fn = func(string) GateResult {
				return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
			}

			_, err := f.lander().Land(context.Background(), f.work)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
				t.Fatalf("Land = %T %v, want a recorded gate rejection", err, err)
			}
			b := f.bead()
			if b.Status != "open" || b.Assignee != crew || !beads.HasLabel(b, LabelRework) {
				t.Errorf("bead after rejection: status=%s assignee=%q labels=%v", b.Status, b.Assignee, b.Labels)
			}
		})
	}
}

// TestRejectKeepsABirdsClaim: a bird claimed the bead it submitted, so a
// rejection leaves the claim and the status alone, still notes the refusal,
// and reaches the owner as one attention item keyed by the bead.
func TestRejectKeepsABirdsClaim(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	const owner = crewOwner
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "in_progress", Type: "task",
		Assignee: owner, Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	f.gate.fn = func(string) GateResult {
		return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
	}
	var alerts []string
	l := f.lander()
	l.BirdOwned = func(assignee string) bool { return assignee == owner }
	l.RejectionAlert = func(key, message string) error {
		alerts = append(alerts, key+": "+message)
		return nil
	}

	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded gate rejection", err, err)
	}
	b := f.bead()
	if b.Status != "in_progress" || b.Assignee != owner {
		t.Errorf("bead after rejection: status=%s assignee=%q, want the bird's claim kept", b.Status, b.Assignee)
	}
	if beads.HasLabel(b, LabelReadyToLand) || !beads.HasLabel(b, LabelRework) {
		t.Errorf("labels after rejection = %v, want the ready label swapped for rework", b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Errorf("rejection not recorded once:\n%s", b.Notes)
	}
	if len(alerts) != 1 {
		t.Fatalf("raised %d attention item(s), want one: %v", len(alerts), alerts)
	}
	if !strings.HasPrefix(alerts[0], "rejected:gt-abc:") || !strings.Contains(alerts[0], owner) {
		t.Errorf("attention item %q; want it keyed rejected:gt-abc and naming %s", alerts[0], owner)
	}
}

// TestRejectReleasesAPolecatsBead: a polecat's claim ends at gt done, so its
// rejected bead is reopened and unassigned for dispatch exactly as before, and
// nothing is raised for an owner who is not a bird.
func TestRejectReleasesAPolecatsBead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	const owner = "gastown/polecats/opal"
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "in_progress", Type: "task",
		Assignee: owner, Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	f.gate.fn = func(string) GateResult {
		return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
	}
	var alerts []string
	l := f.lander()
	l.BirdOwned = func(assignee string) bool { return assignee == crewOwner }
	l.RejectionAlert = func(key, message string) error {
		alerts = append(alerts, key)
		return nil
	}

	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded gate rejection", err, err)
	}
	b := f.bead()
	if b.Status != "open" || b.Assignee != "" {
		t.Errorf("bead after rejection: status=%s assignee=%q, want it released to dispatch", b.Status, b.Assignee)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Errorf("rejection not recorded once:\n%s", b.Notes)
	}
	if len(alerts) != 0 {
		t.Errorf("raised %v for a polecat-owned bead, want nothing", alerts)
	}
}

// TestBirdRejectionAlertIsRaisedBeforeTheWrite: the item is raised while the
// bead still carries ready-to-land, because the write that takes the bead out
// of the queue is the last thing that ever runs the rejection — an item raised
// after it can be lost for good. A pass whose write failed raises again on the
// next pass, and the two deliveries are one item because both carry the bead's
// key.
func TestBirdRejectionAlertIsRaisedBeforeTheWrite(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	const owner = "town/crew/robin"
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "in_progress", Type: "task",
		Assignee: owner, Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	f.gate.fn = func(string) GateResult {
		return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
	}
	// deliveries counts every raise, and items stands in for the notify layer,
	// which keys an attention item by its fingerprint: two deliveries of one
	// key are one item. A map alone would hide a duplicate raise, so both are
	// recorded.
	var deliveries []string
	var readyAtDelivery []bool
	items := map[string]string{}
	l := f.lander()
	l.Beads = &failFirstUpdate{Fake: f.bd}
	l.BirdOwned = func(assignee string) bool { return assignee == owner }
	l.RejectionAlert = func(key, message string) error {
		deliveries = append(deliveries, key)
		readyAtDelivery = append(readyAtDelivery, beads.HasLabel(f.bead(), LabelReadyToLand))
		items[key] = message
		return nil
	}

	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "reopening the bead") {
		t.Fatalf("first Land = %T %v, want a rejection whose bead write failed", err, err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %v, want the item raised before the failed write", deliveries)
	}
	if !readyAtDelivery[0] {
		t.Error("the item was raised after the bead left ready-to-land; want it raised before the write")
	}
	b := f.bead()
	if !beads.HasLabel(b, LabelReadyToLand) || b.Status != "in_progress" || b.Assignee != owner {
		t.Errorf("bead after the failed write: status=%s assignee=%q labels=%v, want it ready with the bird's claim kept",
			b.Status, b.Assignee, b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Fatalf("rejection recorded %d time(s) after the failed write, want once:\n%s", RejectionBlocks(b.Notes), b.Notes)
	}

	_, err = l.Land(context.Background(), f.work)
	if !errors.As(err, &rej) || rej.RecordErr != nil {
		t.Fatalf("retry Land = %T %v, want the completed rejection", err, err)
	}
	if len(deliveries) != 2 {
		t.Errorf("deliveries = %v, want the retry to raise again", deliveries)
	}
	if len(items) != 1 || items["rejected:gt-abc"] == "" {
		t.Errorf("items = %v, want one rejected:gt-abc however many times it is delivered", items)
	}
	b = f.bead()
	if b.Status != "in_progress" || b.Assignee != owner {
		t.Errorf("bead after rejection: status=%s assignee=%q, want the bird's claim kept", b.Status, b.Assignee)
	}
	if beads.HasLabel(b, LabelReadyToLand) || !beads.HasLabel(b, LabelRework) {
		t.Errorf("labels after rejection = %v, want the ready label swapped for rework", b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Errorf("rejections recorded = %d, want the one block:\n%s", RejectionBlocks(b.Notes), b.Notes)
	}
}

// TestBirdRejectionAlertFailureIsSurfaced: the attention item is how the owner
// hears of the refusal, so a sink that refuses it is not just logged. The pass
// reports the failed delivery as RecordErr and leaves the bead ready, keeping
// the claim, so the worker's next pass delivers the item and finishes the
// rejection.
func TestBirdRejectionAlertFailureIsSurfaced(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	const owner = crewOwner
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "in_progress", Type: "task",
		Assignee: owner, Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	f.gate.fn = func(string) GateResult {
		return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
	}
	var attempts int
	items := map[string]string{}
	l := f.lander()
	l.BirdOwned = func(assignee string) bool { return assignee == owner }
	l.RejectionAlert = func(key, message string) error {
		attempts++
		if attempts == 1 {
			return errors.New("bd: database is locked")
		}
		items[key] = message
		return nil
	}

	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "raising the rejection attention item") {
		t.Fatalf("first Land = %T %v, want the failed delivery surfaced as RecordErr", err, err)
	}
	b := f.bead()
	if b.Status != "in_progress" || b.Assignee != owner || !beads.HasLabel(b, LabelReadyToLand) {
		t.Errorf("bead after the failed delivery: status=%s assignee=%q labels=%v, want the claim kept and the bead still ready to retry",
			b.Status, b.Assignee, b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Fatalf("rejection recorded %d time(s), want the note to stand for the retry:\n%s", RejectionBlocks(b.Notes), b.Notes)
	}

	_, err = l.Land(context.Background(), f.work)
	if !errors.As(err, &rej) || rej.RecordErr != nil {
		t.Fatalf("retry Land = %T %v, want the completed rejection", err, err)
	}
	if attempts != 2 {
		t.Errorf("delivery attempts = %d, want the retry", attempts)
	}
	if len(items) != 1 || items["rejected:gt-abc"] == "" {
		t.Errorf("items = %v, want the item delivered on the retry", items)
	}
	b = f.bead()
	if b.Status != "in_progress" || b.Assignee != owner || !beads.HasLabel(b, LabelRework) {
		t.Errorf("bead after the retry: status=%s assignee=%q labels=%v, want the bird's claim kept and rework recorded",
			b.Status, b.Assignee, b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Errorf("rejection recorded %d time(s), want once:\n%s", RejectionBlocks(b.Notes), b.Notes)
	}
}

// failFirstUpdate fails the first bead write so a test sees the pass that
// finishes an interrupted rejection.
type failFirstUpdate struct {
	*beadsfake.Fake
	failed bool
}

func (b *failFirstUpdate) Update(id string, opts beads.UpdateOptions) error {
	if !b.failed {
		b.failed = true
		return errors.New("database is locked")
	}
	return b.Fake.Update(id, opts)
}

// TestBirdRejectionAlertBoundsTheReason: om's summary is free text of any
// length, and the item is a headline the owner reads rather than the rejected
// work's whole review, so the text is flattened and cut while the bead and the
// owner still name themselves.
func TestBirdRejectionAlertBoundsTheReason(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	const owner = crewOwner
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "in_progress", Type: "task",
		Assignee: owner, Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4,
			Summary: strings.Repeat("the summary keeps going ", 500) + "\na second line"}, nil
	}
	var alerts []string
	l := f.lander()
	l.BirdOwned = func(assignee string) bool { return assignee == owner }
	l.RejectionAlert = func(key, message string) error {
		alerts = append(alerts, message)
		return nil
	}

	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectReview {
		t.Fatalf("Land = %T %v, want a review rejection", err, err)
	}
	if len(alerts) != 1 {
		t.Fatalf("raised %d item(s), want one: %v", len(alerts), alerts)
	}
	msg := alerts[0]
	if strings.Contains(msg, "\n") {
		t.Errorf("item carries a newline, want one line: %q", msg)
	}
	if len(msg) > 600 || !strings.Contains(msg, " …") {
		t.Errorf("item is %d bytes and %q; want the summary cut short", len(msg), msg)
	}
	if !strings.Contains(msg, "gt-abc") || !strings.Contains(msg, owner) {
		t.Errorf("item = %q, want it naming the bead and its owner", msg)
	}
}

// TestLandReusesOneWorktreePath is gt-2ycne.2: Go's build cache keys include
// the package directory, so a worktree at a new random path per landing
// recompiled every package and wrote a full new cache generation each time
// (~470 GB). Every landing checks out at the same WorkRoot/wt; what tells two
// landings apart (their log directories) is LandingID on the gate's context.
func TestLandReusesOneWorktreePath(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	red := true
	f.gate.fn = func(string) GateResult {
		if red {
			red = false
			return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
		}
		return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}}
	}
	if _, err := f.lander().Land(context.Background(), f.work); err == nil || !strings.Contains(err.Error(), "landing rejected (gate)") {
		t.Fatalf("first Land (red gate) = %v, want a gate rejection", err)
	}
	f.ready(f.work.Head)
	f.gate.fn = func(string) GateResult { return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}} }
	if _, err := f.lander().Land(context.Background(), f.work); err != nil {
		t.Fatalf("second Land: %v", err)
	}
	want := filepath.Join(f.workRoot, "wt")
	// f.ready replaced f.gate; the first landing's run is on the first gate.
	if len(f.gate.dirs) != 1 || f.gate.dirs[0] != want {
		t.Fatalf("second landing gated in %v, want [%s]", f.gate.dirs, want)
	}
	if f.gate.ids[0] == "" {
		t.Fatal("the gate's context carries no LandingID")
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Errorf("worktree %s left behind after the landing (stat err %v)", want, err)
	}
}

// TestLandReusesTheWorktreePathPastALeftover: a landing that died before its
// cleanup leaves WorkRoot/wt behind; the next landing clears it, not fails.
func TestLandReusesTheWorktreePathPastALeftover(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	leftover := filepath.Join(f.workRoot, "wt")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "stale.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var sawStale bool
	f.gate.fn = func(dir string) GateResult {
		_, err := os.Stat(filepath.Join(dir, "stale.txt"))
		sawStale = err == nil
		return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}}
	}
	if _, err := f.lander().Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land past a leftover worktree: %v", err)
	}
	if sawStale {
		t.Error("the gate saw the dead landing's files")
	}
}

// TestLandingIDsDiffer: two landings get two log directories.
func TestLandingIDsDiffer(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	g := f.gate
	g.fn = func(string) GateResult {
		return GateResult{Passed: false, Steps: []StepResult{{Name: "test", ExitCode: 1}}}
	}
	for i := 0; i < 2; i++ {
		f.ready(f.work.Head)
		f.gate = g
		if _, err := f.lander().Land(context.Background(), f.work); err == nil || !strings.Contains(err.Error(), "landing rejected (gate)") {
			t.Fatalf("Land %d (red gate) = %v, want a gate rejection", i+1, err)
		}
	}
	if len(g.ids) != 2 || g.ids[0] == "" || g.ids[0] == g.ids[1] {
		t.Fatalf("landing IDs = %q, want two distinct non-empty IDs", g.ids)
	}
}

func TestLandMergesGatesPushesAndRecords(t *testing.T) {
	t.Parallel()
	landsAndRecords(t, newLandFixture(t))
}

// The head a landing record carries is the Work's own head, and that is the key
// the sandbox seat's end looks its proof up by: a record keyed on anything else
// would read a landed seat as unlanded and keep it forever.
func TestLandingRecordIsFoundByTheWorksBeadAndHead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	rec, ok, err := l.Landings.Find(f.work.BeadID, f.work.Head)
	if err != nil || !ok {
		t.Fatalf("Find(%q, %q) = (found %v, %v), want the record Land wrote", f.work.BeadID, f.work.Head, ok, err)
	}
	if rec.Head != f.work.Head {
		t.Errorf("record head = %q, want the Work's head %q", rec.Head, f.work.Head)
	}
}

// gt-84gcp: a landing reports each stage as it enters it, so the daemon's
// landing-stuck alarm can judge the stage the pass is running rather than the
// pipeline as a whole. The stages before om are reported by nothing: they have
// no timeout of their own.
func TestLandReportsItsStages(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	var stages []string
	l := f.lander()
	l.Stage = func(beadID, stage string) {
		if beadID != f.work.BeadID {
			t.Errorf("stage %q reported for bead %q, want %q", stage, beadID, f.work.BeadID)
		}
		stages = append(stages, stage)
	}
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if want := []string{StageOM, StageCI}; !slices.Equal(stages, want) {
		t.Fatalf("stages = %v, want %v", stages, want)
	}
}

// landsAndRecords lands the fixture's work onto a main that moved on, and
// checks the merge, the gate and review, the push and the whole record. The
// integration tier runs it over real git.
func landsAndRecords(t *testing.T, f *landFixture) {
	moved := f.pushMain("c.txt", "other\n") // main moved on since the branch
	f.base = moved
	var gatedHasBoth bool
	f.gate.fn = func(dir string) GateResult {
		_, errB := os.Stat(filepath.Join(dir, "b.txt"))
		_, errC := os.Stat(filepath.Join(dir, "c.txt"))
		gatedHasBoth = errB == nil && errC == nil
		return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}}
	}
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if !gatedHasBoth {
		t.Error("the gate did not run on the merged tree (b.txt from the branch and c.txt from main)")
	}
	if got := f.originMain(); got != res.LandedCommit {
		t.Fatalf("origin/main = %s, want landed %s", got, res.LandedCommit)
	}
	if parents := f.parents(res.LandedCommit); len(parents) != 2 || parents[0] != moved || parents[1] != f.work.Head {
		t.Fatalf("landed commit parents = %v, want [%s %s]", parents, moved, f.work.Head)
	}
	if res.Base != moved || res.PatchID == "" {
		t.Fatalf("result = %+v", res)
	}
	rc := f.review.calls
	if len(rc) != 1 || rc[0][1] != moved || rc[0][2] != res.LandedCommit || rc[0][0] != f.gate.dirs[0] {
		t.Fatalf("review calls %v, gate dirs %v: review must see the same tree and range", rc, f.gate.dirs)
	}
	if _, err := os.Stat(f.gate.dirs[0]); !os.IsNotExist(err) {
		t.Errorf("throwaway worktree %s left behind", f.gate.dirs[0])
	}
	b := f.bead()
	if b.Status != "closed" || beads.HasLabel(b, LabelReadyToLand) {
		t.Errorf("bead status=%s labels=%v", b.Status, b.Labels)
	}
	if !strings.Contains(b.CloseReason, "landed_commit: "+res.LandedCommit) || !strings.Contains(b.CloseReason, "patch_id: "+res.PatchID) {
		t.Errorf("close reason = %q", b.CloseReason)
	}
	if strings.Count(b.Notes, LandingNoteMarker) != 1 || !strings.Contains(b.Notes, "om_verdict: approve") || !strings.Contains(b.Notes, "route: daemon") {
		t.Errorf("notes = %q", b.Notes)
	}
	lines := f.landingLines()
	if len(lines) != 1 {
		t.Fatalf("landings lines = %q", lines)
	}
	var rec LandingRecord
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.LandedCommit != res.LandedCommit || rec.PatchID != res.PatchID || rec.BeadID != "gt-abc" || rec.Head != f.work.Head || rec.OMScore != 0.9 {
		t.Errorf("landing record = %+v", rec)
	}
	// gt-as9v8: the head the record names stays reachable at
	// refs/landed/<bead>, in the rig's repository and on origin, so the
	// landing worker may delete the branch without losing the history a
	// worktree still holding it answers its own landing with.
	ref := LandedRef("gt-abc")
	for _, dir := range []string{f.repo, f.origin} {
		if got := f.refAt(dir, ref); got != f.work.Head {
			t.Errorf("%s in %s = %q, want the landed head %q", ref, dir, got, f.work.Head)
		}
	}
}

// recordCarriesPriorityAndEstimate lands f's work with a priority and an
// sp: estimate set, then reads the landings file back: the record it writes
// carries both, the fields the landing worker hands the lander.
// The integration tier runs it over real git.
func recordCarriesPriorityAndEstimate(t *testing.T, f *landFixture) {
	t.Helper()
	priority, estimate := 2, 5
	f.work.Priority = &priority
	f.work.SPEstimate = &estimate
	if _, err := f.lander().Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	lines := f.landingLines()
	if len(lines) != 1 {
		t.Fatalf("landings lines = %q", lines)
	}
	var rec LandingRecord
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Priority == nil || *rec.Priority != priority {
		t.Errorf("record priority = %v, want %d", rec.Priority, priority)
	}
	if rec.SPEstimate == nil || *rec.SPEstimate != estimate {
		t.Errorf("record sp estimate = %v, want %d", rec.SPEstimate, estimate)
	}
}

// TestRecordCarriesPriorityAndLandingRecord: the priority and estimate the
// landing request carries reach the landing record.
func TestRecordCarriesPriorityAndLandingRecord(t *testing.T) {
	t.Parallel()
	recordCarriesPriorityAndEstimate(t, newLandFixture(t))
}

// A rework of a bead that landed before (after a revert) lands a new head,
// and refs/landed/<bead> moves to it: the ref answers "is this worktree's
// work landed?" for the newest landing of the bead, not the first.
func TestLandMovesTheLandedRefOnAReLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	first := f.work.Head
	if _, err := f.lander().Land(context.Background(), f.work); err != nil {
		t.Fatalf("first Land: %v", err)
	}
	ref := LandedRef("gt-abc")

	// The revert put main back where the first branch forked, and the rework
	// adds its own file on top of what landed.
	f.base = f.originMain()
	f.git.SetRef(t, f.origin, "refs/heads/"+fixtureBranch, f.base)
	second := f.git.Commit(t, f.origin, fixtureBranch, "feat: add c", map[string]string{"c.txt": "more\n"})
	f.work.Head = second
	f.ready(second)
	if _, err := f.lander().Land(context.Background(), f.work); err != nil {
		t.Fatalf("second Land: %v", err)
	}
	for _, dir := range []string{f.repo, f.origin} {
		if got := f.refAt(dir, ref); got != second {
			t.Errorf("%s in %s = %q, want the re-landed head %q (first head %q)", ref, dir, got, second, first)
		}
	}
}

// An auto-save commit in the range is squashed away: the landed commit has
// one parent, main, and carries the branch's whole change.
func TestLandSquashesARangeWithAutoSaveCommits(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	head := f.git.Commit(t, f.origin, fixtureBranch, checkpoint.WIPCommitPrefix+" 2026-09-30", map[string]string{"c.txt": "wip\n"})
	f.work.Head = head
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if parents := f.git.Parents(res.LandedCommit); len(parents) != 1 || parents[0] != f.base {
		t.Fatalf("landed commit parents = %v, want the squash's single parent %s", parents, f.base)
	}
	if tree := f.git.Tree(res.LandedCommit); tree["b.txt"] != "work\n" || tree["c.txt"] != "wip\n" {
		t.Fatalf("landed tree = %v, want the branch's b.txt and c.txt", tree)
	}
	if f.originMain() != res.LandedCommit {
		t.Fatalf("origin/main = %s, want %s", f.originMain(), res.LandedCommit)
	}
}

func TestLandConflictIsARejectionWithFiles(t *testing.T) {
	t.Parallel()
	conflictIsARejection(t, newLandFixture(t))
}

// TestConflictRejectionLogsItsTargetTip: a conflicted merge writes no merge
// line, so the rejection line has to name the tip the conflict was built on, or
// the pair cannot be attributed.
func TestConflictRejectionLogsItsTargetTip(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.base = f.pushMain("b.txt", "main's b\n")
	var landLog strings.Builder
	l := f.lander()
	l.Out = &landLog
	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectConflict, LabelRework)
	if rej.TargetTip != f.base {
		t.Errorf("TargetTip = %q, want the target tip %q", rej.TargetTip, f.base)
	}
	if want := "(target tip " + f.base + ")"; !strings.Contains(landLog.String(), want) {
		t.Errorf("landing log lacks %q:\n%s", want, landLog.String())
	}
}

// TestRejectionNoteAddedLines: the count round-trips with and without the
// Added lines line; a rejected landing over the fake clone records its count,
// and an unreadable count writes no line, logs once and changes nothing else.
func TestRejectionNoteAddedLines(t *testing.T) {
	t.Parallel()
	note := RejectionNote{Kind: "gate", Reason: "r", Branch: "b", Target: "main", MR: "m", Head: "h"}
	plain := FormatRejectionNote(note)
	if p, ok := ParseRejectionNote(plain); !ok || p.AddedLines != 0 || strings.Contains(plain, "Added lines:") {
		t.Fatalf("without count: ok=%v added=%d:\n%s", ok, p.AddedLines, plain)
	}
	note.AddedLines = 7
	counted := FormatRejectionNote(note)
	if p, ok := ParseRejectionNote(counted); !ok || p.AddedLines != 7 || !strings.Contains(counted, "\nAdded lines: 7") {
		t.Fatalf("with count: ok=%v added=%d:\n%s", ok, p.AddedLines, counted)
	}
	for _, fail := range []bool{false, true} {
		f := newLandFixture(t)
		f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}} }
		l := f.lander()
		if fail {
			l.Repo = filepath.Join(t.TempDir(), "missing")
		}
		var log strings.Builder
		l.Out = &log
		_, err := l.Land(context.Background(), f.work)
		f.assertRejected(t, err, RejectGate, LabelRework)
		p, _ := ParseRejectionNote(f.bead().Notes)
		want := 1
		if fail {
			want = 0
		}
		if p.AddedLines != want || p.Head != f.work.Head || strings.Contains(f.bead().Notes, "Added lines:") != !fail {
			t.Errorf("fail=%v: AddedLines=%d head=%q; notes:\n%s", fail, p.AddedLines, p.Head, f.bead().Notes)
		}
		if got := strings.Contains(log.String(), "reading the rejected branch's added lines"); got != fail {
			t.Errorf("fail=%v: log=%q, want logged=%v", fail, log.String(), fail)
		}
	}
}

// conflictIsARejection lands a branch that conflicts with main. The
// integration tier runs it over real git.
func conflictIsARejection(t *testing.T, f *landFixture) {
	// The branch and main both write b.txt differently.
	f.base = f.pushMain("b.txt", "main's b\n")
	_, err := f.lander().Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectConflict, LabelRework)
	if len(rej.Conflicting) != 1 || rej.Conflicting[0] != "b.txt" {
		t.Errorf("conflicting = %v", rej.Conflicting)
	}
	if !strings.Contains(f.bead().Notes, "\nConflicting: b.txt") {
		t.Errorf("notes lack the file list:\n%s", f.bead().Notes)
	}
	if len(f.gate.dirs) != 0 {
		t.Error("a conflicted merge was gated")
	}
}

// TestLandCapsTheReworkLoop is gt-28ibg: the review rejection at
// MaxReworkAttempts goes to a human instead of back to a polecat, so a refusal
// the author keeps reproducing ends in an escalation rather than another
// redispatch. Two gate refusals before the first round move nothing: a gate
// refusal spends no review attempt. The gate runs only once om
// passes, so the gate loop's reviewer approves.
func TestLandCapsTheReworkLoop(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	redGate := func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 2}}}
	}
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
	}
	l := f.lander()
	f.gate.fn = redGate
	// One under the gate's own ceiling, so this test measures the
	// review cap: a gate refusal advances no review round's number.
	for i := 0; i < MaxReworkAttempts-1; i++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
			t.Fatalf("gate refusal %d: Land = %T %v, want a recorded gate rejection", i+1, err, err)
		}
		if !rej.Rework || strings.Contains(f.bead().Notes, "the loop is escalated") {
			t.Errorf("gate refusal %d escalated on a gate failure: rework=%v\n%s", i+1, rej.Rework, f.bead().Notes)
		}
		if got := CountRejections(f.bead().Notes); got != 0 {
			t.Errorf("gate refusal %d: %d review rejection(s), want none", i+1, got)
		}
		f.resubmit()
	}

	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
	}
	for attempt := 1; attempt <= MaxReworkAttempts; attempt++ {
		f.gate.fn = func(string) GateResult { return GateResult{Passed: true} }
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Kind != RejectReview {
			t.Fatalf("attempt %d: Land = %T %v, want a review rejection", attempt, err, err)
		}
		if rej.RecordErr != nil {
			t.Fatalf("attempt %d: rejection not recorded: %v", attempt, rej.RecordErr)
		}
		capped := attempt >= MaxReworkAttempts
		if rej.Rework == capped {
			t.Errorf("attempt %d: rej.Rework = %v, want %v", attempt, rej.Rework, !capped)
		}
		b := f.bead()
		wantLabel := LabelRework
		if capped {
			wantLabel = LabelNeedsOverseer
		}
		if !beads.HasLabel(b, wantLabel) || beads.HasLabel(b, LabelRework) == capped || beads.HasLabel(b, LabelReadyToLand) {
			t.Errorf("attempt %d: labels after the rejection = %v, want %s", attempt, b.Labels, wantLabel)
		}
		if got := CountRejections(b.Notes); got != attempt {
			t.Errorf("attempt %d: %d review rejection(s) in the notes", attempt, got)
		}
		if capped != strings.Contains(b.Notes, "the loop is escalated") {
			t.Errorf("attempt %d: capped=%v, notes:\n%s", attempt, capped, b.Notes)
		}
		if !capped {
			f.resubmit()
		}
	}
}

// TestLandCapsAGateLoop is gt-phftg: a gate refusal spends no review attempt,
// but a bead the gate has refused MaxReworkAttempts times is a loop
// all the same, so it goes to a human instead of another redispatch.
func TestLandCapsAGateLoop(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 2}}}
	}
	l := f.lander()
	for attempt := 1; attempt <= MaxReworkAttempts; attempt++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
			t.Fatalf("gate refusal %d: Land = %T %v, want a recorded gate rejection", attempt, err, err)
		}
		capped := attempt >= MaxReworkAttempts
		if rej.Rework == capped {
			t.Errorf("gate refusal %d: rej.Rework = %v, want %v", attempt, rej.Rework, !capped)
		}
		b := f.bead()
		wantLabel := LabelRework
		if capped {
			wantLabel = LabelNeedsOverseer
		}
		if !beads.HasLabel(b, wantLabel) || beads.HasLabel(b, LabelReadyToLand) {
			t.Errorf("gate refusal %d: labels = %v, want %s", attempt, b.Labels, wantLabel)
		}
		if got := CountRejections(b.Notes); got != 0 {
			t.Errorf("gate refusal %d: %d review rejection(s), want none: a gate spends no review attempt", attempt, got)
		}
		if capped != strings.Contains(b.Notes, "the loop is escalated") {
			t.Errorf("gate refusal %d: capped=%v, notes:\n%s", attempt, capped, b.Notes)
		}
		if !capped {
			f.resubmit()
		}
	}
}

// TestLandCapsAPolicyLoop is gt-phftg on the other kind a polecat can fix: the
// unchecked-criteria refusal spends no review attempt either, and
// MaxReworkAttempts of them end the loop.
func TestLandCapsAPolicyLoop(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "hooked", Type: "task",
		AcceptanceCriteria: "- [x] one\n- [ ] two\n",
		Labels:             []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	l := f.lander()
	for attempt := 1; attempt <= MaxReworkAttempts; attempt++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Kind != RejectPolicy || rej.RecordErr != nil {
			t.Fatalf("policy refusal %d: Land = %T %v, want a recorded policy rejection", attempt, err, err)
		}
		capped := attempt >= MaxReworkAttempts
		if rej.Rework == capped {
			t.Errorf("policy refusal %d: rej.Rework = %v, want %v", attempt, rej.Rework, !capped)
		}
		b := f.bead()
		wantLabel := LabelRework
		if capped {
			wantLabel = LabelNeedsOverseer
		}
		if !beads.HasLabel(b, wantLabel) || beads.HasLabel(b, LabelReadyToLand) {
			t.Errorf("policy refusal %d: labels = %v, want %s", attempt, b.Labels, wantLabel)
		}
		if got := CountRejections(b.Notes); got != 0 {
			t.Errorf("policy refusal %d: %d review rejection(s), want none: a policy refusal spends no review attempt", attempt, got)
		}
		if !capped {
			f.resubmit()
		}
	}
}

// TestLandRepeatRejectionCountsTheBlockOnce: the block an interrupted pass
// wrote is this refusal's own, so a repeat completes it in place and counts it
// once. Two gate blocks with a repeat of the second is still the second gate,
// not a third, so the repeat does not escalate.
func TestLandRepeatRejectionCountsTheBlockOnce(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	var notes strings.Builder
	for attempt := 1; attempt <= 2; attempt++ {
		notes.WriteString(FormatRejectionNote(RejectionNote{
			Attempt: attempt, Kind: string(RejectGate), Reason: "earlier refusal",
			Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
		}) + "\n\n")
	}
	f.bd.Seed(beads.Issue{ID: f.work.BeadID, Title: "add b", Status: "hooked", Type: "task",
		Labels: []string{LabelReadyToLand}, Notes: notes.String()})
	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 2}}}
	}

	_, err := f.lander().Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded gate rejection", err, err)
	}
	if !rej.Rework || strings.Contains(f.bead().Notes, "the loop is escalated") {
		t.Errorf("the repeated second gate block escalated: rework=%v, reason=%q", rej.Rework, rej.Reason)
	}
	b := f.bead()
	if got := RejectionBlocks(b.Notes); got != 2 {
		t.Errorf("%d rejection block(s), want the 2 the repeat completed in place:\n%s", got, b.Notes)
	}
	if !beads.HasLabel(b, LabelRework) || beads.HasLabel(b, LabelReadyToLand) {
		t.Errorf("labels after the repeat = %v, want %s", b.Labels, LabelRework)
	}
}

// TestLandHeaderNumbersTheRoundEachKindIsOn is gt-l3zak: a review block's
// attempt is the review round it belongs to, so two gate refusals before it do
// not make it attempt 3, and a gate block numbers itself among the gates.
func TestLandHeaderNumbersTheRoundEachKindIsOn(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	redGate := func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 2}}}
	}
	greenGate := func(string) GateResult { return GateResult{Passed: true} }
	approve := Verdict{Verdict: VerdictApprove, Score: 0.9}
	refuse := Verdict{Verdict: VerdictRequestChanges, Score: 0.4}
	l := f.lander()
	// A gate refusal comes after an om pass now, so its rounds approve; a
	// review refusal is om's own.
	for _, round := range []struct {
		gate    func(string) GateResult
		verdict Verdict
		kind    RejectionKind
		header  string
	}{
		{redGate, approve, RejectGate, "MERGE REJECTION (attempt 1): gate - "},
		{redGate, approve, RejectGate, "MERGE REJECTION (attempt 2): gate - "},
		{greenGate, refuse, RejectReview, "MERGE REJECTION (attempt 1): review - "},
		{greenGate, refuse, RejectReview, "MERGE REJECTION (attempt 2): review - "},
		{redGate, approve, RejectGate, "MERGE REJECTION (attempt 3): gate - "},
	} {
		f.gate.fn = round.gate
		f.review.fn = func(string) (Verdict, error) { return round.verdict, nil }
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Kind != round.kind || rej.RecordErr != nil {
			t.Fatalf("%q: Land = %T %v, want a recorded %s rejection", round.header, err, err, round.kind)
		}
		notes := f.bead().Notes
		if !strings.Contains(notes, "\n"+round.header) {
			t.Errorf("notes lack the header %q:\n%s", round.header, notes)
		}
		if last, ok := ParseRejectionNote(notes); !ok || last.Kind != string(round.kind) {
			t.Errorf("last block = %q (%v), want the %s block this round wrote", last.Kind, ok, round.kind)
		}
		f.resubmit()
	}
}

// TestLandRejectionAfterTheCeilingRecordsTheCeiling is gt-ern0y: a bead can be
// resubmitted after it has been escalated, and its notes keep accumulating, so
// the raw review count would record the next refusal as "attempt 4 of 3".
// The recorded attempt, and the escalation text, stop at MaxReworkAttempts.
func TestLandRejectionAfterTheCeilingRecordsTheCeiling(t *testing.T) {
	t.Parallel()
	for _, prior := range []int{0, 1, MaxReworkAttempts - 1, MaxReworkAttempts, MaxReworkAttempts + 2} {
		prior := prior
		t.Run(fmt.Sprintf("%d_prior_rejections", prior), func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			for i := 1; i <= prior; i++ {
				// Another head, so this block is never read as an unfinished
				// repeat of the rejection the landing below records.
				block := FormatRejectionNote(RejectionNote{
					Attempt: i, Kind: string(RejectReview), Reason: "earlier refusal",
					Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID,
					Head: fmt.Sprintf("%040d", i),
				})
				if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AppendNotes: block}); err != nil {
					t.Fatalf("%d: seeding the notes: %v", i, err)
				}
			}
			f.review.fn = func(string) (Verdict, error) {
				return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
			}
			_, err := f.lander().Land(context.Background(), f.work)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Kind != RejectReview || rej.RecordErr != nil {
				t.Fatalf("Land = %T %v, want a recorded review rejection", err, err)
			}
			want := min(prior+1, MaxReworkAttempts)
			notes := f.bead().Notes
			if got := CountRejections(notes); got != prior+1 {
				t.Fatalf("%d rejection block(s) recorded, want %d", got, prior+1)
			}
			last, ok := ParseRejectionNote(notes)
			if !ok || last.Attempt != want {
				t.Fatalf("last block attempt = %d (ok=%v), want the ceiling %d", last.Attempt, ok, want)
			}
			if prior+1 > MaxReworkAttempts && strings.Contains(notes, fmt.Sprintf("attempt %d of", prior+1)) {
				t.Errorf("the escalation text names attempt %d, above the ceiling %d:\n%s", prior+1, MaxReworkAttempts, notes)
			}
			capped := prior+1 >= MaxReworkAttempts
			if !capped {
				if !rej.Rework || strings.Contains(notes, "the loop is escalated") {
					t.Errorf("rejection %d of %d was escalated early: rework=%v\n%s", prior+1, MaxReworkAttempts, rej.Rework, notes)
				}
				return
			}
			escalation := fmt.Sprintf("attempt %d of %d: the loop is escalated", want, MaxReworkAttempts)
			if rej.Rework || !strings.Contains(notes, escalation) {
				t.Errorf("capped rejection records rework=%v, want false and %q:\n%s", rej.Rework, escalation, notes)
			}
		})
	}
}

// resubmit re-adds the ready label the way a redispatched polecat's gt done
// does, leaving the refusal label behind.
func (f *landFixture) resubmit() {
	f.t.Helper()
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AddLabels: []string{LabelReadyToLand}}); err != nil {
		f.t.Fatalf("re-submitting %s: %v", f.work.BeadID, err)
	}
}

// requeue applies gt land requeue to the fixture's bead the way the command
// does: it restores the ready label, drops the rework label, and records the
// REQUEUED comment naming the rejection attempt it undid.
func (f *landFixture) requeue(attempt int) {
	f.t.Helper()
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{
		AddLabels: []string{LabelReadyToLand}, RemoveLabels: []string{LabelRework},
	}); err != nil {
		f.t.Fatalf("requeue: %v", err)
	}
	if err := f.bd.AddCommentAs(f.work.BeadID, "operator",
		FormatRequeueComment("operator", f.work.Branch, f.work.Head, attempt,
			RejectionBlocks(f.bead().Notes), "runner fault, not the diff")); err != nil {
		f.t.Fatalf("requeue comment: %v", err)
	}
}

// TestLandRejectionAfterRequeueRecordsTheNextAttempt: a landing rejected,
// re-queued unchanged and rejected again for the same kind is the next attempt,
// not the completion of an unfinished pass. A requeue leaves the bead in the
// same shape an interrupted pass does — ready, refusal label gone — so the
// requeue comment naming the attempt it undid is what tells them apart; without
// it the second block collapses into the first and the new gate tail and
// attempt number are lost.
func TestLandRejectionAfterRequeueRecordsTheNextAttempt(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1, Tail: "--- FAIL: TestFirst\n"}}}
	}
	l := f.lander()
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first landing passed; want a gate rejection")
	}
	if got, ok := ParseRejectionNote(f.bead().Notes); !ok || got.Attempt != 1 {
		t.Fatalf("first rejection attempt = %d, %v; want 1", got.Attempt, ok)
	}
	f.requeue(1)

	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1, Tail: "--- FAIL: TestSecond\n"}}}
	}
	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
		t.Fatalf("second Land = %T %v, want a recorded gate rejection", err, err)
	}
	notes := f.bead().Notes
	if got := RejectionBlocks(notes); got != 2 {
		t.Fatalf("%d rejection block(s) after the requeue, want 2:\n%s", got, notes)
	}
	last, ok := ParseRejectionNote(notes)
	if !ok || last.Attempt != 2 || last.Head != f.work.Head {
		t.Errorf("last block = attempt %d head %s, want attempt 2 of %s", last.Attempt, last.Head, f.work.Head)
	}
	if !strings.Contains(notes, "TestSecond") || !strings.Contains(notes, "TestFirst") {
		t.Errorf("the requeued rejection did not carry the new gate tail:\n%s", notes)
	}
}

// TestLandRequeueLoopStillHitsTheAttemptCap: a requeue loop of review
// rejections is rounds like any other, so MaxReworkAttempts ends it. Before the
// requeue comment named the attempt it undid, every round after the first
// collapsed into the first block, the count never advanced and the cap could
// not trip.
func TestLandRequeueLoopStillHitsTheAttemptCap(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
	}
	l := f.lander()
	for attempt := 1; attempt <= MaxReworkAttempts; attempt++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.Kind != RejectReview {
			t.Fatalf("attempt %d: Land = %T %v, want a review rejection", attempt, err, err)
		}
		capped := attempt >= MaxReworkAttempts
		if rej.Rework == capped {
			t.Errorf("attempt %d: rej.Rework = %v, want %v", attempt, rej.Rework, !capped)
		}
		if got := CountRejections(f.bead().Notes); got != attempt {
			t.Fatalf("attempt %d: %d rejection block(s), want %d", attempt, got, attempt)
		}
		if capped {
			if b := f.bead(); !beads.HasLabel(b, LabelNeedsOverseer) || beads.HasLabel(b, LabelReadyToLand) {
				t.Errorf("the cap did not escalate: labels %v", b.Labels)
			}
			return
		}
		f.requeue(attempt)
	}
	t.Errorf("the requeue loop never hit MaxReworkAttempts = %d", MaxReworkAttempts)
}

// TestLandInterruptedPassAfterRequeueIsFinishedNotRepeated: a pass that writes
// its block and then fails to reopen the bead is finished on the retry. The
// requeue marker must not confuse that with a requeued block: the newest
// REQUEUED comment names the earlier attempt, so the block it left unfinished
// is still completed in place rather than appended again.
func TestLandInterruptedPassAfterRequeueIsFinishedNotRepeated(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1, Tail: "--- FAIL: TestFirst\n"}}}
	}
	l := f.lander()
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first landing passed; want a gate rejection")
	}
	f.requeue(1)

	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1, Tail: "--- FAIL: TestSecond\n"}}}
	}
	l.Beads = &failingBeads{Fake: f.bd, failUpdate: true}
	for round := 1; round <= 2; round++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "reopening the bead") {
			t.Fatalf("round %d: Land = %T %v, want a rejection whose reopen failed", round, err, err)
		}
		notes := f.bead().Notes
		if got := RejectionBlocks(notes); got != 2 {
			t.Fatalf("round %d: %d rejection block(s), want 2 — the interrupted block completed, not repeated:\n%s", round, got, notes)
		}
		last, ok := ParseRejectionNote(notes)
		if !ok || last.Attempt != 2 || !strings.Contains(notes, "TestSecond") {
			t.Fatalf("round %d: unfinished block = attempt %d, %v; want attempt 2 carrying the new tail", round, last.Attempt, ok)
		}
	}
}

// TestLandInterruptedPassAfterRequeuedCappedRejectionIsFinished is gt-kwe1l: a
// refusal past the ceiling records its attempt clamped to MaxReworkAttempts,
// the number a re-queue of the capped rejection also names, so the
// attempt alone reads the block a pass writes after that re-queue as the one
// the re-queue undid. The re-queue names the block count it left as well, and
// the count is what tells the two apart.
func TestLandInterruptedPassAfterRequeuedCappedRejectionIsFinished(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	// Three review refusals of this head: the bead is at the ceiling, and the
	// re-queue below puts the capped attempt back in the queue.
	for attempt := 1; attempt <= MaxReworkAttempts; attempt++ {
		block := FormatRejectionNote(RejectionNote{
			Attempt: attempt, Kind: string(RejectReview), Reason: "earlier refusal",
			Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
		})
		if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AppendNotes: block}); err != nil {
			t.Fatalf("seeding rejection %d: %v", attempt, err)
		}
	}
	f.requeue(MaxReworkAttempts)
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
	}

	l := f.lander()
	l.Beads = &failingBeads{Fake: f.bd, failUpdate: true}
	for round := 1; round <= 2; round++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) || rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "reopening the bead") {
			t.Fatalf("round %d: Land = %T %v, want a rejection whose reopen failed", round, err, err)
		}
		notes := f.bead().Notes
		if got := CountRejections(notes); got != MaxReworkAttempts+1 {
			t.Fatalf("round %d: %d review rejection(s), want the round after the re-queue recorded once (%d):\n%s",
				round, got, MaxReworkAttempts+1, notes)
		}
		if got := RejectionBlocks(notes); got != MaxReworkAttempts+1 {
			t.Fatalf("round %d: %d rejection block(s), want %d — the interrupted block completed, not repeated:\n%s",
				round, got, MaxReworkAttempts+1, notes)
		}
	}
}

// TestLandCappedRejectionAfterARequeueIsANewBlock: the refusal a re-queued
// landing earns when it fails again is recorded as a new block, even though the
// ceiling clamps its attempt to the number the re-queue undid.
// Only the block count separates them: a pass that read the clamp as
// the matching attempt would finish the re-queued block in place, and the new
// verdict would be lost.
func TestLandCappedRejectionAfterARequeueIsANewBlock(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	// The blocks carry this head, so without the re-queue they read as one
	// interrupted pass.
	for attempt := 1; attempt <= MaxReworkAttempts; attempt++ {
		block := FormatRejectionNote(RejectionNote{
			Attempt: attempt, Kind: string(RejectReview), Reason: "earlier refusal",
			Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
		})
		if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AppendNotes: block}); err != nil {
			t.Fatalf("seeding rejection %d: %v", attempt, err)
		}
	}
	f.requeue(MaxReworkAttempts)
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
	}

	_, err := f.lander().Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectReview || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded review rejection", err, err)
	}
	notes := f.bead().Notes
	if got := RejectionBlocks(notes); got != MaxReworkAttempts+1 {
		t.Fatalf("%d rejection block(s) after the re-queue, want the refusal recorded as a new one (%d):\n%s",
			got, MaxReworkAttempts+1, notes)
	}
	last, ok := ParseRejectionNote(notes)
	if !ok || last.Attempt != MaxReworkAttempts {
		t.Errorf("last block = attempt %d, %v; want the clamped attempt %d", last.Attempt, ok, MaxReworkAttempts)
	}
	if last.Receipt == nil || last.Receipt.Score != 0.4 {
		t.Errorf("last block carries receipt %+v, want the new refusal's 0.4", last.Receipt)
	}
}

// TestLandRejectionAfterALegacyRequeueIsTheNextAttempt is gt-kwe1l's fallback:
// a REQUEUED comment written before the Blocks: line existed names its attempt
// and no count, and the attempt alone decides. The block it undid is history,
// so the refusal that follows is a new block, not the same one completed.
func TestLandRejectionAfterALegacyRequeueIsTheNextAttempt(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	block := FormatRejectionNote(RejectionNote{
		Attempt: 1, Kind: string(RejectReview), Reason: "earlier refusal",
		Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
	})
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AppendNotes: block}); err != nil {
		t.Fatalf("seeding the rejection: %v", err)
	}
	// Spelled out, not derived from FormatRequeueComment: a fixture built by
	// stripping the Blocks: line silently stops being legacy the day the writer
	// renders it differently, and the test then passes on a current-format
	// comment that never exercises the fallback.
	legacy := "REQUEUED: operator re-queued this rejected landing unchanged\n" +
		"Branch: " + f.work.Branch + "\n" +
		"Head: " + f.work.Head + "\n" +
		"Attempt: 1\n" +
		"Reason: runner fault, not the diff"
	if err := f.bd.AddCommentAs(f.work.BeadID, "operator", legacy); err != nil {
		t.Fatalf("legacy requeue comment: %v", err)
	}
	comments, err := f.bd.Comments(f.work.BeadID)
	if err != nil {
		t.Fatalf("comments: %v", err)
	}
	if q, ok := NewestRequeue(comments); !ok || q.Attempt != 1 || q.Blocks != 0 {
		t.Fatalf("the seeded comment reads %+v, %v; want a legacy re-queue naming attempt 1 and no count", q, ok)
	}
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
	}

	_, landErr := f.lander().Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(landErr, &rej) || rej.Kind != RejectReview || rej.RecordErr != nil {
		t.Fatalf("Land = %T %v, want a recorded review rejection", landErr, landErr)
	}
	notes := f.bead().Notes
	if got := RejectionBlocks(notes); got != 2 {
		t.Fatalf("%d rejection block(s) after the legacy re-queue, want 2 — the block it undid is history:\n%s", got, notes)
	}
	last, ok := ParseRejectionNote(notes)
	if !ok || last.Attempt != 2 {
		t.Errorf("last block = attempt %d, %v; want the next attempt (2)", last.Attempt, ok)
	}
}

// TestOMRejectionSkipsTheGate: om judges the merge candidate before it is
// pushed, so a refusal om decides never spends a gate run: the
// candidate is never pushed, the gate never runs, and the stage line names the
// CI stage it skipped. Mutation: running the gate first again fails the test,
// because the gate runs on a candidate om refused.
func TestOMRejectionSkipsTheGate(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{Verdict: VerdictRequestChanges, Score: 0.3, Summary: "b.txt is wrong.", Findings: []Finding{{ID: "abc123", Severity: "major", Path: "b.txt", Line: 1, Title: "wrong"}}}, nil
	}
	var out strings.Builder
	l := f.lander()
	l.Candidate = stageCandidate(func(context.Context) CandidateResult {
		t.Error("the candidate was pushed for a landing om refused")
		return CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}
	})
	l.Out = &out
	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectReview, LabelRework)
	if !rej.Rework || rej.ReviewSummary != "b.txt is wrong." || rej.ReviewScore != 0.3 || len(rej.Findings) != 1 {
		t.Errorf("rejection does not carry om's verdict: %+v", rej)
	}
	notes := f.bead().Notes
	if !strings.Contains(notes, "- id:abc123 sev:major b.txt:1 — wrong") || !strings.Contains(notes, "Score: 0.3000") {
		t.Errorf("notes lack the findings:\n%s", notes)
	}
	if len(f.gate.dirs) != 0 {
		t.Errorf("the gate ran on %d tree(s) om refused", len(f.gate.dirs))
	}
	if want := "stages: ci skipped (om rejected), om "; !strings.Contains(out.String(), want) {
		t.Errorf("landing log lacks %q:\n%s", want, out.String())
	}
}

func TestLandLostLeaseIsRaceErrorAndLeavesBead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	var raced string
	f.gate.fn = func(string) GateResult {
		raced = f.pushMain("c.txt", "someone else landed\n")
		return GateResult{Passed: true, Steps: []StepResult{{Name: "test"}}}
	}
	_, err := f.lander().Land(context.Background(), f.work)
	var race *RaceError
	if !errors.As(err, &race) || race.Expected != f.base || race.Actual != raced {
		t.Fatalf("Land error = %T %v, want *RaceError %s -> %s", err, err, f.base, raced)
	}
	if got := f.originMain(); got != raced {
		t.Errorf("origin/main = %s, the other landing %s was clobbered", got, raced)
	}
	f.assertUntouched(t)
}

func TestLandReadBackFailureWritesNoRecord(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	// The merge reports success but the target's tip is not the merged commit:
	// a merge that did not take, which the read-back is there to catch.
	f.merger.fn = func(MergeRequest) error { return nil }
	_, err := l.Land(context.Background(), f.work)
	if !errors.Is(err, ErrReadBack) {
		t.Fatalf("Land error = %v, want ErrReadBack", err)
	}
	f.assertUntouched(t)
}

func TestLandRefusesEmptyMerge(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	// main already carries the branch's exact change under another commit.
	f.base = f.pushMain("b.txt", "work\n")
	_, err := f.lander().Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectEmpty, LabelRework)
	if !strings.Contains(rej.Reason, "empty merge") {
		t.Errorf("reason = %q", rej.Reason)
	}
}

func TestLandPolicyRejections(t *testing.T) {
	t.Parallel()
	t.Run("no_merge needs a human", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "hooked", Type: "task", Description: "no_merge: true",
			Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
		_, err := f.lander().Land(context.Background(), f.work)
		rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
		if rej.Rework || !strings.Contains(rej.Reason, "no_merge") {
			t.Errorf("rejection = %+v", rej)
		}
	})
	t.Run("unchecked criteria go back for rework", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "hooked", Type: "task", AcceptanceCriteria: "- [x] one\n- [ ] two\n",
			Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
		_, err := f.lander().Land(context.Background(), f.work)
		rej := f.assertRejected(t, err, RejectPolicy, LabelRework)
		if !rej.Rework || !strings.Contains(rej.Reason, "1 unchecked acceptance criteria") {
			t.Errorf("rejection = %+v", rej)
		}
	})
}

func TestLandHeadMustBeOnOrigin(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	// A head the author never pushed: origin/<branch> does not carry it.
	f.work.Head = strings.Repeat("1", 40)
	_, err := f.lander().Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectNotPushed, LabelRework)
}

// TestLandBranchGone: the town deletes a branch once it merges the landing, so
// a pass that lost the record finds none to check; the target's own land merge
// decides whether the head landed or was never pushed.
func TestLandBranchGone(t *testing.T) {
	t.Parallel()
	t.Run("a merged landing is finished", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		merged := mergeThenDeleteBranch(t, f)
		res, err := f.lander().Land(context.Background(), f.work)
		if err != nil {
			t.Fatalf("the retry did not finish the landing: %v", err)
		}
		b, lines := f.bead(), f.landingLines()
		if res.LandedCommit != merged || len(f.merger.calls) != 1 ||
			b.Status != "closed" || CountRejections(b.Notes) != 0 || len(lines) != 1 || !strings.Contains(lines[0], VerdictUnrecorded) {
			t.Errorf("got %s after %d merges, bead status=%s notes=%q, landings file=%v; want the merge %s recorded and closed",
				res.LandedCommit, len(f.merger.calls), b.Status, b.Notes, lines, merged)
		}
	})
	for _, tc := range []struct {
		name   string
		squash bool            // a merge whose commit does not contain the head
		head   string          // a head the repository lacks
		repo   func(Repo) Repo // nil keeps the fixture's repository
		stage  string          // "" is the not-pushed rejection
	}{
		{"a head the target does not carry is still not pushed", true, "", nil, ""},
		{"a head the repository lacks is still not pushed", false, strings.Repeat("1", 40), nil, ""},
		{"a failed head read is an infrastructure error", false, "", func(g Repo) Repo { return headReadFailsRepo{g} }, "read head"},
		{"a failed ancestry read is an infrastructure error", false, "", func(g Repo) Repo { return ancestryFailsRepo{g} }, "ancestry"},
		{"a failed landing lookup is an infrastructure error", false, "", func(g Repo) Repo { return lookupFailsRepo{g} }, "find the landing on the target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.squash {
				f.squashRange(t)
			}
			f.base = mergeThenDeleteBranch(t, f)
			if tc.head != "" {
				f.work.Head = tc.head
			}
			l := f.lander()
			if tc.repo != nil {
				l.openRepo = func(dir string) Repo { return tc.repo(f.git.Open(dir)) }
			}
			_, err := l.Land(context.Background(), f.work)
			if tc.stage == "" {
				f.assertRejected(t, err, RejectNotPushed, LabelRework)
				return
			}
			var infra *InfraError
			if !errors.As(err, &infra) || infra.Stage != tc.stage {
				t.Fatalf("Land error = %T %v, want an *InfraError at %q", err, err, tc.stage)
			}
			if b := f.bead(); b.Status == "closed" || len(f.landingLines()) != 0 {
				t.Errorf("the failed read recorded a landing: status=%s lines=%v", b.Status, f.landingLines())
			}
		})
	}
}

// mergeThenDeleteBranch merges w in a pass that dies before the record, then
// deletes the branch as the town does for a merged landing. It
// returns the merge commit the record must name.
func mergeThenDeleteBranch(t *testing.T, f *landFixture) string {
	t.Helper()
	first := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := first.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	f.merger.fn = nil
	f.git.DeleteRef(t, f.origin, "refs/heads/"+fixtureBranch)
	return merged
}

// headReadFailsRepo and ancestryFailsRepo fail one read of the branch-gone
// recovery: the head's presence, or its ancestry of the target.
type headReadFailsRepo struct{ Repo }

func (headReadFailsRepo) HasObject(string) (bool, error) {
	return false, errors.New("git cat-file: transient failure")
}

type ancestryFailsRepo struct{ Repo }

func (ancestryFailsRepo) IsAncestor(string, string) (bool, error) {
	return false, errors.New("git merge-base: transient failure")
}

func TestLandNotReadyWritesNothing(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "hooked", Type: "task", Notes: FormatReadyNote(f.work)})
	_, err := f.lander().Land(context.Background(), f.work)
	if !errors.Is(err, ErrNotReady) {
		t.Fatalf("Land error = %v, want ErrNotReady", err)
	}
	if got := f.originMain(); got != f.base {
		t.Error("origin/main moved")
	}
}

// TestLandRefusesAParkedBead is the defer that arrives while the gate ran: the
// worker read the bead before the park and lands nothing it can no longer see.
func TestLandRefusesAParkedBead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.bd.Seed(beads.Issue{ID: "gt-abc", Title: "add b", Status: "deferred", Type: "task", Assignee: "gastown/polecats/opal",
		Labels: []string{LabelReadyToLand}, Notes: FormatReadyNote(f.work)})
	_, err := f.lander().Land(context.Background(), f.work)
	if !errors.Is(err, ErrNotReady) {
		t.Fatalf("Land error = %v, want ErrNotReady", err)
	}
	f.assertUntouched(t)
}

func TestGateInfraErrorIsNotARejection(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult { return GateResult{Err: errors.New("container slot unavailable")} }
	_, err := f.lander().Land(context.Background(), f.work)
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != StageCI {
		t.Fatalf("Land error = %T %v, want *InfraError at the CI stage", err, err)
	}
	f.assertUntouched(t)

	f2 := newLandFixture(t)
	f2.review.fn = func(string) (Verdict, error) { return Verdict{}, errors.New("om exited 2") }
	_, err = f2.lander().Land(context.Background(), f2.work)
	if !errors.As(err, &infra) || infra.Stage != "review" {
		t.Fatalf("Land error = %T %v, want *InfraError at review", err, err)
	}
	f2.assertUntouched(t)
}

// TestGateFailureAfterOMPassRejectsAsGate: om passes the candidate and the
// gate then fails it, so the refusal is the gate's — RejectGate with the job
// log tail — while the om pass stands recorded on the bead at the candidate om
// reviewed and spends no review round.
func TestGateFailureAfterOMPassRejectsAsGate(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: StageCI, Command: "ci / gate (push)", ExitCode: 1,
			Tail: "--- FAIL: TestB\nFAIL\tgithub.com/x/b\n"}}}
	}
	reviewed := 0
	f.review.fn = func(string) (Verdict, error) {
		reviewed++
		return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
	}
	_, err := f.lander().Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectGate, LabelRework)
	if reviewed != 1 {
		t.Fatalf("om reviews = %d, want the one review before the gate", reviewed)
	}
	if notes := f.bead().Notes; !strings.Contains(notes, "FAIL\tgithub.com/x/b") {
		t.Errorf("rejection note lacks the gate tail:\n%s", notes)
	}
	// A gate refusal spends no review attempt: the rework's review is round 1
	// again, whatever the gate block says.
	if got := CountRejections(f.bead().Notes); got != 0 {
		t.Errorf("%d review rejection(s) in the notes after a gate refusal, want none", got)
	}
	// The approving verdict is on the bead, tied to the candidate commit om
	// reviewed, even though that commit never landed.
	comments, err := f.bd.Comments(f.work.BeadID)
	if err != nil {
		t.Fatal(err)
	}
	head := f.review.calls[0][2]
	if !verdictCommented(comments, verdictCommentHead(head), "om "+VerdictApprove+" ") {
		t.Errorf("the bead carries no approving verdict for candidate %s; comments: %+v", shortSHA(head), comments)
	}
}

// TestLandRedGateNeverPushes is the red-gate test moved to the order om runs
// first: om passes, the candidate is pushed for its CI verdict, and
// a red verdict never reaches the target. No merge is requested, origin/main
// does not move, and the gate's tail goes on the rejection.
func TestLandRedGateNeverPushes(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult {
		return GateResult{Steps: []StepResult{{Name: StageCI, Command: "ci / gate (push)", ExitCode: 2,
			Tail: "--- FAIL: TestB\nFAIL\tgithub.com/x/b\n"}}}
	}
	f.merger = &localMerger{f: f}
	_, err := f.lander().Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectGate, LabelRework)
	if n := len(f.merger.calls); n != 0 {
		t.Errorf("the merger was asked to land a red candidate %d time(s): %+v", n, f.merger.calls)
	}
	if notes := f.bead().Notes; !strings.Contains(notes, "FAIL\tgithub.com/x/b") {
		t.Errorf("rejection note lacks the gate tail:\n%s", notes)
	}
}

// TestGateInfraErrorLogsStageTimes: a candidate gate that returns no verdict
// still logs the stage line, the CI stage it ran and om's time, as the red path
// does, so the landing log accounts for om even when the gate never answered.
func TestGateInfraErrorLogsStageTimes(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult { return GateResult{Err: errors.New("container slot unavailable")} }
	var out strings.Builder
	l := f.lander()
	l.Out = &out
	_, err := l.Land(context.Background(), f.work)
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != StageCI {
		t.Fatalf("Land error = %T %v, want *InfraError at the CI stage", err, err)
	}
	if line := out.String(); !strings.Contains(line, "stages: ci ") || !strings.Contains(line, ", om ") {
		t.Errorf("landing log lacks a stage line with the CI stage and om's time:\n%s", line)
	}
}

// TestStageLineStaysParseable: the stage line keeps its "stages: <stage>,
// <stage>" shape on a landing that never reached its candidate gate. The
// skipped CI stage keeps its name and the decision that ended the landing, and
// om's time stays its own part, so the dashboard's reader still splits the
// line into two stages and reads no gate time.
func TestStageLineStaysParseable(t *testing.T) {
	t.Parallel()
	line := stageTimesCISkipped(omRejectedStage, 12*time.Second, false)
	if !strings.HasPrefix(line, "stages: ci skipped (om rejected), om 12s") {
		t.Fatalf("stageTimesCISkipped = %q, want the skipped CI stage and om's time", line)
	}
	stages := strings.TrimPrefix(line, "stages: ")
	if i := strings.Index(stages, " (load1 "); i >= 0 {
		stages = stages[:i]
	}
	parts := strings.Split(stages, ", ")
	if len(parts) != 2 || parts[0] != "ci skipped (om rejected)" || parts[1] != "om 12s" {
		t.Errorf("stage line splits into %q, want two stages: the skipped ci and om", parts)
	}
}

func TestOverseerWaiverWithoutWorkflowChangeRunsOM(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.onCrewBranch()
	f.reviewHead()
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if res.Verdict.Verdict != VerdictApprove || f.originMain() != res.LandedCommit {
		t.Fatalf("verdict %q, want approve and a landing", res.Verdict.Verdict)
	}

	other := newLandFixture(t)
	if err := other.bd.AppendNotes("gt-abc", OverseerReviewedMarker+" 1111111111111111111111111111111111111111"); err != nil {
		t.Fatal(err)
	}
	if err := other.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelOverseerReviewed}}); err != nil {
		t.Fatal(err)
	}
	otherReviewed := false
	other.review.fn = func(string) (Verdict, error) { otherReviewed = true; return Verdict{Verdict: VerdictApprove}, nil }
	if _, err := other.lander().Land(context.Background(), other.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if !otherReviewed {
		t.Error("om did not run although the overseer reviewed a different head")
	}
}

// branchEditing moves the work branch to one commit on base that writes path,
// and declares that commit the head.
func (f *landFixture) branchEditing(path, body string) {
	f.t.Helper()
	f.git.SetRef(f.t, f.origin, "refs/heads/"+fixtureBranch, f.base)
	head := f.git.Commit(f.t, f.origin, fixtureBranch, "feat: edit the review config", map[string]string{path: body})
	f.ready(head)
}

// onCrewBranch moves the work to a crew/ branch on origin at the same head, the
// only branch whose landing honors the overseer's waiver.
func (f *landFixture) onCrewBranch() {
	f.t.Helper()
	const branch = "crew/opal/gt-abc"
	f.git.SetRef(f.t, f.origin, "refs/heads/"+branch, f.work.Head)
	f.work.Branch = branch
}

func (f *landFixture) crewWorkflowHead() {
	f.t.Helper()
	f.onCrewBranch()
	head := f.git.Commit(f.t, f.origin, f.work.Branch, "feat: edit the gate workflow", map[string]string{heldGateWorkflow: "on: push\n"})
	f.work.Head = head
}

func (f *landFixture) reviewHead() {
	f.t.Helper()
	if err := f.bd.AppendNotes(f.work.BeadID, FormatOverseerReviewedNote(f.work.Head)); err != nil {
		f.t.Fatal(err)
	}
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AddLabels: []string{LabelOverseerReviewed}}); err != nil {
		f.t.Fatal(err)
	}
}

// diffFailsRepo is a landing repo whose changed-paths read fails.
type diffFailsRepo struct{ Repo }

func (diffFailsRepo) DiffNameOnly(base, head string) ([]string, error) {
	return nil, errors.New("git diff: fatal: bad revision")
}

// TestLandOMJSONEditWaitsForOverseerReview: a landing whose merge edits the
// root .om.json and carries no waiver for its head is refused before om runs,
// as a policy refusal that leaves the bead for the overseer and names the
// waiver line to write. Mutant: deleting the .om.json check makes it
// fail, because the landing then reaches om instead of being refused.
func TestLandOMJSONEditWaitsForOverseerReview(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing(omConfigFile, "{\"threshold\": 0.8}\n")
	f.review.fn = func(string) (Verdict, error) {
		t.Error("om ran on a head that edits .om.json without the overseer's review")
		return Verdict{}, errors.New("unreachable")
	}

	_, err := f.lander().Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
	if rej.Rework {
		t.Error("a config edit awaiting the overseer is not rework: the author's branch is not what is wrong")
	}
	want := OverseerReviewedMarker + " " + f.work.Head
	if !strings.Contains(rej.Reason, omConfigFile) || !strings.Contains(rej.Reason, want) {
		t.Errorf("reason %q, want it to name %s and the waiver line %q", rej.Reason, omConfigFile, want)
	}
}

// TestLandOMJSONWaivedHeadLandsWithoutTheRefusal: the same .om.json edit lands
// once the overseer has reviewed that exact head: the waiver releases the
// .om.json hold, the refusal above is not written for it, and om reviews the
// head.
func TestLandOMJSONWaivedHeadLandsWithoutTheRefusal(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing(omConfigFile, "{\"threshold\": 0.8}\n")
	f.onCrewBranch()
	f.reviewHead()

	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v; a waived config edit must land", err)
	}
	if res.Verdict.Verdict != VerdictApprove || f.originMain() != res.LandedCommit {
		t.Fatalf("verdict %q landed=%v, want approve and a landing", res.Verdict.Verdict, f.originMain() == res.LandedCommit)
	}
}

func TestOverseerCannotReplaceAnOMVerdict(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		verdict   Verdict
		wantKind  RejectionKind // "" means the landing succeeds
		diffFails bool
	}{
		{"approve lands on om's verdict", Verdict{Verdict: VerdictApprove, Score: 0.9}, "", false},
		{"request changes refuses on om's verdict", Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, RejectReview, false},
		{"a blocking finding refuses on om's verdict", Verdict{Verdict: VerdictApprove, Score: 0.9,
			Findings: []Finding{{ID: "f-1", Severity: "major", Path: "b.txt", Line: 1, Title: "racy"}}}, RejectReview, false},
		{"an unreadable diff runs om", Verdict{Verdict: VerdictApprove, Score: 0.9}, "", true},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.onCrewBranch()
			f.reviewHead()
			verdict := tc.verdict
			f.review.fn = func(string) (Verdict, error) { return verdict, nil }
			l := f.lander()
			if tc.diffFails {
				l.openRepo = func(dir string) Repo { return diffFailsRepo{Repo: f.git.Open(dir)} }
			}
			var out strings.Builder
			l.Out = &out
			res, err := l.Land(context.Background(), f.work)
			if tc.wantKind == "" {
				if err != nil {
					t.Fatalf("Land: %v, want the landing", err)
				}
				if res.Verdict.Verdict != tc.verdict.Verdict || f.originMain() != res.LandedCommit {
					t.Fatalf("verdict %q landed=%v, want %q and a landing", res.Verdict.Verdict, f.originMain() == res.LandedCommit, tc.verdict.Verdict)
				}
			} else if rej := f.assertRejected(t, err, tc.wantKind, LabelRework); rej.ReviewVerdict != tc.verdict.Verdict {
				t.Errorf("rejection verdict = %q, want %q", rej.ReviewVerdict, tc.verdict.Verdict)
			}
			if n := len(f.review.calls); n != 1 {
				t.Errorf("om ran %d time(s), want 1", n)
			}
			if tc.diffFails && !strings.Contains(out.String(), ".forgejo/ waiver check") {
				t.Errorf("the failed diff read was not logged:\n%s", out.String())
			}
			recorded := f.bead().Notes + "\n" + strings.Join(commentTexts(f.beadComments()), "\n") + "\n" + strings.Join(f.landingLines(), "\n")
			if strings.Contains(recorded, VerdictOverseerPrefix) {
				t.Errorf("an overseer verdict was recorded:\n%s", recorded)
			}
		})
	}
}

func TestWorkflowChangeWaiverSkipsOM(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.crewWorkflowHead()
	f.reviewHead()
	f.review.fn = func(string) (Verdict, error) {
		t.Error("om ran on a reviewed head that changes a workflow file")
		return Verdict{}, errors.New("unreachable")
	}
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	want := VerdictOverseerPrefix + shortSHA(f.work.Head)
	if res.Verdict.Verdict != want || f.originMain() != res.LandedCommit {
		t.Fatalf("verdict %q landed=%v, want %q and a landing", res.Verdict.Verdict, f.originMain() == res.LandedCommit, want)
	}
	if n := len(f.review.calls); n != 0 {
		t.Errorf("om ran %d time(s) on a reviewed workflow change, want 0", n)
	}
}

// overseerPathsReadFailsRepo fails the read of the .om-overseer-paths list and
// passes every other read through.
type overseerPathsReadFailsRepo struct {
	Repo
	err error
}

func (r overseerPathsReadFailsRepo) ShowFileAtRev(ref, path string) (string, error) {
	if path == overseerPathsFile {
		return "", r.err
	}
	return r.Repo.ShowFileAtRev(ref, path)
}

// TestOverseerOnlyPathsWaiverSkipsOM: a reviewed crew/ head changing only
// paths the base .om-overseer-paths lists lands on the overseer's verdict and
// calls no reviewer. Every other row calls om once: a second unlisted file,
// no list at base, a list added only by the branch, a list read that fails,
// and a head with no overseer note.
// Mutant: dropping the list read in waiverCoversWorkflow makes om run on the
// first row; returning a failed list read as covering the head skips om on the
// failed-read row.
func TestOverseerOnlyPathsWaiverSkipsOM(t *testing.T) {
	t.Parallel()
	const listed = "eval/manifest.yaml"
	withList := map[string]string{listed: "old\n", overseerPathsFile: listed + "\n"}
	changed := map[string]string{listed: "new\n"}
	rows := []struct {
		name     string
		base     map[string]string
		head     map[string]string
		review   bool
		failList bool
		wantOM   bool
	}{
		{"a listed file only", withList, changed, true, false, false},
		{"a second unlisted file", withList, map[string]string{listed: "new\n", "other.txt": "x\n"}, true, false, true},
		{"no list at base", map[string]string{listed: "old\n"}, changed, true, false, true},
		{"a list added only by the branch", map[string]string{listed: "old\n"},
			map[string]string{listed: "new\n", overseerPathsFile: listed + "\n"}, true, false, true},
		{"a list read that fails", withList, changed, true, true, true},
		{"a head with no overseer note", withList, changed, false, false, true},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.base = f.git.Commit(t, f.origin, "main", "main: seed the listed files", tc.base)
			f.git.SetRef(t, f.origin, "refs/heads/"+fixtureBranch, f.base)
			head := f.git.Commit(t, f.origin, fixtureBranch, "feat: change the listed file", tc.head)
			f.ready(head)
			f.onCrewBranch()
			if tc.review {
				f.reviewHead()
			}
			l := f.lander()
			if tc.failList {
				l.openRepo = func(dir string) Repo {
					return overseerPathsReadFailsRepo{Repo: f.git.Open(dir), err: errors.New("git show: fatal: bad object")}
				}
			}
			res, err := l.Land(context.Background(), f.work)
			if err != nil || f.originMain() != res.LandedCommit {
				t.Fatalf("Land: landed=%v, err=%v; want a landing", f.originMain() == res.LandedCommit, err)
			}
			if tc.wantOM {
				if n := len(f.review.calls); n != 1 {
					t.Errorf("om ran %d time(s), want 1", n)
				}
				if res.Verdict.Verdict != VerdictApprove {
					t.Errorf("verdict %q, want om's approve", res.Verdict.Verdict)
				}
				return
			}
			if n := len(f.review.calls); n != 0 {
				t.Errorf("om ran %d time(s) on a listed-only reviewed head, want 0", n)
			}
			if want := VerdictOverseerPrefix + shortSHA(head); res.Verdict.Verdict != want {
				t.Errorf("verdict %q, want %q", res.Verdict.Verdict, want)
			}
		})
	}
}

func TestReviewedHeadFallsBackWhenOMHasNoVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		reviewed, crew, failNote, fb bool
		omErr                        error
	}{
		{"reviewed head times out", true, true, false, true, ErrOMTimeout},
		{"reviewed head after the retry", true, true, false, true, omError("backend exited 1")},
		{"unreviewed head", false, false, false, false, ErrOMTimeout},
		{"head off a crew/ branch", true, false, false, false, ErrOMTimeout},
		{"failed note write", true, true, true, false, ErrOMTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.crew {
				f.onCrewBranch()
			}
			if tc.reviewed {
				f.reviewHead()
			}
			omErr := tc.omErr
			f.review.fn = func(string) (Verdict, error) { return Verdict{}, omErr }
			l := f.lander()
			if tc.failNote {
				l.Beads = &noVerdictNoteFailsBeads{Fake: f.bd}
			}
			res, err := l.Land(context.Background(), f.work)
			if !tc.fb {
				var infra *InfraError
				if !errors.As(err, &infra) {
					t.Fatalf("Land error = %T %v, want an *InfraError", err, err)
				}
				if strings.Contains(f.bead().Notes, "OM NO VERDICT:") {
					t.Errorf("a denied fallback wrote the note:\n%s", f.bead().Notes)
				}
				return
			}
			if err != nil {
				t.Fatalf("Land: %v", err)
			}
			want := VerdictOverseerPrefix + shortSHA(f.work.Head)
			if res.Verdict.Verdict != want || f.originMain() != res.LandedCommit {
				t.Fatalf("verdict %q, want %q and a landing", res.Verdict.Verdict, want)
			}
			line := "OM NO VERDICT: overseer verdict stands for head " + f.work.Head + ": " + reviewErrorReason(tc.omErr)
			if !strings.Contains(f.bead().Notes, line) {
				t.Errorf("bead notes lack %q:\n%s", line, f.bead().Notes)
			}
		})
	}
}

type noVerdictNoteFailsBeads struct{ *beadsfake.Fake }

func (b *noVerdictNoteFailsBeads) Update(id string, opts beads.UpdateOptions) error {
	if strings.HasPrefix(opts.AppendNotes, "OM NO VERDICT:") {
		return errors.New("database is locked")
	}
	return b.Fake.Update(id, opts)
}

// TestForgedWaiverOnPolecatBranchReachesOM: a seat writes the waiver label and
// note straight to the store, and the landing reads a polecat/ branch: the
// waiver does not count there, so the reviewer is called on the head.
// Mutant: honoring the label and note on any branch skips om and
// the reviewer is never called.
func TestForgedWaiverOnPolecatBranchReachesOM(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	if err := f.bd.AppendNotes("gt-abc", OverseerReviewedMarker+" "+f.work.Head); err != nil {
		t.Fatal(err)
	}
	if err := f.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelOverseerReviewed}}); err != nil {
		t.Fatal(err)
	}
	reviewed := false
	f.review.fn = func(string) (Verdict, error) {
		reviewed = true
		return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
	}

	if _, err := f.lander().Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if !reviewed {
		t.Error("om was not called: a forged waiver on a polecat/ branch skipped the review")
	}
}

// TestForgedWaiverOnPolecatBranchKeepsOMConfigRefusal: a landing that edits
// .om.json on a polecat/ branch stays refused with a forged waiver, because the
// waiver counts only on a crew/ branch. Mutant: honoring the label
// and note on any branch lets the edit through to om.
func TestForgedWaiverOnPolecatBranchKeepsOMConfigRefusal(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.branchEditing(omConfigFile, "{\"threshold\": 0.8}\n")
	if err := f.bd.AppendNotes("gt-abc", OverseerReviewedMarker+" "+f.work.Head); err != nil {
		t.Fatal(err)
	}
	if err := f.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{LabelOverseerReviewed}}); err != nil {
		t.Fatal(err)
	}
	f.review.fn = func(string) (Verdict, error) {
		t.Error("om ran on a forged waiver for a .om.json edit on a polecat/ branch")
		return Verdict{}, errors.New("unreachable")
	}

	_, err := f.lander().Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
}

// TestLandOMJSONOtherPathsLandNormally: a nested file named .om.json is not
// the review config, and a head that touches no config at all, land through om
// as before. Mutant: refusing on any changed path fails it, since
// both rows are then refused.
func TestLandOMJSONOtherPathsLandNormally(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "no change to the config", path: ""},
		{name: "a nested file of the same name", path: "docs/" + omConfigFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.path != "" {
				f.branchEditing(tc.path, "notes\n")
			}
			reviewed := false
			f.review.fn = func(string) (Verdict, error) { reviewed = true; return Verdict{Verdict: VerdictApprove}, nil }

			res, err := f.lander().Land(context.Background(), f.work)
			if err != nil {
				t.Fatalf("Land: %v", err)
			}
			if !reviewed {
				t.Error("om did not run on a head that does not edit the root config")
			}
			if f.originMain() != res.LandedCommit {
				t.Errorf("origin/main = %s, want the landing %s", f.originMain(), res.LandedCommit)
			}
		})
	}
}

// TestLandOMJSONUnreadableDiffIsRefused: when the paths a landing changes
// cannot be read, the landing is refused rather than passed as clean, and the
// refusal does not carry git's error text. Mutant: reading the error
// as a clean diff makes it fail, because the landing then reaches om.
func TestLandOMJSONUnreadableDiffIsRefused(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.openRepo = func(dir string) Repo { return diffFailsRepo{Repo: f.git.Open(dir)} }
	f.review.fn = func(string) (Verdict, error) {
		t.Error("om ran although the paths this landing changes were never read")
		return Verdict{}, errors.New("unreachable")
	}

	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
	if !strings.Contains(rej.Reason, "could not be read") || strings.Contains(rej.Reason, "bad revision") {
		t.Errorf("reason %q, want the unread diff named and git's error text kept out", rej.Reason)
	}
}

// baseWithFiles commits files onto origin/main as the fixture's base and roots
// the work branch there.
func (f *landFixture) baseWithFiles(files map[string]string) {
	f.t.Helper()
	f.base = f.git.Commit(f.t, f.origin, "main", "main: seed the base", files)
	f.git.SetRef(f.t, f.origin, "refs/heads/"+fixtureBranch, f.base)
	f.ready(f.git.Commit(f.t, f.origin, fixtureBranch, "feat: add b", map[string]string{"b.txt": "work\n"}))
}

// omConfigReadFailsRepo is a landing repo whose .om.json read at base fails.
type omConfigReadFailsRepo struct {
	Repo
	err error
}

func (r omConfigReadFailsRepo) ShowFileAtRev(ref, path string) (string, error) {
	if path == omConfigFile {
		return "", r.err
	}
	return r.Repo.ShowFileAtRev(ref, path)
}

// TestLandOMContextFileEditWaitsForOverseerReview: a merge that edits the file
// the base .om.json names as context_file waits for the overseer like an edit
// to .om.json itself. Mutant: deleting the context_file check lands
// the first two rows through om instead of refusing them.
func TestLandOMContextFileEditWaitsForOverseerReview(t *testing.T) {
	t.Parallel()
	const ctx = "docs/ctx.md"
	withCtx := map[string]string{omConfigFile: `{"context_file":"` + ctx + `"}`, ctx: "old\n"}
	rows := []struct {
		name    string
		base    map[string]string
		edit    string
		readErr error
		want    string // substring of the refusal reason; "" means the head lands
	}{
		{"the context file is edited", withCtx, ctx, nil, ctx},
		{"the key names it with a leading dot-slash", map[string]string{omConfigFile: `{"context_file":"./` + ctx + `"}`, ctx: "old\n"}, ctx, nil, ctx},
		{"a different file lands", withCtx, "other.txt", nil, ""},
		{"no context_file key lands", map[string]string{omConfigFile: `{"threshold":0.8}`}, ctx, nil, ""},
		{"no base .om.json lands", nil, ctx, nil, ""},
		{"an unreadable base .om.json is refused", nil, ctx, errors.New("fatal: bad object"), "could not be read"},
		{"an unparseable base .om.json is refused", map[string]string{omConfigFile: `{"context_file":`}, ctx, nil, "could not be read"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			if tc.base != nil {
				f.baseWithFiles(tc.base)
			}
			f.branchEditing(tc.edit, "new\n")
			reviewed := false
			f.review.fn = func(string) (Verdict, error) {
				reviewed = true
				if tc.want != "" {
					t.Error("om ran on a head that edits the context file om reviews under")
				}
				return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
			}
			l := f.lander()
			if tc.readErr != nil {
				l.openRepo = func(dir string) Repo { return omConfigReadFailsRepo{Repo: f.git.Open(dir), err: tc.readErr} }
			}
			res, err := l.Land(context.Background(), f.work)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Land: %v", err)
				}
				if !reviewed || f.originMain() != res.LandedCommit {
					t.Errorf("reviewed=%v origin/main=%s, want a review and the landing %s", reviewed, f.originMain(), res.LandedCommit)
				}
				return
			}
			rej := f.assertRejected(t, err, RejectPolicy, LabelNeedsOverseer)
			if !strings.Contains(rej.Reason, tc.want) {
				t.Errorf("reason %q, want it to name %q", rej.Reason, tc.want)
			}
			if tc.readErr != nil && strings.Contains(rej.Reason, tc.readErr.Error()) {
				t.Errorf("reason %q carries git's error text", rej.Reason)
			}
		})
	}
}

// TestLandRevertLandsWhenOMHasNoVerdict: a revert of a red main lands a green
// tree with om_verdict error rather than wait on om (gt-b5ugw review).
func TestLandRevertLandsWhenOMHasNoVerdict(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	if err := f.bd.Update("gt-abc", beads.UpdateOptions{AddLabels: []string{"gt:revert"}}); err != nil {
		t.Fatal(err)
	}
	f.review.fn = func(string) (Verdict, error) { return Verdict{}, ErrOMTimeout }
	l := f.lander()
	l.ReviewErrorRejects = true
	l.ReviewErrorLandsLabels = []string{"gt:revert"}
	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v; a revert must not wait on om", err)
	}
	if !strings.HasPrefix(res.Verdict.Verdict, VerdictErrorPrefix) || f.originMain() != res.LandedCommit {
		t.Fatalf("verdict %q, want error:<reason> and a landing", res.Verdict.Verdict)
	}
	var rec LandingRecord
	if err := json.Unmarshal([]byte(f.landingLines()[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.OMVerdict, VerdictErrorPrefix) {
		t.Fatalf("landings file om_verdict = %q; want error:<reason>", rec.OMVerdict)
	}
}

// TestLandOMBypassIsScopedToTheLabel: ReviewErrorLandsLabels frees only the
// beads that carry the label. A bead without gt:revert whose om returned no
// verdict still goes to gt:needs-overseer and never lands unreviewed.
func TestLandOMBypassIsScopedToTheLabel(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.review.fn = func(string) (Verdict, error) { return Verdict{}, ErrOMTimeout }
	l := f.lander()
	l.ReviewErrorRejects = true
	l.ReviewErrorLandsLabels = []string{"gt:revert"}
	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectReview, LabelNeedsOverseer)
	if rej.Rework {
		t.Errorf("rejection = %+v; an om error is not rework", rej)
	}
}

// TestLandReviewErrorRejectsWhenItMayNotLand: with ReviewErrorRejects, a
// green tree whose om produced no verdict is rejected to a human rather than
// landed unreviewed or retried by the next pass.
func TestLandReviewErrorRejectsWhenItMayNotLand(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.review.fn = func(string) (Verdict, error) {
		return Verdict{}, errors.New("attempt 1: timed out; attempt 2: timed out")
	}
	l := f.lander()
	l.ReviewErrorRejects = true
	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectReview, LabelNeedsOverseer)
	if rej.Rework || !strings.Contains(rej.Reason, "timed out") {
		t.Errorf("rejection = %+v", rej)
	}
	if f.originMain() != f.base {
		t.Error("origin/main moved: the tree landed unreviewed")
	}
}

// flakyCloseBeads fails the first close, as a Dolt blip after the push would.
type flakyCloseBeads struct {
	*beadsfake.Fake
	failed bool
}

func (b *flakyCloseBeads) ForceCloseWithReason(reason string, ids ...string) error {
	if !b.failed {
		b.failed = true
		return errors.New("database is locked")
	}
	return b.Fake.ForceCloseWithReason(reason, ids...)
}

// TestLandRepairsAnIncompleteRecord: the work landed but the close failed. The
// next Land of the same bead finds its own line in the landings file and
// finishes the record instead of landing twice or rejecting landed work.
func TestLandRepairsAnIncompleteRecord(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.Beads = &flakyCloseBeads{Fake: f.bd}
	res, err := l.Land(context.Background(), f.work)
	var rec *RecordError
	if !errors.As(err, &rec) || rec.Result.LandedCommit != f.originMain() {
		t.Fatalf("first Land = %v, want a RecordError for the landed %s", err, f.originMain())
	}
	if f.bead().Status == "closed" {
		t.Fatal("the failed close closed the bead")
	}
	res2, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("repair Land: %v", err)
	}
	if res2.LandedCommit != res.LandedCommit || res2.PatchID != res.PatchID || f.originMain() != res.LandedCommit {
		t.Fatalf("repair landed again: %+v vs %+v, origin %s", res2, res, f.originMain())
	}
	b := f.bead()
	if b.Status != "closed" || strings.Count(b.Notes, LandingNoteMarker) != 1 || CountRejections(b.Notes) != 0 {
		t.Errorf("after repair: status=%s notes=%q", b.Status, b.Notes)
	}
	if n := len(f.landingLines()); n != 1 {
		t.Errorf("landings lines = %d, want 1", n)
	}
	if len(f.gate.dirs) != 1 {
		t.Errorf("the repair gated again: %d gate runs", len(f.gate.dirs))
	}
}

// TestLandHeadAlreadyOnTargetNeedsAHuman: the head reached the target by some
// route that left no landing record (an operator push). That is not the
// author's fault, so it is not rework.
func TestLandHeadAlreadyOnTargetNeedsAHuman(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.git.SetRef(t, f.origin, "refs/heads/main", f.work.Head)
	f.base = f.work.Head
	_, err := f.lander().Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectEmpty, LabelNeedsOverseer)
	if rej.Rework || !strings.Contains(rej.Reason, "already reachable") {
		t.Errorf("rejection = %+v", rej)
	}
}

// TestLandCompletesALandingWhoseRecordWasNeverWritten: the merge took on the
// target but the pass never recorded it (the daemon died between the merge and
// the record). The next pass finishes that landing — record written, bead
// closed — instead of reading the head on the target as an operator push and
// sending the bead to a human.
func TestLandCompletesALandingWhoseRecordWasNeverWritten(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	if f.bead().Status == "closed" || len(f.landingLines()) != 0 {
		t.Fatalf("the first pass left a record: status=%s lines=%v", f.bead().Status, f.landingLines())
	}
	if got := f.originMain(); got != merged {
		t.Fatalf("origin/main = %s, want the merge %s", got, merged)
	}

	f.merger.fn = nil
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("the second pass did not finish the landing: %v", err)
	}
	if res.LandedCommit != merged {
		t.Errorf("LandedCommit = %s, want the merge %s", res.LandedCommit, merged)
	}
	if len(f.merger.calls) != 1 {
		t.Errorf("the merger ran %d times, want the one merge", len(f.merger.calls))
	}
	if len(f.gate.dirs) != 1 || len(f.review.calls) != 1 {
		t.Errorf("the second pass gated and reviewed again: %d gate runs, %d reviews", len(f.gate.dirs), len(f.review.calls))
	}
	b := f.bead()
	if b.Status != "closed" || !strings.Contains(b.Notes, LandingNoteMarker+"\nlanded_commit: "+merged) {
		t.Errorf("bead after the finished landing: status=%s notes=%q", b.Status, b.Notes)
	}
	if CountRejections(b.Notes) != 0 {
		t.Errorf("the finished landing carries a rejection:\n%s", b.Notes)
	}
	lines := f.landingLines()
	if len(lines) != 1 {
		t.Fatalf("landings lines = %d, want 1", len(lines))
	}
	// The record says what it does not know rather than reading a gate that
	// never ran here as a failure.
	if !strings.Contains(lines[0], `"om_verdict":"`+VerdictUnrecorded+`"`) || !strings.Contains(lines[0], "not recorded") {
		t.Errorf("landing record = %s", lines[0])
	}
}

// squashRange adds an auto-save commit to the work branch, which is what makes
// mergeWork squash: the range it lands then holds a checkpoint commit.
func (f *landFixture) squashRange(t *testing.T) {
	t.Helper()
	f.work.Head = f.git.Commit(t, f.origin, fixtureBranch, checkpoint.WIPCommitPrefix+" 2026-09-30", map[string]string{"c.txt": "wip\n"})
}

// TestLandRecoversUnrecordedSquashLanding: a range with auto-save commits is
// squash-merged, so the commit the target gets has one parent and never
// contains the head. Its record was never written, and the next pass — whose
// ancestry check cannot see a squash at all — read the identical trees as an
// empty merge and sent the author back to rework a landing that had already
// taken.
func TestLandRecoversUnrecordedSquashLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	merged := recoversUnrecordedSquashLanding(t, f)
	// The fake can answer the premise directly: the target holds a squash of
	// the head, not the head.
	if contains, err := f.git.Open(f.repo).IsAncestor(f.work.Head, merged); err != nil || contains {
		t.Fatalf("the head is reachable from the landed %s (%v); the test proves nothing about a squash", shortSHA(merged), err)
	}
}

// recoversUnrecordedSquashLanding takes a fixture whose range has an
// auto-save commit through a landing that squashes and then loses its record,
// lands the same head again and returns the squashed commit the second pass
// must finish. The unit tier runs it over gitfake; the integration tier over
// real git, whose patch ids are what the recovery matches a squash by.
func recoversUnrecordedSquashLanding(t *testing.T, f *landFixture) string {
	t.Helper()
	l := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	if parents := f.parents(merged); len(parents) != 1 {
		t.Fatalf("landed commit parents = %v, want the squash's single parent", parents)
	}
	if f.bead().Status == "closed" || len(f.landingLines()) != 0 {
		t.Fatalf("the first pass left a record: status=%s lines=%v", f.bead().Status, f.landingLines())
	}

	f.merger.fn = nil
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("the second pass did not finish the squash landing: %v", err)
	}
	if res.LandedCommit != merged {
		t.Errorf("LandedCommit = %s, want the squash %s", res.LandedCommit, merged)
	}
	if len(f.merger.calls) != 1 {
		t.Errorf("the merger ran %d times, want the one merge", len(f.merger.calls))
	}
	if len(f.gate.dirs) != 1 || len(f.review.calls) != 1 {
		t.Errorf("the second pass gated and reviewed again: %d gate runs, %d reviews", len(f.gate.dirs), len(f.review.calls))
	}
	b := f.bead()
	if b.Status != "closed" || !strings.Contains(b.Notes, LandingNoteMarker+"\nlanded_commit: "+merged) {
		t.Errorf("bead after the finished landing: status=%s notes=%q", b.Status, b.Notes)
	}
	if CountRejections(b.Notes) != 0 {
		t.Errorf("the finished landing carries a rejection:\n%s", b.Notes)
	}
	lines := f.landingLines()
	if len(lines) != 1 {
		t.Fatalf("landings lines = %d, want 1", len(lines))
	}
	if !strings.Contains(lines[0], `"om_verdict":"`+VerdictUnrecorded+`"`) {
		t.Errorf("landing record = %s", lines[0])
	}
	return merged
}

// TestLandRecoversUnrecordedSquashLandingUnderALaterLanding: another landing
// reached the target between the unrecorded squash and the retry, so the
// retry's base is no longer tree-identical to the head and nothing rejects
// before the merge: MergeSquash stages nothing, git commit fails, and every
// pass reports an InfraError over a landing that already took.
func TestLandRecoversUnrecordedSquashLandingUnderALaterLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	l := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	f.merger.fn = nil
	f.base = f.pushMain("d.txt", "someone else landed\n")
	if f.git.Tree(f.work.Head)["d.txt"] != "" || f.git.Tree(f.originMain())["d.txt"] == "" {
		t.Fatal("the retry's base is still tree-identical to the head; the test proves nothing")
	}

	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("the second pass did not finish the squash landing: %v", err)
	}
	if res.LandedCommit != merged || f.originMain() != f.base {
		t.Errorf("LandedCommit = %s, origin/main = %s; want the squash %s under the later landing %s",
			res.LandedCommit, f.originMain(), merged, f.base)
	}
	if len(f.merger.calls) != 1 {
		t.Errorf("the merger ran %d times, want the one merge", len(f.merger.calls))
	}
	if b := f.bead(); b.Status != "closed" || CountRejections(b.Notes) != 0 {
		t.Errorf("bead after the finished landing: status=%s notes=%q", b.Status, b.Notes)
	}
	if len(f.landingLines()) != 1 {
		t.Fatalf("landings lines = %d, want 1", len(f.landingLines()))
	}
}

// TestLandRecoversUnrecordedSquashLandingWithNearbyMainEdit: the target edited a
// line within three of the head's hunk between the head's fork point and the
// squash. A patch-id hashes context lines, so the squash's diff (against the
// edited base) and the head's own diff (against the fork point) hash
// differently though they change the same lines, and the recovery read the
// landing as another head's and rejected it with the work on the target.
//
// gitfake merges by path, so a retry's squash conflicts with the target's own
// edit of the file, which is the shape gt-01yt6 recovers from: the squash is
// written onto the edited main by hand rather than by a first pass.
func TestLandRecoversUnrecordedSquashLandingWithNearbyMainEdit(t *testing.T) {
	t.Parallel()
	lines := func(edits map[int]string) string {
		var b strings.Builder
		for i := 1; i <= 30; i++ {
			if s, ok := edits[i]; ok {
				b.WriteString(s)
			} else {
				fmt.Fprintf(&b, "line %d", i)
			}
			b.WriteString("\n")
		}
		return b.String()
	}
	f := newLandFixtureAt(t)
	f.git = gitfake.New()
	f.git.InitBare(t, f.origin)
	seed := f.git.Commit(t, f.origin, "main", "main: seed", map[string]string{"n.txt": lines(nil)})
	f.git.SetRef(t, f.origin, "refs/heads/"+fixtureBranch, seed)
	f.git.Commit(t, f.origin, fixtureBranch, "feat: edit line 20", map[string]string{"n.txt": lines(map[int]string{20: "line 20 by the head"})})
	head := f.git.Commit(t, f.origin, fixtureBranch, checkpoint.WIPCommitPrefix+" 2026-09-30", map[string]string{"c.txt": "wip\n"})
	f.base = f.git.Commit(t, f.origin, "main", "main: edit line 18", map[string]string{"n.txt": lines(map[int]string{18: "line 18 by main"})})
	squash := f.git.Commit(t, f.origin, "main", landMergeMarker(Work{Branch: fixtureBranch, Head: head, Target: "main"})+"cafe1234)",
		map[string]string{"n.txt": lines(map[int]string{18: "line 18 by main", 20: "line 20 by the head"}), "c.txt": "wip\n"})
	f.git.Clone(t, f.origin, f.repo)
	f.ready(head)

	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("the retry did not finish the squash landing: %v", err)
	}
	if res.LandedCommit != squash || len(f.merger.calls) != 0 {
		t.Errorf("LandedCommit = %s after %d merges, want the squash %s found on the target", res.LandedCommit, len(f.merger.calls), squash)
	}
	if b := f.bead(); b.Status != "closed" || CountRejections(b.Notes) != 0 {
		t.Errorf("bead after the finished landing: status=%s notes=%q", b.Status, b.Notes)
	}
	if len(f.landingLines()) != 1 {
		t.Errorf("landings lines = %d, want 1", len(f.landingLines()))
	}
}

// lookupFailsRepo is a Repo whose search of the target for a land merge fails,
// the transient git error completeUnrecordedLanding reports as an InfraError.
type lookupFailsRepo struct {
	Repo
}

func (lookupFailsRepo) FindCommitMatchingSubject(ref, prefix string) (string, error) {
	return "", errors.New("git log: transient failure")
}

// TestLandUnrecordedSquashLookupFailureIsInfraNotRejection: a squash landing
// whose record was lost is retried, and the search of the target for the
// landing fails on a transient git error. The pass cannot tell a landing it
// already made from a head that arrived by another route, so it ends as an
// InfraError the worker retries, never as a rejection that sends the author
// to rework work that landed. The recovery is consulted at three
// dead ends, one per shape the retry's base can take after the lost record,
// and each must end the same way.
func TestLandUnrecordedSquashLookupFailureIsInfraNotRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// later is what another landing does to the target between the lost
		// record and the retry; nil leaves the target at the squash.
		later func(f *landFixture)
	}{
		{name: "identical trees before the merge"},
		{name: "squash under a later landing stages nothing", later: func(f *landFixture) {
			f.base = f.pushMain("d.txt", "someone else landed\n")
		}},
		{name: "squash conflicts with a later landing", later: func(f *landFixture) {
			f.base = f.pushMain("b.txt", "a later landing's b\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.squashRange(t)
			first := f.lander()
			f.merger.fn = func(req MergeRequest) error {
				f.setMain(req.Head)
				return errors.New("the pass ended after the merge, before the record")
			}
			if _, err := first.Land(context.Background(), f.work); err == nil {
				t.Fatal("the first pass returned a landing it never recorded")
			}
			f.merger.fn = nil
			if tc.later != nil {
				tc.later(f)
			}
			before := f.bead()
			labelsBefore := slices.Clone(before.Labels)
			notesBefore := before.Notes

			l := f.lander()
			l.openRepo = func(dir string) Repo { return lookupFailsRepo{Repo: f.git.Open(dir)} }
			_, err := l.Land(context.Background(), f.work)
			var rej *Rejection
			if errors.As(err, &rej) {
				t.Fatalf("Land rejected the retry as %s (rework=%v): %s", rej.Kind, rej.Rework, rej.Reason)
			}
			var infra *InfraError
			if !errors.As(err, &infra) || infra.Stage != "find the landing on the target" {
				t.Fatalf("Land error = %T %v, want an *InfraError at the find-the-landing stage", err, err)
			}
			b := f.bead()
			if beads.HasLabel(b, LabelRework) || !slices.Equal(b.Labels, labelsBefore) || b.Notes != notesBefore {
				t.Errorf("the failed lookup changed the bead: labels %v -> %v, notes:\n%s", labelsBefore, b.Labels, b.Notes)
			}
			if b.Status == "closed" || len(f.landingLines()) != 0 {
				t.Errorf("the failed lookup recorded a landing: status=%s lines=%v", b.Status, f.landingLines())
			}
		})
	}
}

// TestAsInfraError: an error that already is an *InfraError, at any depth of
// wrapping, passes through untouched; any other is wrapped at the stage; nil
// stays nil.
func TestAsInfraError(t *testing.T) {
	t.Parallel()
	infra := &InfraError{Stage: "inner", Err: errors.New("boom")}
	for _, tc := range []struct {
		name      string
		err       error
		wantSame  bool
		wantStage string
	}{
		{name: "infra", err: infra, wantSame: true, wantStage: "inner"},
		{name: "wrapped infra", err: fmt.Errorf("context: %w", infra), wantSame: true, wantStage: "inner"},
		{name: "plain", err: errors.New("plain"), wantStage: "outer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := asInfraError("outer", tc.err)
			if tc.wantSame && got != tc.err {
				t.Errorf("asInfraError changed %v to %v", tc.err, got)
			}
			var ie *InfraError
			if !errors.As(got, &ie) || ie.Stage != tc.wantStage {
				t.Fatalf("asInfraError(%v) = %T %v, want an *InfraError at %q", tc.err, got, got, tc.wantStage)
			}
			if !errors.Is(got, tc.err) {
				t.Errorf("the result lost its cause: %v", got)
			}
		})
	}
	if got := asInfraError("outer", nil); got != nil {
		t.Errorf("asInfraError(nil) = %v, want nil", got)
	}
}

// TestLandRecoversUnrecordedSquashLandingOverAConflictingLaterLanding: another
// landing edited the lines the head's own change wrote, between the unrecorded
// squash and the retry. The retry's squash of the head conflicts with the
// target's later version of those lines, and the pass rejected it as a
// conflict, sending the author to rework work that already landed. The target
// holds a land merge naming this head, so the conflict is the landing meeting
// its own work and the pass finishes it.
func TestLandRecoversUnrecordedSquashLandingOverAConflictingLaterLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	l := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	f.merger.fn = nil
	// The later landing rewrites b.txt, which the head's change added.
	f.base = f.pushMain("b.txt", "a later landing's b\n")
	if f.git.Tree(f.originMain())["b.txt"] == f.git.Tree(f.work.Head)["b.txt"] {
		t.Fatal("the target still carries the head's b.txt; the retry's merge cannot conflict")
	}

	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("the second pass did not finish the squash landing: %v", err)
	}
	if res.LandedCommit != merged || f.originMain() != f.base {
		t.Errorf("LandedCommit = %s, origin/main = %s; want the squash %s under the later landing %s",
			res.LandedCommit, f.originMain(), merged, f.base)
	}
	if len(f.merger.calls) != 1 {
		t.Errorf("the merger ran %d times, want the one merge", len(f.merger.calls))
	}
	if len(f.gate.dirs) != 1 || len(f.review.calls) != 1 {
		t.Errorf("the second pass gated and reviewed again: %d gate runs, %d reviews", len(f.gate.dirs), len(f.review.calls))
	}
	if b := f.bead(); b.Status != "closed" || CountRejections(b.Notes) != 0 {
		t.Errorf("bead after the finished landing: status=%s notes=%q", b.Status, b.Notes)
	}
	if len(f.landingLines()) != 1 {
		t.Fatalf("landings lines = %d, want 1", len(f.landingLines()))
	}
}

// TestLandDeclinesRecoveryOfAConflictWithNoLandMergeForTheHead: a squash of
// the head conflicts with a landing that edited its lines, and the target holds
// no land merge naming this head, so the conflict is the author's to resolve.
// The recovery declines and the pass rejects with rework instead of recording a
// landing.
func TestLandDeclinesRecoveryOfAConflictWithNoLandMergeForTheHead(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	f.base = f.pushMain("b.txt", "main's b\n")

	_, err := f.lander().Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectConflict, LabelRework)
	if len(rej.Conflicting) != 1 || rej.Conflicting[0] != "b.txt" {
		t.Errorf("conflicting = %v, want b.txt", rej.Conflicting)
	}
	if len(f.merger.calls) != 0 || len(f.gate.dirs) != 0 {
		t.Errorf("a declined recovery merged or gated: %d merges, %d gate runs", len(f.merger.calls), len(f.gate.dirs))
	}
}

// TestLandRecoversUnrecordedSquashLandingForkedBeforeItsBase: the branch
// forked before the base the squash merged onto — another landing reached the
// target in between — so the head's own change is not the diff between the two
// tips. The recovery still has to match the landing's patch to that change:
// read off the landing's base instead, the target's own work between the fork
// and the landing is folded in reversed, no patch matches, and every retry
// over a head that already landed fails.
func TestLandRecoversUnrecordedSquashLandingForkedBeforeItsBase(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	f.base = f.pushMain("d.txt", "someone else landed\n")
	if f.git.Tree(f.work.Head)["d.txt"] != "" {
		t.Fatal("the head carries the later landing; the branch did not fork before the base it merges onto")
	}
	merged := recoversUnrecordedSquashLanding(t, f)
	if got := f.parents(merged); len(got) != 1 || got[0] != f.base {
		t.Fatalf("the squash's parents = %v, want the later landing %s it merged onto", got, f.base)
	}
}

// TestLandRefusesAHeadWhoseContentIsOnAMovedTarget: the head's changes reached
// the target by commits of someone else's, no land merge names the head, and
// the target has moved on since, so the two trees differ and the head is not
// an ancestor. Nothing before the merge sees the head as empty; the squash
// stages nothing and its commit fails. That is the head's work already being
// there, a RejectEmpty, and not an InfraError at the merge stage that the
// worker would retry and escalate as a commit problem.
func TestLandRefusesAHeadWhoseContentIsOnAMovedTarget(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	f.pushMain("b.txt", "work\n")
	f.pushMain("c.txt", "wip\n")
	f.base = f.pushMain("d.txt", "someone else landed\n")
	if same, _ := f.git.Open(f.origin).TreesIdentical(f.base, f.work.Head); same {
		t.Fatal("the target's tree is the head's; the identical-trees check would reject, so the test proves nothing")
	}

	_, err := f.lander().Land(context.Background(), f.work)
	var infra *InfraError
	if errors.As(err, &infra) {
		t.Fatalf("Land ended as an InfraError at the %s stage: %v", infra.Stage, err)
	}
	rej := f.assertRejected(t, err, RejectEmpty, LabelRework)
	if !strings.Contains(rej.Reason, "empty merge") || !strings.Contains(rej.Reason, "already there") {
		t.Errorf("reason = %q, want it to name that the head's changes are already on the target", rej.Reason)
	}
}

// TestLandDoesNotFinishALandingWhosePatchIsNotTheHeads: the target carries a
// commit whose subject begins with the land merge's marker for this branch,
// head and target, but which did not merge this head. The marker alone is not
// evidence enough to write a record: the recovery reads the commit's patch
// against the head's own change and declines when they differ, rather than put
// a landing the target never saw on the bead.
func TestLandDoesNotFinishALandingWhosePatchIsNotTheHeads(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.squashRange(t)
	l := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	f.merger.fn = nil
	// A later commit carrying the marker's subject — a second landing of the
	// same branch and target, or an operator's commit — whose patch is not the
	// head's change.
	planted := f.git.Commit(t, f.origin, "main", landMergeMarker(f.work)+shortSHA(f.base)+")",
		map[string]string{"z.txt": "not this head's work\n"})
	if planted == merged {
		t.Fatal("the planted commit is the landing itself; the test proves nothing")
	}

	_, err := f.lander().Land(context.Background(), f.work)
	// The squash of the head stages nothing — the target carries its work —
	// and the marker's commit is not its landing, so the pass ends as an
	// empty merge, never as a record of the planted commit.
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectEmpty {
		t.Fatalf("the second pass = %v, want a RejectEmpty: the marker's commit is not this head's landing", err)
	}
	if b := f.bead(); b.Status == "closed" || strings.Contains(b.Notes, planted) {
		t.Errorf("the pass recorded the planted commit %s as the landing: status=%s notes=%q", shortSHA(planted), b.Status, b.Notes)
	}
	if lines := f.landingLines(); len(lines) != 0 {
		t.Errorf("landings lines = %v, want none", lines)
	}
}

// subjectLookups counts the land merge lookups the landing's search of the
// target makes, so a test can pin that a pass with nothing to recover never
// walks the target's history.
type subjectLookups struct {
	n int
}

// countedRepo is a Repo whose unrecorded-landing lookups are counted.
type countedRepo struct {
	Repo
	s *subjectLookups
}

func (r countedRepo) FindCommitMatchingSubject(ref, prefix string) (string, error) {
	r.s.n++
	return r.Repo.FindCommitMatchingSubject(ref, prefix)
}

// TestLandDoesNotSearchTheTargetForAFreshLanding: a landing with nothing to
// recover reads the target's history zero times. The search is what finishes a
// landing the target already carries, so a pass that carries none — the
// ordinary landing — must not pay for it.
func TestLandDoesNotSearchTheTargetForAFreshLanding(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	moved := f.pushMain("c.txt", "other\n")
	f.base = moved
	lookups := &subjectLookups{}
	l := f.lander()
	l.openRepo = func(dir string) Repo { return countedRepo{Repo: f.git.Open(dir), s: lookups} }
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if lines := f.landingLines(); len(lines) != 1 || f.bead().Status != "closed" {
		t.Fatalf("the fixture's landing left %d landings lines and the bead %s; the test proves nothing", len(lines), f.bead().Status)
	}
	if lookups.n != 0 {
		t.Errorf("a fresh landing searched the target's history %d time(s) for a land merge naming this head", lookups.n)
	}
}

// TestLandFinishesTheUnrecordedLandingARevertQuotes: an operator reverts the
// landing whose record was never written, and the revert's message quotes the
// land merge's subject, so a search of whole commit messages finds the revert
// first. The pass still finishes the merge this lander made: the revert is not
// the landing, and the record names the landing.
func TestLandFinishesTheUnrecordedLandingARevertQuotes(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	var merged string
	f.merger.fn = func(req MergeRequest) error {
		merged = req.Head
		f.setMain(req.Head)
		return errors.New("the pass ended after the merge, before the record")
	}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("the first pass returned a landing it never recorded")
	}
	subject := landMergeMarker(f.work) + shortSHA(f.base) + ")"
	revert := f.git.Commit(f.t, f.origin, "main", "Revert \""+subject+"\"\n\nThis reverts commit "+merged+".", map[string]string{"a.txt": "reverted\n"})
	if got := f.originMain(); got != revert {
		t.Fatalf("origin/main = %s, want the revert %s", got, revert)
	}

	f.merger.fn = nil
	res, err := f.lander().Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("the second pass did not finish the landing: %v", err)
	}
	if res.LandedCommit != merged {
		t.Errorf("LandedCommit = %s, want the merge %s (the revert is %s)", res.LandedCommit, merged, revert)
	}
	if len(f.merger.calls) != 1 {
		t.Errorf("the merger ran %d times, want the one merge", len(f.merger.calls))
	}
	b := f.bead()
	if b.Status != "closed" || !strings.Contains(b.Notes, LandingNoteMarker+"\nlanded_commit: "+merged) {
		t.Errorf("bead after the finished landing: status=%s notes=%q", b.Status, b.Notes)
	}
	if strings.Contains(b.Notes, revert) {
		t.Errorf("the record names the revert as the landing:\n%s", b.Notes)
	}
	if lines := f.landingLines(); len(lines) != 1 {
		t.Fatalf("landings lines = %d, want 1", len(lines))
	}
}

// TestLandRecordsALandingAnotherPushMovedTheTargetPast: the target advanced
// between the merge and the read-back. The commit is in the target's history,
// so the landing is recorded rather than failed.
func TestLandRecordsALandingAnotherPushMovedTheTargetPast(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	var merged string
	var askedTarget func(string) (bool, error)
	f.merger.fn = func(req MergeRequest) error {
		merged, askedTarget = req.Head, req.TargetHasCommit
		f.setMain(req.Head)
		f.pushMain("c.txt", "someone else landed\n")
		return nil
	}
	res, err := l.Land(context.Background(), f.work)
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if res.LandedCommit != merged {
		t.Errorf("LandedCommit = %s, want the merge %s", res.LandedCommit, merged)
	}
	if f.originMain() == merged {
		t.Fatal("the target did not advance; the test proves nothing")
	}
	if askedTarget == nil {
		t.Fatal("the merger got no target check")
	}
	if ok, err := askedTarget(merged); err != nil || !ok {
		t.Errorf("TargetHasCommit(%s) = %v, %v; want true for a commit on the target", merged, ok, err)
	}
	b := f.bead()
	if b.Status != "closed" || !strings.Contains(b.Notes, "landed_commit: "+merged) {
		t.Errorf("bead = status %s, notes %q", b.Status, b.Notes)
	}
	if n := len(f.landingLines()); n != 1 {
		t.Errorf("landings lines = %d, want 1", n)
	}
}

// TestLandUnknownVerdictIsInfra: a reviewer that returns no recognizable
// verdict and no error produced no verdict; it is never read as a rejection.
func TestLandUnknownVerdictIsInfra(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.review.fn = func(string) (Verdict, error) { return Verdict{Verdict: "maybe"}, nil }
	_, err := f.lander().Land(context.Background(), f.work)
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != "review" {
		t.Fatalf("Land error = %T %v, want *InfraError at review", err, err)
	}
	f.assertUntouched(t)
}

// TestLandRejectionLeavesABeadThatChangedHands: someone claimed the bead
// while the gate ran. The rejection is noted, but the bead is not reopened or
// unassigned out from under them.
func TestLandRejectionLeavesABeadThatChangedHands(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult {
		mayor := "mayor"
		if err := f.bd.Update("gt-abc", beads.UpdateOptions{Assignee: &mayor, Force: true}); err != nil {
			t.Error(err)
		}
		return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}}
	}
	_, err := f.lander().Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr == nil {
		t.Fatalf("Land error = %v, want a gate rejection whose reopen was withheld", err)
	}
	b := f.bead()
	if b.Assignee != "mayor" || b.Status == "open" || beads.HasLabel(b, LabelRework) {
		t.Errorf("bead taken from its new holder: status=%s assignee=%q labels=%v", b.Status, b.Assignee, b.Labels)
	}
	if RejectionBlocks(b.Notes) != 1 {
		t.Errorf("rejection not noted: %q", b.Notes)
	}
}

// TestRejectSupersededBead: a refusal whose bead was closed, or changed hands,
// while the gate ran comes back Superseded; an open bead left alone does not.
func TestRejectSupersededBead(t *testing.T) {
	t.Parallel()
	closed, mayor := string(beads.StatusClosed), "mayor"
	for _, tc := range []struct {
		name string
		upd  *beads.UpdateOptions
		want bool
	}{
		{"closed", &beads.UpdateOptions{Status: &closed, Force: true}, true},
		{"reassigned", &beads.UpdateOptions{Assignee: &mayor, Force: true}, true},
		{"open", nil, false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.gate.fn = func(string) GateResult {
				if tc.upd != nil {
					if err := f.bd.Update("gt-abc", *tc.upd); err != nil {
						t.Fatal(err)
					}
				}
				return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}}
			}
			_, err := f.lander().Land(context.Background(), f.work)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Kind != RejectGate {
				t.Fatalf("Land error = %v, want a gate rejection", err)
			}
			if rej.Superseded != tc.want || (rej.RecordErr != nil) != tc.want {
				t.Errorf("Superseded = %v, RecordErr = %v; want Superseded=%v with RecordErr set only then",
					rej.Superseded, rej.RecordErr, tc.want)
			}
		})
	}
}

// TestLandRepeatRejectionUnreadableCommentsIsNotGuessed: telling an interrupted
// block from a requeued one reads the bead's comments, and a read that fails is
// reported on RecordErr rather than read as either answer — the block the bead
// carries is left exactly as it was.
func TestLandRepeatRejectionUnreadableCommentsIsNotGuessed(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	// The shape a pass that wrote its block and died leaves: the block names
	// this head and kind, and the bead still looks pre-rejection.
	block := FormatRejectionNote(RejectionNote{
		Attempt: 1, Kind: string(RejectGate), Reason: "earlier refusal",
		Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
	})
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AppendNotes: block}); err != nil {
		t.Fatalf("seeding the notes: %v", err)
	}
	f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}} }
	l := f.lander()
	l.Beads = &failingBeads{Fake: f.bd, failComments: true}
	_, err := l.Land(context.Background(), f.work)
	var rej *Rejection
	if !errors.As(err, &rej) || rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "comments") {
		t.Fatalf("Land = %T %v, want a rejection whose comment read failed", err, err)
	}
	if got := RejectionBlocks(f.bead().Notes); got != 1 {
		t.Errorf("%d rejection block(s), want the seeded one only", got)
	}
}

// failingBeads fails AppendNotes, Update, Comments, or Show after the first
// call.
type failingBeads struct {
	*beadsfake.Fake
	failNotes    bool
	failUpdate   bool
	failComments bool
	shows        int
	failShow     bool
	// failShowNow fails the first Show too, for a caller whose only read it
	// is: the post-landing queue runs after every other read of the bead.
	failShowNow bool
}

func (b *failingBeads) Comments(id string) ([]beads.Comment, error) {
	if b.failComments {
		return nil, errors.New("dolt: connection refused")
	}
	return b.Fake.Comments(id)
}

func (b *failingBeads) AppendNotes(id, note string) error {
	if b.failNotes {
		return errors.New("database is locked")
	}
	return b.Fake.AppendNotes(id, note)
}

func (b *failingBeads) Update(id string, opts beads.UpdateOptions) error {
	if b.failUpdate {
		return errors.New("database is locked")
	}
	return b.Fake.Update(id, opts)
}

func (b *failingBeads) Show(id string) (*beads.Issue, error) {
	b.shows++
	if b.failShowNow || (b.failShow && b.shows > 1) {
		return nil, errors.New("dolt: connection refused")
	}
	return b.Fake.Show(id)
}

// A rejection whose write failed still reports as a rejection, with the
// failure on RecordErr and in Error(), and leaves the bead ready: the caller
// sees the alarm instead of a clean rejection.
func TestLandRejectionRecordFailuresAreObservable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		b    func(*beadsfake.Fake) Beads
		want string
	}{
		{"note write fails", func(f *beadsfake.Fake) Beads { return &failingBeads{Fake: f, failNotes: true} }, "appending the rejection note"},
		{"re-read fails", func(f *beadsfake.Fake) Beads { return &failingBeads{Fake: f, failShow: true} }, "re-reading the bead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}} }
			l := f.lander()
			l.Beads = tc.b(f.bd)
			_, err := l.Land(context.Background(), f.work)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.RecordErr == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Land error = %v, want a rejection carrying %q", err, tc.want)
			}
			if b := f.bead(); b.Status == "open" || !beads.HasLabel(b, LabelReadyToLand) {
				t.Errorf("bead changed although the rejection write failed: status=%s labels=%v", b.Status, b.Labels)
			}
		})
	}
}

// TestLandRejectionRetryDoesNotBurnAttempts: a rejection whose block was
// written but whose bead update failed is finished on the retry, not recorded
// again. Otherwise each retry appends another block, the count reaches
// MaxReworkAttempts and the bead is escalated having never told the author why.
func TestLandRejectionRetryDoesNotBurnAttempts(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	f.gate.fn = func(string) GateResult { return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 1}}} }
	l := f.lander()
	l.Beads = &failingBeads{Fake: f.bd, failUpdate: true}
	for round := 1; round <= MaxReworkAttempts; round++ {
		_, err := l.Land(context.Background(), f.work)
		var rej *Rejection
		if !errors.As(err, &rej) {
			t.Fatalf("round %d: Land = %T %v, want a rejection", round, err, err)
		}
		if rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "reopening the bead") {
			t.Fatalf("round %d: RecordErr = %v, want the failed reopen", round, rej.RecordErr)
		}
		// The refusal never reached the author, so no round is a new attempt.
		if got := RejectionBlocks(f.bead().Notes); got != 1 {
			t.Fatalf("round %d: %d rejection block(s), want 1", round, got)
		}
	}
	b := f.bead()
	if HasNeedsPerson(b) || !beads.HasLabel(b, LabelReadyToLand) {
		t.Errorf("labels after %d failed records = %v; want the bead still ready and not escalated", MaxReworkAttempts, b.Labels)
	}
	if strings.Contains(b.Notes, "the loop is escalated") {
		t.Errorf("notes claim the loop escalated: %s", b.Notes)
	}
}

// TestStageTimesReportsEveryGateStep: a landing whose gate ran several stages
// says how long each took, beside om.
func TestStageTimesReportsEveryGateStep(t *testing.T) {
	t.Parallel()
	got := stageTimes(GateResult{Steps: []StepResult{
		{Name: "lint", Elapsed: 18 * time.Second},
		{Name: "gate", Elapsed: 92 * time.Second},
		{Name: "test", Elapsed: 12 * time.Second},
	}}, 0, false)
	if !strings.Contains(got, "test 12s") {
		t.Errorf("stageTimes = %q, want every step's wall time", got)
	}
}

// TestStageTimesMarksARetriedOMRun: the stages line carries the retry, so a
// flaky reviewer is visible in daemon.log without reading the error beside it.
func TestStageTimesMarksARetriedOMRun(t *testing.T) {
	t.Parallel()
	got := stageTimes(GateResult{Steps: []StepResult{{Name: "gate", Elapsed: 33 * time.Second}}}, 90*time.Second, true)
	if !strings.Contains(got, "om 1m30s (retried)") {
		t.Errorf("stageTimes = %q, want the retried om stage marked", got)
	}
	if plain := stageTimes(GateResult{}, 90*time.Second, false); strings.Contains(plain, "retried") {
		t.Errorf("stageTimes = %q; an unretried om run must not say retried", plain)
	}
}

// TestStageTimesEndsWithTheHostLoad1: the stages line carries the load its
// stages ran under, so a slow gate is read against its host from daemon.log
// alone; a host that reports no load leaves the old line whole.
func TestStageTimesEndsWithTheHostLoad1(t *testing.T) {
	t.Parallel()
	g := GateResult{Steps: []StepResult{{Name: "gate", Elapsed: 29 * time.Second}}}
	readable := func() (float64, bool) { return 7.44, true }
	unreadable := func() (float64, bool) { return 0, false }

	if got, want := stageTimesUnderLoad(g, 95*time.Second, false, readable), "stages: gate 29s, om 1m35s (load1 7.4)"; got != want {
		t.Errorf("stageTimesUnderLoad = %q, want %q", got, want)
	}
	if got, want := stageTimesUnderLoad(g, 95*time.Second, false, unreadable), "stages: gate 29s, om 1m35s"; got != want {
		t.Errorf("stageTimesUnderLoad = %q, want the line unchanged when the load is unreadable", got)
	}
}

// The creator check, slice 7 of the Forgejo landing design: any write-access
// user can post a commit status, so before it merges, the worker asserts the
// gate status carries no user creator and om / review was posted by the
// landing bot. A status failing either check is escalated, never merged.

// TestForgejoMergerAcceptsACleanCandidate is the check's pass arm: the gate
// status came from the workflow run and om / review from the landing bot, so
// the merge goes through.
func TestForgejoMergerAcceptsACleanCandidate(t *testing.T) {
	t.Parallel()
	client := &fakePulls{}
	if err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove})); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(client.merges) != 1 {
		t.Fatalf("merged %d time(s), want once", len(client.merges))
	}
}

// TestForgejoMergerRefusesAUserPostedGateStatus: a gate status posted by an
// account rather than by the run is a forged gate, so the landing is refused
// and nothing is merged.
func TestForgejoMergerRefusesAUserPostedGateStatus(t *testing.T) {
	t.Parallel()
	client := &fakePulls{combined: &forgejo.CombinedStatus{Statuses: []forgejo.CommitStatus{
		gateStatus(&forgejo.User{Login: "mallory"}),
		reviewStatus(testBotLogin),
	}}}
	err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove}))
	var forged *ForgedStatusError
	if !errors.As(err, &forged) {
		t.Fatalf("Merge error = %T %v, want a *ForgedStatusError", err, err)
	}
	if !strings.Contains(forged.Reason, "mallory") || !strings.Contains(forged.Reason, testGateContext) {
		t.Fatalf("reason %q; want it to name the posting account and the %s context", forged.Reason, testGateContext)
	}
	if len(client.merges) != 0 {
		t.Fatal("a candidate whose gate status a user posted was merged")
	}
	if len(client.created) != 0 {
		t.Fatal("a land pull request was opened for a candidate that failed the creator check")
	}
}

// TestForgejoMergerRefusesAReviewNotFromTheLandingBot: om / review posted by
// any other account is not the review the worker posted, so the merge pinned
// to it is refused.
func TestForgejoMergerRefusesAReviewNotFromTheLandingBot(t *testing.T) {
	t.Parallel()
	client := &fakePulls{combined: &forgejo.CombinedStatus{Statuses: []forgejo.CommitStatus{
		gateStatus(nil),
		reviewStatus("mallory"),
	}}}
	err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove}))
	var forged *ForgedStatusError
	if !errors.As(err, &forged) {
		t.Fatalf("Merge error = %T %v, want a *ForgedStatusError", err, err)
	}
	if !strings.Contains(forged.Reason, "mallory") || !strings.Contains(forged.Reason, testBotLogin) {
		t.Fatalf("reason %q; want it to name the posting account and the landing bot", forged.Reason)
	}
	if len(client.merges) != 0 {
		t.Fatal("a candidate whose review another account posted was merged")
	}
}

// TestForgejoMergerRefusesAReviewWithNoCreator: a review status a workflow run
// posted is not the landing bot's either, so it fails the check rather than
// passing it for want of a creator to compare.
func TestForgejoMergerRefusesAReviewWithNoCreator(t *testing.T) {
	t.Parallel()
	client := &fakePulls{combined: &forgejo.CombinedStatus{Statuses: []forgejo.CommitStatus{
		gateStatus(nil),
		reviewStatus(""),
	}}}
	err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove}))
	var forged *ForgedStatusError
	if !errors.As(err, &forged) {
		t.Fatalf("Merge error = %T %v, want a *ForgedStatusError", err, err)
	}
	if len(client.merges) != 0 {
		t.Fatal("a candidate with no landing bot review was merged")
	}
}

// TestForgejoMergerChecksEveryStatusOfAContext: the workflow's own status does
// not vouch for a user-posted one beside it. Reading only the first status the
// API returns would let a forged one hide behind it.
func TestForgejoMergerChecksEveryStatusOfAContext(t *testing.T) {
	t.Parallel()
	client := &fakePulls{combined: &forgejo.CombinedStatus{Statuses: []forgejo.CommitStatus{
		gateStatus(nil),
		gateStatus(&forgejo.User{Login: "mallory"}),
		reviewStatus(testBotLogin),
	}}}
	err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove}))
	var forged *ForgedStatusError
	if !errors.As(err, &forged) {
		t.Fatalf("Merge error = %T %v, want a *ForgedStatusError", err, err)
	}
	if len(client.merges) != 0 {
		t.Fatal("a user-posted gate status was overlooked because a workflow's status came first")
	}
}

// TestForgejoMergerMissingGateStatusIsInfrastructure: the candidate gate read
// this context as a success moments ago, so its absence now is an anomaly
// rather than a verdict, and the landing is retried rather than rejected or
// merged.
func TestForgejoMergerMissingGateStatusIsInfrastructure(t *testing.T) {
	t.Parallel()
	client := &fakePulls{combined: &forgejo.CombinedStatus{Statuses: []forgejo.CommitStatus{
		reviewStatus(testBotLogin),
	}}}
	err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove}))
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != "read the candidate's statuses" {
		t.Fatalf("Merge error = %T %v, want an *InfraError at the status read", err, err)
	}
	if len(client.merges) != 0 {
		t.Fatal("a candidate with no gate status was merged")
	}
}

// TestForgejoMergerStatusReadFailureIsInfrastructure: a status list the API
// will not return says nothing about the work, so the landing is retried.
func TestForgejoMergerStatusReadFailureIsInfrastructure(t *testing.T) {
	t.Parallel()
	client := &fakePulls{combinedErr: errors.New("connection refused")}
	err := testMerger(client).Merge(context.Background(), mergeRequestForTest(Verdict{Verdict: VerdictApprove}))
	var infra *InfraError
	if !errors.As(err, &infra) {
		t.Fatalf("Merge error = %T %v, want an *InfraError", err, err)
	}
	if len(client.merges) != 0 {
		t.Fatal("a candidate was merged without its statuses being read")
	}
}

// TestLandForgedStatusIsAHumanRejection: the forgery check's failure reaches
// the bead as a rejection no author can rework and no retry lifts, so the
// landing worker escalates it (outRejectedHuman) instead of merging.
func TestLandForgedStatusIsAHumanRejection(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	l := f.lander()
	l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	l.Merger = &fakeMerger{fn: func(MergeRequest) error {
		return &ForgedStatusError{Reason: `the ci / gate (push) status on the candidate abc1234 was posted by user "mallory"`}
	}}

	_, err := l.Land(context.Background(), f.work)
	rej := f.assertRejected(t, err, RejectForgedStatus, LabelNeedsOverseer)
	if !strings.Contains(rej.Reason, "mallory") {
		t.Fatalf("reason %q; want it to name the account that posted the status", rej.Reason)
	}
	if rej.Rework {
		t.Fatal("a forged status was left to the author to rework; only a human can settle it")
	}
}

// TestLandLeftForAPersonGetsNeedsOverseer: a landing a person must settle is
// written with gt:needs-overseer, the first step of every escalation. The swap
// clears the person labels the bead still carries, the old spelling and the
// operator's included, so the bead names one owner.
func TestLandLeftForAPersonGetsNeedsOverseer(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	if err := f.bd.Update(f.work.BeadID, beads.UpdateOptions{AddLabels: []string{LabelNeedsHuman, LabelNeedsOperator}}); err != nil {
		t.Fatal(err)
	}
	l := f.lander()
	l.Candidate = &fakeCandidate{res: CandidateResult{State: CandidatePassed, Context: "ci / gate (push)"}}
	l.Merger = &fakeMerger{fn: func(MergeRequest) error {
		return &ForgedStatusError{Reason: `the ci / gate (push) status was posted by an unknown account`}
	}}

	_, err := l.Land(context.Background(), f.work)
	f.assertRejected(t, err, RejectForgedStatus, LabelNeedsOverseer)
	if b := f.bead(); beads.HasLabel(b, LabelNeedsHuman) || beads.HasLabel(b, LabelNeedsOperator) {
		t.Errorf("labels = %v; the swap left a person label beside %s", b.Labels, LabelNeedsOverseer)
	}
}

// TestLandReworkRepeatHonorsEveryPersonLabel: a bead a person already holds
// has its last refusal block as history, so a repeat of that refusal writes a
// new block instead of completing the old one in place. Every person label
// counts, the overseer-first spellings included.
func TestLandReworkRepeatHonorsEveryPersonLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		label  string
		blocks int
	}{
		{name: "no person label completes the block in place", label: "", blocks: 1},
		{name: "gt:needs-human starts a new block", label: LabelNeedsHuman, blocks: 2},
		{name: "gt:needs-overseer starts a new block", label: LabelNeedsOverseer, blocks: 2},
		{name: "gt:needs-operator starts a new block", label: LabelNeedsOperator, blocks: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			labels := []string{LabelReadyToLand}
			if tc.label != "" {
				labels = append(labels, tc.label)
			}
			f.bd.Seed(beads.Issue{ID: f.work.BeadID, Title: "add b", Status: "hooked", Type: "task",
				Labels: labels, Notes: FormatRejectionNote(RejectionNote{
					Attempt: 1, Kind: string(RejectGate), Reason: "earlier refusal",
					Branch: f.work.Branch, Target: f.work.Target, MR: f.work.BeadID, Head: f.work.Head,
				}) + "\n\n"})
			f.gate.fn = func(string) GateResult {
				return GateResult{Steps: []StepResult{{Name: "test", ExitCode: 2}}}
			}

			_, err := f.lander().Land(context.Background(), f.work)
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Kind != RejectGate || rej.RecordErr != nil {
				t.Fatalf("Land = %T %v, want a recorded gate rejection", err, err)
			}
			if got := RejectionBlocks(f.bead().Notes); got != tc.blocks {
				t.Errorf("%d rejection block(s), want %d:\n%s", got, tc.blocks, f.bead().Notes)
			}
		})
	}
}

// writeCountingBeads counts the writes made on the work bead; each is a Dolt
// commit.
type writeCountingBeads struct {
	*beadsfake.Fake
	notes, updates, closes int
}

func (b *writeCountingBeads) AppendNotes(id, note string) error {
	b.notes++
	return b.Fake.AppendNotes(id, note)
}

func (b *writeCountingBeads) Update(id string, opts beads.UpdateOptions) error {
	b.updates++
	return b.Fake.Update(id, opts)
}

func (b *writeCountingBeads) ForceCloseWithReason(reason string, ids ...string) error {
	b.closes++
	return b.Fake.ForceCloseWithReason(reason, ids...)
}

// TestLandRecordsTheBeadInTwoWrites: a landing writes the LANDING RECORD note
// and the ready label's removal in one update, then the close: two Dolt
// commits on the work bead, with the READY TO LAND write before them making
// three from submission to close.
func TestLandRecordsTheBeadInTwoWrites(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	bd := &writeCountingBeads{Fake: f.bd}
	l := f.lander()
	l.Beads = bd
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("Land: %v", err)
	}
	if bd.notes != 0 || bd.updates != 1 || bd.closes != 1 {
		t.Errorf("writes = %d notes, %d updates, %d closes; want 0, 1, 1", bd.notes, bd.updates, bd.closes)
	}
	b := f.bead()
	if b.Status != "closed" || beads.HasLabel(b, LabelReadyToLand) || strings.Count(b.Notes, LandingNoteMarker) != 1 {
		t.Errorf("after landing: status=%s labels=%v notes=%q", b.Status, b.Labels, b.Notes)
	}
}

// TestLandRepairWritesNoSecondRecord: a pass that finds the record and the
// label change already written (only the close failed) writes just the
// close, not the note again.
func TestLandRepairWritesNoSecondRecord(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	bd := &writeCountingBeads{Fake: f.bd}
	l := f.lander()
	l.Beads = &countingFlaky{flakyCloseBeads: flakyCloseBeads{Fake: f.bd}, count: bd}
	if _, err := l.Land(context.Background(), f.work); err == nil {
		t.Fatal("first Land: want the failed close reported")
	}
	if _, err := l.Land(context.Background(), f.work); err != nil {
		t.Fatalf("repair Land: %v", err)
	}
	if bd.updates != 1 {
		t.Errorf("updates = %d, want 1: the repair pass found the record written and rewrote it", bd.updates)
	}
	if n := strings.Count(f.bead().Notes, LandingNoteMarker); n != 1 {
		t.Errorf("%d landing records after the repair, want 1", n)
	}
}

// countingFlaky fails the first close and counts the updates that reach the
// bead.
type countingFlaky struct {
	flakyCloseBeads
	count *writeCountingBeads
}

func (b *countingFlaky) Update(id string, opts beads.UpdateOptions) error {
	b.count.updates++
	return b.Fake.Update(id, opts)
}

// TestLandingRecordAgent: a landing records the agent its seat ran on, in the
// landings file and in the bead's LANDING RECORD block; a landing with no agent
// — a crew's, which has no seat, or a seat whose agent bead named none — records
// no agent at all rather than an empty line the reader would count as a seat.
func TestLandingRecordAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		worker, agent string
	}{
		{"seat with an agent", "opal", "claude-haiku"},
		{"seat whose agent bead names none", "opal", ""},
		{"crew landing", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			f.work.Worker = tc.worker
			f.work.Agent = tc.agent
			if _, err := f.lander().Land(context.Background(), f.work); err != nil {
				t.Fatalf("Land: %v", err)
			}
			line := f.landingLines()[0]
			var rec LandingRecord
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Agent != tc.agent {
				t.Errorf("landings file agent = %q, want %q:\n%s", rec.Agent, tc.agent, line)
			}
			if got := strings.Contains(line, `"agent"`); got != (tc.agent != "") {
				t.Errorf("landings line has an agent key = %v, want %v: %s", got, tc.agent != "", line)
			}
			bead, err := f.bd.Show("gt-abc")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(bead.Notes, "\nagent:"); got != (tc.agent != "") {
				t.Errorf("LANDING RECORD block has an agent line = %v, want %v:\n%s", got, tc.agent != "", bead.Notes)
			}
			if tc.agent != "" && !strings.Contains(bead.Notes, "\nagent: "+tc.agent) {
				t.Errorf("the bead's LANDING RECORD block carries no %q agent line:\n%s", tc.agent, bead.Notes)
			}
		})
	}
}

// TestPolicyRejectionCountsDescriptionAcceptance: the spec dispatcher leaves
// the acceptance field empty and shapes the criteria as a "## Acceptance"
// section of the description, so that section is where policyRejection must
// count unchecked boxes (the same text CriteriaText hands to om).
func TestPolicyRejectionCountsDescriptionAcceptance(t *testing.T) {
	t.Parallel()
	issue := &beads.Issue{ID: "gt-abc", Title: "add b", Status: "hooked", Type: "task",
		AcceptanceCriteria: "", Description: "## Goal\nx\n\n## Acceptance\n- [ ] x"}
	rej := policyRejection(issue)
	if rej == nil || !rej.Rework || rej.Kind != RejectPolicy || !strings.Contains(rej.Reason, "1 unchecked acceptance criteria") {
		t.Fatalf("policyRejection = %+v, want a Rework policy rejection naming 1 unchecked criterion", rej)
	}
	issue.Description = "## Acceptance\n- [x] x\n\n## Notes\n- [ ] not a criterion"
	if rej := policyRejection(issue); rej != nil {
		t.Errorf("ticked section with an unchecked box in another section: rejection = %+v", rej)
	}
	issue.Description = "## Goal\nno acceptance section"
	if rej := policyRejection(issue); rej != nil {
		t.Errorf("bead with no boxes: rejection = %+v", rej)
	}
}

// TestReviewUsageHookCalledOnceWithRunBounds: the usage hook is told of each om
// review once, after its verdict is final, whatever that verdict is. The bead,
// rig and tree it judged are named, and the window it ran in is the run's own:
// a retried execution error is one review, not two.
func TestReviewUsageHookCalledOnceWithRunBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		review func(f *landFixture)
	}{
		{name: "approve", review: func(f *landFixture) {}},
		{name: "request changes", review: func(f *landFixture) {
			f.review.fn = func(string) (Verdict, error) {
				return Verdict{Verdict: VerdictRequestChanges, Score: 0.4}, nil
			}
		}},
		{name: "retried execution error", review: omFailsThenApprove},
		{name: "no verdict", review: func(f *landFixture) {
			f.review.fn = func(string) (Verdict, error) { return Verdict{}, omError("the backend exited 1") }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			tc.review(f)
			l := f.lander()
			var got []ReviewUsage
			l.UsageSink = func(_ context.Context, u ReviewUsage) { got = append(got, u) }
			// The landing's own result is not what this test asserts: a refused
			// or verdict-less review returns its error, and the hook is the
			// subject here.
			_, _ = l.Land(context.Background(), f.work)
			if len(got) != 1 {
				t.Fatalf("usage hook calls = %d, want 1 for one om review", len(got))
			}
			u := got[0]
			if u.BeadID != "gt-abc" || u.Rig != "gastown" {
				t.Errorf("usage names bead %q rig %q, want gt-abc gastown", u.BeadID, u.Rig)
			}
			if len(f.review.calls) == 0 || u.Dir != f.review.calls[0][0] {
				t.Errorf("usage dir = %q, want the tree om reviewed %v", u.Dir, f.review.calls)
			}
			if u.Start.IsZero() || u.End.Before(u.Start) {
				t.Errorf("usage window [%v, %v] is not a run's bounds", u.Start, u.End)
			}
		})
	}
	t.Run("nil sink lands unchanged", func(t *testing.T) {
		t.Parallel()
		f := newLandFixture(t)
		res, err := f.lander().Land(context.Background(), f.work)
		if err != nil {
			t.Fatalf("Land with no usage sink: %v", err)
		}
		if got := f.originMain(); got != res.LandedCommit {
			t.Errorf("origin/main is %s, want the landed commit %s", got, res.LandedCommit)
		}
	})
}

// TestReviewUsageWindowIsInjectedClock: the window the usage hook is told of is
// read from the landing's clock, not the wall clock. The clock is fixed before
// the review and moved while it runs, so the hook must receive exactly the
// start the review opened with and the end it closed at.
func TestReviewUsageWindowIsInjectedClock(t *testing.T) {
	t.Parallel()
	f := newLandFixture(t)
	start := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	end := start.Add(7 * time.Minute)
	now := start
	f.review.fn = func(string) (Verdict, error) {
		now = end
		return Verdict{Verdict: VerdictApprove, Score: 0.9}, nil
	}
	l := f.lander()
	l.Now = func() time.Time { return now }
	var got []ReviewUsage
	l.UsageSink = func(_ context.Context, u ReviewUsage) { got = append(got, u) }
	// The landing's own result is not asserted here: the hook's window is.
	_, _ = l.Land(context.Background(), f.work)
	if len(got) != 1 {
		t.Fatalf("usage hook calls = %d, want 1", len(got))
	}
	if !got[0].Start.Equal(start) || !got[0].End.Equal(end) {
		t.Errorf("usage window = [%v, %v], want the injected clock's [%v, %v]", got[0].Start, got[0].End, start, end)
	}
}

// flakyNoteBeads refuses its first fails AppendNotes calls as a dropped
// connection does, then writes through; calls counts the attempts.
type flakyNoteBeads struct {
	*beadsfake.Fake
	fails int
	calls int
}

func (b *flakyNoteBeads) AppendNotes(id, note string) error {
	b.calls++
	if b.fails > 0 {
		b.fails--
		return errors.New("dolt: connection refused")
	}
	return b.Fake.AppendNotes(id, note)
}

// TestRejectNoteWriteTriedOnce: the note write is tried once. One that fails is
// left off the bead, logged and reported on the rejection; one that succeeds is
// the only attempt and reports nothing.
func TestRejectNoteWriteTriedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fails  int
		noted  bool
		logged bool
	}{
		{"a note that fails is not written", 1, false, true},
		{"a note that is written is not logged", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l := f.lander()
			b := &flakyNoteBeads{Fake: f.bd, fails: tc.fails}
			l.Beads = b
			var log strings.Builder
			l.Out = &log
			rej := &Rejection{Kind: RejectGate, Rework: true, Reason: "r"}
			if err := l.reject(context.Background(), f.bead(), f.work, rej, nil); err != rej {
				t.Fatalf("reject = %v; want the rejection", err)
			}
			if b.calls != 1 {
				t.Errorf("AppendNotes calls = %d; want one try", b.calls)
			}
			_, noted := ParseRejectionNote(f.bead().Notes)
			if noted != tc.noted || (rej.RecordErr != nil) != !tc.noted {
				t.Errorf("noted = %v, RecordErr = %v; want noted = %v", noted, rej.RecordErr, tc.noted)
			}
			if got := strings.Contains(log.String(), "could not append the rejection note"); got != tc.logged {
				t.Errorf("logged %q; want %v", log.String(), tc.logged)
			}
		})
	}
}

// queueAt is a queue in a directory the queue accepts, or with blocked a queue
// whose directory is a file, so it cannot be made. t.TempDir is 0777
// under the CI runner's open umask, which the queue refuses.
func queueAt(t *testing.T, blocked bool) RecordQueue {
	t.Helper()
	dir := t.TempDir()
	if blocked {
		blocker := filepath.Join(dir, "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return RecordQueue{Path: filepath.Join(blocker, "landing-records.jsonl")}
	}
	//testpolicy:allow no-exec-files — a directory, not a file: its owner search bit lets the queue reach its file
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return RecordQueue{Path: filepath.Join(dir, "landing-records.jsonl")}
}

// TestRejectQueuesTheNote: a note whose one try fails is queued, one that is
// written is not, and a queue that also fails is named.
func TestRejectQueuesTheNote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fails   int
		blocked bool // the queue's directory cannot be made
		queued  int
	}{
		{"a note that fails its one try is queued", 1, false, 1},
		{"a note that is written queues nothing", 0, false, 0},
		{"a note that cannot be queued either names both", 1, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l := f.lander()
			b := &flakyNoteBeads{Fake: f.bd, fails: tc.fails}
			l.Beads = b
			q := queueAt(t, tc.blocked)
			l.Records = &q
			rej := &Rejection{Kind: RejectGate, Rework: true, Reason: "r"}
			if err := l.reject(context.Background(), f.bead(), f.work, rej, nil); err != rej {
				t.Fatalf("reject = %v; want the rejection", err)
			}
			if b.calls != 1 {
				t.Errorf("AppendNotes calls = %d; want one try", b.calls)
			}
			if (rej.RecordErr != nil) != (tc.fails > 0) {
				t.Errorf("RecordErr = %v; want it set = %v", rej.RecordErr, tc.fails > 0)
			}
			if tc.blocked {
				if rej.RecordErr == nil || !strings.Contains(rej.RecordErr.Error(), "queueing it for a later pass failed") {
					t.Errorf("RecordErr = %v; want the failed queue named", rej.RecordErr)
				}
				return
			}
			got, err := q.Pending()
			if err != nil || len(got) != tc.queued {
				t.Fatalf("Pending = %+v, %v; want %d queued", got, err, tc.queued)
			}
			if tc.queued == 1 {
				if n, ok := ParseRejectionNote(got[0].Text); !ok || n.Reason != "r" || n.Head != f.work.Head || got[0].Kind != RecordKindNotes {
					t.Errorf("queued %+v; want the notes block for head %s", got[0], f.work.Head)
				}
			}
		})
	}
}

// TestRecordQueueKeysNotesByTextDigest: a rejection note whose one write fails
// is queued under its head, its kind and a digest of its text, so a second,
// different refusal of one kind on one head is a second entry. The same refusal
// again, with a new gate log or at the next attempt, is still one entry, and an
// entry queued under the old head-and-kind key stays queued beside a new one.
// Each row drives reject, the production call that queues the note.
func TestRecordQueueKeysNotesByTextDigest(t *testing.T) {
	t.Parallel()
	type refusal struct {
		reason  string
		gateLog string
		// lanePrior: the bead already carries a gate block on this lane, so this
		// refusal is the next attempt of the same refusal.
		lanePrior bool
	}
	cases := []struct {
		name     string
		refusals []refusal
		oldKey   bool // an entry under the old "<head> <kind>" key is queued first
		want     int
	}{
		{"the same refusal twice is one entry", []refusal{{reason: "r"}, {reason: "r"}}, false, 1},
		{"a repeat pass with a new gate log is the same refusal", []refusal{{reason: "r", gateLog: "/logs/a-1.log"}, {reason: "r", gateLog: "/logs/a-2.log"}}, false, 1},
		{"the next attempt of the same refusal is the same entry", []refusal{{reason: "r"}, {reason: "r", lanePrior: true}}, false, 1},
		{"a different refusal of the same kind and head is a second entry", []refusal{{reason: "r1"}, {reason: "r2"}}, false, 2},
		{"an old-key entry stays queued beside a new refusal", []refusal{{reason: "r"}}, true, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newLandFixture(t)
			l := f.lander()
			l.Beads = &flakyNoteBeads{Fake: f.bd, fails: len(c.refusals)}
			q := queueAt(t, false)
			l.Records = &q
			oldKey := f.work.Head + " " + string(RejectGate)
			if c.oldKey {
				if err := q.Enqueue(PendingRecord{Bead: f.work.BeadID, Kind: RecordKindNotes, Key: oldKey, Text: "an earlier block"}); err != nil {
					t.Fatal(err)
				}
			}
			prior := FormatRejectionNote(RejectionNote{Attempt: 1, Kind: string(RejectGate), Branch: f.work.Branch, Reason: "earlier"})
			for _, r := range c.refusals {
				issue := *f.bead()
				if r.lanePrior {
					issue.Notes = prior
				}
				rej := &Rejection{Kind: RejectGate, Rework: true, Reason: r.reason, GateLog: r.gateLog}
				if err := l.reject(context.Background(), &issue, f.work, rej, nil); err != rej {
					t.Fatalf("reject(%q) = %v; want the rejection", r.reason, err)
				}
			}
			got, err := q.Pending()
			if err != nil || len(got) != c.want {
				t.Fatalf("Pending = %d record(s), %v; want %d:\n%+v", len(got), err, c.want, got)
			}
			if c.oldKey {
				kept := false
				for _, rec := range got {
					kept = kept || (rec.Key == oldKey && rec.Text == "an earlier block")
				}
				if !kept {
					t.Errorf("the old-key entry %q is gone from the queue: %+v", oldKey, got)
				}
			}
		})
	}
}

// wantStage asserts err is the *InfraError of stage.
func wantStage(t *testing.T, err error, stage string) {
	t.Helper()
	var infra *InfraError
	if !errors.As(err, &infra) || infra.Stage != stage {
		t.Fatalf("error = %T %v, want an *InfraError at %s", err, err, stage)
	}
}
