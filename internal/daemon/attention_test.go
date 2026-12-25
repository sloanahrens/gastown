package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/beads"
	"github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/constants"
	"github.com/steveyegge/gastown/internal/formula"
	"github.com/steveyegge/gastown/internal/intent"
	"github.com/steveyegge/gastown/internal/land"
	"github.com/steveyegge/gastown/internal/landworker"
	"github.com/steveyegge/gastown/internal/slot"
	"github.com/steveyegge/gastown/internal/townhealth"
)

// attentionRig is the one rig every attention test's sources report.
const attentionRig = "gastown"

// attentionFixture is a daemon wired for an attention tick: a temp town, a
// logger a test can read, and source funcs that default to answering nothing.
type attentionFixture struct {
	d    *Daemon
	logs *bytes.Buffer
	now  time.Time
	src  *attentionSources
}

// newAttentionFixture builds the fixture at now. Every source answers an
// empty, healthy town until the test replaces it.
func newAttentionFixture(t *testing.T, now time.Time) *attentionFixture {
	t.Helper()
	town := t.TempDir()
	logs := &bytes.Buffer{}
	d := &Daemon{
		config:       &Config{TownRoot: town},
		logger:       log.New(logs, "", 0),
		clock:        clockwork.NewFakeClockAt(now),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{Reconciler: &config.ReconcilerConfig{Enabled: true}}},
	}
	src := &attentionSources{
		d:           d,
		now:         now,
		landingRigs: func() []string { return []string{attentionRig} },
		redMain:     func(context.Context, string) ([]*beads.Issue, error) { return nil, nil },
		escalations: func(context.Context) ([]*beads.Issue, error) { return nil, nil },
		rework:      func(context.Context, string) ([]*beads.Issue, error) { return nil, nil },
		reworkNote:  func(context.Context, string, string) (string, error) { return "", nil },
		holdRigs:    func() []string { return nil },
		holdBeads:   func(context.Context, string, string) ([]*beads.Issue, error) { return nil, nil },
		holdBead:    func(context.Context, string, string) (*beads.Issue, error) { return nil, nil },
		slots:       func() (slot.Report, error) { return slot.Report{}, nil },
		pidAlive:    func(int) bool { return true },
		bdLatency:   func(context.Context) (time.Duration, error) { return 0, nil },
		refusals:    func() ([]attention.Refusal, error) { return nil, nil },
		refusalBead: func(context.Context, string, string) (*beads.Issue, error) { return nil, nil },
		questions: questionReads{
			list:     func(context.Context) ([]*beads.Issue, error) { return nil, nil },
			comments: func(context.Context, string) ([]beads.Comment, error) { return nil, nil },
		},

		landingState:  func(string) landingState { return landingState{} },
		readyToLand:   func(context.Context, string) (readyQueue, error) { return readyQueue{}, nil },
		tierSweep:     func(string) (tierSweepState, error) { return tierSweepState{}, nil },
		tierSweepRigs: func() []string { return nil },
		seats:         func() ([]townhealth.Seat, error) { return nil, nil },
		seatWork:      func(string, string) (bool, error) { return false, nil },
		remoteTip:     func(string) (string, error) { return "", nil },
		landedCommit:  func(string, string) (bool, error) { return false, nil },
		commitInfo:    func(string, string) (string, string) { return "", "" },
		tips:          &directPushTips{},
		riskLandings:  func(string, time.Time) ([]land.LandingRecord, error) { return nil, nil },
		riskIssue:     func(context.Context, string, string) (*beads.Issue, error) { return &beads.Issue{}, nil },

		host:           healthyHost(),
		reworkNotes:    map[string]reworkNote{},
		escalationBead: func(context.Context, string) (*beads.Issue, error) { return nil, nil },
		// A temp town has no formulas directory, which the real plan reads as every formula to install; answer an empty plan so ticks raise nothing (gt-u661sv).
		formulasStalePlan: func(string) (*formula.SyncPlan, error) { return &formula.SyncPlan{}, nil },
	}
	return &attentionFixture{d: d, logs: logs, now: now, src: src}
}

// tick runs one attention tick at at, reconciling against the queue on disk
// exactly the way the daemon does, and returns the state it left there.
func (f *attentionFixture) tick(t *testing.T, at time.Time) attention.State {
	t.Helper()
	prev, err := attention.ReadState(f.d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	acks, err := attention.ReadAcks(f.d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	f.src.now = at
	f.d.attentionTick(context.Background(), f.src, prev, acks, at)
	st, err := attention.ReadState(f.d.config.TownRoot)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// tickFrom runs one tick against prev, the state the daemon carries in memory
// across heartbeats, and returns the state it hands back for the next one.
// tick reads prev back from state.json instead, which is what a daemon
// restarting does.
func (f *attentionFixture) tickFrom(t *testing.T, prev attention.State, at time.Time) attention.State {
	t.Helper()
	acks, err := attention.ReadAcks(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("ReadAcks: %v", err)
	}
	f.src.now = at
	return f.d.attentionTick(context.Background(), f.src, prev, acks, at)
}

// events returns what events.jsonl holds.
func (f *attentionFixture) events(t *testing.T) []attention.Event {
	t.Helper()
	events, err := attention.ReadEvents(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	return events
}

// collect runs one collector from the fixture's sources.
func (f *attentionFixture) collect(t *testing.T, c func(context.Context) ([]attention.Item, error)) []attention.Item {
	t.Helper()
	items, err := c(context.Background())
	if err != nil {
		t.Fatalf("collector: %v", err)
	}
	return items
}

// itemByKey is the named item, or a test failure.
func itemByKey(t *testing.T, st attention.State, key string) attention.Item {
	t.Helper()
	it, ok := attention.Find(st, key)
	if !ok {
		t.Fatalf("no item %q in %+v", key, st.Items)
	}
	return it
}

func TestAttentionCollector_RedMain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.redMain = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{
			ID: "gt-red", Status: "open",
			Title: landworker.RedMainTitle(attentionRig, "internal/cmd"),
		}}, nil
	}

	items := f.collect(t, f.src.collectRedMain)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one per open red-main bead", items)
	}
	got := items[0]
	if got.Key != "red-main:gastown:internal/cmd" || got.Kind != attention.KindRedMain ||
		got.Rig != attentionRig || got.Bead != "gt-red" {
		t.Errorf("item = %+v, want the rig and the package in the key", got)
	}

	// The bead closing is the clear: the read lists open beads, so a closed
	// one is not observed and the item drops.
	f.src.redMain = func(context.Context, string) ([]*beads.Issue, error) { return nil, nil }
	if items := f.collect(t, f.src.collectRedMain); len(items) != 0 {
		t.Errorf("items = %+v, want none once the bead closes", items)
	}
}

func TestAttentionCollector_Escalation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "hq-9", Title: "dolt is wedged"}}, nil
	}

	items := f.collect(t, f.src.collectEscalations)
	if len(items) != 1 || items[0].Key != "esc:hq-9" || items[0].Bead != "hq-9" ||
		items[0].Kind != attention.KindEscalation || items[0].Summary != "dolt is wedged" {
		t.Fatalf("items = %+v, want one escalation item naming hq-9", items)
	}

	f.src.escalations = func(context.Context) ([]*beads.Issue, error) { return nil, nil }
	if items := f.collect(t, f.src.collectEscalations); len(items) != 0 {
		t.Errorf("items = %+v, want none with no open escalation", items)
	}
}

// An escalation whose record names a related bead names that bead's assignee,
// so an item about owned work reads as waiting on its owner.
func TestAttentionCollector_EscalationNamesRelatedBeadOwner(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{
			ID: "hq-9", Title: "gt-abc: gate red",
			Description: "severity: high\nrelated_bead: gt-abc\n",
		}}, nil
	}
	var read string
	f.src.escalationBead = func(_ context.Context, id string) (*beads.Issue, error) {
		read = id
		return &beads.Issue{ID: id, Assignee: " dipper "}, nil
	}

	items := f.collect(t, f.src.collectEscalations)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want the one escalation", items)
	}
	got := items[0]
	if read != "gt-abc" {
		t.Errorf("read %q, want the record's related_bead", read)
	}
	if got.Owner != "dipper" || got.WaitingOn != "escalated, owned by dipper" {
		t.Errorf("item owner %q waiting %q, want dipper and escalated, owned by dipper", got.Owner, got.WaitingOn)
	}
	if got.Key != "esc:hq-9" || got.Kind != attention.KindEscalation ||
		got.Severity != attention.SeverityHigh || got.Summary != "gt-abc: gate red" {
		t.Errorf("item = %+v, want key, kind, severity and summary unchanged", got)
	}
}

// An escalation with no related bead, or whose bead nobody owns, names no owner
// and no waiting-on line, so it reads as needing a person.
func TestAttentionCollector_EscalationWithoutOwnedBead(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		description string
		bead        *beads.Issue
	}{
		{name: "no related bead", description: "severity: high\n"},
		{name: "related bead unowned", description: "severity: high\nrelated_bead: gt-abc\n", bead: &beads.Issue{ID: "gt-abc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))
			f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
				return []*beads.Issue{{ID: "hq-9", Title: "dolt is wedged", Description: tc.description}}, nil
			}
			f.src.escalationBead = func(context.Context, string) (*beads.Issue, error) { return tc.bead, nil }

			items := f.collect(t, f.src.collectEscalations)
			if len(items) != 1 {
				t.Fatalf("items = %+v, want the one escalation", items)
			}
			got := items[0]
			if got.Owner != "" || got.WaitingOn != "" {
				t.Errorf("item owner %q waiting %q, want neither", got.Owner, got.WaitingOn)
			}
			if class := attention.Classify(got); class != attention.ClassAct {
				t.Errorf("classifies as %s, want act", class)
			}
		})
	}
}

// The owner line is the extra; the escalation itself is the alarm, so a failed
// read of its bead still raises the item.
func TestAttentionCollector_EscalationKeptWhenRelatedBeadReadFails(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{
			ID: "hq-9", Title: "gt-abc: gate red",
			Description: "severity: high\nrelated_bead: gt-abc\n",
		}}, nil
	}
	f.src.escalationBead = func(context.Context, string) (*beads.Issue, error) {
		return nil, errors.New("bd show: connection refused")
	}

	items := f.collect(t, f.src.collectEscalations)
	if len(items) != 1 || items[0].Key != "esc:hq-9" {
		t.Fatalf("items = %+v, want the escalation raised despite the failed bead read", items)
	}
	if items[0].Owner != "" || items[0].WaitingOn != "" {
		t.Errorf("item owner %q waiting %q, want neither", items[0].Owner, items[0].WaitingOn)
	}
	// The lost read is said out loud: an ownerless escalation must not hide a
	// store or routing fault (gt-sbaqz).
	if got, want := f.logs.String(), "attention: escalation hq-9: reading related bead gt-abc: bd show: connection refused\n"; got != want {
		t.Errorf("log = %q, want %q", got, want)
	}
}

// related_bead is author-written text that ends up as a bd argument, so a value
// not shaped like a bead ID is refused before the read: a leading '-' would
// parse as a bd flag, and a sentence would look like a bead that is missing.
func TestAttentionCollector_EscalationRefusesANonBeadRelatedValue(t *testing.T) {
	t.Parallel()
	cases := []string{"--help", "-x", "gt abc", "gt-abc --status=closed", "notes: gt-abc"}
	for _, related := range cases {
		t.Run(related, func(t *testing.T) {
			t.Parallel()
			f := newAttentionFixture(t, time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))
			f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
				return []*beads.Issue{{
					ID: "hq-9", Title: "gt-abc: gate red",
					Description: "severity: high\nrelated_bead: " + related + "\n",
				}}, nil
			}
			var read []string
			f.src.escalationBead = func(_ context.Context, id string) (*beads.Issue, error) {
				read = append(read, id)
				return &beads.Issue{ID: id, Assignee: "dipper"}, nil
			}

			items := f.collect(t, f.src.collectEscalations)
			if len(read) != 0 {
				t.Errorf("read %v, want no read of a value that is not a bead ID", read)
			}
			if len(items) != 1 || items[0].Key != "esc:hq-9" {
				t.Fatalf("items = %+v, want the escalation raised", items)
			}
			if items[0].Owner != "" || items[0].WaitingOn != "" {
				t.Errorf("item owner %q waiting %q, want neither", items[0].Owner, items[0].WaitingOn)
			}
			if !strings.Contains(f.logs.String(), "is not a bead ID, not read") {
				t.Errorf("log = %q, want the refused value named", f.logs.String())
			}
		})
	}
}

// writeAttentionTicks drives n attention ticks through the production entry
// point, which is what carries the between-tick cache (gt-l7wyt).
func (f *attentionFixture) writeAttentionTicks(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		f.d.writeAttentionWith(2*time.Second, func(time.Time) *attentionSources { return f.src })
	}
}

// A refused related value holds on every pass, and the line describing it is
// said once: a tick that changed nothing already says so with its queue, and a
// line per pass buries the transition lines beside it (gt-l7wyt).
func TestWriteAttentionEscalationRefusalIsSaidOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	related := "--help"
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{
			ID: "hq-9", Title: "gt-abc: gate red",
			Description: "severity: high\nrelated_bead: " + related + "\n",
		}}, nil
	}

	f.writeAttentionTicks(t, 2)
	if got := strings.Count(f.logs.String(), "related_bead \"--help\" is not a bead ID"); got != 1 {
		t.Errorf("refusal logged %d times, want once: log = %q", got, f.logs.String())
	}

	// The escalation's text changes to another refused value: that is news.
	related = "-x"
	f.writeAttentionTicks(t, 1)
	if got := strings.Count(f.logs.String(), "related_bead \"-x\" is not a bead ID"); got != 1 {
		t.Errorf("a newly refused value logged %d times, want once: log = %q", got, f.logs.String())
	}

	// The alarm itself still repeats: only its line is said once.
	st, err := attention.ReadState(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	itemByKey(t, st, "esc:hq-9")
}

// A failed read of an escalation's related bead is said when it starts, and
// said again after the read recovers and fails anew (gt-l7wyt).
func TestWriteAttentionEscalationFailedReadIsSaidOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{
			ID: "hq-9", Title: "gt-abc: gate red",
			Description: "severity: high\nrelated_bead: gt-abc\n",
		}}, nil
	}
	failing := true
	f.src.escalationBead = func(context.Context, string) (*beads.Issue, error) {
		if failing {
			return nil, errors.New("bd show: connection refused")
		}
		return &beads.Issue{ID: "gt-abc", Assignee: "dipper"}, nil
	}
	const line = "reading related bead gt-abc: bd show: connection refused"

	f.writeAttentionTicks(t, 2)
	if got := strings.Count(f.logs.String(), line); got != 1 {
		t.Errorf("failed read logged %d times, want once: log = %q", got, f.logs.String())
	}

	// The read answers, then fails again: the second run of failures is a new
	// fault for the operator to see.
	failing = false
	f.writeAttentionTicks(t, 1)
	failing = true
	f.writeAttentionTicks(t, 1)
	if got := strings.Count(f.logs.String(), line); got != 2 {
		t.Errorf("failed read after recovering logged %d times in all, want twice: log = %q", got, f.logs.String())
	}
}

// The production escalationBead closure routes the read by the related bead's
// prefix: the bead lives in its rig's database, not the town's, and a prefix no
// route names opens no read at all.
func TestAttentionSources_EscalationBeadReadsTheBeadsOwnRig(t *testing.T) {
	t.Parallel()
	townRoot, rigBeads := routedTown(t)
	bd := newWorkBD(t)
	bd.onlyIn = rigBeads
	bd.seed("gt-abc", "open", time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))
	d := &Daemon{
		config:         &Config{TownRoot: townRoot},
		logger:         log.New(io.Discard, "", 0),
		openWorkBeads:  bd.open,
		execCmd:        bd.run,
		forgejoBaseURL: noForgejo,
	}
	src := d.attentionSources(time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))

	is, err := src.escalationBead(context.Background(), "gt-abc")
	if err != nil {
		t.Fatalf("escalationBead(gt-abc): %v", err)
	}
	if is == nil || is.ID != "gt-abc" {
		t.Fatalf("escalationBead(gt-abc) = %+v, want the bead from the gt- rig's database", is)
	}
	if got, want := bd.calls(t), "show gt-abc"; got != want {
		t.Errorf("reads = %q, want %q", got, want)
	}

	opened := len(bd.envs)
	if is, err := src.escalationBead(context.Background(), "zzz-abc"); err != nil || is != nil {
		t.Errorf("escalationBead(zzz-abc) = %+v, %v; want no bead and no error", is, err)
	}
	if len(bd.envs) != opened {
		t.Errorf("opened %d reads, want none for a prefix no route names", len(bd.envs)-opened)
	}
}

// A landing left for a person is a rework item whichever person label holds it,
// so the attention queue shows it (gt-zjel5).
func TestAttentionSources_ReworkReadsEveryPersonLabel(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	bd := &labelBeads{issuesByLabel: map[string][]*beads.Issue{
		land.LabelRework:        {{ID: "gt-rework", Status: "open"}},
		land.LabelNeedsHuman:    {{ID: "gt-human", Status: "open"}},
		land.LabelNeedsOverseer: {{ID: "gt-overseer", Status: "open"}},
		land.LabelNeedsOperator: {{ID: "gt-operator", Status: "open"}},
	}}
	d := &Daemon{
		config:         &Config{TownRoot: t.TempDir()},
		logger:         log.New(io.Discard, "", 0),
		openWorkBeads:  bd.open,
		forgejoBaseURL: noForgejo,
	}
	issues, err := d.attentionSources(now).rework(context.Background(), attentionRig)
	if err != nil {
		t.Fatalf("rework: %v", err)
	}
	got := map[string]bool{}
	for _, is := range issues {
		got[is.ID] = true
	}
	for _, id := range []string{"gt-rework", "gt-human", "gt-overseer", "gt-operator"} {
		if !got[id] {
			t.Errorf("rework collector missed %s; got %d issues", id, len(issues))
		}
	}
}

// reworkNotes builds a bead's notes with n MERGE REJECTION blocks.
func reworkNotes(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString(land.FormatRejectionNote(land.RejectionNote{
			Attempt: i, Kind: "gate", Reason: "make test exit 2",
			Branch: "polecat/x/gt-r", Target: "main", MR: "gt-r", Head: "abc123",
		}))
		b.WriteString("\n")
	}
	return b.String()
}

// reviewRejection is one om review rejection block, the kind a landing review
// writes, carrying the findings om raised.
func reviewRejection(attempt int, findings ...land.Finding) string {
	return land.FormatRejectionNote(land.RejectionNote{
		Attempt: attempt, Kind: string(land.RejectReview), Reason: "om requested changes",
		Branch: "polecat/x/gt-r", Target: "main", MR: "gt-r", Head: "abc123",
		Findings: findings,
	}) + "\n"
}

func TestAttentionCollector_ReviewRejected(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	major := land.Finding{ID: "f1", Severity: "major", Path: "internal/x.go", Line: 12, Title: "nil map write in lander"}
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-first", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Assignee: "gastown/polecats/furiosa", Notes: reviewRejection(1, major)},
			// A gate refusal is not an om review rejection.
			{ID: "gt-gate", Status: "open", UpdatedAt: "t2", CreatedBy: "town/crew/dipper", Notes: reworkNotes(1)},
			// A closed bead is no longer actionable.
			{ID: "gt-closed", Status: "closed", UpdatedAt: "t3", CreatedBy: "town/crew/dipper", Notes: reviewRejection(1, major)},
		}, nil
	}

	items := f.collect(t, f.src.collectReviewRejected)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want only the first review rejection of gt-first", items)
	}
	it := items[0]
	if it.Key != "review-rejected:gt-first:1" || it.Kind != attention.KindReviewRejected {
		t.Errorf("item key %q kind %q, want review-rejected:gt-first:1 and review-rejected", it.Key, it.Kind)
	}
	if it.Owner != "dipper" {
		t.Errorf("item owner %q, want dipper", it.Owner)
	}
	for _, want := range []string{"gt-first", "count 1", "owner dipper", "nil map write in lander"} {
		if !strings.Contains(it.Summary, want) {
			t.Errorf("summary %q lacks %q", it.Summary, want)
		}
	}
}

// TestAttentionTickRaisesReviewRejected runs the whole collector set, so the
// review-rejection collector is registered and its item reaches the queue.
func TestAttentionTickRaisesReviewRejected(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	major := land.Finding{ID: "f1", Severity: "major", Path: "internal/x.go", Line: 12, Title: "nil map write in lander"}
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: reviewRejection(1, major)},
		}, nil
	}

	st := f.tick(t, now)
	var raised []attention.Item
	for _, it := range st.Items {
		if it.Kind == attention.KindReviewRejected {
			raised = append(raised, it)
		}
	}
	if len(raised) != 1 || raised[0].Key != "review-rejected:gt-r:1" {
		t.Fatalf("queue holds %+v, want one review-rejected item gt-r:1", raised)
	}
}

// TestAttentionTick_ReviewRejectedAckSurvivesReworkSeat: a re-slung bead on no
// list keeps its acked review-rejected item while it is hooked and its notes
// hold the rejection, and a closed bead clears it (gt-fkd7jx).
func TestAttentionTick_ReviewRejectedAckSurvivesReworkSeat(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	const key = "review-rejected:gt-r:1"
	major := land.Finding{ID: "f1", Severity: "major", Path: "internal/x.go", Line: 12, Title: "nil map write in lander"}
	notes := reviewRejection(1, major)
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: notes},
		}, nil
	}
	if _, ok := attention.Find(f.tick(t, now), key); !ok {
		t.Fatalf("first tick lacks %s", key)
	}
	if err := attention.Acknowledge(f.d.config.TownRoot, key, now); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}

	// The bead is re-slung: every list is empty and only the held read answers,
	// hooked with no labels.
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) { return nil, nil }
	f.src.submitted = func(context.Context, string) ([]*beads.Issue, error) { return nil, nil }
	held := func(status beads.IssueStatus) func(context.Context, string, string) (*beads.Issue, error) {
		return func(_ context.Context, _ string, id string) (*beads.Issue, error) {
			return &beads.Issue{ID: id, Status: string(status), UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: notes}, nil
		}
	}
	f.src.holdBead = held(beads.IssueStatusHooked)
	st := f.tick(t, now.Add(time.Minute))
	kept, ok := attention.Find(st, key)
	if !ok || kept.AckedAt == nil {
		t.Fatalf("second tick = %+v, want %s kept and acked", st.Items, key)
	}
	if got := f.events(t); len(got) != 1 || got[0].Key != key || got[0].State != attention.EventNew {
		t.Errorf("events = %+v, want only the first pass's raised event for %s", got, key)
	}

	// The bead closes: the held read no longer keeps the item.
	f.src.holdBead = held("closed")
	if _, ok := attention.Find(f.tick(t, now.Add(2*time.Minute)), key); ok {
		t.Errorf("third tick still holds %s after the bead closed", key)
	}
	if got := f.events(t); len(got) != 2 || got[1].Key != key || got[1].State != attention.EventCleared {
		t.Errorf("events = %+v, want a cleared event for %s after the raised one", got, key)
	}
}

func TestAttentionCollector_ReviewRejectedOwnerUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	major := land.Finding{ID: "f1", Severity: "major", Path: "internal/x.go", Line: 12, Title: "nil map write in lander"}
	cases := []struct {
		name      string
		createdBy string
		assignee  string
	}{
		{name: "created by the overseer", createdBy: "town/crew/overseer"},
		{name: "created by a polecat", createdBy: "gastown/polecats/furiosa"},
		{name: "assigned to a polecat", assignee: "gastown/polecats/furiosa"},
		{name: "no actor at all"},
	}
	for _, c := range cases {
		f := newAttentionFixture(t, now)
		f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
			return []*beads.Issue{
				{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: c.createdBy, Assignee: c.assignee, Notes: reviewRejection(1, major)},
			}, nil
		}
		items := f.collect(t, f.src.collectReviewRejected)
		if len(items) != 1 {
			t.Fatalf("%s: items = %+v, want one review rejection", c.name, items)
		}
		if items[0].Owner != "" || !strings.Contains(items[0].Summary, "owner unknown") {
			t.Errorf("%s: owner %q summary %q, want no owner and owner unknown", c.name, items[0].Owner, items[0].Summary)
		}
	}
}

func TestAttentionCollector_ReviewRejectedKeyPerRejection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	major := land.Finding{ID: "f1", Severity: "major", Path: "internal/x.go", Line: 12, Title: "nil map write in lander"}
	first := reviewRejection(1, major)
	second := first + reviewRejection(2, major)
	notes := first
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: notes},
		}, nil
	}

	keyOf := func() string {
		items := f.collect(t, f.src.collectReviewRejected)
		if len(items) != 1 {
			t.Fatalf("items = %+v, want one review rejection", items)
		}
		return items[0].Key
	}
	firstKey := keyOf()
	if again := keyOf(); again != firstKey {
		t.Errorf("the same rejection raised key %q then %q, want one key", firstKey, again)
	}
	notes = second
	if next := keyOf(); next == firstKey || next != "review-rejected:gt-r:2" {
		t.Errorf("a second rejection raised key %q, want a new key review-rejected:gt-r:2", next)
	}
}

// TestAttentionCollector_ReviewRejectedSubmitted: a bead only submitted is
// raised, a bead both sources list is raised once, a clean one is not, and a
// nil submitted source is empty.
func TestAttentionCollector_ReviewRejectedSubmitted(t *testing.T) {
	t.Parallel()
	rejected := func(id string) []*beads.Issue {
		return []*beads.Issue{{ID: id, Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: reviewRejection(1)}}
	}
	cases := []struct {
		name         string
		rework       []*beads.Issue
		submitted    []*beads.Issue
		nilSubmitted bool
		want         string
	}{
		{name: "a bead only submitted", submitted: rejected("gt-s"), want: "review-rejected:gt-s:1"},
		{name: "a bead both sources list", rework: rejected("gt-b"), submitted: rejected("gt-b"), want: "review-rejected:gt-b:1"},
		{name: "a ready-to-land bead without a rejection", submitted: []*beads.Issue{{ID: "gt-ok", Status: "open", UpdatedAt: "t1"}}},
		{name: "a nil submitted source", rework: rejected("gt-r"), nilSubmitted: true, want: "review-rejected:gt-r:1"},
	}
	for _, c := range cases {
		f := newAttentionFixture(t, time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC))
		f.src.rework = func(context.Context, string) ([]*beads.Issue, error) { return c.rework, nil }
		if !c.nilSubmitted {
			f.src.submitted = func(context.Context, string) ([]*beads.Issue, error) { return c.submitted, nil }
		}
		var keys []string
		for _, it := range f.collect(t, f.src.collectReviewRejected) {
			keys = append(keys, it.Key)
		}
		if got := strings.Join(keys, ","); got != c.want {
			t.Errorf("%s: keys %q, want exactly %q", c.name, got, c.want)
		}
	}
}

// TestAttentionCollector_ReviewRejectedSubmittedReadFailure: a failed submitted
// read returns its error wrapped with the rig.
func TestAttentionCollector_ReviewRejectedSubmittedReadFailure(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC))
	readErr := errors.New("bd list failed")
	f.src.submitted = func(context.Context, string) ([]*beads.Issue, error) { return nil, readErr }
	if _, err := f.src.collectReviewRejected(context.Background()); !errors.Is(err, readErr) || !strings.Contains(err.Error(), attentionRig) {
		t.Errorf("err %v, want the submitted read error wrapped with rig %s", err, attentionRig)
	}
}

// The production submitted closure reads the ready-to-land label once (gt-hobj1z).
func TestAttentionSources_SubmittedReadsReadyToLand(t *testing.T) {
	t.Parallel()
	bd := &labelBeads{issuesByLabel: map[string][]*beads.Issue{land.LabelReadyToLand: {{ID: "gt-ready", Status: "open"}}}}
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), openWorkBeads: bd.open, forgejoBaseURL: noForgejo}
	issues, err := d.attentionSources(time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)).submitted(context.Background(), attentionRig)
	if err != nil || len(issues) != 1 || len(bd.reads) != 1 || bd.reads[0].label != land.LabelReadyToLand {
		t.Fatalf("submitted = %v, %v after reads %+v; want the ready-to-land bead from one read", issues, err, bd.reads)
	}
}

// A canceled context refuses the production submitted closure before any read.
func TestAttentionSources_SubmittedRefusesCanceledContext(t *testing.T) {
	t.Parallel()
	bd := &labelBeads{}
	d := &Daemon{config: &Config{TownRoot: t.TempDir()}, logger: log.New(io.Discard, "", 0), openWorkBeads: bd.open, forgejoBaseURL: noForgejo}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.attentionSources(time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)).submitted(ctx, attentionRig); !errors.Is(err, context.Canceled) || len(bd.reads) != 0 {
		t.Errorf("submitted = %v after %d reads; want context.Canceled and no read", err, len(bd.reads))
	}
}

func TestAttentionCollector_ReviewRejectedTitle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	major := land.Finding{ID: "f1", Severity: "major", Path: "a.go", Line: 1, Title: "major title"}
	critical := land.Finding{ID: "f2", Severity: "critical", Path: "b.go", Line: 2, Title: "critical title"}
	minor := land.Finding{ID: "f3", Severity: "minor", Path: "c.go", Line: 3, Title: "minor title"}
	cases := []struct {
		name     string
		findings []land.Finding
		want     string
	}{
		{name: "the major finding is named", findings: []land.Finding{minor, major}, want: "major title"},
		{name: "a critical finding is named when there is no major", findings: []land.Finding{minor, critical}, want: "critical title"},
		{name: "a minor-only refusal names no title", findings: []land.Finding{minor}, want: ""},
	}
	for _, c := range cases {
		f := newAttentionFixture(t, now)
		f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
			return []*beads.Issue{
				{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: reviewRejection(1, c.findings...)},
			}, nil
		}
		items := f.collect(t, f.src.collectReviewRejected)
		if len(items) != 1 {
			t.Fatalf("%s: items = %+v, want one review rejection", c.name, items)
		}
		if c.want == "" {
			if strings.Contains(items[0].Summary, ": ") {
				t.Errorf("%s: summary %q names a title, want none", c.name, items[0].Summary)
			}
			continue
		}
		if !strings.HasSuffix(items[0].Summary, ": "+c.want) {
			t.Errorf("%s: summary %q, want it to end with %q", c.name, items[0].Summary, c.want)
		}
	}
}

// TestAttentionCollector_ReviewRejectedTitleOneLine: a title is bead text, so
// the summary keeps it to one line: a carriage return or tab inside it is read
// as a space.
func TestAttentionCollector_ReviewRejectedTitleOneLine(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	major := land.Finding{ID: "f1", Severity: "major", Path: "internal/x.go", Line: 12, Title: "nil map write in lander"}
	notes := strings.Replace(reviewRejection(1, major), "nil map write in lander", "nil map\rwrite\tin lander", 1)
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper", Notes: notes},
		}, nil
	}

	items := f.collect(t, f.src.collectReviewRejected)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one review rejection", items)
	}
	if strings.ContainsAny(items[0].Summary, "\r\t") {
		t.Errorf("summary %q holds a carriage return or tab, want one line", items[0].Summary)
	}
	if !strings.HasSuffix(items[0].Summary, ": nil map write in lander") {
		t.Errorf("summary %q, want it to end with the title on one line", items[0].Summary)
	}
}

// TestAttentionCollector_ReviewRejectedReadFailure: a failed read returns the
// collector's error with no items, so the caller sees the failure rather than a
// clean read.
func TestAttentionCollector_ReviewRejectedReadFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		setup func(f *attentionFixture)
	}{
		{name: "the rework list fails", setup: func(f *attentionFixture) {
			f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
				return nil, errors.New("bd list failed")
			}
		}},
		{name: "a bead's notes cannot be read", setup: func(f *attentionFixture) {
			f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
				return []*beads.Issue{{ID: "gt-r", Status: "open", UpdatedAt: "t1", CreatedBy: "town/crew/dipper"}}, nil
			}
			f.src.reworkNote = func(context.Context, string, string) (string, error) {
				return "", errors.New("bd show failed")
			}
		}},
		{name: "a held bead cannot be read", setup: func(f *attentionFixture) {
			f.src.prev = attention.State{Updated: now, Items: []attention.Item{{
				Key: "review-rejected:gt-r:1", Kind: attention.KindReviewRejected, Rig: attentionRig, Bead: "gt-r",
			}}}
			f.src.holdBead = func(context.Context, string, string) (*beads.Issue, error) {
				return nil, errors.New("bd show failed")
			}
		}},
	}
	for _, c := range cases {
		f := newAttentionFixture(t, now)
		c.setup(f)
		items, err := f.src.collectReviewRejected(context.Background())
		if err == nil {
			t.Errorf("%s: err nil with items %+v, want the read error", c.name, items)
		}
		if len(items) != 0 {
			t.Errorf("%s: items %+v, want none on a failed read", c.name, items)
		}
	}
}

// TestHeldRejectionBeads: an unlisted bead is read once, and listed, other-kind or other-rig items are not read (gt-e2xtd5).
func TestHeldRejectionBeads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	prevItems := []attention.Item{
		{Key: "review-rejected:gt-listed:1", Kind: attention.KindReviewRejected, Rig: attentionRig, Bead: "gt-listed"},
		{Key: "review-rejected:gt-held:1", Kind: attention.KindReviewRejected, Rig: attentionRig, Bead: "gt-held"},
		{Key: "review-rejected:gt-held:2", Kind: attention.KindReviewRejected, Rig: attentionRig, Bead: "gt-held"},
		{Key: "review-rejected:gt-gone:1", Kind: attention.KindReviewRejected, Rig: attentionRig, Bead: "gt-gone"},
		{Key: "review-rejected:gt-nil:1", Kind: attention.KindReviewRejected, Rig: attentionRig, Bead: "gt-nil"},
		{Key: "rework:gt-kind:2", Kind: attention.KindRejectedTwice, Rig: attentionRig, Bead: "gt-kind"},
		{Key: "review-rejected:gt-other:1", Kind: attention.KindReviewRejected, Rig: "otherrig", Bead: "gt-other"},
	}
	t.Run("returns each held bead once and reads nothing else", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.prev = attention.State{Updated: now, Items: prevItems}
		var reads []string
		f.src.holdBead = func(_ context.Context, rig, id string) (*beads.Issue, error) {
			reads = append(reads, rig+"/"+id)
			switch id {
			case "gt-held":
				return &beads.Issue{ID: id, Status: "closed"}, nil
			case "gt-gone":
				return nil, fmt.Errorf("bd show: %w", beads.ErrNotFound)
			}
			return nil, nil
		}
		got, err := f.src.heldRejectionBeads(context.Background(), attentionRig, []*beads.Issue{{ID: "gt-listed"}, nil})
		if err != nil {
			t.Fatalf("heldRejectionBeads: %v", err)
		}
		if len(got) != 1 || got[0].ID != "gt-held" {
			t.Errorf("beads = %+v, want only gt-held, whatever its status", got)
		}
		if read := strings.Join(reads, " "); read != "gastown/gt-held gastown/gt-gone gastown/gt-nil" {
			t.Errorf("reads = %q, want gt-held once, then gt-gone and gt-nil", read)
		}
	})

	t.Run("another read error is returned naming the rig and the bead", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.prev = attention.State{Updated: now, Items: prevItems}
		errRead := errors.New("bd show: timeout")
		f.src.holdBead = func(context.Context, string, string) (*beads.Issue, error) { return nil, errRead }
		_, err := f.src.heldRejectionBeads(context.Background(), attentionRig, []*beads.Issue{{ID: "gt-listed"}, nil})
		if !errors.Is(err, errRead) || !strings.Contains(err.Error(), "gastown") || !strings.Contains(err.Error(), "gt-held") {
			t.Errorf("err = %v, want the read error wrapped with gastown and gt-held", err)
		}
	})
}

func TestAttentionCollector_RejectedTwice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-twice", Status: "open", UpdatedAt: "t2", Assignee: "dipper", Notes: reworkNotes(2)},
			{ID: "gt-orphan", Status: "open", UpdatedAt: "t4", Notes: reworkNotes(2)},
			{ID: "gt-once", Status: "open", UpdatedAt: "t1", Assignee: "dipper", Notes: reworkNotes(1)},
			{ID: "gt-parked", Status: "deferred", UpdatedAt: "t3", Assignee: "dipper", Notes: reworkNotes(2)},
		}, nil
	}

	items := f.collect(t, f.src.collectRejectedTwice)
	if len(items) != 2 {
		t.Fatalf("items = %+v, want only the two twice-rejected actionable beads", items)
	}
	byKey := map[string]attention.Item{}
	for _, it := range items {
		byKey[it.Key] = it
	}
	owned, ok := byKey["rework:gt-twice:2"]
	if !ok || owned.Kind != attention.KindRejectedTwice {
		t.Fatalf("items = %+v, want rework:gt-twice:2", items)
	}
	if owned.Owner != "dipper" || owned.WaitingOn != "rework by dipper, attempt 2" {
		t.Errorf("owned item owner %q waiting %q, want dipper and rework by dipper, attempt 2", owned.Owner, owned.WaitingOn)
	}
	if got := attention.Classify(owned); got != attention.ClassPipeline {
		t.Errorf("owned rejected-twice classifies as %s, want pipeline", got)
	}
	// Nobody owns the orphan, so it waits on a person: the act path is reachable.
	orphan, ok := byKey["rework:gt-orphan:2"]
	if !ok {
		t.Fatalf("items = %+v, want rework:gt-orphan:2", items)
	}
	if orphan.Owner != "" || orphan.WaitingOn != "" {
		t.Errorf("orphan owner %q waiting %q, want neither", orphan.Owner, orphan.WaitingOn)
	}
	if got := attention.Classify(orphan); got != attention.ClassAct {
		t.Errorf("orphan rejected-twice classifies as %s, want act", got)
	}

	// The count is part of the key, so an ack of this round must not hide the
	// next one (gt-r1dek8): ack the two-rejection item, then reject the same
	// bead once more and look for a new, unacked item.
	if err := attention.Acknowledge(f.d.config.TownRoot, "rework:gt-twice:2", now); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{
			{ID: "gt-twice", Status: "open", UpdatedAt: "t5", Assignee: "dipper", Notes: reworkNotes(3)},
		}, nil
	}
	next := f.collect(t, f.src.collectRejectedTwice)
	if len(next) != 1 || next[0].Key != "rework:gt-twice:3" {
		t.Fatalf("items = %+v, want one rework:gt-twice:3 item", next)
	}
	acks, err := attention.ReadAcks(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("ReadAcks: %v", err)
	}
	if attention.AckedKey(acks, next[0].Key) {
		t.Errorf("acks = %+v, want the three-rejection item unacked", acks.Acks)
	}

	// Once the bead lands it is closed, so the read stops listing it.
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) { return nil, nil }
	if items := f.collect(t, f.src.collectRejectedTwice); len(items) != 0 {
		t.Errorf("items = %+v, want none once the bead lands", items)
	}
}

// The list carries no notes, so a candidate's notes come from one bd show,
// cached by updated_at: a bead that did not change is not shown again.
func TestAttentionCollector_RejectedTwiceCachesNotesByUpdatedAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	shows := 0
	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-twice", Status: "open", UpdatedAt: "t2"}}, nil
	}
	f.src.reworkNote = func(context.Context, string, string) (string, error) {
		shows++
		return reworkNotes(2), nil
	}

	if items := f.collect(t, f.src.collectRejectedTwice); len(items) != 1 {
		t.Fatalf("items = %+v, want the twice-rejected bead", items)
	}
	if shows != 1 {
		t.Fatalf("shows = %d, want one bd show", shows)
	}
	if items := f.collect(t, f.src.collectRejectedTwice); len(items) != 1 {
		t.Fatalf("items = %+v, want the item on the second tick too", items)
	}
	if shows != 1 {
		t.Errorf("shows = %d, want the unchanged bead to be cached, not re-read", shows)
	}

	f.src.rework = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-twice", Status: "open", UpdatedAt: "t3"}}, nil
	}
	f.collect(t, f.src.collectRejectedTwice)
	if shows != 2 {
		t.Errorf("shows = %d, want a changed bead to be re-read", shows)
	}
}

func TestAttentionCollector_SlotHeld(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.slots = func() (slot.Report, error) {
		return slot.Report{Slots: []slot.SlotState{
			{Index: 0, Held: true, Owner: &slot.Owner{Role: "refinery", PID: 4242, AcquiredAt: now.Add(-40 * time.Minute)}},
			{Index: 1, Held: true, Owner: &slot.Owner{Role: "polecat", PID: 4243, AcquiredAt: now.Add(-5 * time.Minute)}},
		}}, nil
	}

	items := f.collect(t, f.src.collectSlotHeld)
	if len(items) != 1 || items[0].Key != "slot:slot0" || items[0].Kind != attention.KindSlotHeld {
		t.Fatalf("items = %+v, want only the 40-minute hold", items)
	}
}

func TestAttentionCollector_SlotDeadHolder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.slots = func() (slot.Report, error) {
		return slot.Report{Slots: []slot.SlotState{
			{Index: 0, Held: true, Owner: &slot.Owner{Role: "refinery", PID: 4242, AcquiredAt: now.Add(-2 * time.Minute)}},
			{Index: 1, Held: true, Owner: &slot.Owner{Role: "polecat", PID: 4243, AcquiredAt: now.Add(-2 * time.Minute)}},
		}}, nil
	}
	f.src.pidAlive = func(pid int) bool { return pid != 4242 }

	items := f.collect(t, f.src.collectSlotDeadHolder)
	if len(items) != 1 || items[0].Key != "slot-dead:slot0" || items[0].Kind != attention.KindSlotDeadHolder {
		t.Fatalf("items = %+v, want only the dead holder", items)
	}
}

func TestAttentionCollector_BDSlow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	t.Run("a slow read is an item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.bdLatency = func(context.Context) (time.Duration, error) { return 6 * time.Second, nil }
		items := f.collect(t, f.src.collectBDSlow)
		if len(items) != 1 || items[0].Key != "bd-slow" || items[0].Kind != attention.KindBDSlow {
			t.Fatalf("items = %+v, want one bd-slow item", items)
		}
	})
	t.Run("a red dolt verdict is an item even when the read was fast", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.report = &townhealth.Report{Fields: []townhealth.Field{
			{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Red, Value: "unreachable", Detail: "connection refused"},
		}}
		items := f.collect(t, f.src.collectBDSlow)
		if len(items) != 1 || !strings.Contains(items[0].Summary, "unreachable") {
			t.Fatalf("items = %+v, want one bd-slow item naming the red Dolt", items)
		}
	})
	t.Run("a fast read and a green dolt is not an item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.report = &townhealth.Report{Fields: []townhealth.Field{
			{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Green, Value: "p50 4ms"},
		}}
		if items := f.collect(t, f.src.collectBDSlow); len(items) != 0 {
			t.Fatalf("items = %+v, want none", items)
		}
	})
	t.Run("a failed read still raises the item when dolt is red", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.report = &townhealth.Report{Fields: []townhealth.Field{
			{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Red, Value: "unreachable", Detail: "connection refused"},
		}}
		// bd is down: the probe does not answer at all. The report the same
		// tick already made is what raises the item.
		f.src.bdLatency = func(context.Context) (time.Duration, error) {
			return 0, os.ErrDeadlineExceeded
		}
		items := f.collect(t, f.src.collectBDSlow)
		if len(items) != 1 || items[0].Key != "bd-slow" || items[0].Kind != attention.KindBDSlow ||
			items[0].Severity != attention.SeverityHigh {
			t.Fatalf("items = %+v, want one high-severity bd-slow item", items)
		}
		if !strings.Contains(items[0].Summary, "unreachable") {
			t.Errorf("summary = %q, want it to name the red Dolt", items[0].Summary)
		}
	})
	t.Run("a failed read with no red verdict is still the item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.report = &townhealth.Report{Fields: []townhealth.Field{
			{Name: townhealth.FieldDolt, Tag: townhealth.Live, Verdict: townhealth.Green, Value: "p50 4ms"},
		}}
		f.src.bdLatency = func(context.Context) (time.Duration, error) {
			return 0, os.ErrDeadlineExceeded
		}
		items := f.collect(t, f.src.collectBDSlow)
		if len(items) != 1 || items[0].Key != "bd-slow" {
			t.Fatalf("items = %+v, want the read that did not answer to be the item", items)
		}
	})
}

// gt-cuzjj: the daemon writes the surviving acks back, so an ack dies with its
// item. A key that cleared comes back unacked on a recurrence instead of
// hiding behind the ack the previous item left behind.
func TestAttentionTick_PrunesAcksWhoseItemCleared(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	town := f.d.config.TownRoot
	const redKey = "red-main:gastown:internal/cmd"
	raised := func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-red", Status: "open", Title: landworker.RedMainTitle(attentionRig, "internal/cmd")}}, nil
	}
	cleared := func(context.Context, string) ([]*beads.Issue, error) { return nil, nil }

	f.src.redMain = raised
	itemByKey(t, f.tick(t, now), redKey)

	if err := attention.Acknowledge(town, redKey, now); err != nil {
		t.Fatalf("Acknowledge: %v", err)
	}
	if it := itemByKey(t, f.tick(t, now.Add(time.Minute)), redKey); it.AckedAt == nil {
		t.Fatalf("item = %+v, want the ack recorded", it)
	}

	// The condition clears: the item goes, and its ack with it.
	f.src.redMain = cleared
	if _, ok := attention.Find(f.tick(t, now.Add(2*time.Minute)), redKey); ok {
		t.Fatalf("item %q survived its condition clearing", redKey)
	}
	acks, err := attention.ReadAcks(town)
	if err != nil {
		t.Fatalf("ReadAcks: %v", err)
	}
	if attention.AckedKey(acks, redKey) {
		t.Errorf("acks = %+v, want the cleared item's ack dropped", acks.Acks)
	}

	// A recurrence is a new item: the dead ack must not hide it.
	f.src.redMain = raised
	if it := itemByKey(t, f.tick(t, now.Add(3*time.Minute)), redKey); it.AckedAt != nil {
		t.Errorf("item = %+v, want the recurrence unacked", it)
	}
}

// refusal is one recorded gt done refusal at head, for a refusal collector
// test.
func refusal(bead, rig, head string) attention.Refusal {
	return attention.Refusal{
		Bead: bead, Rig: rig, Worker: "emerald", Branch: "polecat/emerald/" + bead,
		Head: head, Kind: attention.KindRevertGuard,
		Summary: "branch reverts 2 merged commit(s): aaaa1234 do the thing",
	}
}

// TestAttentionCollector_RevertRefused (gt-vsct7.6): a record from the last
// 48 h whose bead is open and not since resubmitted at another head is an
// item; the bead closing or a different READY TO LAND head clears it.
func TestAttentionCollector_RevertRefused(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	const head = "abcdef1234567890"
	readyAt := func(h string) string {
		return land.FormatReadyNote(land.Work{Branch: "b", Head: h, Target: "main", Worker: "emerald"})
	}

	t.Run("an open refused bead is one item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		ref := refusal("gt-x", attentionRig, head)
		ref.TS = now.Add(-time.Hour)
		f.src.refusals = func() ([]attention.Refusal, error) { return []attention.Refusal{ref}, nil }
		f.src.refusalBead = func(context.Context, string, string) (*beads.Issue, error) {
			return &beads.Issue{ID: "gt-x", Status: "open"}, nil
		}
		items := f.collect(t, f.src.collectRevertRefused)
		if len(items) != 1 {
			t.Fatalf("items = %+v, want the refused bead", items)
		}
		got := items[0]
		if got.Key != "refused:gt-x:abcdef123456" || got.Kind != attention.KindRevertRefused ||
			got.Bead != "gt-x" || got.Rig != attentionRig || got.SHA != head {
			t.Errorf("item = %+v, want refused:gt-x:abcdef123456", got)
		}
	})

	t.Run("a closed bead clears it", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		ref := refusal("gt-x", attentionRig, head)
		ref.TS = now.Add(-time.Hour)
		f.src.refusals = func() ([]attention.Refusal, error) { return []attention.Refusal{ref}, nil }
		f.src.refusalBead = func(context.Context, string, string) (*beads.Issue, error) {
			return &beads.Issue{ID: "gt-x", Status: "closed"}, nil
		}
		if items := f.collect(t, f.src.collectRevertRefused); len(items) != 0 {
			t.Errorf("items = %+v, want none for a closed bead", items)
		}
	})

	t.Run("a later submission at another head clears it", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		ref := refusal("gt-x", attentionRig, head)
		ref.TS = now.Add(-time.Hour)
		f.src.refusals = func() ([]attention.Refusal, error) { return []attention.Refusal{ref}, nil }
		f.src.refusalBead = func(context.Context, string, string) (*beads.Issue, error) {
			return &beads.Issue{ID: "gt-x", Status: "open", Notes: readyAt("9999999999999999")}, nil
		}
		if items := f.collect(t, f.src.collectRevertRefused); len(items) != 0 {
			t.Errorf("items = %+v, want none once resubmitted at another head", items)
		}
	})

	t.Run("a READY note at the refused head keeps it", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		ref := refusal("gt-x", attentionRig, head)
		ref.TS = now.Add(-time.Hour)
		f.src.refusals = func() ([]attention.Refusal, error) { return []attention.Refusal{ref}, nil }
		f.src.refusalBead = func(context.Context, string, string) (*beads.Issue, error) {
			return &beads.Issue{ID: "gt-x", Status: "open", Notes: readyAt(head)}, nil
		}
		if items := f.collect(t, f.src.collectRevertRefused); len(items) != 1 {
			t.Errorf("items = %+v, want the item while the head still matches", items)
		}
	})

	t.Run("a refusal older than the window is not an item", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		ref := refusal("gt-x", attentionRig, head)
		ref.TS = now.Add(-49 * time.Hour)
		f.src.refusals = func() ([]attention.Refusal, error) { return []attention.Refusal{ref}, nil }
		f.src.refusalBead = func(context.Context, string, string) (*beads.Issue, error) {
			return &beads.Issue{ID: "gt-x", Status: "open"}, nil
		}
		if items := f.collect(t, f.src.collectRevertRefused); len(items) != 0 {
			t.Errorf("items = %+v, want none past the 48 h window", items)
		}
	})

	t.Run("a failed ledger read is an error", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.refusals = func() ([]attention.Refusal, error) { return nil, os.ErrDeadlineExceeded }
		if _, err := f.src.collectRevertRefused(context.Background()); err == nil {
			t.Error("a failed ledger read returned items, want an error")
		}
	})
}

// A collector whose source fails keeps the previous tick's items of its kind:
// an unanswered query must not clear a real alarm.
func TestAttentionTick_FailedCollectorKeepsItsItems(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.redMain = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-red", Status: "open", Title: landworker.RedMainTitle(attentionRig, "internal/cmd")}}, nil
	}
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "hq-9", Title: "dolt is wedged"}}, nil
	}
	first := f.tick(t, now)
	if _, ok := attention.Find(first, "red-main:gastown:internal/cmd"); !ok {
		t.Fatalf("first tick = %+v, want the red-main item", first.Items)
	}
	if _, ok := attention.Find(first, "esc:hq-9"); !ok {
		t.Fatalf("first tick = %+v, want the escalation item", first.Items)
	}

	// The red-main read fails; the escalation read answers, now empty.
	f.logs.Reset()
	f.src.redMain = func(context.Context, string) ([]*beads.Issue, error) {
		return nil, os.ErrDeadlineExceeded
	}
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) { return nil, nil }
	second := f.tick(t, now.Add(time.Minute))

	kept := itemByKey(t, second, "red-main:gastown:internal/cmd")
	if !kept.LastSeen.Equal(now.Add(time.Minute)) {
		t.Errorf("red-main LastSeen = %v, want the second tick's time", kept.LastSeen)
	}
	if !kept.FirstSeen.Equal(now) {
		t.Errorf("red-main FirstSeen = %v, want the first tick's time kept", kept.FirstSeen)
	}
	if _, ok := attention.Find(second, "esc:hq-9"); ok {
		t.Errorf("escalation item survived a successful empty read: %+v", second.Items)
	}
	if got := f.logs.String(); !strings.Contains(got, "attention: collector red-main") {
		t.Errorf("log = %q, want one line naming the failed collector", got)
	}
}

func TestAttentionTick_LogsOneLinePerTransitionAndNothingOnNoChange(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	raised := func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-red", Status: "open", Title: landworker.RedMainTitle(attentionRig, "internal/cmd")}}, nil
	}
	gone := func(context.Context, string) ([]*beads.Issue, error) { return nil, nil }
	const line = "red-main:gastown:internal/cmd red main (gastown): internal/cmd"

	// A new item names the transition, so the line reads on its own.
	f.src.redMain = raised
	f.tick(t, now)
	want := "attention: raised " + line + "\n"
	if got := f.logs.String(); got != want {
		t.Errorf("log = %q, want %q", got, want)
	}

	// A beat with no change says nothing.
	f.logs.Reset()
	f.tick(t, now.Add(time.Minute))
	if got := f.logs.String(); got != "" {
		t.Errorf("log = %q, want nothing on a tick with no change", got)
	}

	// A cleared line labels the item's last held text as the last read, so it
	// does not read as a fresh failure (gt-t4n5r, gt-vv4v9y).
	f.logs.Reset()
	f.src.redMain = gone
	f.tick(t, now.Add(2*time.Minute))
	want = "attention: cleared red-main:gastown:internal/cmd (last read: red main (gastown): internal/cmd)\n"
	if got := f.logs.String(); got != want {
		t.Errorf("log = %q, want %q", got, want)
	}

	// The tick after a clear raises the item again, under the same word.
	f.logs.Reset()
	f.src.redMain = raised
	f.tick(t, now.Add(3*time.Minute))
	want = "attention: raised " + line + "\n"
	if got := f.logs.String(); got != want {
		t.Errorf("log = %q, want %q", got, want)
	}
}

// gt-2y4b7: a write that fails must neither lose nor duplicate a transition.
// The events land before the state they were derived from, so a tick whose
// state write fails has already delivered them, and one whose append fails
// hands back the state it was given — the next tick re-derives and delivers
// the same transitions instead of reconciling them away.
func TestAttentionTick_SurvivesAFailedWrite(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	const redKey = "red-main:gastown:internal/cmd"
	raised := func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-red", Status: "open", Title: landworker.RedMainTitle(attentionRig, "internal/cmd")}}, nil
	}

	t.Run("both writes land", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.redMain = raised
		next := f.tickFrom(t, attention.State{}, now)
		if got := f.events(t); len(got) != 1 || got[0].Key != redKey || got[0].State != attention.EventNew {
			t.Fatalf("events = %+v, want the one raise", got)
		}
		if st, err := attention.ReadState(f.d.config.TownRoot); err != nil || len(st.Items) != 1 {
			t.Errorf("state = %+v, %v, want the raised item written", st, err)
		}
		// The same observed set reconciled against the state the tick wrote is
		// no change: the transition is emitted once, not once per tick.
		f.tickFrom(t, next, now.Add(time.Minute))
		if got := f.events(t); len(got) != 1 {
			t.Errorf("events = %+v, want the raise emitted once", got)
		}
	})

	t.Run("the state write fails", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.redMain = raised
		// state.json is a directory: the atomic replace cannot land on it, and
		// the events append beside it still can.
		if err := os.MkdirAll(attention.StatePath(f.d.config.TownRoot), 0o755); err != nil {
			t.Fatal(err)
		}
		next := f.tickFrom(t, attention.State{}, now)
		if got := f.events(t); len(got) != 1 || got[0].Key != redKey || got[0].State != attention.EventNew {
			t.Fatalf("events = %+v, want the transition the state write failed to record", got)
		}
		logs := f.logs.String()
		if !strings.Contains(logs, "attention: raised "+redKey) {
			t.Errorf("log = %q, want the transition the events log holds reported", logs)
		}
		if !strings.Contains(logs, "attention: writing "+attention.StateFileName) {
			t.Errorf("log = %q, want the failed state write named", logs)
		}
		// The events are durable, so the next tick reconciles against the
		// state it wrote them from and emits nothing more.
		f.tickFrom(t, next, now.Add(time.Minute))
		if got := f.events(t); len(got) != 1 {
			t.Errorf("events = %+v, want the raise not repeated", got)
		}
	})

	t.Run("the event write fails", func(t *testing.T) {
		t.Parallel()
		f := newAttentionFixture(t, now)
		f.src.redMain = raised
		// events.jsonl is a directory: the append cannot open it.
		if err := os.MkdirAll(attention.EventsPath(f.d.config.TownRoot), 0o755); err != nil {
			t.Fatal(err)
		}
		next := f.tickFrom(t, attention.State{}, now)
		if !next.Updated.IsZero() {
			t.Errorf("tick = %+v, want the state it was handed, so the next tick re-derives the raise", next)
		}
		if got := f.logs.String(); !strings.Contains(got, "attention: appending "+attention.EventsFileName) {
			t.Errorf("log = %q, want the failed append named", got)
		}
		if got := f.logs.String(); strings.Contains(got, "attention: raised") {
			t.Errorf("log = %q, want a transition the events log does not hold left unreported", got)
		}
		// The state only lands with the events: a state that advanced here
		// would leave the next tick reconciling against a raise it never
		// delivered.
		if st, err := attention.ReadState(f.d.config.TownRoot); err != nil || len(st.Items) != 0 {
			t.Errorf("state = %+v, %v, want the state write held back with the append", st, err)
		}

		// The append path is clear: the next tick delivers the held-back
		// raise, once.
		if err := os.Remove(attention.EventsPath(f.d.config.TownRoot)); err != nil {
			t.Fatal(err)
		}
		f.logs.Reset()
		next = f.tickFrom(t, next, now.Add(time.Minute))
		if got := f.events(t); len(got) != 1 || got[0].Key != redKey || got[0].State != attention.EventNew {
			t.Fatalf("events = %+v, want the held-back raise delivered", got)
		}
		if got, want := f.logs.String(), "attention: raised "+redKey+" red main (gastown): internal/cmd\n"; got != want {
			t.Errorf("log = %q, want %q", got, want)
		}
		f.tickFrom(t, next, now.Add(2*time.Minute))
		if got := f.events(t); len(got) != 1 {
			t.Errorf("events = %+v, want the raise delivered once", got)
		}
	})
}

// writeAttention is the heartbeat step: it reads the daemon's own sources and
// writes state.json every tick, so gt attention shows the queue without the
// daemon being asked.
func TestWriteAttention_WritesTheQueueFromTheDaemonsOwnReads(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	writeJSONFile(t, filepath.Join(town, "mayor", "rigs.json"), map[string]any{
		"version": 1, "rigs": map[string]any{attentionRig: map[string]any{}},
	})
	bd := &labelBeads{
		issuesByLabel: map[string][]*beads.Issue{
			landworker.LabelRedMain: {{
				ID: "gt-red", Status: "open",
				Title: landworker.RedMainTitle(attentionRig, "internal/cmd"),
			}},
		},
		wispsByLabel: map[string][]*beads.Issue{
			// A real record beside the mail carrier routed for it: the shared
			// query drops the carrier (gt-9k2bx).
			"gt:escalation": {
				{ID: "hq-9", Status: "open", Title: "dolt is wedged", Labels: []string{"gt:escalation"}, CreatedAt: now.Add(-90 * time.Minute).Format(time.RFC3339)},
				{ID: "hq-msg", Status: "open", Title: "escalation carrier", Labels: []string{"gt:escalation", "gt:message"}},
			},
		},
	}
	logs := &bytes.Buffer{}
	d := &Daemon{
		config: &Config{TownRoot: town},
		logger: log.New(logs, "", 0),
		clock:  clockwork.NewFakeClockAt(now),
		patrolConfig: &DaemonPatrolConfig{Patrols: &PatrolsConfig{
			LandingWorker: &LandingWorkerConfig{Enabled: true},
		}},
		openWorkBeads: bd.open,
		hostProbes:    healthyHost(),
	}
	pinOMConfigAbsent(d)

	d.writeAttention()

	st, err := attention.ReadState(town)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Updated.Equal(now) {
		t.Errorf("state.Updated = %v, want the tick time", st.Updated)
	}
	if _, ok := attention.Find(st, "red-main:gastown:internal/cmd"); !ok {
		t.Errorf("state = %+v, want the red-main item", st.Items)
	}
	if _, ok := attention.Find(st, "esc:hq-9"); !ok {
		t.Errorf("state = %+v, want the escalation item", st.Items)
	}
	if _, ok := attention.Find(st, "esc:hq-msg"); ok {
		t.Errorf("state = %+v, want the mail carrier dropped", st.Items)
	}

	// The next tick carries the state in lastAttention, so a recurrence of
	// the same condition keeps its first_seen rather than raising a new item.
	first := itemByKey(t, st, "esc:hq-9")
	d.writeAttention()
	st2, err := attention.ReadState(town)
	if err != nil {
		t.Fatal(err)
	}
	again := itemByKey(t, st2, "esc:hq-9")
	if !again.FirstSeen.Equal(first.FirstSeen) {
		t.Errorf("FirstSeen = %v, want the first tick's %v", again.FirstSeen, first.FirstSeen)
	}
	if strings.Count(logs.String(), "attention: raised esc:hq-9") != 1 {
		t.Errorf("log = %q, want one new-item line, not one per beat", logs.String())
	}
}

// gt-vsct7.3: a rig whose landing pass has been on the same bead longer than
// the threshold raises landing-stuck, and the item clears when the pass moves
// on. The clock is the fixture's fake one. A pass that has reported no stage
// is judged against the whole landing budget, the fast work before the gate.
func TestAttentionLandingStuck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)

	// Exactly at the threshold is not yet past it.
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-townhealth.LandingWaitBudget)}
	}
	if items := f.collect(t, f.src.collectLandingStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none at exactly the threshold", items)
	}

	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-townhealth.LandingWaitBudget - time.Minute)}
	}
	items := f.collect(t, f.src.collectLandingStuck)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one stuck landing", items)
	}
	got := items[0]
	if got.Key != "landing-stuck:gastown:gt-a" || got.Kind != attention.KindLandingStuck ||
		got.Rig != attentionRig || got.Bead != "gt-a" || got.Severity != attention.SeverityHigh {
		t.Errorf("item = %+v, want the rig and bead in the key, high severity", got)
	}

	// The pass moves on to the next bead: the condition no longer holds.
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-b", since: now}
	}
	if items := f.collect(t, f.src.collectLandingStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none once the pass moved on", items)
	}
}

// gt-84gcp, the reported incident: the alarm judges the stage the pass is
// running, not the whole landing, so a healthy landing that has been waiting
// on CI for eight minutes — inside the CI wait's own budget — is not an item,
// and the CI minutes do not count against the review that follows it.
func TestAttentionLandingStuckJudgesTheStage(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	ciBudget := f.d.attentionLandingStuckBudget(land.StageCI)
	omBudget := f.d.attentionLandingStuckBudget(land.StageOM)

	// The incident: eight minutes into the CI wait, the old flat threshold, is
	// healthy — the candidate gate may legitimately wait on the runner.
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-8 * time.Minute), stage: land.StageCI, stageSince: now.Add(-8 * time.Minute)}
	}
	if items := f.collect(t, f.src.collectLandingStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none for a healthy CI wait", items)
	}

	// A long pipeline is still healthy while the stage it is running is not
	// wedged: twenty minutes of in-flight time, three of them in the CI wait.
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-20 * time.Minute), stage: land.StageCI, stageSince: now.Add(-3 * time.Minute)}
	}
	if items := f.collect(t, f.src.collectLandingStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none for a stage inside its budget", items)
	}

	// The review is judged by its own, shorter budget, and the item names the
	// stage it outlived.
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-20 * time.Minute), stage: land.StageOM, stageSince: now.Add(-omBudget - time.Minute)}
	}
	items := f.collect(t, f.src.collectLandingStuck)
	if len(items) != 1 || items[0].Bead != "gt-a" {
		t.Fatalf("items = %+v, want one wedged review", items)
	}
	if !strings.Contains(items[0].Summary, land.StageOM) {
		t.Errorf("summary = %q, want it to name the %s stage", items[0].Summary, land.StageOM)
	}

	// A CI wait past its own budget is the item.
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-40 * time.Minute), stage: land.StageCI, stageSince: now.Add(-ciBudget - time.Minute)}
	}
	if items := f.collect(t, f.src.collectLandingStuck); len(items) != 1 {
		t.Fatalf("items = %+v, want one wedged CI wait", items)
	}
}

// gt-84gcp: the stage belongs to the bead in flight. Entering a new bead
// clears it, so the next landing's CI wait is not judged by the last one's.
func TestLandingStatesStageFollowsTheBead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	var l landingStates
	l.setBead("gastown", "gt-a", now)
	l.setStage("gastown", land.StageCI, now.Add(time.Minute))

	p := l.get("gastown")
	if p.stage != land.StageCI || !p.stageSince.Equal(now.Add(time.Minute)) {
		t.Fatalf("state = %+v, want the CI stage from a minute in", p)
	}

	l.setBead("gastown", "gt-b", now.Add(2*time.Minute))
	if p := l.get("gastown"); p.stage != "" || !p.stageSince.IsZero() {
		t.Fatalf("state = %+v, want no stage on the next bead", p)
	}

	l.setStage("gastown", land.StageOM, now.Add(3*time.Minute))
	l.endPass("gastown")
	if p := l.get("gastown"); p.stage != "" || !p.stageSince.IsZero() {
		t.Fatalf("state = %+v, want the stage cleared with the pass", p)
	}
}

// The item clears in the queue, not just in one collector: the next tick stops
// returning it and Reconcile drops it.
func TestAttentionLandingStuckClearsWhenThePassMoves(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.landingState = func(string) landingState {
		return landingState{bead: "gt-a", since: now.Add(-townhealth.LandingWaitBudget - time.Minute)}
	}
	st := f.tick(t, now)
	itemByKey(t, st, "landing-stuck:gastown:gt-a")

	f.src.landingState = func(string) landingState { return landingState{} }
	st = f.tick(t, now.Add(time.Minute))
	if _, ok := attention.Find(st, "landing-stuck:gastown:gt-a"); ok {
		t.Fatalf("state = %+v, want the landed item cleared", st.Items)
	}
}

// gt-m36as: queue-stuck judges the oldest pending submission's own age, so a
// rig with ready-to-land work raises no item while its oldest submission is
// inside the budget, and one once it is past it; a rig with nothing waiting
// never does.
func TestAttentionQueueStuck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 1, oldest: now.Add(-townhealth.LandingWaitBudget), bead: "gt-a"}, nil
	}
	if items := f.collect(t, f.src.collectQueueStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none at exactly the budget", items)
	}

	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 1, oldest: now.Add(-townhealth.LandingWaitBudget - time.Minute), bead: "gt-a"}, nil
	}
	items := f.collect(t, f.src.collectQueueStuck)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one stuck queue", items)
	}
	if got := items[0]; got.Key != "queue-stuck:gastown" || got.Kind != attention.KindQueueStuck ||
		got.Rig != attentionRig || got.Severity != attention.SeverityHigh || got.Bead != "gt-a" {
		t.Errorf("item = %+v, want queue-stuck:gastown naming gt-a", got)
	}

	// Nothing waiting: no item however long the rig has been quiet.
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{}, nil
	}
	if items := f.collect(t, f.src.collectQueueStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none with an empty queue", items)
	}

	// A waiting bead whose submission time cannot be read has no age to
	// judge; the landing health field reports the unreadable stamp.
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 1}, nil
	}
	if items := f.collect(t, f.src.collectQueueStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none without a submission time", items)
	}
}

// gt-cpefw: queue-stuck scales its allowance with the queue's depth, the same
// townhealth.LandingWaitLimits the health field uses, so a healthy serial
// queue of three is not an item while a single submission past one budget
// still is.
func TestAttentionQueueStuckScalesWithDepth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)

	// Three waiting, the oldest 20m in: under three budgets, healthy.
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 3, oldest: now.Add(-20 * time.Minute), bead: "gt-busy"}, nil
	}
	if items := f.collect(t, f.src.collectQueueStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none for a three-deep queue inside three budgets", items)
	}

	// The same queue once the oldest has waited past three budgets.
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 3, oldest: now.Add(-3*townhealth.LandingWaitBudget - time.Minute), bead: "gt-busy"}, nil
	}
	items := f.collect(t, f.src.collectQueueStuck)
	if len(items) != 1 || items[0].Key != "queue-stuck:gastown" || items[0].Bead != "gt-busy" {
		t.Fatalf("items = %+v, want queue-stuck:gastown naming gt-busy past three budgets", items)
	}

	// A single submission keeps the flat budget: past one, it is an item
	// however healthy the rig has otherwise been.
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 1, oldest: now.Add(-townhealth.LandingWaitBudget - time.Minute), bead: "gt-solo"}, nil
	}
	items = f.collect(t, f.src.collectQueueStuck)
	if len(items) != 1 || items[0].Bead != "gt-solo" {
		t.Fatalf("items = %+v, want the lone stale submission to still be an item", items)
	}
}

// gt-m36as, the reported incident: a landing submitted after hours of quiet is
// judged by the submission's own age, not by the time since the rig last
// landed, so the first landing of the day is not instantly an item.
func TestAttentionQueueStuckJudgesTheSubmissionAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	submitted := now.Add(-time.Minute)
	f := newAttentionFixture(t, now)
	f.src.readyToLand = func(context.Context, string) (readyQueue, error) {
		return readyQueue{count: 1, oldest: submitted, bead: "gt-a"}, nil
	}
	if items := f.collect(t, f.src.collectQueueStuck); len(items) != 0 {
		t.Fatalf("items = %+v, want none for a submission a minute old after a long quiet", items)
	}

	// The same bead, still waiting a budget later: now the queue is the
	// problem, and the item names the bead and its wait.
	f.src.now = submitted.Add(townhealth.LandingWaitBudget + time.Minute)
	items := f.collect(t, f.src.collectQueueStuck)
	if len(items) != 1 || items[0].Key != "queue-stuck:gastown" || items[0].Bead != "gt-a" {
		t.Fatalf("items = %+v, want queue-stuck:gastown naming gt-a once its wait passed the budget", items)
	}
}

// gt-vsct7.3: a running polecat whose intent record shows no progress for the
// threshold, and which holds assigned open work, raises stall:<rig>/<name>.
// The walk is the same one townhealth judges (healthSources.Seats), so the
// item reads the samples the liveness sampler already wrote.
func TestAttentionPolecatStall(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	d := &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)}

	writeSeat := func(name string, rec intent.Record) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(town, attentionRig, "polecats", name), 0o755); err != nil {
			t.Fatal(err)
		}
		writeJSONFile(t, intent.Seat{Rig: attentionRig, Role: constants.RolePolecat, Name: name}.Path(town), rec)
	}
	quiet := now.Add(-attentionPolecatStall - time.Minute)
	writeSeat("opal", intent.Record{
		Desired:  intent.DesiredRun,
		Progress: &intent.Progress{SampledAt: now.Add(-time.Minute), ChangedAt: quiet},
	})

	src := &attentionSources{
		d:           d,
		now:         now,
		landingRigs: func() []string { return []string{attentionRig} },
		seats: func() ([]townhealth.Seat, error) {
			return (&healthSources{d: d, evidence: time.Hour, now: now}).Seats()
		},
		seatWork:     func(string, string) (bool, error) { return true, nil },
		landingState: func(string) landingState { return landingState{} },
	}
	items, err := src.collectPolecatStall(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one stalled polecat", items)
	}
	got := items[0]
	if got.Key != "stall:gastown/opal" || got.Kind != attention.KindPolecatStall ||
		got.Rig != attentionRig || got.Severity != attention.SeverityLow {
		t.Errorf("item = %+v, want stall:gastown/opal at low severity", got)
	}

	// A seat with no assigned work is idle, not stalled.
	src.seatWork = func(string, string) (bool, error) { return false, nil }
	if items, err := src.collectPolecatStall(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("items = %+v (err %v), want none for a seat holding no work", items, err)
	}
	src.seatWork = func(string, string) (bool, error) { return true, nil }

	// An unanswered work read is UNKNOWN, not "no work": the collector fails
	// and the tick keeps the kind's previous items.
	src.seatWork = func(string, string) (bool, error) { return false, errors.New("bd is down") }
	if _, err := src.collectPolecatStall(context.Background()); err == nil {
		t.Fatal("want the collector to fail when the seat's work cannot be read")
	}
	src.seatWork = func(string, string) (bool, error) { return true, nil }

	// Progress moving again clears it.
	writeSeat("opal", intent.Record{
		Desired:  intent.DesiredRun,
		Progress: &intent.Progress{SampledAt: now.Add(-time.Minute), ChangedAt: now.Add(-time.Minute)},
	})
	if items, err := src.collectPolecatStall(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("items = %+v (err %v), want none once the seat moved", items, err)
	}
}

// A frozen seat and a seat that is not a polecat are never stall items.
func TestAttentionPolecatStallSkipsFrozenAndOtherRoles(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	quiet := now.Add(-attentionPolecatStall - time.Minute)
	f := newAttentionFixture(t, now)
	f.src.seats = func() ([]townhealth.Seat, error) {
		return []townhealth.Seat{
			{Rig: attentionRig, Name: "polecat/frozen", Run: true, Frozen: true, Sampled: now.Add(-time.Minute), Changed: quiet},
			{Rig: attentionRig, Name: "witness", Run: true, Sampled: now.Add(-time.Minute), Changed: quiet},
			{Rig: attentionRig, Name: "polecat/stopped", Sampled: now.Add(-time.Minute), Changed: quiet},
		}, nil
	}
	f.src.seatWork = func(string, string) (bool, error) {
		t.Fatal("no seat here may be asked for work")
		return false, nil
	}
	if items := f.collect(t, f.src.collectPolecatStall); len(items) != 0 {
		t.Fatalf("items = %+v, want none for frozen, non-polecat or stopped seats", items)
	}
}

// gt-vsct7.3: a tip that reached origin with no landing record naming it
// raises direct-push:<rig>:<sha12> with the commit's author and subject. A
// worker landing raises nothing, the tip is judged one tick after it moves so
// the record has time to appear, and the item clears a day after the tip was
// first seen.
func TestAttentionDirectPush(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.tips = &directPushTips{}

	tip := "aaaa000000000000000000000000000000000000"
	landed := map[string]bool{}
	f.src.remoteTip = func(string) (string, error) { return tip, nil }
	f.src.landedCommit = func(string, string) (bool, error) { return landed[tip], nil }
	f.src.commitInfo = func(string, string) (string, string) { return "Alice", "push straight to main" }

	// The first read is a baseline: the tip already on origin is not a move.
	if items := f.collect(t, f.src.collectDirectPush); len(items) != 0 {
		t.Fatalf("items = %+v, want none for the first reading", items)
	}

	// The landing worker lands: the tip moves, and its record is there by the
	// time the next tick judges it.
	tip = "bbbb000000000000000000000000000000000000"
	f.src.now = now.Add(time.Minute)
	if items := f.collect(t, f.src.collectDirectPush); len(items) != 0 {
		t.Fatalf("items = %+v, want nothing on the tick the tip moved", items)
	}
	landed[tip] = true
	f.src.now = now.Add(2 * time.Minute)
	if items := f.collect(t, f.src.collectDirectPush); len(items) != 0 {
		t.Fatalf("items = %+v, want nothing for a recorded landing", items)
	}

	// A tip nothing recorded: one item, with the commit's author and subject.
	tip = "cccc000000000000000000000000000000000000"
	f.src.now = now.Add(3 * time.Minute)
	if items := f.collect(t, f.src.collectDirectPush); len(items) != 0 {
		t.Fatalf("items = %+v, want nothing on the grace tick", items)
	}
	f.src.now = now.Add(4 * time.Minute)
	items := f.collect(t, f.src.collectDirectPush)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one direct push", items)
	}
	got := items[0]
	if got.Key != "direct-push:gastown:cccc00000000" || got.Kind != attention.KindDirectPush ||
		got.Rig != attentionRig || got.Severity != attention.SeverityHigh {
		t.Errorf("item = %+v, want the twelve-character sha in the key", got)
	}
	if got.SHA != tip {
		t.Errorf("SHA = %q, want the full %q", got.SHA, tip)
	}
	if !strings.Contains(got.Summary, "Alice") || !strings.Contains(got.Summary, "push straight to main") {
		t.Errorf("summary = %q, want the commit's author and subject", got.Summary)
	}

	// It holds while the tip stays.
	f.src.now = now.Add(5 * time.Minute)
	if items := f.collect(t, f.src.collectDirectPush); len(items) != 1 {
		t.Fatalf("items = %+v, want the item to hold", items)
	}

	// A day after the tip was first seen it is dropped, so an unacked push
	// does not hold forever.
	f.src.now = now.Add(3*time.Minute + attentionDirectPushHold)
	if items := f.collect(t, f.src.collectDirectPush); len(items) != 0 {
		t.Fatalf("items = %+v, want the item expired after the hold", items)
	}
}

// TestAttentionLandedCommitSeesThePinCommit: a landing that re-gated a red
// candidate into a pin commit records it; an unrecorded sha stays false (gt-740vx9).
func TestAttentionLandedCommitSeesThePinCommit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	pin, other := strings.Repeat("d", 40), strings.Repeat("e", 40)
	lf, err := land.RigLandingsFile(f.d.config.TownRoot, attentionRig)
	if err != nil {
		t.Fatalf("RigLandingsFile: %v", err)
	}
	if err := lf.Append(land.LandingRecord{BeadID: "dv-9si47", Rig: attentionRig, LandedCommit: pin, LandedAt: now}); err != nil {
		t.Fatalf("appending a landing record: %v", err)
	}
	if landed, err := f.d.attentionLandedCommit(attentionRig, pin); err != nil || !landed {
		t.Errorf("attentionLandedCommit(%s) = %v, %v; want the pin commit recorded", pin, landed, err)
	}
	if landed, err := f.d.attentionLandedCommit(attentionRig, other); err != nil || landed {
		t.Errorf("attentionLandedCommit(%s) = %v, %v; want an unrecorded sha false", other, landed, err)
	}
}

// gt-vsct7.4: a landing that touched a risk path raises risk:<bead>:<head12>
// until a review note names that head. Only an "OVERSEER REVIEW <head> PASS"
// line clears it (gt-pe01w: a FAIL keeps it open until a later PASS): the
// om-bypass marker "OVERSEER REVIEWED" and a review of another head both leave
// it holding. A FAIL names the finding beads it covers in its summary, and a
// FAIL written before that suffix existed reads the same way (gt-86uzs).
func TestAttentionRiskPath(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	head := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-abc", Head: head, RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
			// A landing that touched nothing on the list is not an item.
			{BeadID: "gt-doc", Head: other, LandedAt: now.Add(-time.Hour)},
		}, nil
	}
	notes := ""
	f.src.riskIssue = func(context.Context, string, string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Notes: notes, Priority: 2}, nil
	}

	items := f.collect(t, f.src.collectRiskPaths)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one risk-path item", items)
	}
	got := items[0]
	if got.Key != "risk:gt-abc:"+head[:12] || got.Kind != attention.KindRiskPath ||
		got.Rig != attentionRig || got.Bead != "gt-abc" || got.SHA != head || got.Severity != attention.SeverityLow {
		t.Errorf("item = %+v, want risk:gt-abc:<head12> with the full head in SHA", got)
	}
	if !strings.Contains(got.Summary, "internal/daemon/attention.go") {
		t.Errorf("summary = %q, want the touched path", got.Summary)
	}

	// The om-bypass marker is not a review of this head.
	notes = land.OverseerReviewedMarker + " " + head
	if items := f.collect(t, f.src.collectRiskPaths); len(items) != 1 {
		t.Errorf("items = %+v, want the item held for %q", items, land.OverseerReviewedMarker)
	}
	// A review of another head does not clear this one.
	notes = land.OverseerReviewMarker + " " + other + " PASS"
	if items := f.collect(t, f.src.collectRiskPaths); len(items) != 1 {
		t.Errorf("items = %+v, want the item held for a review of another head", items)
	}
	// A FAIL review of this head keeps the item open, now saying the review
	// failed (gt-pe01w): the review found a defect, so it is not an ack.
	notes = land.OverseerReviewMarker + " " + head + " FAIL"
	items = f.collect(t, f.src.collectRiskPaths)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want the item held for a FAIL review of this head", items)
	}
	if g := items[0]; g.Key != "risk:gt-abc:"+head[:12] || g.Bead != "gt-abc" || g.Severity != attention.SeverityLow ||
		!strings.Contains(g.Summary, "gt-abc") || !strings.Contains(g.Summary, "FAILED") {
		t.Errorf("item = %+v, want the review-debt item naming gt-abc and the failed review", g)
	}
	// A FAIL naming its findings holds the item and says which beads the
	// landing broke, so the reader knows what the rework answers (gt-86uzs).
	notes = land.OverseerReviewMarker + " " + head + " FAIL findings=gt-f1,gt-f2"
	items = f.collect(t, f.src.collectRiskPaths)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want the item held for a FAIL naming its findings", items)
	}
	if g := items[0]; !strings.Contains(g.Summary, "FAILED") ||
		!strings.Contains(g.Summary, "gt-f1") || !strings.Contains(g.Summary, "gt-f2") {
		t.Errorf("item = %+v, want the summary to name the finding beads", g)
	}
	// A PASS written after the FAIL clears it.
	notes += "\n" + land.OverseerReviewMarker + " " + head + " PASS"
	if items := f.collect(t, f.src.collectRiskPaths); len(items) != 0 {
		t.Errorf("items = %+v, want a later PASS review of this head to clear it", items)
	}
	// A PASS alone clears it too.
	notes = land.OverseerReviewMarker + " " + head + " PASS"
	if items := f.collect(t, f.src.collectRiskPaths); len(items) != 0 {
		t.Errorf("items = %+v, want a PASS review of this head to clear it", items)
	}
	// A FAIL of this head after a PASS of another head still holds.
	notes = land.OverseerReviewMarker + " " + other + " PASS\n" + land.OverseerReviewMarker + " " + head + " FAIL"
	if items := f.collect(t, f.src.collectRiskPaths); len(items) != 1 {
		t.Errorf("items = %+v, want the FAIL of this head to hold past another head's PASS", items)
	}
	// WAIVED and AUDITED clear it too, but only with their reason (gt-r5ne9).
	for _, tc := range []struct {
		notes string
		held  bool
	}{
		{land.OverseerReviewMarker + " " + head + " WAIVED: docs-only", false},
		{land.OverseerReviewMarker + " " + head + " AUDITED: file-level audit", false},
		{land.OverseerReviewMarker + " " + head + " WAIVED", true},
		{land.OverseerReviewMarker + " " + other + " AUDITED: file-level audit", true},
	} {
		notes = tc.notes
		if items := f.collect(t, f.src.collectRiskPaths); (len(items) == 1) != tc.held || len(items) > 1 {
			t.Errorf("notes %q: items = %+v, want held = %v", tc.notes, items, tc.held)
		}
	}
}

// A record whose file list covers more than one commit names the count and
// calls the sha the head; one commit, or no count recorded, keeps the old
// wording, and two landings in a row each report their own head, count and
// files (gt-dhun8o).
func TestAttentionRiskPathNamesTheCommitCount(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	head, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	rec := func(head string, commits int, path string) land.LandingRecord {
		return land.LandingRecord{BeadID: "gt-abc", Head: head, Commits: commits,
			RiskPaths: []string{path}, LandedAt: now}
	}
	for _, tc := range []struct {
		name    string
		records []land.LandingRecord
		want    []string
	}{
		{"two commits", []land.LandingRecord{rec(head, 2, "internal/land/land.go")},
			[]string{"gt-abc landed head " + head[:12] + " (2 commits) touching internal/land/land.go; overseer review wanted"}},
		{"one commit", []land.LandingRecord{rec(head, 1, "internal/land/land.go")},
			[]string{"gt-abc landed " + head[:12] + " touching internal/land/land.go; overseer review wanted"}},
		{"no count", []land.LandingRecord{rec(head, 0, "internal/land/land.go")},
			[]string{"gt-abc landed " + head[:12] + " touching internal/land/land.go; overseer review wanted"}},
		{"two landings in a row", []land.LandingRecord{rec(head, 2, "internal/land/land.go"), rec(other, 1, "internal/daemon/attention.go")},
			[]string{"gt-abc landed head " + head[:12] + " (2 commits) touching internal/land/land.go; overseer review wanted",
				"gt-abc landed " + other[:12] + " touching internal/daemon/attention.go; overseer review wanted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) { return tc.records, nil }
			items := f.collect(t, f.src.collectRiskPaths)
			if len(items) != len(tc.want) {
				t.Fatalf("items = %+v, want %d", items, len(tc.want))
			}
			for i := range tc.want {
				if items[i].Summary != tc.want[i] {
					t.Errorf("item %d summary = %q, want %q", i, items[i].Summary, tc.want[i])
				}
			}
		})
	}
}

// gt-691ob: a bead read that reports no issue and no error leaves nothing to
// judge, so the landing raises no item. Reading its notes anyway would panic
// the tick on the nil.
func TestAttentionRiskPathSkipsABeadReadWithNoIssue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	good := strings.Repeat("a", 40)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-gone", Head: strings.Repeat("b", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now},
			// The same bead again: the cached nil must not panic either.
			{BeadID: "gt-gone", Head: strings.Repeat("c", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now},
			{BeadID: "gt-abc", Head: good, RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now},
		}, nil
	}
	f.src.riskIssue = func(_ context.Context, _, id string) (*beads.Issue, error) {
		if id == "gt-gone" {
			return nil, nil
		}
		return &beads.Issue{ID: id, Priority: 2}, nil
	}

	items := f.collect(t, f.src.collectRiskPaths)
	if len(items) != 1 || items[0].Bead != "gt-abc" {
		t.Fatalf("items = %+v, want the one item of the bead that read back", items)
	}
}

// gt-zevjx: a risk-path item's severity is judged by its landing's own evidence
// (attention.RiskPathSeverity), not by the kind alone. A failed review of a P1
// landing — the machinery the town runs on — is the one that stays high; every
// other, reviewed or not, is review debt the queue holds dozens of, and it is
// low.
func TestAttentionRiskPathSeverityIsReviewDebt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	head := func(seed string) string { return strings.Repeat(seed, 40) }
	landing := func(id, seed string) land.LandingRecord {
		return land.LandingRecord{BeadID: id, Head: head(seed), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)}
	}
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{landing("gt-debt", "a"), landing("gt-core", "b"), landing("gt-new", "c")}, nil
	}
	issues := map[string]*beads.Issue{
		// An ordinary landing whose review found a defect: review debt.
		"gt-debt": {ID: "gt-debt", Priority: 2, Notes: land.OverseerReviewMarker + " " + head("a") + " FAIL findings=gt-f1"},
		// A P1 landing — the daemon, the guards, git, dolt — failed: an incident.
		"gt-core": {ID: "gt-core", Priority: 1, Notes: land.OverseerReviewMarker + " " + head("b") + " FAIL"},
		// A P1 landing nobody has reviewed yet: review debt all the same.
		"gt-new": {ID: "gt-new", Priority: 1},
	}
	f.src.riskIssue = func(_ context.Context, _, id string) (*beads.Issue, error) { return issues[id], nil }

	want := map[string]attention.Severity{
		"gt-debt": attention.SeverityLow,
		"gt-core": attention.SeverityHigh,
		"gt-new":  attention.SeverityLow,
	}
	items := f.collect(t, f.src.collectRiskPaths)
	if len(items) != len(want) {
		t.Fatalf("items = %+v, want one per landing", items)
	}
	for _, it := range items {
		if it.Severity != want[it.Bead] {
			t.Errorf("item %+v is severity %q, want %q", it, it.Severity, want[it.Bead])
		}
	}
}

// gt-zevjx: the debt is quieter than the alarms it sits beside. The same tick
// raises an escalation, a red main and a daemon-down host — each an incident
// that wants somebody now — at the queue's high severity, and the risk-path
// item of an ordinary landing is the low one.
func TestAttentionRiskPathItemIsQuieterThanTheAlarms(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{{BeadID: "gt-abc", Head: strings.Repeat("a", 40),
			RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)}}, nil
	}
	f.src.riskIssue = func(context.Context, string, string) (*beads.Issue, error) {
		return &beads.Issue{ID: "gt-abc", Priority: 2}, nil
	}
	f.src.escalations = func(context.Context) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "hq-1", Title: "the volume is filling"}}, nil
	}
	f.src.redMain = func(context.Context, string) ([]*beads.Issue, error) {
		return []*beads.Issue{{ID: "gt-red", Title: "internal/cmd is red"}}, nil
	}
	severity := map[attention.Kind]attention.Severity{}
	for _, collect := range []func(context.Context) ([]attention.Item, error){
		f.src.collectRiskPaths, f.src.collectEscalations, f.src.collectRedMain,
	} {
		for _, it := range f.collect(t, collect) {
			severity[it.Kind] = it.Severity
		}
	}
	for _, kind := range []attention.Kind{attention.KindEscalation, attention.KindRedMain} {
		if got := severity[kind]; got != attention.SeverityHigh {
			t.Errorf("the %s item is severity %q, want the high an incident carries", kind, got)
		}
	}
	if got := severity[attention.KindRiskPath]; got != attention.SeverityLow {
		t.Errorf("the risk-path item is severity %q, want the low of review debt beside %v", got, severity)
	}
}

// The collector is wired into the tick, and two records naming one bead cost
// one bd show.
func TestAttentionRiskPathTickAndOneReadPerBead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-abc", Head: strings.Repeat("a", 40), RiskPaths: []string{"a"}, LandedAt: now},
			{BeadID: "gt-abc", Head: strings.Repeat("c", 40), RiskPaths: []string{"b"}, LandedAt: now},
		}, nil
	}
	reads := 0
	f.src.riskIssue = func(context.Context, string, string) (*beads.Issue, error) {
		reads++
		return &beads.Issue{}, nil
	}

	st := f.tick(t, now)
	var risk []attention.Item
	for _, it := range st.Items {
		if it.Kind == attention.KindRiskPath {
			risk = append(risk, it)
		}
	}
	if len(risk) != 2 {
		t.Fatalf("risk items = %+v, want one per landing head", risk)
	}
	if reads != 1 {
		t.Errorf("bd shows = %d, want one per bead per tick", reads)
	}
}

// A failed landings read emits no items and keeps the previous tick's.
func TestAttentionRiskPathKeepsItemsWhenTheReadFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return nil, errors.New("landings unreadable")
	}
	prev := attention.State{Updated: now, Items: []attention.Item{{
		Key: "risk:gt-abc:aaaaaaaaaaaa", Kind: attention.KindRiskPath,
		Severity: attention.SeverityHigh, Rig: attentionRig, Summary: "risky landing",
	}}}
	collectors := []attentionCollector{{kind: attention.KindRiskPath, collect: f.src.collectRiskPaths}}
	observed := collectAttention(context.Background(), prev, collectors, func(string, ...any) {})
	if len(observed) != 1 || observed[0].Key != "risk:gt-abc:aaaaaaaaaaaa" {
		t.Fatalf("observed = %+v, want the previous item kept", observed)
	}
}

// gt-hkldq: the starved tiers are their own collector, so a record that will
// not read carries the starved items forward rather than clearing them with
// the RED ones the other collector keeps.
func TestAttentionStarvedTierKeepsItemsWhenTheReadFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.tierSweepRigs = func() []string { return []string{attentionRig} }
	f.src.tierSweep = func(string) (tierSweepState, error) {
		return tierSweepState{}, errors.New("record unreadable")
	}
	prev := attention.State{Updated: now, Items: []attention.Item{{
		Key: "sweep-starved:gastown:race", Kind: attention.KindTierSweepStarved,
		Severity: attention.SeverityLow, Rig: attentionRig, Summary: "race starved",
	}}}
	collectors := []attentionCollector{{kind: attention.KindTierSweepStarved, collect: f.src.collectTierSweepStarved}}
	observed := collectAttention(context.Background(), prev, collectors, func(string, ...any) {})
	if len(observed) != 1 || observed[0].Key != "sweep-starved:gastown:race" {
		t.Fatalf("observed = %+v, want the previous starved item kept", observed)
	}
}

// gt-hkldq: the starved collector stops on a cancelled tick rather than
// reading a record nobody is left to see.
func TestCollectTierSweepStarvedStopsOnACancelledTick(t *testing.T) {
	t.Parallel()
	f := newAttentionFixture(t, time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC))
	f.src.tierSweepRigs = func() []string { return []string{attentionRig} }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.src.collectTierSweepStarved(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// gt-hlo2ac, gt-n5mohc: a tick whose context is done before it starts runs no
// collector and keeps every previous item. A passed deadline logs the deadline
// line; a cancel, such as the daemon's shutdown, logs the canceled line.
func TestCollectAttentionStartsNoCollectorAfterTheDeadline(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want string
	}{
		{"a deadline already past logs the deadline line", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Unix(1, 0))
		}, "attention: tick deadline expired before collector red-main; skipped 2"},
		{"a canceled context logs the canceled line", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, "attention: tick canceled before collector red-main; skipped 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := tc.ctx()
			defer cancel()
			prev := attention.State{Items: []attention.Item{
				{Key: "red-main:prev", Kind: attention.KindRedMain, Severity: attention.SeverityHigh, Summary: "red"},
				{Key: "escalation:prev", Kind: attention.KindEscalation, Severity: attention.SeverityHigh, Summary: "escalated"},
			}}
			var started int
			counting := func(context.Context) ([]attention.Item, error) {
				started++
				return nil, nil
			}
			collectors := []attentionCollector{
				{kind: attention.KindRedMain, collect: counting},
				{kind: attention.KindEscalation, collect: counting},
			}
			var logs []string
			observed := collectAttention(ctx, prev, collectors, func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			})
			if started != 0 {
				t.Errorf("collectors started = %d, want none after the stop", started)
			}
			if !hasKeys(observed, "red-main:prev", "escalation:prev") {
				t.Errorf("observed = %+v, want every previous item kept", observed)
			}
			if len(logs) != 1 || logs[0] != tc.want {
				t.Errorf("logs = %q, want one line %q", logs, tc.want)
			}
		})
	}
}

// gt-hlo2ac, gt-n5mohc: the context is canceled while the first collector runs.
// Its items come through, and the collectors after it start none and keep theirs.
func TestCollectAttentionStopsAtACancelMidTick(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := attention.Item{Key: "red-main:first", Kind: attention.KindRedMain, Severity: attention.SeverityHigh, Summary: "first"}
	prev := attention.State{Items: []attention.Item{
		{Key: "escalation:prev", Kind: attention.KindEscalation, Severity: attention.SeverityHigh, Summary: "escalated"},
		{Key: "rejected:prev", Kind: attention.KindRejectedTwice, Severity: attention.SeverityHigh, Summary: "rejected"},
	}}
	var started int
	counting := func(context.Context) ([]attention.Item, error) {
		started++
		return nil, nil
	}
	collectors := []attentionCollector{
		{kind: attention.KindRedMain, collect: func(context.Context) ([]attention.Item, error) {
			cancel()
			return []attention.Item{first}, nil
		}},
		{kind: attention.KindEscalation, collect: counting},
		{kind: attention.KindRejectedTwice, collect: counting},
	}
	var logs []string
	observed := collectAttention(ctx, prev, collectors, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})
	if started != 0 {
		t.Errorf("collectors started after the deadline = %d, want none", started)
	}
	if !hasKeys(observed, "red-main:first", "escalation:prev", "rejected:prev") {
		t.Errorf("observed = %+v, want the first collector's item and the later collectors' previous items", observed)
	}
	want := "attention: tick canceled before collector escalation; skipped 2"
	if len(logs) != 1 || logs[0] != want {
		t.Errorf("logs = %q, want one line %q", logs, want)
	}
}

// hasKeys reports whether items hold exactly the keys in want, in any order.
func hasKeys(items []attention.Item, want ...string) bool {
	if len(items) != len(want) {
		return false
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		seen[it.Key] = true
	}
	for _, k := range want {
		if !seen[k] {
			return false
		}
	}
	return true
}

// gt-pqpq8: one failed bd show skips that bead alone. The landing whose read
// failed keeps the item it had, a bead that reads back with a PASS for its head
// raises nothing, and the collector returns no error, so the kind is not carried
// forward for the whole pass.
func TestAttentionRiskPathSkipsOneFailedBeadRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	headA, headB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-a", Head: headA, RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
			{BeadID: "gt-b", Head: headB, RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
		}, nil
	}
	f.src.riskIssue = func(_ context.Context, _, id string) (*beads.Issue, error) {
		if id == "gt-a" {
			return nil, context.DeadlineExceeded
		}
		return &beads.Issue{ID: id, Priority: 2, Notes: land.OverseerReviewMarker + " " + headB + " PASS"}, nil
	}
	itemA := attention.Item{Key: "risk:gt-a:" + sha12(headA), Kind: attention.KindRiskPath,
		Severity: attention.SeverityLow, Rig: attentionRig, Bead: "gt-a", SHA: headA, Summary: "gt-a landed"}
	f.src.prev = attention.State{Updated: now, Items: []attention.Item{itemA}}

	items, err := f.src.collectRiskPaths(context.Background())
	if err != nil {
		t.Fatalf("collector: %v, want no error for one failed bead read", err)
	}
	if len(items) != 1 || items[0].Key != itemA.Key {
		t.Errorf("items = %+v, want gt-a's previous item kept and the PASS of gt-b raising none", items)
	}
}

// gt-pqpq8: a failed read with no previous item raises nothing and does not
// abort the pass; the other bead still raises its item. A bead that keeps
// failing is logged once, when it starts failing, not on every tick.
func TestAttentionRiskPathLogsAFailedBeadOnceAndRaisesNothingForIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-a", Head: strings.Repeat("a", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
			{BeadID: "gt-b", Head: strings.Repeat("b", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
		}, nil
	}
	f.src.riskIssue = func(_ context.Context, _, id string) (*beads.Issue, error) {
		if id == "gt-a" {
			return nil, errors.New("bd show: timeout")
		}
		return &beads.Issue{ID: id, Priority: 2}, nil
	}

	for range 3 {
		items := f.collect(t, f.src.collectRiskPaths)
		if len(items) != 1 || items[0].Bead != "gt-b" {
			t.Fatalf("items = %+v, want only gt-b's item while gt-a's read fails", items)
		}
	}
	if n := strings.Count(f.logs.String(), "skipping gt-a"); n != 1 {
		t.Errorf("gt-a logged %d times over three ticks, want once:\n%s", n, f.logs.String())
	}
}

// gt-pqpq8: the collector returns an error only when every bead read failed, so
// the kind is carried forward as a failed collector's is: the previous items
// survive the pass.
func TestAttentionRiskPathErrorsWhenEveryBeadReadFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	headA := strings.Repeat("a", 40)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-a", Head: headA, RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
			{BeadID: "gt-b", Head: strings.Repeat("b", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
		}, nil
	}
	f.src.riskIssue = func(context.Context, string, string) (*beads.Issue, error) {
		return nil, errors.New("bd show: timeout")
	}
	itemA := attention.Item{Key: "risk:gt-a:" + sha12(headA), Kind: attention.KindRiskPath,
		Severity: attention.SeverityLow, Rig: attentionRig, Bead: "gt-a", SHA: headA, Summary: "gt-a landed"}
	prev := attention.State{Updated: now, Items: []attention.Item{itemA}}
	f.src.prev = prev

	if _, err := f.src.collectRiskPaths(context.Background()); err == nil {
		t.Fatal("collector returned no error, want one when every bead read failed")
	}
	collectors := []attentionCollector{{kind: attention.KindRiskPath, collect: f.src.collectRiskPaths}}
	observed := collectAttention(context.Background(), prev, collectors, func(string, ...any) {})
	if len(observed) != 1 || observed[0].Key != itemA.Key {
		t.Errorf("observed = %+v, want the previous item kept when every read failed", observed)
	}
}

// gt-pqpq8: a count short by a failed bead read is not published, so the review
// backlog cannot clear a standing item on it. The count returns once a tick
// reads every bead.
func TestAttentionRiskPathWithholdsTheCountOnAPartialRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	headA := strings.Repeat("a", 40)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-a", Head: headA, RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
			{BeadID: "gt-b", Head: strings.Repeat("b", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
		}, nil
	}
	f.src.riskIssue = func(_ context.Context, _, id string) (*beads.Issue, error) {
		if id == "gt-a" {
			return nil, errors.New("bd show: timeout")
		}
		return &beads.Issue{ID: id, Priority: 2}, nil
	}
	f.src.prev = attention.State{Updated: now, Items: []attention.Item{{
		Key: "risk:gt-a:" + sha12(headA), Kind: attention.KindRiskPath,
		Severity: attention.SeverityLow, Rig: attentionRig, Bead: "gt-a", SHA: headA, Summary: "gt-a landed",
	}}}

	items, err := f.src.collectRiskPaths(context.Background())
	if err != nil {
		t.Fatalf("collector: %v, want no error for one failed bead read", err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %+v, want gt-a's kept item and gt-b's new item", items)
	}
	if f.src.riskCounted {
		t.Errorf("riskCounted = true after a partial read, want the count withheld")
	}
	if f.src.riskOpen != len(items) {
		t.Errorf("riskOpen = %d, want the %d items observed", f.src.riskOpen, len(items))
	}

	f.src.riskIssue = func(_ context.Context, _, id string) (*beads.Issue, error) {
		return &beads.Issue{ID: id, Priority: 2}, nil
	}
	items, err = f.src.collectRiskPaths(context.Background())
	if err != nil {
		t.Fatalf("collector after the read recovered: %v", err)
	}
	if !f.src.riskCounted || f.src.riskOpen != len(items) || len(items) != 2 {
		t.Errorf("after a full read: riskCounted = %v, riskOpen = %d, items = %d; want the count published for two items",
			f.src.riskCounted, f.src.riskOpen, len(items))
	}
}

// gt-pqpq8: a context that ends during a failed read returns the context's
// error, not a skip, and publishes no count.
func TestAttentionRiskPathStopsWhenTheContextEndsDuringAFailedRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.riskLandings = func(string, time.Time) ([]land.LandingRecord, error) {
		return []land.LandingRecord{
			{BeadID: "gt-a", Head: strings.Repeat("a", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
			{BeadID: "gt-b", Head: strings.Repeat("b", 40), RiskPaths: []string{"internal/daemon/attention.go"}, LandedAt: now.Add(-time.Hour)},
		}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reads := 0
	f.src.riskIssue = func(context.Context, string, string) (*beads.Issue, error) {
		reads++
		cancel()
		return nil, errors.New("bd show: killed")
	}

	_, err := f.src.collectRiskPaths(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("collector error = %v, want context.Canceled", err)
	}
	if reads != 1 {
		t.Errorf("bd shows = %d, want the pass to stop after the cancelled read", reads)
	}
	if f.src.riskCounted {
		t.Errorf("riskCounted = true after the context ended, want the count withheld")
	}
}

// A failed ls-remote emits no items and keeps the previous tick's.
func TestAttentionDirectPushKeepsItemsWhenTheReadFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.tips = &directPushTips{}
	f.src.remoteTip = func(string) (string, error) { return "", errors.New("origin unreachable") }

	prev := attention.State{Updated: now, Items: []attention.Item{{
		Key: "direct-push:gastown:cccc00000000", Kind: attention.KindDirectPush,
		Severity: attention.SeverityHigh, Rig: attentionRig, Summary: "main -> cccc00000000 with no landing record",
	}}}
	collectors := []attentionCollector{{kind: attention.KindDirectPush, collect: f.src.collectDirectPush}}
	observed := collectAttention(context.Background(), prev, collectors, func(string, ...any) {})
	if len(observed) != 1 || observed[0].Key != "direct-push:gastown:cccc00000000" {
		t.Fatalf("observed = %+v, want the previous item kept", observed)
	}
}

// The observed tip and the raised push survive a daemon restart: a fresh
// collector reading tips.json off disk raises the same item without judging
// the tip again.
func TestDirectPushTipsSurviveARestart(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	town := t.TempDir()
	const sha = "cccc000000000000000000000000000000000000"
	if err := writeDirectPushTips(town, directPushTips{Rigs: []directPushTip{{
		Rig: attentionRig, Tip: sha, Pushes: []directPush{{SHA: sha, FirstSeen: now, Author: "Alice", Subject: "straight to main"}},
	}}}, now); err != nil {
		t.Fatal(err)
	}

	tips, err := readDirectPushTips(town)
	if err != nil {
		t.Fatal(err)
	}
	src := &attentionSources{
		d:            &Daemon{config: &Config{TownRoot: town}, logger: log.New(io.Discard, "", 0)},
		now:          now.Add(time.Minute),
		landingRigs:  func() []string { return []string{attentionRig} },
		tips:         &tips,
		remoteTip:    func(string) (string, error) { return sha, nil },
		landedCommit: func(string, string) (bool, error) { return false, nil },
		commitInfo:   func(string, string) (string, string) { return "", "" },
	}
	items, err := src.collectDirectPush(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Key != "direct-push:gastown:cccc00000000" {
		t.Fatalf("items = %+v, want the persisted push raised again", items)
	}
}

// TestCollectTierSweepRed_RaisesTheRedTiersAndClearsOnGreen walks one rig's
// sweep record from RED to GREEN through a full tick, so the item's clear is
// the reconcile's, not a collector-local special case (gt-vsct7.5).
func TestCollectTierSweepRed_RaisesTheRedTiersAndClearsOnGreen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 15, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.tierSweepRigs = func() []string { return []string{attentionRig} }
	f.src.tierSweep = func(string) (tierSweepState, error) {
		return tierSweepState{Tiers: map[string]tierSweepTierResult{
			"shell":       {Verdict: tierSweepRed, Passed: 5, Failed: 1, FailedNames: []string{"scripts/x.sh"}},
			"integration": {Verdict: tierSweepGreen, Passed: 29},
		}}, nil
	}

	st := f.tick(t, now)
	it, ok := attention.Find(st, "sweep:gastown:shell")
	if !ok {
		t.Fatalf("items = %+v, want sweep:gastown:shell", st.Items)
	}
	if it.Kind != attention.KindTierSweepRed || it.Severity != attention.SeverityHigh || it.Rig != attentionRig {
		t.Errorf("item = %+v", it)
	}
	if _, ok := attention.Find(st, "sweep:gastown:integration"); ok {
		t.Error("a GREEN tier raised an item")
	}

	// The tier goes green: the next tick clears the item.
	f.src.tierSweep = func(string) (tierSweepState, error) {
		return tierSweepState{Tiers: map[string]tierSweepTierResult{
			"shell":       {Verdict: tierSweepGreen, Passed: 6},
			"integration": {Verdict: tierSweepGreen, Passed: 29},
		}}, nil
	}
	st = f.tick(t, now.Add(time.Minute))
	if _, ok := attention.Find(st, "sweep:gastown:shell"); ok {
		t.Errorf("items = %+v, want the shell item cleared", st.Items)
	}
}

// gt-hkldq: a starved tier is not a red one. The tick raises it through its
// own collector, at its own kind and low severity, so the queue does not read a
// tier nobody measured as a tier that failed.
func TestAttentionTickRaisesAStarvedTierApartFromRed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 15, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.tierSweepRigs = func() []string { return []string{attentionRig} }
	f.src.tierSweep = func(string) (tierSweepState, error) {
		return tierSweepState{
			Tiers:   map[string]tierSweepTierResult{"race": {Verdict: tierSweepRed, SHA: "abc123"}},
			Starved: map[string]int{"race": tierSweepStarvedAlertAfter},
		}, nil
	}

	st := f.tick(t, now)
	red, ok := attention.Find(st, "sweep:gastown:race")
	if !ok {
		t.Fatalf("items = %+v, want sweep:gastown:race", st.Items)
	}
	if red.Kind != attention.KindTierSweepRed || red.Severity != attention.SeverityHigh {
		t.Errorf("red item = %+v, want the sweep's RED kind at high severity", red)
	}
	starved, ok := attention.Find(st, "sweep-starved:gastown:race")
	if !ok {
		t.Fatalf("items = %+v, want sweep-starved:gastown:race", st.Items)
	}
	if starved.Kind != attention.KindTierSweepStarved || starved.Severity != attention.SeverityLow {
		t.Errorf("starved item = %+v, want the starved kind at low severity", starved)
	}
}

// TestCollectTierSweepRed_NoRigsWhenThePatrolIsOff pins that turning the patrol
// off clears its items rather than holding a stale red forever.
func TestCollectTierSweepRed_NoRigsWhenThePatrolIsOff(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 15, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	f.src.tierSweep = func(string) (tierSweepState, error) {
		return tierSweepState{Tiers: map[string]tierSweepTierResult{
			"shell": {Verdict: tierSweepRed, Failed: 1},
		}}, nil
	}
	if items := f.collect(t, f.src.collectTierSweepRed); len(items) != 0 {
		t.Errorf("items = %+v, want none: the fixture's sweep patrol is off", items)
	}
}

// TestWriteAttentionRiskAuditDoesNotStarveTheCollectors covers gt-0h4i0: the
// resolved-FAIL audit runs under the tick's context before the collectors, and
// its bd reads are unbounded by how many risk-path landings there are. An audit
// whose read will not answer used to spend the whole budget, so the collectors
// ran on an expired context and the queue went stale. The audit now gets a
// bounded share, and a collector behind it still answers.
func TestWriteAttentionRiskAuditDoesNotStarveTheCollectors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	f := newAttentionFixture(t, now)
	w := newRiskAuditWorld(f)
	head := strings.Repeat("a", 40)
	w.land("gt-abc", head, failNote(head, "gt-fa"))
	w.status["gt-fa"] = "closed"
	// The audit's read of the finding never answers: it holds until its own
	// context ends, the shape of a bd show that has stopped responding.
	f.src.findingIssue = func(ctx context.Context, _ string) (*beads.Issue, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	// The tick's budget is short so the test does not wait out the real one,
	// and the one item it must end up carrying is the escalation below.
	var collectorErr error
	f.src.escalations = func(ctx context.Context) ([]*beads.Issue, error) {
		if err := ctx.Err(); err != nil {
			collectorErr = err
			return nil, err
		}
		return []*beads.Issue{{ID: "gt-esc", Title: "an unhandled escalation"}}, nil
	}

	f.d.writeAttentionWith(400*time.Millisecond, func(time.Time) *attentionSources { return f.src })

	if collectorErr != nil {
		t.Fatalf("the collectors ran on an expired context (%v): the audit spent the whole tick", collectorErr)
	}
	// The audit running out of its own share reads differently from a failed
	// read, so the operator can tell a slow bd from a broken one.
	if got := f.logs.String(); !strings.Contains(got, "stopped at its") {
		t.Errorf("log = %q, want the audit's share running out named", got)
	}
	st, err := attention.ReadState(f.d.config.TownRoot)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	itemByKey(t, st, "esc:gt-esc")
}
